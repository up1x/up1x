package store

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// ObjectsDir returns the Tx.ObjectsDir of the store in the folder dir.
func ObjectsDir(dir string) string { return filepath.Join(dir, "objects") }

// ObjectFolder is the folder of an object with what its steps keep there, such as the state of
// a tool.
type ObjectFolder struct {
	Path string `json:"path"`
	// Size is that of its files, in bytes.
	Size int64 `json:"size"`
}

// ObjectFolders returns the folders that hold something, by path, of the objects of the store
// in the folder dir, also of those that are gone. A file beside them counts as one, and so does
// what cannot be read.
func ObjectFolders(dir string) []ObjectFolder {
	var out []ObjectFolder
	objects := ObjectsDir(dir)
	// Each is <plural>.<group>/<name>.
	_ = filepath.WalkDir(objects, func(path string, d fs.DirEntry, err error) error {
		above := path == objects || filepath.Dir(path) == objects
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return nil
		case err == nil && d.IsDir() && above:
			return nil
		case err == nil && d.IsDir():
			if entries, err := os.ReadDir(path); err == nil && len(entries) == 0 {
				return fs.SkipDir
			}
		}
		out = append(out, ObjectFolder{Path: path, Size: sizeOf(path)})
		if d != nil && d.IsDir() {
			return fs.SkipDir
		}
		return nil
	})
	return out
}

// ObjectFolders returns the ObjectFolders of s.
func (s *Store) ObjectFolders() []ObjectFolder { return ObjectFolders(filepath.Dir(s.path)) }

// sizeOf returns the size of the files at and below path, without those that cannot be read.
func sizeOf(path string) int64 {
	var size int64
	_ = filepath.WalkDir(path, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil //nolint:nilerr // what it holds is not told, but it is there
		}
		if info, err := d.Info(); err == nil && info.Mode().IsRegular() {
			size += info.Size()
		}
		return nil
	})
	return size
}
