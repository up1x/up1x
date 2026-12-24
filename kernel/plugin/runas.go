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

	"github.com/up1x/up1x/kernel/internal/shebang"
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

// RootOnlyProgram returns the real path of the program at p once it has
// checked that only root may change it, nor, when it is a script, its
// interpreter, as a kernel that runs as root checks a program that it
// runs as root, such as the up1x program, which starts every plugin
// program as root.
func RootOnlyProgram(p string) (string, error) {
	resolved, err := safeProgram(p)
	if err == nil {
		err = checkInterpreter(resolved, rootOnlyPath(rootPath), 0)
	}
	if err != nil {
		return "", err
	}
	return resolved, nil
}

// SystemProgram returns the real path of the program name in the first folder of
// rootPath where only root can change it. The PATH of the user is never looked in,
// as any program of the user can change it. The error says why each one found was
// passed over.
func SystemProgram(name string) (string, error) { return programIn(rootPath, name) }

func programIn(path, name string) (string, error) {
	var refused []error
	for _, dir := range filepath.SplitList(path) {
		p := filepath.Join(dir, name)
		if _, err := os.Lstat(p); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		resolved, err := rootOnlyTool(p)
		if err == nil {
			return resolved, nil
		}
		refused = append(refused, err)
	}
	if len(refused) == 0 {
		return "", fmt.Errorf("%s is in none of %s", name, path)
	}
	return "", fmt.Errorf("%s is in no folder of %s where only root can change it: %w", name, path, errors.Join(refused...))
}

// rootOnlyTool returns the real path of the program at p, once it has checked it
// as rootOnlyProgram does. One that may be run but not read, such as the sudo of
// macOS, is taken as it is: what it holds cannot be told, and only root made it so.
func rootOnlyTool(p string) (string, error) {
	resolved, info, err := rootOnlyWalk(p)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return "", fmt.Errorf("%s is not an executable file", resolved)
	}
	if err := checkInterpreter(resolved, rootOnlyPath(rootPath), 0); err != nil && (!errors.Is(err, fs.ErrPermission) || os.Geteuid() == 0) {
		return "", err
	}
	return resolved, nil
}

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

// checkInterpreter returns an error unless only root may change the
// interpreter that file names when it is a script, which runs as the
// script does, nor, when that is env, the program that env finds with
// path as its PATH. Each is started by the path it is named with, so it
// is checked as rootOnlyProgram says, up to shebang.MaxScripts scripts deep.
func checkInterpreter(file, path string, scripts int) error {
	interp, arg, err := shebang.Read(file)
	switch {
	case err != nil:
		return fmt.Errorf("cannot tell whether %s is a script, and which interpreter it starts: %w", file, err)
	case interp == "":
		return nil
	case scripts == shebang.MaxScripts:
		return fmt.Errorf("%s leads through more than %d scripts to its interpreter", file, shebang.MaxScripts)
	}
	if err := rootOnlyProgram(interp, path, scripts+1); err != nil {
		return fmt.Errorf("the interpreter of the script %s: %w", file, err)
	}
	if filepath.Base(interp) != "env" {
		return nil
	}
	p, passed, err := shebang.EnvProgram(arg, path)
	for _, q := range passed {
		if err == nil {
			// What env passes over now must not become what it runs.
			if _, _, werr := rootOnlyWalk(q); werr != nil {
				err = fmt.Errorf("%s, which env passes over as no executable file: %w", q, werr)
			}
		}
	}
	if err == nil {
		err = rootOnlyProgram(p, path, scripts+1)
	}
	if err != nil {
		return fmt.Errorf("the program that the script %s starts through %s: %w", file, interp, err)
	}
	return nil
}

// rootOnlyProgram returns an error unless only root can change the program
// at p, an absolute path, the folders above it, and every symbolic link on
// the way to it, with the folders above each, as rootOnlyWalk says, nor,
// when it is a script, its interpreter, as checkInterpreter says.
func rootOnlyProgram(p, path string, scripts int) error {
	if !filepath.IsAbs(p) {
		return fmt.Errorf("the program %q is not an absolute path", p)
	}
	resolved, info, err := rootOnlyWalk(p)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf("%s is not an executable file", resolved)
	}
	return checkInterpreter(resolved, path, scripts)
}

// onlyRootChanges returns an error unless only root may change the file at
// p, a what, that info describes: root owns it, and neither group nor
// others may write it, by its mode or, on macOS, by an access control
// list, except a folder with the sticky bit. Only the owner of a symbolic
// link counts, as its mode is not used.
func onlyRootChanges(p, what string, info fs.FileInfo) error {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("%s: cannot tell who owns it", p)
	}
	if st.Uid != 0 {
		return fmt.Errorf("the %s %s belongs to user %d, not root", what, p, st.Uid)
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return nil
	}
	perm := info.Mode().Perm()
	sticky := info.IsDir() && info.Mode()&fs.ModeSticky != 0
	if perm&0o022 != 0 && !sticky {
		var who []string
		if perm&0o020 != 0 {
			who = append(who, "its group "+groupName(st.Gid))
		}
		if perm&0o002 != 0 {
			who = append(who, "others")
		}
		by := strings.Join(who, " and ")
		return fmt.Errorf("the %s %s, mode %04o, may be written by group or others: by %s", what, p, perm, by)
	}
	if err := aclGrants(p); err != nil {
		return fmt.Errorf("the %s %w", what, err)
	}
	return nil
}

// groupName returns the name of the group gid, or gid N when it has none.
func groupName(gid uint32) string {
	id := strconv.FormatUint(uint64(gid), 10)
	if g, err := user.LookupGroupId(id); err == nil && g.Name != "" {
		return g.Name
	}
	return "gid " + id
}

// rootOnlyFolder returns an error unless only root can change the folder
// d, every folder above it, and every symbolic link on the way to it, with
// the folders above each, as rootOnlyWalk says.
func rootOnlyFolder(d string) error {
	_, info, err := rootOnlyWalk(d)
	if err == nil && !info.IsDir() {
		err = fmt.Errorf("%s is not a folder", d)
	}
	return err
}

// rootOnlyWalk follows p, an absolute path, one name at a time from /, as
// the system does, and returns the real path it leads to and what Lstat
// says of it, once onlyRootChanges has passed for every folder, file and
// symbolic link on the way. A name .. leads to the folder above the real
// path reached so far, never to the one above in the text: what is checked
// is what p opens.
func rootOnlyWalk(p string) (string, fs.FileInfo, error) {
	if !filepath.IsAbs(p) {
		return "", nil, fmt.Errorf("%s is not an absolute path", p)
	}
	root := string(filepath.Separator)
	at := root
	info, err := os.Lstat(root)
	if err != nil {
		return "", nil, err
	}
	if err := onlyRootChanges(root, "folder", info); err != nil {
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
			at = filepath.Dir(at)
			if info, err = os.Lstat(at); err != nil {
				return "", nil, err
			}
			continue
		}
		next := filepath.Join(at, name)
		li, err := os.Lstat(next)
		if err != nil {
			return "", nil, err
		}
		if err := onlyRootChanges(next, kindOf(li), li); err != nil {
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
			at = root
			if info, err = os.Lstat(at); err != nil {
				return "", nil, err
			}
		}
		rest = append(strings.Split(target, root), rest...)
	}
	return at, info, nil
}

// kindOf names the file that info describes: a symbolic link, a folder or
// a file.
func kindOf(info fs.FileInfo) string {
	switch {
	case info.Mode()&fs.ModeSymlink != 0:
		return "symbolic link"
	case info.IsDir():
		return "folder"
	}
	return "file"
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
	base, err := dropBase()
	if err != nil {
		return "", err
	}
	dir, err = os.MkdirTemp(base, "up1x-plugin-")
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

// dropBase returns the folder that dropDir makes its folders in: the
// temporary folder of the kernel, or else /tmp, the first that only root
// may change, as rootOnlyFolder says, so that no other user can put a
// folder of their own in place of one, such as the user whose TMPDIR
// sudo -E keeps.
func dropBase() (string, error) {
	var refused []string
	for _, base := range []string{os.TempDir(), "/tmp"} {
		err := rootOnlyFolder(base)
		if err == nil {
			return base, nil
		}
		refused = append(refused, err.Error())
	}
	return "", fmt.Errorf("no temporary folder that only root may change, for the HOME and TMPDIR of the instance: %s", strings.Join(refused, "; "))
}

// rootOnlyPath returns the folders of path, a PATH, that only root can
// change, as rootOnlyFolder says. The others are left out without a word,
// such as a /usr/local/bin that Homebrew gave to the user on macOS.
func rootOnlyPath(path string) string {
	var out []string
	for _, d := range filepath.SplitList(path) {
		if rootOnlyFolder(d) == nil {
			out = append(out, d)
		}
	}
	return strings.Join(out, string(filepath.ListSeparator))
}

// rootStateDir makes the folder d under base, step by step, with mode
// 0700, and returns an error when base, a folder above it, or a step is a
// folder that someone other than root may change, as onlyRootChanges says,
// or a step is a symbolic link or no folder, so that the instance that
// keeps root never uses a folder that another user made, can rename, or
// points it to.
func rootStateDir(base, d string) error {
	rel, err := filepath.Rel(base, d)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("the folder %s is not under %s", d, base)
	}
	if err := os.MkdirAll(base, 0o700); err != nil {
		return err
	}
	if err := rootOnlyFolder(base); err != nil {
		return fmt.Errorf("the folders of the instance that keeps root: %w; "+
			"run the kernel with the HOME of root (sudo -H), without the XDG_STATE_HOME of a user and with no .up1x/store-path into a folder of a user, "+
			"so that its store is in folders that only root may change", err)
	}
	at := base
	for part := range strings.SplitSeq(rel, string(filepath.Separator)) {
		at = filepath.Join(at, part)
		info, err := os.Lstat(at)
		if errors.Is(err, fs.ErrNotExist) {
			if err := os.Mkdir(at, 0o700); err != nil {
				return err
			}
			info, err = os.Lstat(at)
		}
		if err != nil {
			return err
		}
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			return fmt.Errorf("the folder %s of the instance that keeps root is a symbolic link", at)
		case !info.IsDir():
			return fmt.Errorf("%s, a folder of the instance that keeps root, is not a folder", at)
		}
		if err := onlyRootChanges(at, "folder of the instance that keeps root", info); err != nil {
			return err
		}
	}
	return nil
}
