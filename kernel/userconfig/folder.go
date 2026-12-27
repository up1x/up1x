package userconfig

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"github.com/up1x/up1x/kernel/internal/atomicfile"
	"github.com/up1x/up1x/kernel/internal/fileowner"
)

// EnvHome is the environment variable that names another up1x folder than
// ~/.up1x.
const EnvHome = "UP1X_HOME"

// ignored is the .gitignore of the up1x folder, which leaves what the user
// writes there for a repository of dotfiles.
const ignored = "/stores/\n/cache/\n/trust.yaml\n"

// Dir returns the up1x folder of the user, which holds all that up1x keeps
// for them: the one that UP1X_HOME names, or ~/.up1x, on macOS too.
func Dir() (string, error) {
	if x := os.Getenv(EnvHome); x != "" {
		if !filepath.IsAbs(x) {
			return "", fmt.Errorf("find the up1x folder: %s is %q, which is not an absolute path", EnvHome, x)
		}
		return filepath.Clean(x), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("find the up1x folder: %w", err)
	}
	if !filepath.IsAbs(home) {
		return "", fmt.Errorf("find the up1x folder: home folder %q is not an absolute path", home)
	}
	return filepath.Join(home, ".up1x"), nil
}

// GlobalDir returns the folder of the user workspace, inside the up1x folder
// but apart from config.yaml and trust.yaml.
func GlobalDir() (string, error) {
	dir, err := Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "global"), nil
}

// Folder is an up1x folder whose owner and mode have been checked.
type Folder struct {
	path string
}

// Open returns the up1x folder at dir, creating it with mode 0700 when it
// does not exist, and its .gitignore whenever it has none. A folder that does
// not belong to the user who runs up1x, or that is open to other users, is an
// error, so nothing in it is ever read. A symbolic link to a folder is
// followed and the folder it leads to is checked.
func Open(dir string) (*Folder, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create the up1x folder: %w", err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		return nil, fmt.Errorf("check the up1x folder: %w", err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("the up1x folder %s is not a folder", dir)
	}
	if err := fileowner.Check(dir, info); err != nil {
		return nil, err
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return nil, fmt.Errorf("the up1x folder %s is open to other users (mode %04o); run chmod 700 %s", dir, perm, dir)
	}
	if err := writeIgnored(dir); err != nil {
		return nil, fmt.Errorf("write %s: %w", filepath.Join(dir, ".gitignore"), err)
	}
	return &Folder{path: dir}, nil
}

// writeIgnored writes the .gitignore of the folder dir unless it has one.
func writeIgnored(dir string) error {
	if _, err := os.Lstat(filepath.Join(dir, ".gitignore")); !isNotExist(err) {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	return atomicfile.Write(root, ".gitignore", []byte(ignored), 0o600)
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
	file, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK, 0) //nolint:gosec // p is a fixed file name in the checked up1x folder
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
	if err := fileowner.Check(p, info); err != nil {
		return nil, err
	}
	return io.ReadAll(file)
}

// isNotExist reports whether err says a file does not exist.
func isNotExist(err error) bool {
	return errors.Is(err, fs.ErrNotExist)
}
