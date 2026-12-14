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

// checkExecutable returns an error unless the user c may execute the
// program at p by the modes of the file and of every folder above it, as c
// alone, without supplementary groups. A plugin program that runs as c
// must be reachable by its path, as it may run itself again, such as to
// start the programs of its actions.
func checkExecutable(p string, c Credential) error {
	for d := filepath.Dir(p); ; d = filepath.Dir(d) {
		if err := mayExecute(d, "folder", c); err != nil {
			return err
		}
		if d == filepath.Dir(d) {
			break
		}
	}
	return mayExecute(p, "program", c)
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

// dropDir makes a folder of state that the user c owns, for an instance
// that runs as c: the folders of the kernel are closed to c. It holds home
// and tmp, and goes once the program exits.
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
	for _, d := range []string{dir, filepath.Join(dir, "home"), filepath.Join(dir, "tmp")} {
		if d != dir {
			if err := os.Mkdir(d, 0o700); err != nil {
				return "", err
			}
		}
		if err := os.Lchown(d, c.UID, c.GID); err != nil {
			return "", err
		}
	}
	return dir, nil
}
