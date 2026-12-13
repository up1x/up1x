package plugin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"
	"time"
)

// minimalPath is the PATH of a plugin without the host-env permission.
const minimalPath = "/usr/bin:/bin:/usr/sbin:/sbin"

// The permissions the Launcher reads.
const (
	PermissionHostEnv    = "host-env"
	PermissionPrivileged = "privileged"
)

// Program is a plugin program the Launcher starts.
type Program struct {
	// Plugin is the name of the plugin, which names its folder of state.
	Plugin string
	// Path is the absolute path of the program.
	Path string
	// Permissions are the permissions the plugin was granted.
	Permissions []string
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
	// Wrapper is the up1x program, which starts plugin programs through
	// its hidden command WrapperCommand to set their limits and, on Linux,
	// no_new_privs. Without it, programs start directly; on Linux a plugin
	// without the privileged permission is then refused.
	Wrapper string
	// WrapperArgs come before WrapperCommand. Tests use them to run the
	// test binary as the wrapper.
	WrapperArgs []string
	// StateDir holds a folder per plugin with its HOME and TMPDIR.
	StateDir string
	// Host is the user's environment, for plugins with host-env.
	Host HostEnv
}

// Launcher starts plugin programs as local processes, each in its own
// process group.
type Launcher struct {
	opts LauncherOptions
}

// NewLauncher returns a Launcher.
func NewLauncher(opts LauncherOptions) *Launcher { return &Launcher{opts: opts} }

// Process is a running plugin program.
type Process struct {
	// PID is the PID of the program and the id of its process group.
	PID int
	// Start is when the program started, as the OS counts it.
	Start int64
	// Forwarded are the names of the variables of the user's environment
	// the program received, for the record of each Run it serves.
	Forwarded []string

	Stdin  io.WriteCloser
	Stdout io.ReadCloser
	Stderr io.ReadCloser

	cmd  *exec.Cmd
	done chan struct{}
	err  error
}

// Start starts p. The program runs until it exits or is killed; ctx only
// bounds the start.
func (l *Launcher) Start(ctx context.Context, p Program) (*Process, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	privileged := slices.Contains(p.Permissions, PermissionPrivileged)
	if noNewPrivsSupported && !privileged && l.opts.Wrapper == "" {
		return nil, fmt.Errorf("start plugin %s: no wrapper to set no_new_privs", p.Plugin)
	}
	env, forwarded, err := l.env(p)
	if err != nil {
		return nil, err
	}
	name, args := p.Path, []string(nil)
	if l.opts.Wrapper != "" {
		name = l.opts.Wrapper
		args = append(slices.Clone(l.opts.WrapperArgs), WrapperCommand)
		if noNewPrivsSupported && !privileged {
			args = append(args, "-no-new-privs")
		}
		args = append(args, "--", p.Path)
	}
	// The process outlives ctx: it is stopped by Kill or shutdown.
	cmd := exec.CommandContext(context.WithoutCancel(ctx), name, args...) //nolint:gosec // the program of an installed plugin
	cmd.Env = env
	cmd.Dir = filepath.Dir(p.Path)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	proc := &Process{Forwarded: forwarded, cmd: cmd, done: make(chan struct{})}
	if proc.Stdin, err = cmd.StdinPipe(); err != nil {
		return nil, fmt.Errorf("start plugin %s: %w", p.Plugin, err)
	}
	if proc.Stdout, err = cmd.StdoutPipe(); err != nil {
		return nil, fmt.Errorf("start plugin %s: %w", p.Plugin, err)
	}
	if proc.Stderr, err = cmd.StderrPipe(); err != nil {
		return nil, fmt.Errorf("start plugin %s: %w", p.Plugin, err)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start plugin %s: %w", p.Plugin, err)
	}
	proc.PID = cmd.Process.Pid
	proc.Start, err = processStart(proc.PID)
	if err != nil {
		_ = proc.Kill()
		_ = cmd.Wait()
		return nil, fmt.Errorf("start plugin %s: %w", p.Plugin, err)
	}
	go func() {
		proc.err = cmd.Wait()
		close(proc.done)
	}()
	return proc, nil
}

// env returns the environment of p and the names of the variables of the
// user it forwards.
func (l *Launcher) env(p Program) (env, forwarded []string, err error) {
	dir := filepath.Join(l.opts.StateDir, p.Plugin)
	home, tmp := filepath.Join(dir, "home"), filepath.Join(dir, "tmp")
	for _, d := range []string{home, tmp} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, nil, fmt.Errorf("start plugin %s: %w", p.Plugin, err)
		}
	}
	lang := l.opts.Host.Lang
	if lang == "" {
		lang = "C.UTF-8"
	}
	vars := map[string]string{"PATH": minimalPath, "HOME": home, "TMPDIR": tmp, "LANG": lang}
	if slices.Contains(p.Permissions, PermissionHostEnv) {
		h := l.opts.Host
		for _, name := range slices.Sorted(maps.Keys(h.Allowed)) {
			vars[name] = h.Allowed[name]
			forwarded = append(forwarded, name)
		}
		for name, v := range map[string]string{"HOME": h.Home, "USER": h.User, "PATH": h.Path} {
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
	return env, forwarded, nil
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
