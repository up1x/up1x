package packages

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/up1x/up1x/kernel/internal/fileowner"
	"github.com/up1x/up1x/kernel/manifest"
	"github.com/up1x/up1x/kernel/semver"
)

// Bounds of one git command: one that asks for the refs of a repository,
// and one that fetches or reads objects.
const (
	refsTimeout  = time.Minute
	fetchTimeout = 10 * time.Minute
)

// Bounds of what a repository can write before the user is asked about its
// Package: the files of the Package and their size, and the folder that git
// fetches into, which is looked at every fetchLook.
const (
	maxFiles  = 10_000
	maxSize   = 256 << 20
	maxFetch  = 1 << 30
	fetchLook = 200 * time.Millisecond
)

// maxLink bounds the target of a symbolic link, and maxStderr what a message
// quotes of git.
const (
	maxLink   = 4096
	maxStderr = 1000
)

// gitConfig keeps git from running anything but itself, its transports and
// the credential helpers of the user, and from waiting on a dead server.
var gitConfig = []string{
	"-c", "core.hooksPath=/dev/null",
	"-c", "core.fsmonitor=false",
	"-c", "gc.auto=0",
	"-c", "maintenance.auto=false",
	"-c", "protocol.version=2",
	"-c", "credential.interactive=false",
	"-c", "http.lowSpeedLimit=1000",
	"-c", "http.lowSpeedTime=30",
}

// CacheDir returns the folder that Packages from git are kept in: up1x
// under XDG_CACHE_HOME, or ~/.cache/up1x when XDG_CACHE_HOME is not set or is
// not an absolute path. macOS uses the same folder. For root, whose home is
// closed to the runAs user that plugins run as, it is /var/cache/up1x instead.
func CacheDir() (string, error) {
	if x := os.Getenv("XDG_CACHE_HOME"); filepath.IsAbs(x) {
		return filepath.Join(x, "up1x"), nil
	}
	if os.Geteuid() == 0 {
		return "/var/cache/up1x", nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("find the cache folder: %w", err)
	}
	if !filepath.IsAbs(home) {
		return "", fmt.Errorf("find the cache folder: home folder %q is not an absolute path", home)
	}
	return filepath.Join(home, ".cache", "up1x"), nil
}

// checkout is the files of a Package from git, in the cache.
type checkout struct {
	dir, commit string
	// version is the version its tag names, empty for a ref that is not
	// the tag of a version.
	version string
	// skipped are the files of the commit that dir leaves out.
	skipped  []string
	warnings []string
	// release holds the program of its plugin.
	release release
}

// Fetched is what Fetch found of one item.
type Fetched struct {
	// pin is what the lock file recorded of the item.
	pin Pin
	co  *checkout
	err error
}

// errNotCached is a commit, or an archive of its release, that the lock file
// records and the cache lacks, when nothing may be fetched.
var errNotCached = errors.New("is not in the cache")

// NotCached reports whether an item of found could not be used only because
// the cache lacks the commit, or the program of it, that the lock file
// records.
func NotCached(found map[string]Fetched) bool {
	for _, f := range found {
		if errors.Is(f.err, errNotCached) || f.co != nil && errors.Is(f.co.release.err, errNotCached) {
			return true
		}
	}
	return false
}

// offlineError is what only a fetch can tell.
type offlineError string

func (e offlineError) Error() string { return string(e) }

// NeedsFetch reports whether an item of found could not be used only because
// nothing may be fetched.
func NeedsFetch(found map[string]Fetched) bool {
	for _, f := range found {
		err := f.err
		if f.co != nil {
			err = f.co.release.err
		}
		if _, ok := errors.AsType[offlineError](err); ok || errors.Is(err, errNotCached) {
			return true
		}
	}
	return false
}

// Fetch puts in the cache the Packages from git that the Project lists under
// packages, and returns what it found of each item, for Options.Fetched. The
// error is that of ctx: Load reports what is wrong with an item.
func Fetch(ctx context.Context, project *manifest.Manifest, opts Options) (map[string]Fetched, error) {
	found := map[string]Fetched{}
	items, _ := project.Object.Spec["packages"].([]any)
	for _, v := range items {
		item, _ := v.(string)
		src, err := ParseSource(item)
		if err != nil || src.Kind == Local {
			continue
		}
		f := Fetched{pin: opts.Pins[item]}
		if f.co, f.err = opts.checkout(ctx, src, f.pin); f.err == nil {
			f.co.release = opts.release(ctx, src, f.co, f.pin)
		}
		found[item] = f
	}
	return found, ctx.Err()
}

// target is the commit of a source, and how to get it.
type target struct {
	commit, version string
	// history is the ref whose whole history must hold commit, empty when
	// the repository just said that the ref of the source is commit.
	history  string
	warnings []string
}

// entry returns the folder of the cache for commit of src. The repository is
// part of its name, so that a commit of one is never taken for a commit of
// another.
func (o *Options) entry(src Source, commit string) string {
	sum := sha256.Sum256([]byte(src.Repository + "//" + src.Folder))
	return filepath.Join(o.Cache, "packages", hex.EncodeToString(sum[:16]), commit)
}

// checkout returns the files of src at the commit of pin, or, when pin does
// not fit src, at the commit its version or ref resolves to now.
func (o *Options) checkout(ctx context.Context, src Source, pin Pin) (*checkout, error) {
	if o.Cache == "" {
		dir, err := CacheDir()
		if err != nil {
			return nil, err
		}
		o.Cache = dir
	}
	refVersion := ""
	if v, err := semver.Parse(strings.TrimPrefix(src.Ref, "v")); err == nil && src.Ref != v.String() {
		refVersion = v.String()
	}
	if err := o.prepare(); err != nil {
		return nil, err
	}
	pinned := pin.Commit != "" && !pin.Update
	if pinned && src.Ref == "" {
		v, err := semver.Parse(pin.Version)
		pinned = err == nil && src.matches(v)
	}
	if pinned {
		t := target{commit: pin.Commit, version: refVersion}
		if src.Ref == "" {
			t.version = pin.Version
		}
		// The lock file has the digest of the content, which Load checks.
		if e, ok := readEntry(o.entry(src, t.commit)); ok {
			return t.at(src, e), nil
		}
	}
	if o.Offline {
		if pinned {
			return nil, fmt.Errorf("commit %s %w; run the command without --offline to fetch it", pin.Commit, errNotCached)
		}
		return nil, offlineError("up1x.lock does not record it yet; run the command without --offline to find its version")
	}

	tmp, err := os.MkdirTemp(o.Cache, "fetch-")
	if err != nil {
		return nil, fmt.Errorf("make a folder to fetch into: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	g := &repository{dir: filepath.Join(tmp, "git"), url: src.Repository, env: o.Env}
	// The commits of hosts are SHA-1, whatever git makes by default.
	if _, err := g.git(ctx, refsTimeout, "init", "--quiet", "--bare", "--object-format=sha1", "--template=", g.dir); err != nil {
		return nil, err
	}
	var t target
	if src.Ref == "" {
		t, err = g.resolveVersion(ctx, src, pin, pinned)
	} else {
		t, err = g.resolveRef(ctx, src, refVersion, pin, pinned)
	}
	if err != nil {
		return nil, err
	}
	dir := o.entry(src, t.commit)
	if e, ok := readEntry(dir); ok && e.intact() {
		return t.at(src, e), nil
	}
	if err := g.fetch(ctx, t); err != nil {
		return nil, err
	}
	made := filepath.Join(tmp, "entry")
	if err := g.extract(ctx, t.commit, src.Folder, made); err != nil {
		return nil, err
	}
	e, err := place(made, dir, filepath.Join(tmp, "old"))
	if err != nil {
		return nil, fmt.Errorf("keep the Package in the cache: %w", err)
	}
	return t.at(src, e), nil
}

// prepare makes the cache folder, which only the user may write to, unless
// nothing may be fetched into it.
func (o *Options) prepare() error {
	if _, err := os.Stat(o.Cache); o.Offline && errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err := makePass(o.Cache); err != nil {
		return fmt.Errorf("make the cache folder: %w", err)
	}
	info, err := os.Stat(o.Cache)
	if err != nil {
		return fmt.Errorf("check the cache folder: %w", err)
	}
	if err := fileowner.Check(o.Cache, info); err != nil {
		return err
	}
	if perm := info.Mode().Perm(); perm&0o022 != 0 {
		return fmt.Errorf("other users may write to the cache folder %s (mode %04o); run chmod 700 %s", o.Cache, perm, o.Cache)
	} else if perm&0o011 != 0o011 {
		if err := os.Chmod(o.Cache, perm|0o011); err != nil {
			return fmt.Errorf("let the programs in the cache folder be reached: %w", err)
		}
	}
	return nil
}

// at returns the checkout of t for src in dir.
func (t target) at(src Source, e entry) *checkout {
	if src.Ref != "" && t.version == "" {
		t.warnings = append(t.warnings, fmt.Sprintf("%s follows %s, which is not the tag of a version and may move; up1x.lock keeps it at commit %s", src, src.Ref, t.commit))
	}
	return &checkout{dir: e.files(), commit: t.commit, version: t.version, skipped: e.skipped(), warnings: t.warnings}
}

// repository is a remote repository and the folder of a bare repository to
// fetch it into.
type repository struct {
	dir, url string
	// env holds more variables for git, by name.
	env map[string]string
}

// resolveVersion returns the commit of the tag of the version of pin, when
// pinned, or else of the highest version that src requires.
func (g *repository) resolveVersion(ctx context.Context, src Source, pin Pin, pinned bool) (target, error) {
	prefix := "refs/tags/" + src.tagPrefix()
	refs, err := g.refs(ctx, prefix+"*")
	if err != nil {
		return target{}, err
	}
	var all, matching []semver.Version
	for ref := range refs {
		text, ok := strings.CutPrefix(ref, prefix)
		if !ok {
			continue
		}
		// A tag that is not a version is not one of the Package.
		if v, err := semver.Parse(text); err == nil {
			all = append(all, v)
			if src.matches(v) {
				matching = append(matching, v)
			}
		}
	}
	if pinned {
		commit, ok := refs[prefix+pin.Version]
		if !ok {
			return target{}, fmt.Errorf("the repository no longer has the tag %s%s that up1x.lock records", src.tagPrefix(), pin.Version)
		}
		return moved(src, target{commit: commit, version: pin.Version}, pin), nil
	}
	if len(matching) == 0 {
		return target{}, noVersion(src, all)
	}
	v := slices.MaxFunc(matching, compareVersions)
	t := target{commit: refs[prefix+v.String()], version: v.String()}
	if pin.Update && t.version == pin.Version {
		t = moved(src, t, pin)
	}
	return t, nil
}

// compareVersions orders versions, those that differ only in their build
// metadata by its text, so that the choice does not depend on chance.
func compareVersions(a, b semver.Version) int {
	if c := semver.Compare(a, b); c != 0 {
		return c
	}
	return strings.Compare(a.Build, b.Build)
}

// noVersion returns the error of src when none of the versions all that its
// repository has matches its requirement.
func noVersion(src Source, all []semver.Version) error {
	if len(all) == 0 {
		return fmt.Errorf("the repository has no tag of a version, written %s<version>", src.tagPrefix())
	}
	if src.Exact != "" {
		return fmt.Errorf("the repository has no tag %s%s", src.tagPrefix(), src.Exact)
	}
	slices.SortFunc(all, compareVersions)
	slices.Reverse(all)
	for _, v := range all {
		if e, ok := errors.AsType[*semver.MismatchError](src.Req.Check(v)); ok && e.Prerelease {
			return fmt.Errorf("no tag matches: %w", e)
		}
	}
	return fmt.Errorf("no tag matches %s; the highest version is %s", src.Req, all[0])
}

// moved returns t, warning when the tag of its version is no longer at the
// commit of pin.
func moved(src Source, t target, pin Pin) target {
	if t.commit != pin.Commit {
		t.warnings = append(t.warnings, fmt.Sprintf("the tag of version %s of %s moved from commit %s, which up1x.lock records, to %s; a tag of a version should never move", t.version, src, pin.Commit, t.commit))
	}
	return t
}

// resolveRef returns the commit of the tag or branch of src, whose name
// says version when it is the tag of one. A ref that is not, and that moved
// since pin, stays at the commit of pin.
func (g *repository) resolveRef(ctx context.Context, src Source, version string, pin Pin, pinned bool) (target, error) {
	tag, branch := "refs/tags/"+src.Ref, "refs/heads/"+src.Ref
	refs, err := g.refs(ctx, tag, tag+peeled, branch)
	if err != nil {
		return target{}, err
	}
	ref := tag
	if refs[tag] == "" {
		ref = branch
	}
	t := target{commit: refs[ref], version: version}
	switch {
	case t.commit == "":
		return target{}, fmt.Errorf("the repository has no branch or tag %s", src.Ref)
	case version != "" && pin.Commit != "":
		return moved(src, t, pin), nil
	case !pinned || t.commit == pin.Commit:
		return t, nil
	}
	return target{commit: pin.Commit, history: ref}, nil
}

// peeled ends the name that git gives the commit an annotated tag leads to.
const peeled = "^{}"

// refs returns the commit of each ref of the repository that patterns match.
func (g *repository) refs(ctx context.Context, patterns ...string) (map[string]string, error) {
	out, err := g.git(ctx, refsTimeout, append([]string{"ls-remote", "--quiet", "--", g.url}, patterns...)...)
	if err != nil {
		return nil, err
	}
	refs := map[string]string{}
	for line := range strings.Lines(out) {
		id, ref, ok := strings.Cut(strings.TrimSuffix(line, "\n"), "\t")
		if !ok {
			continue
		}
		// The commit of an annotated tag follows the line of the tag itself.
		refs[strings.TrimSuffix(ref, peeled)] = id
	}
	return refs, nil
}

// fetch fetches the commit of t, and stops once the repository takes more than
// maxFetch.
func (g *repository) fetch(ctx context.Context, t target) error {
	tooMuch := fmt.Errorf("the repository takes more than %d MiB to fetch, the most that up1x takes", maxFetch>>20)
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(fetchLook):
			}
			if sizeOf(g.dir) > maxFetch {
				stop(tooMuch)
			}
		}
	}()
	err := g.fetchInto(ctx, t)
	if cause := context.Cause(ctx); err != nil && cause != nil {
		return cause
	}
	if err == nil && sizeOf(g.dir) > maxFetch {
		// It ended between two looks.
		return tooMuch
	}
	return err
}

// sizeOf returns what the files in dir take, but for those that go meanwhile.
func sizeOf(dir string) int64 {
	var n int64
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil //nolint:nilerr // git moves its files as it fetches
		}
		if info, err := d.Info(); err == nil && info.Mode().IsRegular() {
			n += info.Size()
		}
		return nil
	})
	return n
}

func (g *repository) fetchInto(ctx context.Context, t target) error {
	args := []string{"fetch", "--quiet", "--no-tags", "--no-recurse-submodules"}
	if t.history == "" {
		_, err := g.git(ctx, fetchTimeout, append(args, "--depth=1", "--", g.url, t.commit)...)
		return err
	}
	// A host may serve a commit of any fork by its id, so a commit that only
	// the lock file names must be in the history of the ref.
	if _, err := g.git(ctx, fetchTimeout, append(args, "--", g.url, t.history)...); err != nil {
		return err
	}
	if _, err := g.git(ctx, fetchTimeout, "cat-file", "-e", t.commit+"^{commit}"); err != nil {
		return fmt.Errorf("commit %s, which up1x.lock records, is not in the history of %s", t.commit, path.Base(t.history))
	}
	return nil
}

// blob is a file of a commit.
type blob struct {
	mode, id, path string
}

// extract makes the entry dir of the cache from the files of folder at
// commit, as the commit holds them: no filter, line ending or attribute
// applies.
func (g *repository) extract(ctx context.Context, commit, folder, dir string) error {
	blobs, err := g.list(ctx, commit, folder)
	if err != nil {
		return fmt.Errorf("read folder %q at commit %s: %w", folder, commit, err)
	}
	blobs, skipped := portable(blobs)
	e := entry{dir: dir, Skipped: skipped}
	if err := os.MkdirAll(e.files(), 0o700); err != nil {
		return err
	}
	if err := g.write(ctx, blobs, commit, e.files()); err != nil {
		return err
	}
	return e.seal()
}

// list returns the files of folder at commit, or an error when they are more than
// a Package may have. It stops reading there: a small repository may hold far more
// files than fit anywhere, as folders with the same content are one object.
func (g *repository) list(ctx context.Context, commit, folder string) ([]blob, error) {
	var blobs []blob
	var size int64
	err := g.read(ctx, "", func(r *bufio.Reader) error {
		for {
			line, err := r.ReadString(0)
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				return err
			}
			meta, p, _ := strings.Cut(strings.TrimSuffix(line, "\x00"), "\t")
			f := strings.Fields(meta)
			// A submodule is left out, as an empty folder would be.
			if len(f) != 4 || f[1] != "blob" {
				continue
			}
			n, err := strconv.ParseInt(f[3], 10, 64)
			if err != nil {
				return err
			}
			if size += n; size > maxSize {
				return fmt.Errorf("its files take more than %d MiB, the most that a Package may take", maxSize>>20)
			}
			if blobs = append(blobs, blob{mode: f[0], id: f[2], path: p}); len(blobs) > maxFiles {
				return fmt.Errorf("it has more than %d files, the most that a Package may have", maxFiles)
			}
		}
	}, "ls-tree", "-r", "-l", "-z", commit+"^{commit}:"+folder)
	return blobs, err
}

// write writes blobs, files of commit, into the folder dir.
func (g *repository) write(ctx context.Context, blobs []blob, commit, dir string) error {
	var ids strings.Builder
	for _, b := range blobs {
		ids.WriteString(b.id + "\n")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()

	return g.read(ctx, ids.String(), func(r *bufio.Reader) error {
		for _, b := range blobs {
			if err := b.write(root, r); err != nil {
				return fmt.Errorf("write %s of commit %s: %w", b.path, commit, err)
			}
		}
		return nil
	}, "cat-file", "--batch")
}

// read runs git in the repository with input as its standard input, and has take
// read what it prints. Git is stopped once take fails.
func (g *repository) read(ctx context.Context, input string, take func(r *bufio.Reader) error, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	cmd := g.command(ctx, args...)
	cmd.Stdin = strings.NewReader(input)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("run git: %w", err)
	}
	if err = take(bufio.NewReader(out)); err != nil {
		cancel()
	}
	waitErr := cmd.Wait()
	if err == nil && waitErr != nil {
		err = fmt.Errorf("git %s: %w", args[0], waitErr)
	}
	if said := shown(stderr.String()); err != nil && said != "" {
		err = fmt.Errorf("%w: git %s: %s", err, args[0], said)
	}
	return err
}

// write writes b under root, with its content from r, which git cat-file
// --batch writes.
func (b blob) write(root *os.Root, r *bufio.Reader) error {
	head, err := r.ReadString('\n')
	if err != nil {
		return err
	}
	f := strings.Fields(head)
	if len(f) != 3 || f[0] != b.id {
		return fmt.Errorf("git answers %q", strings.TrimSpace(head))
	}
	size, err := strconv.ParseInt(f[2], 10, 64)
	if err != nil {
		return err
	}
	if err := root.MkdirAll(path.Dir(b.path), 0o700); err != nil {
		return err
	}
	if b.mode == "120000" {
		err = writeLink(root, b.path, io.LimitReader(r, size), size)
	} else {
		err = writeFile(root, b, io.LimitReader(r, size), size)
	}
	if err != nil {
		return err
	}
	_, err = r.Discard(1)
	return err
}

func writeLink(root *os.Root, name string, r io.Reader, size int64) error {
	if size > maxLink {
		return errors.New("the target of the symbolic link is too long")
	}
	to, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	return root.Symlink(string(to), name)
}

func writeFile(root *os.Root, b blob, r io.Reader, size int64) (err error) {
	mode := fs.FileMode(0o600)
	if b.mode == "100755" {
		mode = 0o700
	}
	f, err := root.OpenFile(b.path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	_, err = io.CopyN(f, r, size)
	return err
}

// git runs git in the repository within timeout and returns what it prints.
func (g *repository) git(ctx context.Context, timeout time.Duration, args ...string) (string, error) {
	tctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := g.command(tctx, args...)
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	err := cmd.Run()
	if tctx.Err() == nil && errors.Is(err, exec.ErrWaitDelay) {
		// git succeeded, and something it started, such as the shared
		// connection of ssh, still holds its output open.
		err = nil
	}
	switch {
	case err == nil:
		return out.String(), nil
	case ctx.Err() != nil:
		return "", ctx.Err()
	case tctx.Err() != nil:
		return "", fmt.Errorf("git %s gave no answer within %s", args[0], timeout)
	case errors.Is(err, exec.ErrNotFound):
		return "", errors.New("git is not installed; a Package that is not local is fetched with it")
	}
	return "", fmt.Errorf("git %s: %w: %s", args[0], err, shown(stderr.String()))
}

// command returns the command that runs git in the repository. It cannot
// ask anything: it has no terminal, and no program that asks for passwords.
// The variables also keep it to the transports of a Package source, whatever
// the configuration of the user makes of its URL.
func (g *repository) command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", slices.Concat(gitConfig, args)...) //nolint:gosec // the git of the user, with a checked URL after --
	cmd.Dir = filepath.Dir(g.dir)
	cmd.Env = gitEnv()
	for name, v := range g.env {
		if !strings.HasPrefix(name, "GIT_") {
			cmd.Env = append(cmd.Env, name+"="+v)
		}
	}
	cmd.Env = append(cmd.Env,
		"GIT_ALLOW_PROTOCOL=https:ssh:file", "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=", "SSH_ASKPASS_REQUIRE=never",
		"GCM_INTERACTIVE=never", "GIT_NO_REPLACE_OBJECTS=1", "LC_ALL=C",
	)
	if args[0] != "init" {
		cmd.Env = append(cmd.Env, "GIT_DIR="+g.dir)
	}
	// The helpers of git, such as ssh, end with it.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	return cmd
}

// shown returns what git printed, some of which the server wrote, as one
// line for a message.
func shown(s string) string {
	s = strings.Join(strings.FieldsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsPrint(r) }), " ")
	if len(s) > maxStderr {
		s = strings.ToValidUTF8(s[:maxStderr], "") + "..."
	}
	return s
}
