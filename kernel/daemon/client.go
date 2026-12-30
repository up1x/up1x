package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/storeloc"
)

// StartTimeout bounds how long a client waits for a kernel it started, or
// for a kernel it asked to stop, before it gives up.
const StartTimeout = 30 * time.Second

// ConnectOptions configure Connect.
type ConnectOptions struct {
	// Version is the version of the client. A kernel of another version is
	// asked to stop, once no Run is Running, and replaced.
	Version string
	// Program is the absolute path of the up1x program, run as
	// Program kernel -C <workspace> -f <entry> to start a kernel.
	Program string
	// Entry is the entry file, relative to the workspace.
	Entry string
	// Allow are the variables that env.allow names, which the kernel gets
	// besides the base variables.
	Allow []string
	// Restart asks a running kernel of the same version to stop and starts
	// a new one, as up1x kernel restart does.
	Restart bool
	// AnyVersion takes the kernel as it runs, whatever its version. It is for a client that
	// goes on after its kernel made way for another: to replace that one in turn would cut
	// off whoever asked for it.
	AnyVersion bool
	// Service runs the service manager, when a kernel service is installed
	// for the workspace; nil means ExecRunner.
	Service ServiceRunner
	// Handler answers what the kernel sends, such as the notifications of
	// api/watch; nil answers nothing.
	Handler jsonrpc.Handler
}

// takes reports whether the client goes on with the running kernel st, rather than
// replace it.
func (o ConnectOptions) takes(st Status) bool {
	return !o.Restart && (o.AnyVersion || st.Version == o.Version)
}

// Client is a connection to the kernel of a workspace.
type Client struct {
	*jsonrpc.Conn
	// Status is what the kernel said about itself when the client
	// connected.
	Status Status
	nc     io.Closer
	done   chan struct{}
}

// Close closes the connection.
func (c *Client) Close() error {
	err := c.nc.Close()
	<-c.done
	return err
}

// Connect returns a connection to the kernel of the workspace whose store
// is at loc, starting the kernel when it does not run. The kernel is found
// through the discovery file in the store folder, whatever the environment
// of the client says.
func Connect(ctx context.Context, loc *storeloc.Location, opts ConnectOptions) (*Client, error) {
	ctx, cancel := context.WithTimeout(ctx, StartTimeout)
	defer cancel()
	// An installed service starts the kernel, never the client: two ways
	// of starting it would race for the store.
	if svc := NewService(loc.ID, ServiceOptions{Run: opts.Service}); svc.Installed() {
		return connectService(ctx, loc, svc, opts)
	}
	var own ownKernel
	for {
		c, err := dial(ctx, loc, opts.Handler)
		if err == nil {
			switch {
			case c.Status.Server && opts.Restart:
				_ = c.Close()
				return nil, errors.New("the kernel of this workspace is that of up1x serve; restart that")
			case c.Status.Server, c.Status.PID == own.pid, opts.takes(c.Status):
				// No client replaces a server, which others use, nor the kernel that
				// it started: the program may be of another version by now.
				return c, nil
			}
			if err := replace(ctx, c, loc, opts.Version); err != nil {
				return nil, err
			}
			// The one that is found next is new, whoever started it.
			opts.Restart = false
			continue
		}
		if err := own.start(ctx, loc, opts); err != nil {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("start the kernel: %w; see %s", err, filepath.Join(loc.Dir, LogFile))
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// ownKernel is the kernel that a client starts while it finds none.
type ownKernel struct {
	// pid is that of the last one, and exited gets the outcome when it exits. It
	// is nil when none runs.
	pid    int
	exited <-chan error
}

// start starts a kernel, unless the last one still runs.
func (k *ownKernel) start(ctx context.Context, loc *storeloc.Location, opts ConnectOptions) (err error) {
	select {
	case err := <-k.exited:
		if err != nil {
			log := filepath.Join(loc.Dir, LogFile)
			return fmt.Errorf("the kernel stopped as it started: %w: %s; see %s", err, lastLine(log), log)
		}
		// A kernel that exits cleanly at once found the store held: by a kernel
		// that is still starting, which is found next, or by one that is still
		// stopping, after which another is started.
		k.exited = nil
		select {
		case <-ctx.Done():
		case <-time.After(100 * time.Millisecond):
		}
	default:
	}
	// The discovery file may be left by a kernel that was killed, so the first
	// one is started whatever it says.
	if _, runs, _ := ReadInfo(loc.Dir); k.exited != nil || (runs && k.pid != 0) {
		return nil
	}
	k.pid, k.exited, err = start(ctx, loc, opts)
	return err
}

// lastLine returns the last line of the log at p, which says why a kernel
// stopped.
func lastLine(p string) string {
	data, err := os.ReadFile(p) //nolint:gosec // a fixed name in the store folder
	if err != nil {
		return err.Error()
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	return strings.TrimPrefix(lines[len(lines)-1], "up1x: ")
}

// Dial connects to the kernel that the discovery file names and asks
// for its status.
func Dial(ctx context.Context, loc *storeloc.Location) (*Client, error) {
	return dial(ctx, loc, nil)
}

func dial(ctx context.Context, loc *storeloc.Location, h jsonrpc.Handler) (*Client, error) {
	in, ok, err := ReadInfo(loc.Dir)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errors.New("no kernel runs")
	}
	return dialSocket(ctx, in.Socket, h)
}

// Runs reports whether a kernel listens on the socket that the discovery file in the store
// folder dir names. A kernel that was killed leaves that file. It never takes the lock of
// the store, which a kernel that starts just then would find held.
func Runs(ctx context.Context, dir string) bool {
	in, ok, err := ReadInfo(dir)
	if err != nil || !ok {
		return false
	}
	// One that listens and does not answer, as it is busy, runs too.
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	c, err := dialSocket(ctx, in.Socket, nil)
	if err == nil {
		_ = c.Close()
	}
	return !errors.Is(err, errNoAnswer)
}

// errNoAnswer reports a socket on which nothing listens.
var errNoAnswer = errors.New("no kernel listens on the socket")

// dialSocket is dial for the kernel that listens on sock.
func dialSocket(ctx context.Context, sock string, h jsonrpc.Handler) (*Client, error) {
	if err := checkSocket(sock); err != nil {
		return nil, fmt.Errorf("%w: %w", errNoAnswer, err)
	}
	nc, err := (&net.Dialer{}).DialContext(ctx, "unix", sock)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errNoAnswer, err)
	}
	conn := jsonrpc.New(nc, nc, jsonrpc.Options{Closer: nc, Handler: h})
	c := &Client{Conn: conn, nc: nc, done: make(chan struct{})}
	go func() {
		defer close(c.done)
		_ = conn.Serve(context.WithoutCancel(ctx))
	}()
	if err := conn.Call(ctx, MethodStatus, nil, &c.Status); err != nil {
		_ = c.Close()
		return nil, err
	}
	return c, nil
}

// replace asks the kernel of c to stop, and waits until its discovery file is
// gone, or is that of another kernel, which another client started since.
// successor is that of ShutdownParams.
func replace(ctx context.Context, c *Client, loc *storeloc.Location, successor string) error {
	err := c.Call(ctx, MethodShutdown, ShutdownParams{Successor: successor}, nil)
	_ = c.Close()
	// A kernel that another client asked before may close the connection first.
	if _, answered := errors.AsType[*jsonrpc.Error](err); answered {
		return fmt.Errorf("ask the kernel %s to stop: %w", c.Status.Version, err)
	}
	return poll(ctx, "the kernel to stop", func() (bool, error) {
		in, ok, err := ReadInfo(loc.Dir)
		return !ok || in.PID != c.Status.PID || in.Version != c.Status.Version, err
	})
}

// connectService connects to the kernel that the service svc runs,
// asking the manager to start it when none runs. A kernel of another
// version is replaced once: the service runs the program it was installed
// with, so when that is still another version, the service needs
// installing again.
func connectService(ctx context.Context, loc *storeloc.Location, svc *Service, opts ConnectOptions) (*Client, error) {
	c, err := serviceKernel(ctx, loc, svc, opts.Handler)
	if err != nil || opts.takes(c.Status) {
		return c, err
	}
	if err := stopService(ctx, c, loc, opts.Version); err != nil {
		return nil, err
	}
	if c, err = serviceKernel(ctx, loc, svc, opts.Handler); err != nil {
		return nil, err
	}
	if c.Status.Version != opts.Version {
		_ = c.Close()
		return nil, fmt.Errorf("the kernel service %s runs version %s, and this up1x is %s: run up1x kernel install-service again; see %s",
			svc.Name, c.Status.Version, opts.Version, svc.LogHint(loc.Dir))
	}
	return c, nil
}

// stopService asks the kernel of c to stop and waits until its process is
// gone: the store is let go of just before, and a manager asked to start
// the service in between does nothing, as it still runs.
func stopService(ctx context.Context, c *Client, loc *storeloc.Location, successor string) error {
	pid := c.Status.PID
	if err := replace(ctx, c, loc, successor); err != nil {
		return err
	}
	return poll(ctx, "the kernel to exit", func() (bool, error) { return !alive(pid), nil })
}

// serviceKernel waits for the kernel that the service svc runs, asking
// the manager to start it whenever no kernel holds the store. A kernel
// that holds the store but does not answer yet is starting.
func serviceKernel(ctx context.Context, loc *storeloc.Location, svc *Service, h jsonrpc.Handler) (*Client, error) {
	var c *Client
	var asked time.Time
	err := poll(ctx, "the kernel service "+svc.Name, func() (bool, error) {
		var err error
		if c, err = dial(ctx, loc, h); err == nil {
			return true, nil
		}
		free, err := unlocked(loc.Dir)
		if err != nil || !free || time.Since(asked) < time.Second {
			return false, err
		}
		asked = time.Now()
		if err := svc.Start(ctx); err != nil {
			return false, fmt.Errorf("start the kernel service %s: %w; remove it with up1x kernel install-service --uninstall", svc.Name, err)
		}
		return false, nil
	})
	if err != nil {
		return nil, fmt.Errorf("%w; see %s", err, svc.LogHint(loc.Dir))
	}
	return c, nil
}

// unlocked reports whether no kernel holds the store folder dir.
func unlocked(dir string) (bool, error) {
	f, err := lockStore(dir)
	if errors.Is(err, ErrRunning) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, f.Close()
}

// alive reports whether the process pid runs. Tests replace it, as their
// kernels run in the test process.
var alive = func(pid int) bool { return unix.Kill(pid, 0) != unix.ESRCH }

// poll calls done until it reports true or fails, or ctx ends.
func poll(ctx context.Context, what string, done func() (bool, error)) error {
	for {
		ok, err := done()
		if err != nil || ok {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for %s: %w", what, ctx.Err())
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// maxLog is how large the log of the kernels may get before the next one starts another,
// and keeps the old one beside it, as LogFile.1.
const maxLog = 10 << 20

// rotate moves the log at path, in the store folder dir, aside when it is large. Of
// clients that start a kernel at the same time, one does.
func rotate(dir, path string) error {
	large := func() bool {
		info, err := os.Lstat(path)
		return err == nil && info.Size() > maxLog
	}
	if !large() {
		return nil
	}
	d, err := os.Open(dir) //nolint:gosec // the store folder
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	if err := unix.Flock(int(d.Fd()), unix.LOCK_EX); err != nil {
		return err
	}
	if !large() {
		return nil // Another client moved it meanwhile.
	}
	return os.Rename(path, path+".1")
}

// start starts a kernel for the workspace at loc, detached from the
// client in a session of its own, with what it writes going to the log
// file in the store folder. The channel gets the outcome when it exits.
func start(ctx context.Context, loc *storeloc.Location, opts ConnectOptions) (pid int, exited <-chan error, err error) {
	path := filepath.Join(loc.Dir, LogFile)
	// shortcut: one that launchd keeps running has its log opened by launchd, which only
	// grows; cut that too once a kernel service writes much.
	if err := rotate(loc.Dir, path); err != nil {
		return 0, nil, fmt.Errorf("put the old kernel log aside: %w", err)
	}
	log, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600) //nolint:gosec // a fixed name in the store folder
	if err != nil {
		return 0, nil, fmt.Errorf("open the kernel log: %w", err)
	}
	defer func() { _ = log.Close() }()
	args := []string{"kernel", "-C", loc.Workspace}
	if opts.Entry != "" {
		args = append(args, "-f", opts.Entry)
	}
	// The kernel outlives the client, so ending ctx never stops it.
	cmd := exec.CommandContext(context.WithoutCancel(ctx), opts.Program, args...) //nolint:gosec // the up1x program itself
	cmd.Env = KernelEnv(os.Environ(), opts.Allow)
	cmd.Dir = loc.Workspace
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return 0, nil, fmt.Errorf("start the kernel: %w", err)
	}
	outcome := make(chan error, 1)
	go func() { outcome <- cmd.Wait() }()
	return cmd.Process.Pid, outcome, nil
}
