// Package rootfile opens files through an os.Root without ever reading
// anything but a regular file, so a named pipe or a device in a folder that
// someone else wrote cannot block or confuse the reader.
package rootfile

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"syscall"
)

var (
	// ErrFolder is returned for a name that leads to a folder.
	ErrFolder = errors.New("is a folder")
	// ErrNotRegular is returned for a name that leads to anything but a
	// regular file or a folder.
	ErrNotRegular = errors.New("is not a regular file")
)

// Open opens the file name within root for reading and returns it only when
// it is a regular file. Symbolic links are followed only while they stay
// inside root. The file is opened without blocking, so a named pipe is
// rejected rather than waited on.
func Open(root *os.Root, name string) (*os.File, error) {
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	switch {
	case err != nil:
	case info.IsDir():
		err = ErrFolder
	case !info.Mode().IsRegular():
		err = ErrNotRegular
	}
	if err != nil {
		return nil, errors.Join(err, f.Close())
	}
	return f, nil
}

// Read returns the content of the regular file name within root, as Open
// finds it.
func Read(root *os.Root, name string) ([]byte, error) {
	f, err := Open(root, name)
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(f)
	return data, errors.Join(err, f.Close())
}

// Cause returns the message of err without the operation and the path that
// an *fs.PathError adds, for a message that already names the file.
func Cause(err error) string {
	if pe, ok := errors.AsType[*fs.PathError](err); ok {
		return pe.Err.Error()
	}
	return err.Error()
}
