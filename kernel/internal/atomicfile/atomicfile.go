// Package atomicfile replaces files so that a reader sees either the old
// content or the new one, never a partial file.
package atomicfile

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
)

// attempts is how many temporary names Write tries before it gives up.
const attempts = 10

// Write replaces the file name within root with data and mode perm. The
// data is written to a new temporary file in the same folder, synced, and
// renamed over name. A symbolic link at name is replaced, never followed.
func Write(root *os.Root, name string, data []byte, perm fs.FileMode) (err error) {
	dir, base := path.Split(name)
	var tmp string
	var f *os.File
	for range attempts {
		tmp = dir + "." + base + "." + rand.Text()
		f, err = root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
		if !errors.Is(err, fs.ErrExist) {
			break
		}
	}
	if err != nil {
		return fmt.Errorf("write %s: %w", name, err)
	}
	defer func() {
		if err != nil {
			_ = root.Remove(tmp)
		}
	}()
	for _, step := range []func() error{
		func() error { return f.Chmod(perm) },
		func() error { _, err := f.Write(data); return err },
		f.Sync,
	} {
		if err := step(); err != nil {
			return errors.Join(fmt.Errorf("write %s: %w", name, err), f.Close())
		}
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("write %s: %w", name, err)
	}
	if err := root.Rename(tmp, name); err != nil {
		return fmt.Errorf("write %s: %w", name, err)
	}
	return nil
}
