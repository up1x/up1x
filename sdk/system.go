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
// only root can change on this machine.
func SystemPath() string {
	var dirs []string
	for dir := range strings.FieldsSeq(SystemDirs) {
		if resolved, err := filepath.EvalSymlinks(dir); err == nil && rootFolders(resolved) == nil {
			dirs = append(dirs, dir)
		}
	}
	return strings.Join(dirs, ":")
}

// SystemProgram returns the real path of the program name in the first
// folder of SystemDirs where only root can change it: the file, every
// folder above it up to /, and every symbolic link on the way to it, with
// the folders above each, belong to root, and none may be written by group
// or others, except a folder with the sticky bit. A file of that name that
// someone else can change is passed over, since whoever can change it would
// get what up1x gives it. Without one, the error says why.
func SystemProgram(name string) (string, error) {
	var refused []string
	for dir := range strings.FieldsSeq(SystemDirs) {
		p, err := rootOnly(filepath.Join(dir, name))
		if err == nil {
			return p, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			refused = append(refused, err.Error())
		}
	}
	if len(refused) > 0 {
		return "", fmt.Errorf("%s is in no folder of %s where only root can change it: %s", name, SystemDirs, strings.Join(refused, "; "))
	}
	return "", fmt.Errorf("%s is in none of %s: %w", name, SystemDirs, fs.ErrNotExist)
}

// rootOnly follows p, link by link, and returns the real path of the file
// it leads to, when only root can change that file and every link on the
// way.
func rootOnly(p string) (string, error) {
	for range 40 {
		dir, err := filepath.EvalSymlinks(filepath.Dir(p))
		if err != nil {
			return "", err
		}
		if err := rootFolders(dir); err != nil {
			return "", err
		}
		p = filepath.Join(dir, filepath.Base(p))
		info, err := os.Lstat(p)
		if err != nil {
			return "", err
		}
		if info.Mode()&fs.ModeSymlink == 0 {
			if !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
				return "", fmt.Errorf("%s is not an executable file", p)
			}
			if err := rootOwned(p, info); err != nil {
				return "", err
			}
			return p, nil
		}
		// Only root can change the link, as it is in such a folder.
		target, err := os.Readlink(p)
		if err != nil {
			return "", err
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(dir, target)
		}
		p = target
	}
	return "", fmt.Errorf("%s: too many symbolic links", p)
}

// rootFolders returns an error unless only root can change dir, a real
// path, and every folder above it.
func rootFolders(dir string) error {
	for d := dir; ; d = filepath.Dir(d) {
		info, err := os.Lstat(d)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("%s is not a folder", d)
		}
		if err := rootOwned(d, info); err != nil {
			return err
		}
		if d == filepath.Dir(d) {
			return nil
		}
	}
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
	sticky := info.IsDir() && info.Mode()&fs.ModeSticky != 0
	if info.Mode().Perm()&0o022 != 0 && !sticky {
		return fmt.Errorf("%s, mode %04o, may be written by group or others", p, info.Mode().Perm())
	}
	return nil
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
// program such as busybox reads.
func lookSystem(name string) (string, error) {
	if strings.Contains(name, "/") {
		return name, nil
	}
	for dir := range strings.FieldsSeq(SystemDirs) {
		p := filepath.Join(dir, name)
		if _, err := rootOnly(p); err == nil {
			return p, nil
		}
	}
	return "", fmt.Errorf("%s is in no folder of %s where only root can change it", name, SystemDirs)
}
