package sdk

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"syscall"
)

// SystemDirs are the folders, in this order, where up1x looks for the
// programs that it gives a password or root, such as sudo and ssh, and that
// make up the PATH of a program that runs as root without sudo. It never
// looks in the PATH of the user, which any program of the user can change.
// /run/wrappers/bin holds the sudo of NixOS. They are separated by spaces,
// as a loop of a shell reads them.
const SystemDirs = "/run/wrappers/bin /usr/local/sbin /usr/local/bin /usr/sbin /usr/bin /sbin /bin"

// SystemPath returns, as a value of PATH, the folders of SystemDirs that
// only root can change on this machine, as SystemProgram checks them. The
// others are left out without a word, such as a /usr/local/bin that
// Homebrew gave to the user on macOS.
func SystemPath() string {
	var dirs []string
	for dir := range strings.FieldsSeq(SystemDirs) {
		if _, info, err := resolveRootOnly(dir, rootOwned); err == nil && info.IsDir() {
			dirs = append(dirs, dir)
		}
	}
	return strings.Join(dirs, ":")
}

// SystemProgram returns the real path of the program name in the first
// folder of SystemDirs where only root can change it: the file, every
// folder above it up to /, and every symbolic link on the way to it, with
// the folders above each, belong to root, and none may be written by group
// or others, except a folder with the sticky bit, nor by an entry of an
// access control list on macOS. A file of that name that someone else can
// change is passed over, since whoever can change it would get what up1x
// gives it. So is a script whose interpreter someone else can change, or,
// when that is env, the program env finds in SystemPath. Without one, the
// error says why for each folder passed over.
func SystemProgram(name string) (string, error) {
	_, resolved, err := findSystem(name)
	return resolved, err
}

// SystemProgramPath is SystemProgram, but returns the path in the folder of
// SystemDirs where name was found, in place of the real path: a program
// that is many, such as that of BusyBox, knows by it which one to be. Only
// root can change where it leads.
func SystemProgramPath(name string) (string, error) {
	p, _, err := findSystem(name)
	return p, err
}

// findSystem returns the path of the program name in the first folder of
// SystemDirs where only root can change it, as SystemProgram checks it,
// and its real path.
func findSystem(name string) (p, resolved string, err error) {
	var refused []string
	for dir := range strings.FieldsSeq(SystemDirs) {
		p := filepath.Join(dir, name)
		resolved, err := rootOnly(p)
		if err == nil {
			return p, resolved, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			refused = append(refused, err.Error())
		}
	}
	if len(refused) > 0 {
		return "", "", fmt.Errorf("%s is in no folder of %s where only root can change it: %s", name, SystemDirs, strings.Join(refused, "; "))
	}
	return "", "", fmt.Errorf("%s is in none of %s: %w", name, SystemDirs, fs.ErrNotExist)
}

// rootOnly returns the real path of the file p leads to, when it is an
// executable file and only root can change it, every folder and link on
// the way, and the folders above each, nor, when it is a script, its
// interpreter, as rootOnlyInterpreter says.
func rootOnly(p string) (string, error) { return rootOnlyScripts(p, 0) }

// rootOnlyScripts is rootOnly for a program that scripts scripts lead to,
// each naming the next as its interpreter.
func rootOnlyScripts(p string, scripts int) (string, error) {
	resolved, info, err := resolveRootOnly(p, rootOwned)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return "", fmt.Errorf("%s is not an executable file", resolved)
	}
	if err := rootOnlyInterpreter(resolved, scripts); err != nil {
		return "", err
	}
	return resolved, nil
}

// rootOnlyInterpreter returns an error unless only root can change the
// interpreter that file names when it is a script, which runs as the
// script does, nor, when that is env, the program that env finds in
// SystemPath, as rootOnly says, up to maxScripts scripts deep. Its errors
// never say that a file does not exist, so that the program is passed over
// with why, as one that someone else can change is.
func rootOnlyInterpreter(file string, scripts int) error {
	interp, arg, err := readShebang(file)
	switch {
	case errors.Is(err, fs.ErrPermission) && os.Geteuid() != 0:
		// A program that may be run but not read, such as the sudo of
		// macOS, mode 4111, is taken as it is: what it holds cannot be
		// told, and only root made it so.
		return nil
	case err != nil:
		return fmt.Errorf("cannot tell whether %s is a script, and which interpreter it starts: %v", file, err) //nolint:errorlint // never read as a program that does not exist
	case interp == "":
		return nil
	case scripts == maxScripts:
		return fmt.Errorf("%s leads through more than %d scripts to its interpreter", file, maxScripts)
	case !filepath.IsAbs(interp):
		return fmt.Errorf("the script %s names its interpreter %q without an absolute path", file, interp)
	}
	if _, err := rootOnlyScripts(interp, scripts+1); err != nil {
		return fmt.Errorf("the interpreter of the script %s: %v", file, err) //nolint:errorlint // never read as a program that does not exist
	}
	if filepath.Base(interp) != "env" {
		return nil
	}
	p, passed, err := envProgram(arg, SystemPath())
	for _, q := range passed {
		if err == nil {
			// What env passes over now must not become what it runs.
			if _, _, werr := resolveRootOnly(q, rootOwned); werr != nil {
				err = fmt.Errorf("%s, which env passes over as no executable file: %v", q, werr) //nolint:errorlint // never read as a program that does not exist
			}
		}
	}
	if err == nil {
		_, err = rootOnlyScripts(p, scripts+1)
	}
	if err != nil {
		return fmt.Errorf("the program that the script %s starts through %s: %v", file, interp, err) //nolint:errorlint // never read as a program that does not exist
	}
	return nil
}

// resolveRootOnly follows p, an absolute path, one name at a time from /,
// as the system does when it opens p, and returns the real path it leads
// to and what Lstat says of it, once check has passed for every folder,
// file and symbolic link on the way: a link lies in a folder that passed.
// A name .. leads to the folder
// above the real path reached so far, as the system takes it, never to the
// one above in the text: so what is checked is what p opens.
func resolveRootOnly(p string, check func(string, fs.FileInfo) error) (string, fs.FileInfo, error) {
	if !filepath.IsAbs(p) {
		return "", nil, fmt.Errorf("%s is not an absolute path", p)
	}
	root := string(filepath.Separator)
	at, info, err := checked(root, check)
	if err != nil {
		return "", nil, err
	}
	rest := strings.Split(p, root)
	for links := 0; len(rest) > 0; {
		name := rest[0]
		rest = rest[1:]
		if name == "" || name == "." {
			continue
		}
		if !info.IsDir() {
			return "", nil, fmt.Errorf("%s is not a folder", at)
		}
		if name == ".." {
			if at, info, err = checked(filepath.Dir(at), check); err != nil {
				return "", nil, err
			}
			continue
		}
		next := filepath.Join(at, name)
		li, err := os.Lstat(next)
		if err != nil {
			return "", nil, err
		}
		if err := check(next, li); err != nil {
			return "", nil, err
		}
		if li.Mode()&fs.ModeSymlink == 0 {
			at, info = next, li
			continue
		}
		if links++; links > 40 {
			return "", nil, fmt.Errorf("%s: too many symbolic links", p)
		}
		target, err := os.Readlink(next)
		if err != nil {
			return "", nil, err
		}
		if filepath.IsAbs(target) {
			if at, info, err = checked(root, check); err != nil {
				return "", nil, err
			}
		}
		rest = append(strings.Split(target, root), rest...)
	}
	return at, info, nil
}

// checked returns p and what Lstat says of it, once check has passed.
func checked(p string, check func(string, fs.FileInfo) error) (string, fs.FileInfo, error) {
	info, err := os.Lstat(p)
	if err != nil {
		return "", nil, err
	}
	if err := check(p, info); err != nil {
		return "", nil, err
	}
	return p, info, nil
}

// rootOwned returns an error unless only root can change p, which info
// describes.
func rootOwned(p string, info fs.FileInfo) error {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("%s: cannot tell who owns it", p)
	}
	if st.Uid != 0 {
		return fmt.Errorf("%s belongs to user %d, not root", p, st.Uid)
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		// Its mode is not used, and its owner alone can replace it in a
		// folder with the sticky bit.
		return nil
	}
	sticky := info.IsDir() && info.Mode()&fs.ModeSticky != 0
	if info.Mode().Perm()&0o022 != 0 && !sticky {
		return fmt.Errorf("%s, mode %04o, may be written by group or others", p, info.Mode().Perm())
	}
	return aclGrants(p)
}

// fileUID returns the user who owns the file described by info.
func fileUID(info fs.FileInfo) (int64, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return int64(st.Uid), true
}

// rootEnv returns what a program that runs as root without sudo gets in
// place of the HOME, USER and PATH of the plugin, as the policy of sudo
// would set them: the home of root, root, and SystemPath. It gets no
// TMPDIR, which the caller drops.
func rootEnv() []string {
	env := []string{"USER=root", "PATH=" + SystemPath()}
	if u, err := user.LookupId("0"); err == nil && u.HomeDir != "" {
		env = append(env, "HOME="+u.HomeDir)
	}
	return env
}

// lookSystem returns the path of the program name in the first folder of
// SystemDirs where only root can change it, as SystemProgram checks it, or
// name itself when it holds a /: the approval of a Run holds for its argv,
// not for what the file it names holds. The path keeps the name, which a
// program such as busybox reads; only root can make it lead elsewhere than
// the real path that was checked.
func lookSystem(name string) (string, error) {
	if strings.Contains(name, "/") {
		return name, nil
	}
	p, _, err := findSystem(name)
	return p, err
}
