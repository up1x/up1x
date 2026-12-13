package daemon

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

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
}

// Client is a connection to the kernel of a workspace.
type Client struct {
	*jsonrpc.Conn
	// Status is what the kernel said about itself when the client
	// connected.
	Status Status
	nc     net.Conn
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
	c, err := dialKernel(ctx, loc)
	if err == nil {
		if c.Status.Version == opts.Version && !opts.Restart {
			return c, nil
		}
		if err := c.Call(ctx, MethodShutdown, nil, nil); err != nil {
			_ = c.Close()
			return nil, fmt.Errorf("ask the kernel %s to stop: %w", c.Status.Version, err)
		}
		_ = c.Close()
		if err := awaitStopped(ctx, loc.Dir); err != nil {
			return nil, err
		}
	}
	exited, err := start(ctx, loc, opts)
	if err != nil {
		return nil, err
	}
	for {
		c, err := dialKernel(ctx, loc)
		if err == nil {
			return c, nil
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("start the kernel: %w; see %s", err, filepath.Join(loc.Dir, LogFile))
		case werr := <-exited:
			if werr != nil {
				return nil, fmt.Errorf("the kernel stopped as it started: %w; see %s", werr, filepath.Join(loc.Dir, LogFile))
			}
			// A kernel that exits cleanly at once found the store held: by
			// a kernel that is still starting, which is found next, or by
			// one that is still stopping, after which another is started.
			select {
			case <-ctx.Done():
			case <-time.After(100 * time.Millisecond):
			}
			if _, ok, _ := ReadInfo(loc.Dir); !ok {
				if exited, err = start(ctx, loc, opts); err != nil {
					return nil, err
				}
			}
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// dialKernel connects to the kernel that the discovery file names and asks
// for its status.
func dialKernel(ctx context.Context, loc *storeloc.Location) (*Client, error) {
	in, ok, err := ReadInfo(loc.Dir)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errors.New("no kernel runs")
	}
	if err := checkSocket(in.Socket); err != nil {
		return nil, err
	}
	nc, err := (&net.Dialer{}).DialContext(ctx, "unix", in.Socket)
	if err != nil {
		return nil, err
	}
	conn := jsonrpc.New(nc, nc, jsonrpc.Options{Closer: nc})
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

// awaitStopped waits until the kernel of the store folder dir, which was
// asked to stop, has removed its discovery file.
func awaitStopped(ctx context.Context, dir string) error {
	for {
		_, ok, err := ReadInfo(dir)
		if err != nil || !ok {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for the kernel to stop: %w", ctx.Err())
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// start starts a kernel for the workspace at loc, detached from the
// client in a session of its own, with what it writes going to the log
// file in the store folder. The channel gets the outcome when it exits.
func start(ctx context.Context, loc *storeloc.Location, opts ConnectOptions) (<-chan error, error) {
	log, err := os.OpenFile(filepath.Join(loc.Dir, LogFile), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open the kernel log: %w", err)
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
		return nil, fmt.Errorf("start the kernel: %w", err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	return exited, nil
}
