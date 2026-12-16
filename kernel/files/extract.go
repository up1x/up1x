package files

import (
	"archive/tar"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"slices"
	"strings"
)

// CopyPrefix starts the name of each folder that MakeCopy makes.
const CopyPrefix = "up1x-dir-"

// MakeCopy makes a new folder in parent, named CopyPrefix and random
// letters, and returns its name and a Root of it. It works through parent
// alone, so that whoever may change the folder of parent cannot make it
// lead elsewhere.
func MakeCopy(parent *os.Root) (string, *os.Root, error) {
	for range 10 {
		name := CopyPrefix + strings.ToLower(rand.Text()[:12])
		err := parent.Mkdir(name, 0o700)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return "", nil, fmt.Errorf("make copy: %w", err)
		}
		sub, err := parent.OpenRoot(name)
		if err != nil {
			return "", nil, fmt.Errorf("make copy: %w", err)
		}
		return name, sub, nil
	}
	return "", nil, errors.New("make copy: no free name")
}

// Extract writes the snapshot of a folder that r yields into root, and
// leaves it read-only: files 0444 or 0555, folders 0555, root included.
// RemoveCopy takes it away again.
func Extract(r io.Reader, root *os.Root) error {
	tr := tar.NewReader(r)
	dirs := map[string]bool{}
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("extract snapshot: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg {
			return fmt.Errorf("extract snapshot: %s is not a file", hdr.Name)
		}
		for d := path.Dir(hdr.Name); d != "." && !dirs[d]; d = path.Dir(d) {
			dirs[d] = true
		}
		if parent := path.Dir(hdr.Name); parent != "." {
			if err := root.MkdirAll(parent, 0o755); err != nil {
				return fmt.Errorf("extract snapshot: %w", err)
			}
		}
		if err := extractFile(root, hdr, tr); err != nil {
			return fmt.Errorf("extract snapshot: %w", err)
		}
	}
	// The deepest folders first, so that each is still writable while its
	// folders change.
	for _, d := range slices.Backward(slices.Sorted(maps.Keys(dirs))) {
		if err := root.Chmod(d, 0o555); err != nil {
			return fmt.Errorf("extract snapshot: %w", err)
		}
	}
	if err := root.Chmod(".", 0o555); err != nil {
		return fmt.Errorf("extract snapshot: %w", err)
	}
	return nil
}

func extractFile(root *os.Root, hdr *tar.Header, r io.Reader) error {
	mode := os.FileMode(0o444)
	if hdr.Mode&0o111 != 0 {
		mode = 0o555
	}
	f, err := root.OpenFile(hdr.Name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, r)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return root.Chmod(hdr.Name, mode)
}

// RemoveCopy removes the folder name of parent, a copy that Extract wrote,
// read-only as it is, through parent alone.
func RemoveCopy(parent *os.Root, name string) error {
	sub, err := parent.OpenRoot(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("remove copy %s: %w", name, err)
	}
	err = fs.WalkDir(sub.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return sub.Chmod(p, 0o700)
		}
		return nil
	})
	if err = errors.Join(err, sub.Close()); err != nil {
		return fmt.Errorf("remove copy %s: %w", name, err)
	}
	if err := parent.RemoveAll(name); err != nil {
		return fmt.Errorf("remove copy %s: %w", name, err)
	}
	return nil
}

// Sweep removes every copy that Extract left in the folder dir, such as
// those of a kernel that stopped during an invoke.
func Sweep(dir string) error {
	parent, err := os.OpenRoot(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("sweep copies: %w", err)
	}
	defer func() { _ = parent.Close() }()
	entries, err := fs.ReadDir(parent.FS(), ".")
	if err != nil {
		return fmt.Errorf("sweep copies: %w", err)
	}
	var errs []error
	for _, e := range entries {
		if e.IsDir() && strings.HasPrefix(e.Name(), CopyPrefix) {
			errs = append(errs, RemoveCopy(parent, e.Name()))
		}
	}
	return errors.Join(errs...)
}
