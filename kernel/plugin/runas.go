package plugin

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// Credential is the user a plugin program runs as once a kernel that runs
// as root has dropped its privileges for it: that user's id and primary
// group, with no supplementary groups.
type Credential struct {
	// Name is the name of the user, or its id when it has none.
	Name string
	UID  int
	GID  int
}

// LookupRunAs returns the Credential of the user that runAs names, by name
// or numeric id. Root is refused, since running as root drops nothing.
func LookupRunAs(runAs string) (Credential, error) {
	var u *user.User
	var err error
	if _, nerr := strconv.Atoi(runAs); nerr == nil {
		u, err = user.LookupId(runAs)
	} else {
		u, err = user.Lookup(runAs)
	}
	if err != nil {
		return Credential{}, fmt.Errorf("runAs user %s: %w", runAs, err)
	}
	uid, err := strconv.Atoi(u.Uid)
	if err != nil {
		return Credential{}, fmt.Errorf("runAs user %s: user id %q is not a number", runAs, u.Uid)
	}
	gid, err := strconv.Atoi(u.Gid)
	if err != nil {
		return Credential{}, fmt.Errorf("runAs user %s: group id %q is not a number", runAs, u.Gid)
	}
	if uid == 0 || gid == 0 {
		return Credential{}, fmt.Errorf("runAs user %s is root, or in the group of root, which drops nothing", runAs)
	}
	name := u.Username
	if name == "" {
		name = u.Uid
	}
	return Credential{Name: name, UID: uid, GID: gid}, nil
}

// String returns the credential as name (uid N, gid M).
func (c Credential) String() string {
	return fmt.Sprintf("%s (uid %d, gid %d)", c.Name, c.UID, c.GID)
}

// arg returns the credential as the wrapper takes it: uid:gid.
func (c Credential) arg() string { return strconv.Itoa(c.UID) + ":" + strconv.Itoa(c.GID) }

// parseCredential reads the credential the wrapper is given as uid:gid.
func parseCredential(s string) (uid, gid int, err error) {
	u, g, ok := strings.Cut(s, ":")
	if !ok {
		return 0, 0, fmt.Errorf("credential %q is not uid:gid", s)
	}
	if uid, err = strconv.Atoi(u); err != nil || uid <= 0 {
		return 0, 0, fmt.Errorf("credential %q has no user id other than root", s)
	}
	if gid, err = strconv.Atoi(g); err != nil || gid <= 0 {
		return 0, 0, fmt.Errorf("credential %q has no group id other than root", s)
	}
	return uid, gid, nil
}

// DropError reports a plugin that a kernel running as root could not run
// as its runAs user, such as one that does not exist. Nothing was started.
type DropError struct {
	Plugin string
	RunAs  string
	Err    error
}

func (e *DropError) Error() string {
	return fmt.Sprintf("plugin %s cannot run as user %s: %v", e.Plugin, e.RunAs, e.Err)
}

func (e *DropError) Unwrap() error { return e.Err }

// ErrNotPrivileged refuses the instance that keeps root to a plugin without
// the privileged permission. Nothing was started.
var ErrNotPrivileged = errors.New("it does not have the permission " + PermissionPrivileged)

// UnsafeProgramError reports a plugin program that a kernel running as
// root does not start, as someone other than root could change it, or the
// folders it lies in, between the check and the start. Nothing was
// started.
type UnsafeProgramError struct {
	Plugin string
	Err    error
}

func (e *UnsafeProgramError) Error() string {
	return fmt.Sprintf("plugin %s is not started by a kernel that runs as root: %v", e.Plugin, e.Err)
}

func (e *UnsafeProgramError) Unwrap() error { return e.Err }

// safeProgram returns the real path of the program at p, with every
// symbolic link resolved, once it has checked that only root may change
// it: root owns the program and every folder from it up to the root of the
// file system, and none of them may be written by group or others, except
// a folder with the sticky bit, such as /tmp, where no one but root may
// rename or remove what root owns. The program is then started by that
// path, which nothing but root can make point elsewhere.
func safeProgram(p string) (string, error) {
	resolved, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(resolved) {
		return "", fmt.Errorf("the program %s is not an absolute path", p)
	}
	info, err := os.Lstat(resolved)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("the program %s is not a regular file", resolved)
	}
	if err := onlyRootChanges(resolved, "program", info); err != nil {
		return "", err
	}
	for d := filepath.Dir(resolved); ; d = filepath.Dir(d) {
		info, err := os.Lstat(d)
		if err != nil {
			return "", err
		}
		if !info.IsDir() {
			return "", fmt.Errorf("%s, above the program %s, is not a folder", d, resolved)
		}
		if err := onlyRootChanges(d, "folder", info); err != nil {
			return "", err
		}
		if d == filepath.Dir(d) {
			break
		}
	}
	return resolved, nil
}

// onlyRootChanges returns an error unless only root may change the file at
// p, a what, that info describes.
func onlyRootChanges(p, what string, info fs.FileInfo) error {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("%s: cannot tell who owns it", p)
	}
	if st.Uid != 0 {
		return fmt.Errorf("the %s %s belongs to user %d, not root", what, p, st.Uid)
	}
	perm := info.Mode().Perm()
	sticky := info.IsDir() && info.Mode()&fs.ModeSticky != 0
	if perm&0o022 != 0 && !sticky {
		return fmt.Errorf("the %s %s, mode %04o, may be written by group or others", what, p, perm)
	}
	return nil
}

// checkReachable returns an error unless the user c may pass through every
// folder from p up to the root of the file system, and execute p itself,
// or pass through it when it is a folder, by their modes, as c alone,
// without supplementary groups. A plugin program that runs as c must be
// reachable by its path, as it may run itself again, such as to start the
// programs of its actions, and so must its HOME and TMPDIR.
func checkReachable(p, what string, c Credential) error {
	for d := filepath.Dir(p); ; d = filepath.Dir(d) {
		if err := mayExecute(d, "folder", c); err != nil {
			return err
		}
		if d == filepath.Dir(d) {
			break
		}
	}
	return mayExecute(p, what, c)
}

// mayExecute returns an error unless the mode of the file at p, a what,
// lets the user c execute it, or pass through it when it is a folder.
func mayExecute(p, what string, c Credential) error {
	info, err := os.Stat(p)
	if err != nil {
		return err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("%s: cannot tell who owns it", p)
	}
	perm := info.Mode().Perm()
	var bit fs.FileMode
	switch {
	case int(st.Uid) == c.UID:
		bit = 0o100
	case int(st.Gid) == c.GID:
		bit = 0o010
	default:
		bit = 0o001
	}
	if perm&bit == 0 {
		return fmt.Errorf("the %s %s, mode %04o, is closed to user %s", what, p, perm, c.Name)
	}
	return nil
}

// dropDir makes a folder of state for an instance that runs as c, as the
// folders of the kernel are closed to c. Root keeps the folder itself,
// which c may only pass through; it holds home and tmp, which c owns. The
// whole folder goes once the program exits.
func dropDir(c Credential) (dir string, err error) {
	dir, err = os.MkdirTemp("", "up1x-plugin-")
	if err != nil {
		return "", err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.RemoveAll(dir))
		}
	}()
	if err := os.Chmod(dir, 0o711); err != nil { //nolint:gosec // others pass through to the folders that c owns, and list nothing
		return "", err
	}
	for _, name := range []string{"home", "tmp"} {
		d := filepath.Join(dir, name)
		if err := os.Mkdir(d, 0o700); err != nil {
			return "", err
		}
		if err := os.Lchown(d, c.UID, c.GID); err != nil {
			return "", err
		}
	}
	return dir, nil
}
