package sudoers

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

// interpreters run the program or the script that they are given, and
// folderTools what they find in the folder they start in, or read from their
// input. A version at the end of the name, as in python3.11, does not count.
var (
	interpreters = []string{
		"sh", "ash", "bash", "dash", "ksh", "mksh", "zsh", "fish", "csh", "tcsh", "busybox",
		"python", "perl", "awk", "gawk", "mawk", "ruby", "node", "nodejs", "php", "lua", "tclsh", "expect",
		"env", "nice", "ionice", "nohup", "setsid", "stdbuf", "timeout",
	}
	folderTools = []string{
		"make", "gmake", "cmake", "ninja", "just", "rake", "npm", "npx", "pnpm", "yarn", "bun", "deno", "cargo", "go", "mvn", "gradle",
		"ant", "composer", "bundle", "docker-compose", "vagrant", "terraform", "tofu", "ansible-playbook", "git", "xargs",
	}
)

// fileTools take a file or a folder in every argument that is no flag.
var fileTools = []string{"cp", "mv", "ln", "tee", "install", "cat", "tar", "rsync"}

// CheckArgs returns an error when a program that runs as argv in the folder dir
// may run or read, as root, what the user who runs up1x can change: a file or a
// folder that an argument names, or what an interpreter or a tool that reads the
// folder it starts in finds. A rule of sudoers holds in any folder, so an argument
// that names a relative path is refused, and so is such a tool, and an interpreter
// too unless its first argument is the absolute path of a file that the user cannot
// change.
func CheckArgs(argv []string, dir string) error { return checkArgs(argv, dir, canChange) }

func checkArgs(argv []string, dir string, changes changeFunc) error {
	for _, a := range argv[1:] {
		abs, relative := pathsIn(a, dir)
		for _, p := range abs {
			if err := checkNamed(p, changes); err != nil {
				return fmt.Errorf("its argument %q: %w", a, err)
			}
		}
		if relative {
			return isRelative(a)
		}
	}
	return checkTool(argv, changes)
}

func isRelative(a string) error {
	return fmt.Errorf("its argument %q is relative, and a rule holds in any folder, which the user chooses", a)
}

// pathsIn returns the absolute paths that the argument a may name, and whether it
// names a relative one: what holds a /, or is there in dir. It looks at a, at what
// begins at its first /, and at each part between the characters that join paths to
// others and to flags. A path may also follow a flag of one letter at once.
func pathsIn(a, dir string) (abs []string, relative bool) {
	if i := strings.IndexByte(a, '/'); i >= 0 {
		abs = append(abs, a[i:])
	}
	parts := strings.FieldsFunc(a, func(r rune) bool { return strings.ContainsRune(":,=@", r) })
	for _, p := range append(parts, a) {
		i := strings.IndexByte(p, '/')
		flag := strings.HasPrefix(p, "-")
		switch {
		case i == 0 || flag && i == 2 && p[1] != '-':
			abs = append(abs, p[i:])
		case flag && i < 0:
			relative = relative || len(p) > 2 && p[1] != '-' && inDir(dir, p[2:])
		case p == a && len(parts) > 1:
			// Its parts tell more; only a file of this very name does not.
			relative = relative || inDir(dir, p)
		default:
			relative = relative || i > 0 || inDir(dir, p)
		}
	}
	return abs, relative
}

func inDir(dir, name string) bool {
	_, err := os.Lstat(filepath.Join(dir, name))
	return name != "" && err == nil
}

// checkNamed checks, as CheckProgram does, the file or folder at the absolute path
// p or, when there is none, the nearest folder above it, where the user could make
// it.
func checkNamed(p string, changes changeFunc) error {
	for ; ; p = filepath.Dir(p) {
		_, err := os.Stat(p)
		if !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) && !errors.Is(err, syscall.ENAMETOOLONG) {
			break
		}
		if _, err := os.Lstat(p); err == nil {
			// A symbolic link to nothing: what it leads to cannot be checked.
			return fmt.Errorf("%s leads to nothing", p)
		}
	}
	_, err := follow(p, func(p string, info fs.FileInfo) (bool, error) {
		if info.Mode()&fs.ModeDevice != 0 {
			// Everyone may write to /dev/null, which nobody changes so.
			return false, nil
		}
		return changes(p, info)
	})
	return err
}

// named reports whether the program at path has one of names, but for a version at
// its end.
func named(path string, names []string) bool {
	return slices.Contains(names, strings.TrimRight(filepath.Base(path), "0123456789.-"))
}

// checkTool checks the program that argv runs by what it is, and each that it runs
// in turn.
func checkTool(argv []string, changes changeFunc) error {
	name := filepath.Base(argv[0])
	if named(name, []string{"docker", "podman"}) && slices.Contains(argv[1:], "compose") {
		name += " compose"
	}
	switch {
	case named(name, folderTools) || strings.HasSuffix(name, " compose"):
		return fmt.Errorf("%s reads what it does from the folder it starts in or from its input, which the user chooses", name)
	case named(name, fileTools):
		for _, a := range argv[1:] {
			if a != "" && a[0] != '-' && a[0] != '/' {
				return isRelative(a)
			}
		}
		return nil
	case !named(name, interpreters):
		return nil
	case len(argv) < 2 || !filepath.IsAbs(argv[1]):
		return fmt.Errorf("%s runs what it is given, and its first argument is not the absolute path of a script or a program", name)
	}
	file, err := follow(argv[1], changes)
	if err != nil {
		return fmt.Errorf("its argument %q: %w", argv[1], err)
	}
	if info, err := os.Lstat(file); err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("%s is given %s, which is not a file", name, argv[1])
	}
	return checkTool(argv[1:], changes)
}
