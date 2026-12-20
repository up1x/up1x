package packages

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// notPortable is why a file of a commit is left out of the cache.
const notPortable = "its path is not UTF-8, or differs from another only in upper and lower case or in equivalent letters, such as ß and ss, so it does not work on every system"

// entryFile describes an entry of the cache, next to its files.
const entryFile = "entry.json"

// entry is the files of one commit, or the program of one archive of a
// release, in the cache, in a folder that holds them and an entryFile.
type entry struct {
	dir string
	// Program is the path of the program that the entry is for, empty for the
	// files of a commit. Only the program counts: a plugin runs in its
	// folder and may write other files there.
	Program string `json:"program,omitzero"`
	// Digest is that of the files, as digest gives it.
	Digest string `json:"digest"`
	// Skipped are the paths of the files left out, as bytes, since they may
	// not be UTF-8.
	Skipped [][]byte `json:"skipped,omitzero"`
}

func (e entry) files() string { return filepath.Join(e.dir, "files") }

func (e entry) skipped() []string {
	var out []string
	for _, p := range e.Skipped {
		out = append(out, string(p))
	}
	return out
}

// readEntry reads the entry in dir. ok is false when there is none, or one
// that is not whole.
func readEntry(dir string) (e entry, ok bool) {
	data, err := os.ReadFile(filepath.Join(dir, entryFile)) //nolint:gosec // a file of the cache
	if err != nil || json.Unmarshal(data, &e) != nil {
		return entry{}, false
	}
	e.dir = dir
	info, err := os.Lstat(e.files())
	return e, err == nil && info.IsDir()
}

// intact reports whether the files are those that seal saw.
func (e entry) intact() bool {
	d, err := e.digest()
	return err == nil && d == e.Digest
}

// seal writes the entryFile of e.
func (e entry) seal() error {
	var err error
	if e.Digest, err = e.digest(); err != nil {
		return err
	}
	data, err := json.Marshal(e)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(e.dir, entryFile), data, 0o600)
}

// digest returns a digest of the path, the content and the execute bit of
// each file, or of Program alone.
func (e entry) digest() (string, error) {
	root, err := os.OpenRoot(e.files())
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()
	all := sha256.New()
	err = fs.WalkDir(root.FS(), cmp.Or(e.Program, "."), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if d.Type()&fs.ModeSymlink != 0 {
			to, err := root.Readlink(p)
			_, _ = fmt.Fprintf(all, "link %q %q\n", p, to)
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s is not a regular file", p)
		}
		f, err := root.Open(p)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		one := sha256.New()
		if _, err := io.Copy(one, f); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(all, "file %q %t %x\n", p, info.Mode().Perm()&0o100 != 0, one.Sum(nil))
		return nil
	})
	return hex.EncodeToString(all.Sum(nil)), err
}

// place moves the entry in made to dir and returns it. An entry there that is
// not intact moves to old.
func place(made, dir, old string) (entry, error) {
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return entry{}, err
	}
	if os.Rename(made, dir) != nil {
		// Another kernel of the user may have put the same commit there.
		if e, ok := readEntry(dir); ok && e.intact() {
			return e, nil
		}
		if err := os.Rename(dir, old); err != nil {
			return entry{}, err
		}
		if err := os.Rename(made, dir); err != nil {
			return entry{}, err
		}
	}
	e, ok := readEntry(dir)
	if !ok {
		return entry{}, fmt.Errorf("%s changed while it was written", dir)
	}
	return e, nil
}

// portable returns the blobs whose paths work on every system, and the paths
// of the others. Where paths differ only in case or in equivalent letters,
// none of them works: a system that ignores that has room for one.
func portable(blobs []blob) (keep []blob, skipped [][]byte) {
	// spelled maps each path and each folder, folded, to how it is written
	// first, and clash holds those written in several ways.
	spelled, clash := map[string]string{}, map[string]bool{}
	for _, b := range blobs {
		for p := range prefixes(b.path) {
			k := foldCase(p)
			if first, ok := spelled[k]; ok && first != p {
				clash[k] = true
			} else {
				spelled[k] = p
			}
		}
	}
	for _, b := range blobs {
		ok := fs.ValidPath(b.path)
		for p := range prefixes(b.path) {
			ok = ok && !clash[foldCase(p)]
		}
		if ok {
			keep = append(keep, b)
		} else {
			skipped = append(skipped, []byte(b.path))
		}
	}
	return keep, skipped
}

// prefixes yields each folder of the path p, and p.
func prefixes(p string) func(yield func(string) bool) {
	return func(yield func(string) bool) {
		for i := range len(p) {
			if p[i] == '/' && !yield(p[:i]) {
				return
			}
		}
		yield(p)
	}
}

// foldCase returns the same string for all that a system which ignores case
// may take for the name s.
func foldCase(s string) string {
	// Folding alone swaps the two cases of Cherokee letters, so they are
	// lowered first. Its result may hold letters that decompose further, or
	// marks in another order.
	s = strings.ToLower(norm.NFD.String(s))
	return norm.NFD.String(cases.Fold().String(s))
}
