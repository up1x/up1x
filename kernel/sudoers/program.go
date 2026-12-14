package sudoers

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/up1x/up1x/kernel/internal/fileowner"
)

// maxLinks is the most symbolic links a path may lead through.
const maxLinks = 40

// CheckProgram returns an error unless the program at path, an absolute path,
// is one that the user who runs up1x cannot change: neither the file, nor any
// folder from it up to the root, nor, where a symbolic link is on the way,
// those of the link and those of what it leads to.
func CheckProgram(path string) error { return checkProgram(path, canChange) }

func checkProgram(path string, changes func(string, fs.FileInfo) (bool, error)) error {
	// dir is the folder reached so far, free of symbolic links.
	dir, rest := "/", strings.Split(path, "/")
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if err := refuse(dir, info, changes); err != nil {
		return err
	}
	for links := 0; len(rest) > 0; {
		name := rest[0]
		rest = rest[1:]
		switch name {
		case "", ".":
			continue
		case "..":
			dir = filepath.Dir(dir)
			continue
		}
		p := filepath.Join(dir, name)
		if info, err = os.Lstat(p); err != nil {
			return err
		}
		if info.Mode()&fs.ModeSymlink == 0 {
			if err := refuse(p, info, changes); err != nil {
				return err
			}
			dir = p
			continue
		}
		if links++; links > maxLinks {
			return fmt.Errorf("%s leads through too many symbolic links", path)
		}
		to, err := os.Readlink(p)
		if err != nil {
			return err
		}
		if filepath.IsAbs(to) {
			dir = "/"
		}
		rest = append(strings.Split(to, "/"), rest...)
	}
	if info, err = os.Lstat(dir); err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
		return fmt.Errorf("%s is not a program", path)
	}
	return nil
}

func refuse(p string, info fs.FileInfo, changes func(string, fs.FileInfo) (bool, error)) error {
	can, err := changes(p, info)
	if err != nil {
		return fmt.Errorf("cannot tell who may change %s: %w", p, err)
	}
	if can {
		return fmt.Errorf("the user can change %s, and so what would run as root", p)
	}
	return nil
}

// canChange reports whether the user who runs up1x can write to the file or
// folder at p, or give themselves the right to, as its owner.
func canChange(p string, info fs.FileInfo) (bool, error) {
	if uid, ok := fileowner.UID(info); !ok || uid == int64(os.Getuid()) {
		return true, nil
	}
	const write = 2 // W_OK
	err := syscall.Access(p, write)
	if errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EROFS) {
		return false, nil
	}
	return err == nil, err
}
