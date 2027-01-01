package files

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/up1x/up1x/kernel/store"
)

// The formats of a field that holds a file or a folder of the workspace.
const (
	FormatFile = "up1x-file"
	FormatDir  = "up1x-dir"
)

// The bounds of what Read keeps.
const (
	// MaxFileSize is the most bytes of a file.
	MaxFileSize = 64 << 20
	// MaxDirFiles is the most files in the snapshot of a folder.
	MaxDirFiles = 10_000
	// MaxDirSize is the most bytes of the files in the snapshot of a
	// folder, together.
	MaxDirSize = 512 << 20
)

// RefusedError is why a path cannot be read: what is wrong with the path or
// with what it names. It is the fault of the spec, not of the kernel.
type RefusedError string

// Error implements the error interface.
func (r RefusedError) Error() string { return string(r) }

func refuse(format string, args ...any) error { return RefusedError(fmt.Sprintf(format, args...)) }

// Key returns the key of the value of a field with format and path in the
// Files of a store.Record.
func Key(format, p string) string { return format + ":" + p }

// Reader reads the files and folders of the workspace Dir and keeps their
// content as blobs through Tx. It reads each path once.
type Reader struct {
	Dir   string
	Tx    *store.Tx
	cache map[string]map[string]any
}

// Read reads the file or folder at p, relative to the workspace, for a
// field with format, and returns the value the effective spec holds for it.
// A path that cannot be read, leads out of the workspace or breaks a bound
// returns a RefusedError.
func (r *Reader) Read(ctx context.Context, format, p string) (map[string]any, error) {
	key := Key(format, p)
	if v, ok := r.cache[key]; ok {
		return v, nil
	}
	if r.Dir == "" {
		return nil, refuse("the folder of the workspace is not known, so %s cannot be read", p)
	}
	clean, err := r.inside(p)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(r.Dir)
	if err != nil {
		return nil, fmt.Errorf("open workspace: %w", err)
	}
	defer func() { _ = root.Close() }()
	var v map[string]any
	if format == FormatDir {
		v, err = r.readDir(ctx, root, p, clean)
	} else {
		v, err = r.readFile(ctx, root, p, clean)
	}
	if err != nil {
		return nil, err
	}
	if r.cache == nil {
		r.cache = map[string]map[string]any{}
	}
	r.cache[key] = v
	return v, nil
}

// inside returns p cleaned, after checking that it names something that
// exists in the workspace, following symbolic links.
func (r *Reader) inside(p string) (string, error) {
	clean := path.Clean(p)
	if path.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", refuse("%s leads out of the workspace", p)
	}
	if err := r.within(p, clean); err != nil {
		return "", err
	}
	return clean, nil
}

// within checks that clean, a path relative to the workspace, leads to
// something inside it once its symbolic links are followed. It names p in
// what it says.
func (r *Reader) within(p, clean string) error {
	base, err := filepath.EvalSymlinks(r.Dir)
	if err != nil {
		return fmt.Errorf("resolve workspace: %w", err)
	}
	resolved, err := filepath.EvalSymlinks(filepath.Join(base, filepath.FromSlash(clean)))
	if errors.Is(err, fs.ErrNotExist) {
		return refuse("%s does not exist", p)
	}
	if err != nil {
		return refuse("%s cannot be read: %v", p, err)
	}
	rel, err := filepath.Rel(base, resolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return refuse("%s leads out of the workspace through a symbolic link", p)
	}
	if hidden(clean) || hidden(filepath.ToSlash(rel)) {
		return refuse("%s is in a folder .git or in the folder .up1x of the workspace, which are never read", p)
	}
	return nil
}

// hidden reports whether rel, a slash path relative to the workspace, is in
// what a snapshot always leaves out: a folder .git, or the folder .up1x at
// the root of the workspace.
func hidden(rel string) bool {
	segs := strings.Split(rel, "/")
	return segs[0] == ".up1x" || slices.Contains(segs, ".git")
}

// openFile opens the file rel of root for reading without waiting: a FIFO
// put in place of a file since it was checked must not block the
// transaction that reads it.
func openFile(root *os.Root, rel string) (*os.File, error) {
	return root.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
}

// openRegular opens the file rel of root, which must be a regular file, for
// reading. It names p in what it refuses.
func openRegular(root *os.Root, p, rel string) (*os.File, fs.FileInfo, error) {
	// What is not a regular file, such as a FIFO that would never give an
	// end, is refused before it is opened.
	if info, err := root.Stat(rel); err != nil {
		return nil, nil, refuse("%s cannot be read: %v", p, err)
	} else if !info.Mode().IsRegular() {
		return nil, nil, refuse("%s is not a file", p)
	}
	f, err := openFile(root, rel)
	if err != nil {
		return nil, nil, refuse("%s cannot be read: %v", p, err)
	}
	info, err := f.Stat()
	if err == nil && info.Mode().IsRegular() {
		return f, info, nil
	}
	_ = f.Close()
	if err != nil {
		return nil, nil, refuse("%s cannot be read: %v", p, err)
	}
	return nil, nil, refuse("%s is not a file", p)
}

// readFile reads the file p and keeps its content.
func (r *Reader) readFile(ctx context.Context, root *os.Root, p, clean string) (map[string]any, error) {
	f, info, err := openRegular(root, p, clean)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	if info.Size() > MaxFileSize {
		return nil, refuse("%s holds %d bytes; a file may hold at most %d (%d MiB)", p, info.Size(), MaxFileSize, MaxFileSize>>20)
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, MaxFileSize+1))
	if err != nil {
		return nil, refuse("%s cannot be read: %v", p, err)
	}
	if n > MaxFileSize {
		return nil, refuse("%s holds more than %d bytes; a file may hold at most %d MiB", p, MaxFileSize, MaxFileSize>>20)
	}
	digest := "sha256:" + hex.EncodeToString(h.Sum(nil))
	err = r.keep(ctx, digest, p, func(w io.Writer) error {
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return err
		}
		_, err := io.Copy(w, io.LimitReader(f, MaxFileSize+1))
		return err
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"path": p, "digest": digest, "size": number(n)}, nil
}

// number returns n as the value model has it, which expressions read.
func number(n int64) json.Number { return json.Number(strconv.FormatInt(n, 10)) }

// keep stores the content that write writes as a blob, unless content with
// digest is stored already. Content that is not what was hashed changed
// while it was read.
//
// shortcut: files and folders are read and hashed within the write
// transaction of the store, so a folder of 512 MiB holds its writer lock
// that long; read and hash them before the transaction once that matters.
func (r *Reader) keep(ctx context.Context, digest, p string, write func(io.Writer) error) error {
	ok, err := r.Tx.HasBlob(ctx, digest)
	if err != nil || ok {
		return err
	}
	pr, pw := io.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		pw.CloseWithError(write(pw))
	}()
	b, err := r.Tx.PutBlob(ctx, pr)
	_ = pr.CloseWithError(errors.New("blob kept"))
	<-done
	if err != nil {
		return fmt.Errorf("keep %s: %w", p, err)
	}
	if b.Digest != digest {
		return refuse("%s changed while it was read; apply again", p)
	}
	return nil
}
