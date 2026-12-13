// Package fileowner tells who owns a file, so that up1x never reads or uses
// a file or folder that belongs to another user.
package fileowner

import (
	"fmt"
	"io/fs"
	"os"
	"syscall"
)

// UID returns the user who owns the file described by info.
func UID(info fs.FileInfo) (int64, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return int64(st.Uid), true
}

// Check returns an error when the file at p, described by info, does not
// belong to the user who runs up1x.
func Check(p string, info fs.FileInfo) error {
	uid, ok := UID(info)
	if !ok {
		return fmt.Errorf("%s: cannot tell who owns it", p)
	}
	if self := int64(os.Getuid()); uid != self {
		return fmt.Errorf("%s belongs to user %d, not to user %d who runs up1x", p, uid, self)
	}
	return nil
}

// Device returns the file system that holds the file described by info.
func Device(info fs.FileInfo) (uint64, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return uint64(st.Dev), true //nolint:gosec // Dev is signed on some systems
}
