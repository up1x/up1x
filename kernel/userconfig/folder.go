package userconfig

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// Dir returns the configuration folder of the user: up1x under
// XDG_CONFIG_HOME, or ~/.config/up1x when XDG_CONFIG_HOME is not set or is
// not an absolute path, which the XDG Base Directory Specification says to
// ignore. macOS uses the same folder.
func Dir() (string, error) {
	if x := os.Getenv("XDG_CONFIG_HOME"); filepath.IsAbs(x) {
		return filepath.Join(x, "up1x"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("find the configuration folder: %w", err)
	}
	if !filepath.IsAbs(home) {
		return "", fmt.Errorf("find the configuration folder: home folder %q is not an absolute path", home)
	}
	return filepath.Join(home, ".config", "up1x"), nil
}

// WorkspaceDir returns the folder of the user workspace, inside the
// configuration folder but apart from config.yaml and trust.yaml.
func WorkspaceDir() (string, error) {
	dir, err := Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "workspace"), nil
}

// Folder is a configuration folder whose owner and mode have been checked.
type Folder struct {
	path string
}

// Open returns the configuration folder at dir, creating it with mode 0700
// when it does not exist. A folder that does not belong to the user who
// runs up1x, or that is open to other users, is an error, so nothing in it
// is ever read. A symbolic link to a folder is followed and the folder it
// leads to is checked.
func Open(dir string) (*Folder, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create the configuration folder: %w", err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		return nil, fmt.Errorf("check the configuration folder: %w", err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("configuration folder %s is not a folder", dir)
	}
	if err := checkOwner(dir, info); err != nil {
		return nil, err
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return nil, fmt.Errorf("configuration folder %s is open to other users (mode %04o); run chmod 700 %s", dir, perm, dir)
	}
	return &Folder{path: dir}, nil
}

// Path returns the path of the folder.
func (f *Folder) Path() string {
	return f.path
}

// read returns the content of the regular file name in the folder, after
// checking its owner. The file is checked and read through one open file,
// opened without blocking, so neither a swapped file nor a named pipe can
// slip past the checks. A missing file gives an error that wraps
// fs.ErrNotExist.
func (f *Folder) read(name string) ([]byte, error) {
	p := filepath.Join(f.path, name)
	file, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK, 0) //nolint:gosec // p is a fixed file name in the checked configuration folder
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", p)
	}
	if err := checkOwner(p, info); err != nil {
		return nil, err
	}
	return io.ReadAll(file)
}

// checkOwner returns an error when the file at p, described by info, does
// not belong to the user who runs up1x.
func checkOwner(p string, info fs.FileInfo) error {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("%s: cannot tell who owns it", p)
	}
	if uid := os.Getuid(); int64(st.Uid) != int64(uid) {
		return fmt.Errorf("%s belongs to user %d, not to user %d who runs up1x", p, st.Uid, uid)
	}
	return nil
}

// isNotExist reports whether err says a file does not exist.
func isNotExist(err error) bool {
	return errors.Is(err, fs.ErrNotExist)
}
