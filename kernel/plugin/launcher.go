package plugin

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/up1x/up1x/kernel/files"
)

// minimalPath is the PATH of a plugin without the host-env permission.
const minimalPath = "/usr/bin:/bin:/usr/sbin:/sbin"

// rootPath is the PATH that a kernel that runs as root gives a plugin with
// the host-env permission, in place of the PATH of the user, as the policy
// of sudo sets it, less the folders that someone other than root can
// change on this machine. /run/wrappers/bin holds the sudo of NixOS.
const rootPath = "/run/wrappers/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

// rootVars are the variables that a plugin of a kernel that runs as root
// gets from the kernel alone, whatever env.allow names. Its TMPDIR is a
// folder of its own.
var rootVars = []string{"HOME", "PATH", "TMPDIR", "USER"}

// The permissions the Launcher reads.
const (
	PermissionHostEnv    = "host-env"
	PermissionPrivileged = "privileged"
)

// Program is a plugin program the Launcher starts.
type Program struct {
	// Plugin is the name of the plugin, which names its folder of state.
	Plugin string
	// Path is the absolute path of the program, and Args its arguments.
	Path string
	Args []string
	// Dir is the folder that the program runs in: that of its state when
	// empty.
	Dir string
	// Permissions are the permissions the plugin was granted.
	Permissions []string
	// Root asks for the instance that keeps root in a kernel that runs as
	// root, for Runs with privilege root; the plugin must have the
	// privileged permission. Elsewhere it changes nothing.
	Root bool
}

// HostEnv is the environment of the user that the kernel recorded when it
// started, for plugins with the host-env permission.
type HostEnv struct {
	Home string
	User string
	// Path is the PATH of the user's login shell.
	Path string
	Lang string
	// Allowed are the variables that env.allow in the user's configuration
	// names, with their values.
	Allowed map[string]string
}

// LauncherOptions configure a Launcher.
type LauncherOptions struct {
	// Wrapper is the absolute path of the up1x program, which starts
	// plugin programs through its hidden command WrapperCommand to set
	// their limits and, on Linux, no_new_privs. Without it, programs start
	// directly; on Linux a plugin without the privileged permission is
	// then refused.
	Wrapper string
	// StateDir holds a folder per plugin with its HOME and TMPDIR.
	StateDir string
	// Host is the user's environment, for plugins with host-env.
	Host HostEnv
	// RunAs, set only in a kernel that runs as root, names the user, by
	// name or numeric id, that programs run as unless started for root:
	// with no supplementary groups, the primary group of the user, and
	// no_new_privs on Linux, whatever their permissions.
	RunAs string
}

// Launcher starts plugin programs as local processes, each in its own
// process group.
type Launcher struct {
	opts LauncherOptions

	mu sync.Mutex
	// swept holds the TMPDIRs that Start has swept.
	swept map[string]bool
}

// NewLauncher returns a Launcher.
func NewLauncher(opts LauncherOptions) *Launcher {
	return &Launcher{opts: opts, swept: map[string]bool{}}
}

// Process is a running plugin program.
type Process struct {
	// PID is the PID of the program and the id of its process group.
	PID int
	// Start is when the program started, as the OS counts it.
	Start int64
	// Forwarded are the names of the variables of the user's environment
	// the program received, for the record of each Run it serves.
	Forwarded []string
	// Tmp is the TMPDIR of the program, a folder of its own.
	Tmp string

	Stdin  io.WriteCloser
	Stdout io.ReadCloser
	// Stderr is open until whoever reads it closes it, after its end.
	Stderr io.ReadCloser

	cmd  *exec.Cmd
	done chan struct{}
	err  error
	// dropFailure is what the wrapper wrote to reportFD.
	dropFailure string
}

// DropsPrivileges reports whether the Launcher runs programs as the
// runAs user, as in a kernel that runs as root.
func (l *Launcher) DropsPrivileges() bool { return l.opts.RunAs != "" }

// Start starts p. The program runs until it exits or is killed; ctx only
// bounds the start. In a kernel that runs as root, a program that someone
// other than root could change returns an *UnsafeProgramError, and one
// that should run as the runAs user and cannot a *DropError, having
// started nothing; asking for the instance that keeps root of a plugin
// without the privileged permission returns ErrNotPrivileged.
func (l *Launcher) Start(ctx context.Context, p Program) (*Process, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	privileged := slices.Contains(p.Permissions, PermissionPrivileged)
	cred, err := l.checkRoot(&p, privileged)
	if err != nil {
		return nil, err
	}
	noNewPrivs := noNewPrivsSupported && (!privileged || cred != nil)
	if (noNewPrivs || cred != nil) && l.opts.Wrapper == "" {
		return nil, fmt.Errorf("start plugin %s: no wrapper to set no_new_privs or drop root", p.Plugin)
	}
	home, tmp, cleanup, err := l.stateDirs(p, cred)
	if err != nil {
		return nil, fmt.Errorf("start plugin %s: %w", p.Plugin, err)
	}
	// Copies of folders that a kernel stopped during an invoke left are
	// read-only, so the plugin cannot remove them itself.
	if err := l.sweep(tmp, cleanup); err != nil {
		return nil, fmt.Errorf("start plugin %s: %w", p.Plugin, err)
	}
	if cred != nil {
		for _, d := range []struct{ name, path string }{{"HOME", home}, {"TMPDIR", tmp}} {
			if err := checkReachable(d.path, d.name, *cred); err != nil {
				return nil, errors.Join(&DropError{Plugin: p.Plugin, RunAs: l.opts.RunAs, Err: err}, os.RemoveAll(cleanup))
			}
		}
	}
	env, forwarded := l.env(p, home, tmp, cred)
	name, args := p.Path, []string(nil)
	if l.opts.Wrapper != "" {
		name = l.opts.Wrapper
		args = []string{WrapperCommand}
		if noNewPrivs {
			args = append(args, "-no-new-privs")
		}
		if cred != nil {
			args = append(args, "-run-as", cred.arg())
		}
		args = append(args, "--", p.Path)
	}
	args = append(args, p.Args...)
	p.Dir = cmp.Or(p.Dir, filepath.Dir(home))
	proc, err := l.exec(ctx, p, name, args, env, cred != nil, cleanup)
	if err != nil {
		if cleanup != "" {
			err = errors.Join(err, os.RemoveAll(cleanup))
		}
		return nil, err
	}
	proc.Forwarded, proc.Tmp = forwarded, tmp
	return proc, nil
}

// sweep removes the copies of folders left in tmp, the TMPDIR of a plugin,
// once in the life of l: later ones are of this kernel, and an instance of
// the plugin may use them still. A tmp that goes with its program, in the
// folder cleanup, is new.
func (l *Launcher) sweep(tmp, cleanup string) error {
	if cleanup != "" {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.swept[tmp] {
		return nil
	}
	if err := files.Sweep(tmp); err != nil {
		return err
	}
	l.swept[tmp] = true
	return nil
}

// Command returns the command that runs the program path with args and
// env as a program that does not keep root, such as a tool of a Package
// that prints its version, and what to call once it has run. Elsewhere
// than in a kernel that runs as root, path runs itself. In a kernel that
// runs as root, it runs through the wrapper as the runAs user, with
// no_new_privs on Linux and a HOME and TMPDIR of its own, which done
// removes; a runAs user that cannot be used, or cannot reach path, is an
// error, and nothing runs as root.
func (l *Launcher) Command(ctx context.Context, path string, args, env []string) (cmd *exec.Cmd, done func(), err error) {
	if l.opts.RunAs == "" {
		if os.Geteuid() == 0 {
			return nil, nil, errors.New("the kernel runs as root without a runAs user, and runs nothing as root for it")
		}
		cmd = exec.CommandContext(ctx, path, args...) //nolint:gosec // a tool of a Package, without a shell
		cmd.Env = env
		return cmd, func() {}, nil
	}
	if l.opts.Wrapper == "" {
		return nil, nil, errors.New("the kernel runs as root and has no wrapper to drop root with")
	}
	c, err := LookupRunAs(l.opts.RunAs)
	if err == nil {
		err = checkReachable(path, "program", c)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("run it as runAs %s: %w", l.opts.RunAs, err)
	}
	dir, err := dropDir(c)
	if err != nil {
		return nil, nil, fmt.Errorf("run it as runAs %s: %w", l.opts.RunAs, err)
	}
	wargs := []string{WrapperCommand}
	if noNewPrivsSupported {
		wargs = append(wargs, "-no-new-privs")
	}
	wargs = append(append(wargs, "-run-as", c.arg(), "--", path), args...)
	cmd = exec.CommandContext(ctx, l.opts.Wrapper, wargs...) //nolint:gosec // the up1x program as the wrapper
	cmd.Env = slices.DeleteFunc(slices.Clone(env), func(kv string) bool {
		return strings.HasPrefix(kv, "HOME=") || strings.HasPrefix(kv, "TMPDIR=")
	})
	cmd.Env = append(cmd.Env, "HOME="+filepath.Join(dir, "home"), "TMPDIR="+filepath.Join(dir, "tmp"))
	return cmd, func() { _ = os.RemoveAll(dir) }, nil
}

// checkRoot checks, in a kernel that runs as root, that p may be started,
// replaces its path with its real path, and returns the user it runs as,
// or nil for the instance that keeps root. Elsewhere it does nothing.
func (l *Launcher) checkRoot(p *Program, privileged bool) (*Credential, error) {
	if l.opts.RunAs == "" {
		return nil, nil
	}
	if p.Root && !privileged {
		return nil, fmt.Errorf("start plugin %s as root: %w", p.Plugin, ErrNotPrivileged)
	}
	resolved, err := safeProgram(p.Path)
	if err == nil && p.Root {
		// The interpreter of a script runs as the script does: as root only
		// for the instance that keeps root.
		err = checkInterpreter(resolved, rootProgramPath(*p), 0)
	}
	if err != nil {
		return nil, &UnsafeProgramError{Plugin: p.Plugin, Err: err}
	}
	p.Path = resolved
	if p.Root {
		return nil, nil
	}
	c, err := LookupRunAs(l.opts.RunAs)
	if err == nil {
		err = checkReachable(p.Path, "program", c)
	}
	if err != nil {
		return nil, &DropError{Plugin: p.Plugin, RunAs: l.opts.RunAs, Err: err}
	}
	return &c, nil
}

// exec starts the program name with args and env for p. drops says that it
// is the wrapper, which drops root and reports on reportFD when it cannot.
// cleanup, when not empty, is a folder removed once the program exits.
func (l *Launcher) exec(ctx context.Context, p Program, name string, args, env []string, drops bool, cleanup string) (*Process, error) {
	// The process outlives ctx: it is stopped by Kill or shutdown.
	cmd := exec.CommandContext(context.WithoutCancel(ctx), name, args...) //nolint:gosec // the program of an installed plugin
	cmd.Env = env
	cmd.Dir = p.Dir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	proc := &Process{cmd: cmd, done: make(chan struct{})}
	var err error
	if proc.Stdin, err = cmd.StdinPipe(); err != nil {
		return nil, fmt.Errorf("start plugin %s: %w", p.Plugin, err)
	}
	if proc.Stdout, err = cmd.StdoutPipe(); err != nil {
		return nil, fmt.Errorf("start plugin %s: %w", p.Plugin, err)
	}
	// Unlike the pipe of StderrPipe, which Wait closes as soon as the
	// program exits, this one is read to its end: the last words of a
	// program that fails as it starts are not lost.
	stderr, stderrW, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("start plugin %s: %w", p.Plugin, err)
	}
	cmd.Stderr = stderrW
	var report, reportW *os.File
	if drops {
		if report, reportW, err = os.Pipe(); err != nil {
			_, _ = stderr.Close(), stderrW.Close()
			return nil, fmt.Errorf("start plugin %s: %w", p.Plugin, err)
		}
		cmd.ExtraFiles = []*os.File{reportW} // the first is descriptor 3, reportFD
	}
	err = cmd.Start()
	// An error here must not leave behind a program that did start. Closing
	// a file that is nil only returns an error.
	_, _ = stderrW.Close(), reportW.Close()
	if err != nil {
		_, _ = stderr.Close(), report.Close()
		return nil, fmt.Errorf("start plugin %s: %w", p.Plugin, err)
	}
	proc.Stderr = stderr
	proc.PID = cmd.Process.Pid
	proc.Start, err = processStart(proc.PID)
	if err != nil {
		_ = proc.Kill()
		_ = cmd.Wait()
		_, _ = stderr.Close(), report.Close()
		return nil, fmt.Errorf("start plugin %s: %w", p.Plugin, err)
	}
	go func() {
		proc.err = cmd.Wait()
		if report != nil {
			// Only the wrapper ever holds the other end: this does not wait.
			why, _ := io.ReadAll(report)
			proc.dropFailure = string(why)
			_ = report.Close()
		}
		if cleanup != "" {
			// What the program left in its group would use the folder.
			_ = proc.Kill()
			_ = os.RemoveAll(cleanup)
		}
		close(proc.done)
	}()
	return proc, nil
}

// stateDirs returns the HOME and TMPDIR of p, and a folder to remove once
// the program exits, if any. A program that runs as cred gets a folder of
// its own outside those of the kernel, which cred cannot reach.
func (l *Launcher) stateDirs(p Program, cred *Credential) (home, tmp, cleanup string, err error) {
	if cred != nil {
		dir, err := dropDir(*cred)
		if err != nil {
			return "", "", "", err
		}
		return filepath.Join(dir, "home"), filepath.Join(dir, "tmp"), dir, nil
	}
	dir := filepath.Join(l.opts.StateDir, p.Plugin)
	if p.Root && l.opts.RunAs != "" {
		// The instance that keeps root has a folder of its own, which only
		// root may have made and changed.
		home, tmp = filepath.Join(dir, "root", "home"), filepath.Join(dir, "root", "tmp")
		for _, d := range []string{home, tmp} {
			if err := rootStateDir(l.opts.StateDir, d); err != nil {
				return "", "", "", err
			}
		}
		return home, tmp, "", nil
	}
	home, tmp = filepath.Join(dir, "home"), filepath.Join(dir, "tmp")
	for _, d := range []string{home, tmp} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return "", "", "", err
		}
	}
	return home, tmp, "", nil
}

// rootProgramPath returns the PATH of p in a kernel that runs as root: the
// folders of rootPath with host-env, else those of minimalPath, that only
// root can change, so that no program that the user may change is found by
// name, whichever user p runs as.
func rootProgramPath(p Program) string {
	if slices.Contains(p.Permissions, PermissionHostEnv) {
		return rootOnlyPath(rootPath)
	}
	return rootOnlyPath(minimalPath)
}

// env returns the environment of p, with home and tmp as HOME and
// TMPDIR, and the names of the variables of the user it forwards. In a
// kernel that runs as root, p gets the PATH of rootProgramPath in place of
// that of the user. A program that runs as cred keeps its own HOME, which
// it can use, and gets the name of cred as USER. The instance that keeps
// root gets, in place of the HOME and USER of the user, those of root, so
// that what it runs as root reads no file of the user.
func (l *Launcher) env(p Program, home, tmp string, cred *Credential) (env, forwarded []string) {
	root := l.opts.RunAs != ""
	lang := l.opts.Host.Lang
	if lang == "" {
		lang = "C.UTF-8"
	}
	vars := map[string]string{"PATH": minimalPath, "HOME": home, "TMPDIR": tmp, "LANG": lang}
	if root {
		vars["PATH"] = rootProgramPath(p)
	}
	if slices.Contains(p.Permissions, PermissionHostEnv) {
		h := l.opts.Host
		for _, name := range slices.Sorted(maps.Keys(h.Allowed)) {
			// In a kernel that runs as root, a program keeps the folders,
			// the name and the PATH that the kernel gives it: those of the
			// user are of no use to one that runs as cred, and a PATH of
			// the user would find programs that the user may change.
			if root && slices.Contains(rootVars, name) {
				continue
			}
			vars[name] = h.Allowed[name]
			forwarded = append(forwarded, name)
		}
		fromUser := map[string]string{"HOME": h.Home, "USER": h.User, "PATH": h.Path}
		switch {
		case cred != nil:
			fromUser = nil
			vars["USER"] = cred.Name
		case root:
			fromUser = nil
			vars["USER"] = "root"
			if u, err := user.LookupId("0"); err == nil && u.HomeDir != "" {
				vars["HOME"] = u.HomeDir
			}
		}
		for name, v := range fromUser {
			if v != "" {
				vars[name] = v
				forwarded = append(forwarded, name)
			}
		}
		slices.Sort(forwarded)
		forwarded = slices.Compact(forwarded)
	}
	for _, name := range slices.Sorted(maps.Keys(vars)) {
		env = append(env, name+"="+vars[name])
	}
	return env, forwarded
}

// Kill kills the process group of the program.
func (p *Process) Kill() error {
	err := syscall.Kill(-p.PID, syscall.SIGKILL)
	if errors.Is(err, syscall.ESRCH) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("kill plugin process %d: %w", p.PID, err)
	}
	return nil
}

// dropFailed returns, once the program has exited, why the wrapper could
// not drop root for it, or "" when it did or the program keeps its user.
func (p *Process) dropFailed() string {
	<-p.done
	return p.dropFailure
}

// Done is closed once the program has exited and been reaped.
func (p *Process) Done() <-chan struct{} { return p.done }

// Err returns how the program exited, once Done is closed.
func (p *Process) Err() error {
	<-p.done
	return p.err
}

// Leftover is a process a previous kernel recorded.
type Leftover struct {
	PID   int
	Start int64
}

// KillLeftover kills the process group of a process a previous kernel
// started, unless its PID now names another process, and waits up to wait
// for it to be gone. It reports whether it killed anything.
func KillLeftover(l Leftover, wait time.Duration) (bool, error) {
	start, err := processStart(l.PID)
	if errors.Is(err, errNoProcess) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if start != l.Start {
		return false, nil
	}
	if err := syscall.Kill(-l.PID, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return false, fmt.Errorf("kill leftover process %d: %w", l.PID, err)
	}
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		start, err := processStart(l.PID)
		if errors.Is(err, errNoProcess) || (err == nil && start != l.Start) {
			return true, nil
		}
		time.Sleep(10 * time.Millisecond)
	}
	return true, fmt.Errorf("leftover process %d is still there after %s", l.PID, wait)
}
