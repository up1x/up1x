package daemon

import (
	"context"
	"errors"
	"io/fs"

	"github.com/up1x/up1x/kernel/storeloc"
)

// SetOwner makes the socket folder checks see owner as the owner of every
// file, and returns the function that undoes it.
func SetOwner(owner func(path string) int64) (restore func()) {
	old := ownerOf
	ownerOf = func(path string, _ fs.FileInfo) (int64, bool) { return owner(path), true }
	return func() { ownerOf = old }
}

// Held reports whether a kernel holds the store folder dir. It takes the
// lock for a moment, so it is only for tests.
func Held(dir string) (bool, error) {
	f, err := lockStore(dir)
	if errors.Is(err, ErrRunning) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return false, f.Close()
}

// Replace asks the kernel of c to stop, as a client that needs another one does.
func Replace(ctx context.Context, c *Client, loc *storeloc.Location) error {
	return replace(ctx, c, loc, "")
}

// WriteInfo writes the discovery file in the store folder dir.
func WriteInfo(dir string, in Info) error { return writeInfo(dir, in) }

// SetAlive makes the kernel see alive as whether a process runs, and
// returns the function that undoes it.
func SetAlive(fn func(pid int) bool) (restore func()) {
	old := alive
	alive = fn
	return func() { alive = old }
}

// Lock takes the lock of the store folder dir, as a starting kernel does.
func Lock(dir string) (release func() error, err error) {
	f, err := lockStore(dir)
	if err != nil {
		return nil, err
	}
	return f.Close, nil
}
