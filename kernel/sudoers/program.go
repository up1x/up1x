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
	"github.com/up1x/up1x/kernel/internal/shebang"
)

// maxLinks is the most symbolic links a path may lead through.
const maxLinks = 40

// CheckProgram returns an error unless the program at path, an absolute path,
// is one that the user who runs up1x cannot change: neither the file, nor any
// folder from it up to the root, nor, where a symbolic link is on the way,
// those of the link and those of what it leads to. For a script, whose first
// line starts with #!, the same holds for its interpreter, which runs as
// root too.
func CheckProgram(path string) error { return checkProgram(path, canChange, 0) }

// changeFunc reports whether the user can change the file or folder at a
// path.
type changeFunc func(string, fs.FileInfo) (bool, error)

func checkProgram(path string, changes changeFunc, scripts int) error {
	file, err := follow(path, changes)
	if err != nil {
		return err
	}
	info, err := os.Lstat(file)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
		return fmt.Errorf("%s is not a program", path)
	}
	return checkInterpreter(path, file, changes, scripts)
}

// follow returns path, an absolute one, without symbolic links, or an error
// when the user can change what is there or on the way.
func follow(path string, changes changeFunc) (string, error) {
	// dir is the folder reached so far, free of symbolic links.
	dir, rest := "/", strings.Split(path, "/")
	info, err := os.Lstat(dir)
	if err != nil {
		return "", err
	}
	if err := refuse(dir, info, changes); err != nil {
		return "", err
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
			return "", err
		}
		if info.Mode()&fs.ModeSymlink == 0 {
			if err := refuse(p, info, changes); err != nil {
				return "", err
			}
			dir = p
			continue
		}
		if links++; links > maxLinks {
			return "", fmt.Errorf("%s leads through too many symbolic links", path)
		}
		to, err := os.Readlink(p)
		if err != nil {
			return "", err
		}
		if filepath.IsAbs(to) {
			dir = "/"
		}
		rest = append(strings.Split(to, "/"), rest...)
	}
	return dir, nil
}

// checkInterpreter checks, as checkProgram does, the interpreter that file,
// the program at path without symbolic links, names when it is a script.
func checkInterpreter(path, file string, changes changeFunc, scripts int) error {
	interp, _, err := shebang.Read(file)
	switch {
	case err != nil:
		return fmt.Errorf("cannot tell whether %s is a script, and which interpreter it starts: %w", path, err)
	case interp == "":
		return nil
	case scripts == shebang.MaxScripts:
		return fmt.Errorf("%s leads through more than %d scripts to its interpreter", path, shebang.MaxScripts)
	case filepath.Base(interp) == "env":
		return fmt.Errorf("the script %s starts %s, which finds the interpreter in the PATH that sudo sets", path, interp)
	case !filepath.IsAbs(interp):
		return fmt.Errorf("the script %s names its interpreter %q without an absolute path", path, interp)
	}
	if err := checkProgram(interp, changes, scripts+1); err != nil {
		return fmt.Errorf("the interpreter of the script %s: %w", path, err)
	}
	return nil
}

func refuse(p string, info fs.FileInfo, changes changeFunc) error {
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
