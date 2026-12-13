package workspace

import "io/fs"

// SetOwner makes Find see owner as the owner of every file, and returns the
// function that undoes it.
func SetOwner(owner func(path string) int64) (restore func()) {
	old := ownerOf
	ownerOf = func(path string, _ fs.FileInfo) (int64, bool) {
		return owner(path), true
	}
	return func() { ownerOf = old }
}
