package packages

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/up1x/up1x/kernel/internal/atomicfile"
	"github.com/up1x/up1x/kernel/internal/rootfile"
	"github.com/up1x/up1x/kernel/semver"
	"github.com/up1x/up1x/kernel/yamlval"
)

// LoadFile loads the Package in the folder dir for its author, outside any
// workspace. Its Package file is the one named file, or the one of dir when
// file is empty. Problems are returned together as a yamlval.Errors.
func LoadFile(ctx context.Context, dir, file string) (*Package, error) {
	resolved, err := filepath.Abs(dir)
	if err == nil {
		resolved, err = filepath.EvalSymlinks(resolved)
	}
	if err != nil {
		return nil, fmt.Errorf("open the folder of the Package: %w", err)
	}
	r, err := os.OpenRoot(resolved)
	if err != nil {
		return nil, fmt.Errorf("open the folder of the Package: %w", err)
	}
	defer func() { _ = r.Close() }()
	l := &loader{}
	p := &Package{Source: Source{Item: filepath.ToSlash(dir), Kind: Local}, Dir: resolved}
	pl := l.folder(r, p, nil, yamlval.Position{})
	pl.named = file
	if file != "" && file != fileYAML && file != fileYML {
		p.Warnings = append(p.Warnings, fmt.Sprintf("an install from git reads %s or %s alone, not %s, so the digest of the content is not the one it gives", fileYAML, fileYML, file))
	}
	if p = pl.load(ctx); p != nil {
		return p, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	l.errs.Sort()
	return nil, l.errs
}

// ErrSystem is given by WriteRelease for a system that no archive can be named
// after.
var ErrSystem = errors.New("not an os and an arch as Go writes them, such as linux and amd64")

// Release is what a release of a Package with a plugin has.
type Release struct {
	// Archive is the path of the archive of the program that was written, and
	// Checksums that of the checksum file.
	Archive, Checksums string
	// Digest is the digest of the content of the Package with such a release:
	// that of every archive in the checksum file.
	Digest string
}

// WriteRelease writes the assets of a release of p, a Package that LoadFile
// loaded and that has a plugin, into the folder out, which it makes when there
// is none: an archive with the program that plugin.entry names now, for the
// system goos and goarch, and a checksum file of it and of the archives of
// other systems for the same version that are in out.
func WriteRelease(p *Package, out, goos, goarch string) (*Release, error) {
	prefix := p.Name() + "_" + p.Spec.Version + "_"
	if suffix := goos + "_" + goarch + ".tar.gz"; !system.MatchString(suffix) {
		return nil, fmt.Errorf("%w: %s_%s", ErrSystem, goos, goarch)
	}
	data, err := p.archive()
	if err != nil {
		return nil, fmt.Errorf("make the archive: %w", err)
	}
	if err := os.MkdirAll(out, 0o755); err != nil { //nolint:gosec // holds files that are published
		return nil, err
	}
	root, err := os.OpenRoot(out)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	archive, checksums := prefix+goos+"_"+goarch+".tar.gz", prefix+"checksums.txt"
	rel := &Release{
		Archive:   filepath.Join(out, archive),
		Checksums: filepath.Join(out, checksums),
	}
	if err := atomicfile.Write(root, archive, data, 0o644); err != nil {
		return nil, fmt.Errorf("write %s: %w", rel.Archive, err)
	}
	hashes, err := p.committed(root)
	if err != nil {
		return nil, err
	}
	entries, err := fs.ReadDir(root.FS(), ".") // sorted by name
	if err != nil {
		return nil, err
	}
	var sums strings.Builder
	for _, e := range entries {
		if rest, ok := strings.CutPrefix(e.Name(), prefix); !ok || !system.MatchString(rest) {
			continue
		}
		sum, err := fileHash(root, e.Name())
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", filepath.Join(out, e.Name()), err)
		}
		fmt.Fprintf(&sums, "%s  %s\n", sum, e.Name())
		hashes[releasePath+e.Name()] = sum
	}
	if err := atomicfile.Write(root, checksums, []byte(sums.String()), 0o644); err != nil {
		return nil, fmt.Errorf("write %s: %w", rel.Checksums, err)
	}
	rel.Digest, err = contentDigest(hashes)
	return rel, err
}

// committed returns the hashes of the files of the content that the repository
// of the Package holds: without the program, unless a pattern matches it, and
// without the assets that WriteRelease put in the folder out before, which a
// broad pattern matches when out is in the folder of the Package.
func (p *Package) committed(out *os.Root) (map[string]string, error) {
	hashes := maps.Clone(p.hashes)
	if !p.entryMatched {
		delete(hashes, p.Spec.Plugin.Entry)
	}
	at, err := out.Stat(".")
	if err != nil {
		return nil, err
	}
	for name := range p.hashes {
		if !p.isAsset(path.Base(name)) {
			continue
		}
		if dir, err := os.Stat(filepath.Join(p.Dir, filepath.FromSlash(path.Dir(name)))); err == nil && os.SameFile(dir, at) {
			delete(hashes, name)
		}
	}
	return hashes, nil
}

// isAsset reports whether WriteRelease gives the name to an asset of p in some
// version.
func (p *Package) isAsset(name string) bool {
	rest, ok := strings.CutPrefix(name, p.Name()+"_")
	version, rest, _ := strings.Cut(rest, "_")
	if _, err := semver.Parse(version); !ok || err != nil {
		return false
	}
	return rest == "checksums.txt" || system.MatchString(rest)
}

// archive returns a .tar.gz archive of the program of the plugin. The same
// program gives the same bytes: the archive holds no time and no user.
func (p *Package) archive() ([]byte, error) {
	r, err := os.OpenRoot(p.Dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = r.Close() }()
	f, err := rootfile.Open(r, p.Spec.Plugin.Entry)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if info.Size() > maxUnpacked {
		return nil, fmt.Errorf("the program %s is larger than the %d MiB that install takes", p.Spec.Plugin.Entry, maxUnpacked>>20)
	}
	var buf bytes.Buffer
	z := gzip.NewWriter(&buf)
	t := tar.NewWriter(z)
	if err := t.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: p.Spec.Plugin.Entry, Mode: 0o755, Size: info.Size()}); err != nil {
		return nil, err
	}
	if _, err := io.Copy(t, f); err != nil {
		return nil, err
	}
	if err := errors.Join(t.Close(), z.Close()); err != nil {
		return nil, err
	}
	if buf.Len() > maxArchive {
		return nil, fmt.Errorf("the archive of %s is larger than the %d MiB that install takes", p.Spec.Plugin.Entry, maxArchive>>20)
	}
	return buf.Bytes(), nil
}

// fileHash returns the lowercase hex SHA-256 of the file name in root.
func fileHash(root *os.Root, name string) (string, error) {
	f, err := rootfile.Open(root, name)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	_, err = io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil)), err
}
