package files

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"time"
)

// entry is a file of the snapshot of a folder.
type entry struct {
	// rel is its path relative to the workspace, and name relative to the
	// folder.
	rel, name string
	exec      bool
	size      int64
}

// readDir takes the snapshot of the folder p and keeps it.
func (r *Reader) readDir(ctx context.Context, root *os.Root, p, clean string) (map[string]any, error) {
	info, err := root.Stat(clean)
	if err != nil {
		return nil, refuse("%s cannot be read: %v", p, err)
	}
	if !info.IsDir() {
		return nil, refuse("%s is not a folder", p)
	}
	entries, total, err := r.list(root, p, clean)
	if err != nil {
		return nil, err
	}
	h := sha256.New()
	if err := writeTar(h, root, entries); err != nil {
		return nil, refuse("%s cannot be read: %v", p, err)
	}
	digest := "sha256:" + hex.EncodeToString(h.Sum(nil))
	if err := r.keep(ctx, digest, p, func(w io.Writer) error { return writeTar(w, root, entries) }); err != nil {
		return nil, err
	}
	return map[string]any{"path": p, "digest": digest, "files": number(int64(len(entries))), "size": number(total)}, nil
}

// list returns the files of the snapshot of the folder clean, in the order
// of a walk, and their size together. It leaves out the folders .git, the
// folder .up1x at the root of the workspace, and what the ignore files of
// the folder, and of the folders above it up to the workspace, ignore, but for
// the patterns above it that ignore the folder as a whole.
func (r *Reader) list(root *os.Root, p, clean string) ([]entry, int64, error) {
	fsys := root.FS()
	var pats []pattern
	// The ignore files above the folder count too, from the workspace down.
	if clean != "." {
		parts := strings.Split(clean, "/")
		for i := range parts {
			more, err := readIgnore(root, path.Join(append([]string{"."}, parts[:i]...)...))
			if err != nil {
				return nil, 0, err
			}
			pats = append(pats, more...)
		}
		// The folder is named, so it is taken, whatever ignores it whole.
		pats = slices.DeleteFunc(pats, func(p pattern) bool { return p.whole(clean) })
	}
	var out []entry
	var total int64
	err := fs.WalkDir(fsys, clean, func(rel string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := strings.TrimPrefix(strings.TrimPrefix(rel, clean), "/")
		if clean == "." {
			name = rel
		}
		if d.IsDir() {
			if rel != clean && (d.Name() == ".git" || rel == ".up1x" || ignored(pats, rel, true)) {
				return fs.SkipDir
			}
			more, err := readIgnore(root, rel)
			pats = append(pats, more...)
			return err
		}
		if ignored(pats, rel, linksToDir(root, rel, d)) {
			return nil
		}
		e, err := r.fileEntry(root, rel, d)
		if err != nil {
			return err
		}
		e.name = name
		out = append(out, e)
		total += e.size
		switch {
		case len(out) > MaxDirFiles:
			return refuse("%s holds more than %d files that are not ignored; a folder may hold at most %d", p, MaxDirFiles, MaxDirFiles)
		case total > MaxDirSize:
			return refuse("%s holds more than %d bytes in files that are not ignored; a folder may hold at most %d MiB", p, MaxDirSize, MaxDirSize>>20)
		}
		return nil
	})
	if err != nil {
		if rf, ok := errors.AsType[RefusedError](err); ok {
			return nil, 0, rf
		}
		return nil, 0, refuse("%s cannot be read: %v", p, err)
	}
	return out, total, nil
}

// linksToDir reports whether d, the entry rel of a walk, is a symbolic link
// that leads to a folder, or leads nowhere it may, so that patterns for
// folders ignore it as they would a folder.
func linksToDir(root *os.Root, rel string, d fs.DirEntry) bool {
	if d.Type()&fs.ModeSymlink == 0 {
		return false
	}
	info, err := root.Stat(rel)
	return err != nil || info.IsDir()
}

// fileEntry returns the entry of the file rel. A symbolic link counts as
// the file it leads to, which must be in the workspace; one that leads to
// a folder is refused.
func (r *Reader) fileEntry(root *os.Root, rel string, d fs.DirEntry) (entry, error) {
	if d.Type()&fs.ModeSymlink != 0 {
		if err := r.within(rel, rel); err != nil {
			return entry{}, err
		}
	}
	info, err := root.Stat(rel)
	if err != nil {
		return entry{}, refuse("%s cannot be read: %v", rel, err)
	}
	switch {
	case info.IsDir():
		return entry{}, refuse("%s is a symbolic link to a folder; a snapshot follows links to files only", rel)
	case !info.Mode().IsRegular():
		return entry{}, refuse("%s is not a file or a folder", rel)
	}
	return entry{rel: rel, exec: info.Mode()&0o111 != 0, size: info.Size()}, nil
}

// maxIgnoreSize is the most bytes of an ignore file.
const maxIgnoreSize = 1 << 20

// readIgnore returns the patterns of the ignore files of the folder dir.
// One that is there but cannot be read is refused, so that a snapshot never
// holds what it was to leave out.
func readIgnore(root *os.Root, dir string) ([]pattern, error) {
	var out []pattern
	for _, name := range ignoreFiles {
		p := path.Join(dir, name)
		if _, err := root.Lstat(p); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		f, _, err := openRegular(root, p, p)
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(io.LimitReader(f, maxIgnoreSize+1))
		_ = f.Close()
		if err != nil {
			return nil, refuse("%s cannot be read: %v", p, err)
		}
		if len(data) > maxIgnoreSize {
			return nil, refuse("%s holds more than %d bytes; an ignore file may hold at most 1 MiB", p, maxIgnoreSize)
		}
		out = append(out, parseIgnore(dir, data)...)
	}
	return out, nil
}

// writeTar writes the snapshot of entries to w as a tar archive that is
// the same for the same content: no times, owners or modes other than
// whether a file is executable.
func writeTar(w io.Writer, root *os.Root, entries []entry) error {
	tw := tar.NewWriter(w)
	for _, e := range entries {
		mode := int64(0o644)
		if e.exec {
			mode = 0o755
		}
		hdr := &tar.Header{Typeflag: tar.TypeReg, Name: e.name, Mode: mode, Size: e.size, ModTime: time.Unix(0, 0)}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if err := copyFile(tw, root, e); err != nil {
			return err
		}
	}
	return tw.Close()
}

func copyFile(w io.Writer, root *os.Root, e entry) error {
	f, err := openFile(root, e.rel)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if _, err := io.CopyN(w, f, e.size); err != nil {
		return fmt.Errorf("%s changed while it was read: %w", e.rel, err)
	}
	return nil
}
