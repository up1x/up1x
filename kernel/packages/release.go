package packages

import (
	"archive/tar"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/up1x/up1x/kernel/yamlval"
)

// Bounds of what a release gives: its checksum file, an archive, and the
// content of an archive.
const (
	maxChecksums = 1 << 20
	maxArchive   = 256 << 20
	maxUnpacked  = 1 << 30
)

// passMode is the mode of the folders that lead to a program in the cache:
// the runAs user of a kernel that runs as root passes through them, and no
// other user lists them.
const passMode = 0o711

// makePass makes the folder dir and those above it that are missing, with
// passMode whatever the umask. It leaves one that exists as it is.
func makePass(dir string) error {
	err := os.Mkdir(dir, passMode) //nolint:gosec // see passMode
	if errors.Is(err, fs.ErrNotExist) && dir != filepath.Dir(dir) {
		if err := makePass(filepath.Dir(dir)); err != nil {
			return err
		}
		err = os.Mkdir(dir, passMode) //nolint:gosec // see passMode
	}
	if errors.Is(err, fs.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return os.Chmod(dir, passMode) //nolint:gosec // see passMode
}

// Binary is an archive of a release that holds the program of a plugin for
// one system.
type Binary struct {
	// Name is the name of the archive, <package>_<version>_<os>_<arch>.tar.gz.
	Name string `json:"name" yaml:"name"`
	// Digest is "sha256:" and the lowercase hex SHA-256 of its bytes.
	Digest string `json:"digest" yaml:"digest"`
}

// release is the program of the plugin of a Package from git.
type release struct {
	// program is its path in the cache.
	program string
	// binaries are the archives for every system, sorted by name.
	binaries []Binary
	// err is why there is no program. It is set too for a Package that has
	// no plugin or is not valid, whose program nothing asks for.
	err error
}

// release returns the program of the plugin of the Package src in co, from
// the cache or else from the release of its tag.
func (o *Options) release(ctx context.Context, src Source, co *checkout, pin Pin) release {
	p := co.head(src)
	if p == nil || p.Spec.Plugin == nil || entryProblem(p.Spec.Plugin.Entry) != "" {
		return release{err: errors.New("the Package changed while it was fetched; run the command again")}
	}
	base, err := releaseURL(src, co)
	if err != nil {
		return release{err: err}
	}
	var r release
	from := "up1x.lock"
	if pin.Commit == co.commit && !pin.Update {
		r.binaries = pin.Binaries
	}
	if len(r.binaries) == 0 {
		if o.Offline {
			return release{err: offlineError("up1x.lock does not record its checksums yet; run the command without --offline to fetch them")}
		}
		from = "the release"
		if r.binaries, err = o.checksums(ctx, base, p.Name()+"_"+p.Spec.Version+"_"); err != nil {
			return release{err: err}
		}
	}
	asset := fmt.Sprintf("%s_%s_%s_%s.tar.gz", p.Name(), p.Spec.Version, runtime.GOOS, runtime.GOARCH)
	i := slices.IndexFunc(r.binaries, func(b Binary) bool { return b.Name == asset })
	if i < 0 {
		var names []string
		for _, b := range r.binaries {
			names = append(names, b.Name)
		}
		return release{err: fmt.Errorf("%s has no %s, the one for this system; it has %s", from, asset, strings.Join(names, ", "))}
	}
	r.program, r.err = o.program(ctx, base+url.PathEscape(asset), r.binaries[i], p.Spec.Plugin.Entry, from)
	return r
}

// head returns the Package src in co with its manifest, spec and version
// alone, or nil when they are not valid, which Load reports.
func (co *checkout) head(src Source) *Package {
	r, err := os.OpenRoot(co.dir)
	if err != nil {
		return nil
	}
	defer func() { _ = r.Close() }()
	l := &loader{}
	pl := l.folder(r, &Package{Source: src}, co, yamlval.Position{})
	if !pl.head() {
		return nil
	}
	return pl.p
}

// releaseURL returns the URL that the assets of the release of co, a
// checkout of src, are under.
func releaseURL(src Source, co *checkout) (string, error) {
	u, err := url.Parse(src.Repository)
	if err != nil {
		return "", err
	}
	repo := strings.TrimSuffix(strings.Trim(u.EscapedPath(), "/"), ".git")
	if u.Scheme == "file" || !strings.EqualFold(u.Host, "github.com") || strings.Count(repo, "/") != 1 {
		return "", errors.New("only the releases of a repository of github.com are supported; use a local Package, written ./path, whose program is built")
	}
	if co.version == "" {
		return "", fmt.Errorf("a release belongs to the tag of a version, which %s is not", src.Ref)
	}
	// The tag of a Package in a folder has a / in it, which GitHub writes
	// as %2F in the URLs of its assets.
	return "https://github.com/" + repo + "/releases/download/" + url.PathEscape(src.tagPrefix()+co.version) + "/", nil
}

var (
	// system is what follows the version in the name of an archive.
	system    = regexp.MustCompile(`^[a-z0-9]+_[a-z0-9_]+\.tar\.gz$`)
	sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// checksums returns the archives that the checksum file of the release under
// base lists, sorted by name. Their names start with prefix.
func (o *Options) checksums(ctx context.Context, base, prefix string) ([]Binary, error) {
	file := prefix + "checksums.txt"
	var text strings.Builder
	if err := o.download(ctx, base+url.PathEscape(file), maxChecksums, &text); err != nil {
		return nil, err
	}
	var out []Binary
	for line := range strings.Lines(text.String()) {
		f := strings.Fields(line)
		if len(f) != 2 {
			continue
		}
		// sha256sum puts a * before the name of a file it read as binary.
		name := strings.TrimPrefix(f[1], "*")
		if rest, ok := strings.CutPrefix(name, prefix); !ok || !system.MatchString(rest) {
			continue
		}
		sum := strings.ToLower(f[0])
		if !sha256Hex.MatchString(sum) {
			return nil, fmt.Errorf("%s of the release has no SHA-256 of %s", file, name)
		}
		if slices.ContainsFunc(out, func(b Binary) bool { return b.Name == name }) {
			return nil, fmt.Errorf("%s of the release lists %s twice", file, name)
		}
		out = append(out, Binary{Name: name, Digest: "sha256:" + sum})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s of the release lists no archive named %s<os>_<arch>.tar.gz", file, prefix)
	}
	slices.SortFunc(out, func(a, b Binary) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// program returns the path in the cache of the file name of the archive b,
// which is at address when the cache does not hold it. from says where the
// digest of b comes from. The address is part of its name in the cache, so
// that a lock file cannot pass off a program of another Package as this one.
func (o *Options) program(ctx context.Context, address string, b Binary, name, from string) (string, error) {
	key := sha256.Sum256([]byte(address + "\n" + b.Digest + "\n" + name))
	programs := filepath.Join(o.Cache, "programs")
	dir := filepath.Join(programs, hex.EncodeToString(key[:16]))
	program := filepath.Join(entry{dir: dir}.files(), filepath.FromSlash(name))
	if e, ok := readEntry(dir); ok && e.Program == name && e.intact() {
		return program, nil
	}
	if o.Offline {
		return "", fmt.Errorf("%s %w; run the command without --offline to fetch it", b.Name, errNotCached)
	}
	tmp, err := os.MkdirTemp(o.Cache, "fetch-")
	if err != nil {
		return "", fmt.Errorf("make a folder to fetch into: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	archive, err := os.Create(filepath.Join(tmp, "archive")) //nolint:gosec // a file of the folder just made
	if err != nil {
		return "", err
	}
	defer func() { _ = archive.Close() }()
	sum := sha256.New()
	if err := o.download(ctx, address, maxArchive, io.MultiWriter(archive, sum)); err != nil {
		return "", err
	}
	if got := "sha256:" + hex.EncodeToString(sum.Sum(nil)); got != b.Digest {
		return "", fmt.Errorf("%s has the checksum %s, not %s as %s says; it was replaced, so nothing of it is used", b.Name, got, b.Digest, from)
	}
	if _, err := archive.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	e := entry{dir: filepath.Join(tmp, "entry"), Program: name}
	if err := makePass(e.files()); err != nil {
		return "", err
	}
	if err := unpack(archive, name, e.files(), maxUnpacked); err != nil {
		return "", fmt.Errorf("unpack %s: %w", b.Name, err)
	}
	if err := e.seal(); err != nil {
		return "", err
	}
	if err := errors.Join(makePass(programs), os.Chmod(programs, passMode)); err != nil { //nolint:gosec // see passMode
		return "", err
	}
	if _, err := place(e.dir, dir, filepath.Join(tmp, "old")); err != nil {
		return "", fmt.Errorf("keep the program in the cache: %w", err)
	}
	return program, nil
}

// unpack writes the file name of the .tar.gz archive r, whose content is at
// most limit bytes, into the folder dir.
// The other files of the archive, such as a license, are left out, but a
// path that leads out of it is an error in any of them.
func unpack(r io.Reader, name, dir string, limit int64) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	z, err := gzip.NewReader(r)
	if err != nil {
		return err
	}
	found := false
	for t := tar.NewReader(http.MaxBytesReader(nil, z, limit)); ; {
		h, err := t.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return tooLarge(err)
		}
		p := strings.TrimSuffix(strings.TrimPrefix(h.Name, "./"), "/")
		if p != "" && !fs.ValidPath(p) {
			return fmt.Errorf("the path %q is not a clean path inside the archive", h.Name)
		}
		if p != name {
			continue
		}
		switch {
		case found:
			return fmt.Errorf("it has the file %s twice", name)
		case h.Typeflag != tar.TypeReg:
			return fmt.Errorf("entry %s is not a regular file", name)
		case h.Mode&0o111 == 0:
			return fmt.Errorf("entry %s is not executable", name)
		}
		if err := writeProgram(root, name, t); err != nil {
			return tooLarge(err)
		}
		found = true
	}
	if !found {
		return fmt.Errorf("it has no file %s, the entry of the plugin", name)
	}
	return nil
}

func writeProgram(root *os.Root, name string, r io.Reader) (err error) {
	// The modes are set apart from making each, for the umask.
	for dir := range prefixes(name) {
		if dir == name {
			break
		}
		if err := errors.Join(root.Mkdir(dir, passMode), root.Chmod(dir, passMode)); err != nil {
			return err
		}
	}
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o755)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	if _, err := io.Copy(f, r); err != nil {
		return err
	}
	return f.Chmod(0o755)
}

// download writes what address gives to w, at most limit bytes. The
// certificate of every server on the way is verified, as the standard
// library does.
func (o *Options) download(ctx context.Context, address string, limit int64, w io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return err
	}
	// The checksum is that of the bytes as they are served.
	req.Header.Set("Accept-Encoding", "identity")
	client := http.Client{Transport: o.transport(), CheckRedirect: func(req *http.Request, via []*http.Request) error {
		switch {
		case req.URL.Scheme != "https":
			return errors.New("it leads to a URL that is not https")
		case len(via) >= 10:
			return errors.New("it leads to more than 10 other URLs")
		}
		return nil
	}}
	defer client.CloseIdleConnections()
	resp, err := client.Do(req)
	if e, ok := errors.AsType[*url.Error](err); ok {
		// Its text holds the last URL, which may be signed.
		err = e.Err
	}
	if err != nil {
		return fmt.Errorf("download %s: %w", address, err)
	}
	defer func() { _ = resp.Body.Close() }()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return fmt.Errorf("%s does not exist; the tag needs a release with that file, in a repository that is not private", address)
	case resp.StatusCode != http.StatusOK:
		return fmt.Errorf("download %s: the server answers %d", address, resp.StatusCode)
	}
	if _, err := io.Copy(w, http.MaxBytesReader(nil, resp.Body, limit)); err != nil {
		return fmt.Errorf("download %s: %w", address, tooLarge(err))
	}
	return nil
}

// transport returns what the requests for releases go through.
func (o *Options) transport() http.RoundTripper {
	standard, ok := http.DefaultTransport.(*http.Transport)
	if o.Releases != nil || !ok {
		return o.Releases
	}
	t := standard.Clone()
	t.Proxy = o.proxy
	return t
}

// proxy returns the proxy for req: that of Env, as git gets it, or else that
// of the environment of the kernel.
func (o *Options) proxy(req *http.Request) (*url.URL, error) {
	env := func(name string) string { return cmp.Or(o.Env[name], o.Env[strings.ToLower(name)]) }
	address := env("HTTPS_PROXY")
	if address == "" {
		return http.ProxyFromEnvironment(req)
	}
	// shortcut: NO_PROXY of Env is read as names of domains and *, without
	// ports or address ranges; enough while releases come from github.com.
	for item := range strings.SplitSeq(env("NO_PROXY"), ",") {
		domain := strings.TrimPrefix(strings.TrimPrefix(strings.ToLower(strings.TrimSpace(item)), "*"), ".")
		host := strings.ToLower(req.URL.Hostname())
		if strings.TrimSpace(item) == "*" || domain != "" && (host == domain || strings.HasSuffix(host, "."+domain)) {
			return nil, nil
		}
	}
	if !strings.Contains(address, "://") {
		address = "http://" + address
	}
	u, err := url.Parse(address)
	if err != nil || u.Host == "" {
		// Its text may hold a password.
		return nil, errors.New("HTTPS_PROXY is not the URL of a proxy")
	}
	return u, nil
}

// tooLarge says which bound err is about, if it is about one.
func tooLarge(err error) error {
	if e, ok := errors.AsType[*http.MaxBytesError](err); ok {
		return fmt.Errorf("it is larger than %d MiB", e.Limit>>20)
	}
	return err
}
