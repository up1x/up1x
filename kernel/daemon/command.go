package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/up1x/up1x/kernel/check"
	"github.com/up1x/up1x/kernel/packages"
	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/storeloc"
	"github.com/up1x/up1x/kernel/userconfig"
	"github.com/up1x/up1x/kernel/workspace"
)

// CommandOptions is what up1x kernel and up1x serve run with.
type CommandOptions struct {
	// Workspace chooses the workspace.
	Workspace workspace.Query
	// Version, Build and Bundles are those of Options.
	Version, Build string
	Bundles        []packages.Bundle
	// Keyring is where the kernel keeps the key of its store; nil means the
	// keyring of the system.
	Keyring secret.Keyring
	// Rules are those of Options.
	Rules          []check.Rule
	Stdout, Stderr io.Writer
}

// find returns the entry file of the workspace, and the path of the up1x
// program.
func (o *CommandOptions) find() (e workspace.Entry, program string, err error) {
	if e, err = workspace.Find(o.Workspace); err != nil {
		return e, "", err
	}
	if program, err = os.Executable(); err != nil {
		return e, "", fmt.Errorf("find the up1x program: %w", err)
	}
	return e, program, nil
}

// options returns the Options of a kernel of e that program runs.
func (o *CommandOptions) options(e workspace.Entry, program string, logger *slog.Logger) Options {
	return Options{Dir: e.Dir, Entry: e.Name, Version: o.Version, Build: o.Build, Bundles: o.Bundles, Program: program, Logger: logger, Keyring: o.Keyring, Rules: o.Rules}
}

// serviceGone is what a kernel service without its workspace logs as it ends.
const serviceGone = "the workspace of this kernel service is not there, so the service stops; once it is back, the next up1x command in it starts the service"

// Command runs the kernel in the foreground, as up1x kernel does. As a
// kernel service, which service says it is, it never stops for being idle.
//
// The kernel exits without error when another kernel holds the store, and a kernel
// service also when its workspace is not there.
func Command(ctx context.Context, o CommandOptions, service bool) error {
	logger := slog.New(slog.NewTextHandler(o.Stderr, nil))
	e, program, err := o.find()
	if service && errors.Is(err, fs.ErrNotExist) {
		// Its manager starts one that fails again and again, and does not start one that
		// succeeds.
		logger.ErrorContext(ctx, serviceGone, "err", err)
		return nil
	}
	if err != nil {
		return err
	}
	if service {
		// Where a command starts a kernel, as what the profile of the login shell says may
		// depend on it. The service runs elsewhere all the same.
		_ = os.Chdir(e.Dir)
	}
	opts := o.options(e, program, logger)
	opts.Service = service
	err = Run(ctx, opts)
	// A kernel service that still finds the store held after a moment fails, so
	// that its manager starts it again.
	if errors.Is(err, ErrReplaced) && !service {
		// The next command starts the one that goes on.
		logger.InfoContext(ctx, err.Error())
		return nil
	}
	if errors.Is(err, ErrRunning) && !service {
		logger.InfoContext(ctx, "another kernel holds the store of this workspace")
		return nil
	}
	return err
}

// RestartCommand stops the kernel of the workspace and starts a new one, as
// up1x kernel restart does.
func RestartCommand(ctx context.Context, o CommandOptions) error {
	e, program, err := o.find()
	if err != nil {
		return err
	}
	return restartKernel(ctx, e, o.Version, program, o.Stdout)
}

// StopCommand stops the kernel of the workspace, as up1x kernel stop does, also that of a
// workspace that is no longer in its folder, or lost its .up1x folder. It makes no store and
// starts no kernel.
func StopCommand(ctx context.Context, o CommandOptions) error {
	locs, err := o.stores()
	if err != nil {
		return err
	}
	none := true
	for _, loc := range locs {
		st, stopped, err := Stop(ctx, loc)
		if err != nil {
			return err
		}
		if !stopped {
			continue
		}
		none = false
		if _, err := fmt.Fprintf(o.Stdout, "kernel %s stopped (pid %d)\n", st.Version, st.PID); err != nil {
			return err
		}
	}
	if none {
		_, err = fmt.Fprintln(o.Stdout, "no kernel runs for this workspace")
	}
	return err
}

// stores returns the store that the pointers of the workspace name, or without them, as
// after git clean, those last used from its folder; and when no workspace is found, those of
// the workspaces that were in the folder of the command. It makes none.
func (o *CommandOptions) stores() ([]*storeloc.Location, error) {
	e, _, err := o.find()
	if err != nil {
		locs, lerr := o.left(e, err)
		if len(locs) == 0 {
			return nil, errors.Join(err, lerr)
		}
		return locs, nil
	}
	loc, ok, err := storeloc.Current(e.Dir)
	if err != nil {
		return nil, err
	}
	if !ok {
		return storeloc.At(e.Dir)
	}
	return []*storeloc.Location{loc}, nil
}

// Stop asks the kernel of the workspace at loc to stop once no Run is Running, and waits
// until its process is gone, and so its hold on the store. It returns what the kernel said
// about itself, and false when none runs. It refuses the kernel of a server, that of a
// kernel service, and that of a workspace that loc is a copy of.
func Stop(ctx context.Context, loc *storeloc.Location) (st Status, stopped bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, StartTimeout)
	defer cancel()
	var c *Client
	if err := poll(ctx, "the kernel to answer", func() (bool, error) {
		var err error
		if c, err = Dial(ctx, loc); err == nil {
			return true, nil
		}
		// One that holds the store and does not answer is starting or stopping.
		free, err := unlocked(loc.Dir)
		if errors.Is(err, fs.ErrNotExist) {
			return true, nil // The store folder is missing.
		}
		return free, err
	}); err != nil || c == nil {
		return Status{}, false, err
	}
	st = c.Status
	if err := stoppable(loc, st); err != nil {
		_ = c.Close()
		return st, false, err
	}
	err = stopService(ctx, c, loc, "")
	if errors.Is(err, context.DeadlineExceeded) {
		err = fmt.Errorf("%w; it was asked to, and stops once no Run is Running", err)
	}
	return st, err == nil, err
}

// stoppable returns why up1x kernel stop does not stop the kernel of loc that says st.
func stoppable(loc *storeloc.Location, st Status) error {
	if st.Server {
		return errors.New("the kernel of this workspace is that of up1x serve; stop that where it runs")
	}
	if st.Service || NewService(loc.ID, ServiceOptions{}).Installed() {
		return errors.New("the kernel of this workspace runs as a service, which starts it again; remove that with up1x kernel install-service --uninstall")
	}
	return loc.CheckCopied(st.Workspace)
}

// InstallServiceCommand runs the kernel of the workspace as a service of the
// user, or removes that service, as up1x kernel install-service does. It removes also the
// services of a workspace that is no longer in its folder, or whose folder is gone.
func InstallServiceCommand(ctx context.Context, o CommandOptions, uninstall bool) error {
	e, program, err := o.find()
	svc := InstallService{Entry: e, Version: o.Version, Program: calledAs(program), Uninstall: uninstall, Stdout: o.Stdout, Stderr: o.Stderr}
	if uninstall {
		locs, lerr := o.left(e, err)
		if lerr != nil {
			return lerr
		}
		// Without a service of theirs, the workspace further up is meant.
		if len(locs) > 0 && (err != nil || slices.ContainsFunc(locs, func(l *storeloc.Location) bool { return NewService(l.ID, svc.Service).Installed() })) {
			return svc.remove(ctx, locs)
		}
	}
	if err != nil {
		return err
	}
	return svc.Do(ctx)
}

// left returns the stores of the workspaces that were in the folder of the command, when it
// holds none any more: found is what find found instead, further up, with its error.
func (o *CommandOptions) left(found workspace.Entry, err error) ([]*storeloc.Location, error) {
	q := o.Workspace
	if q.File != "" || q.Global || q.Project != "" || os.Getenv(workspace.EnvFile) != "" {
		return nil, nil // It names a workspace, not a folder.
	}
	dir, aerr := filepath.Abs(q.Dir)
	if aerr != nil || err == nil && storeloc.RealPath(dir) == found.Dir {
		return nil, aerr
	}
	return storeloc.At(dir)
}

// ServeCommand runs the kernel of the workspace in the foreground as that of a
// server, as up1x serve does, after the local kernel of it, if one runs, has
// stopped. What listen leaves empty comes from the configuration of the user.
// Once ctx ends, by a signal, it stops when no Run is Running.
func ServeCommand(ctx context.Context, o CommandOptions, listen ListenOptions) error {
	cfg, err := readConfig()
	if err != nil {
		return err
	}
	listen.Addr = cmp.Or(listen.Addr, cfg.Serve.Listen, DefaultListen)
	listen.CertFile = cmp.Or(listen.CertFile, cfg.Serve.TLSCert)
	listen.KeyFile = cmp.Or(listen.KeyFile, cfg.Serve.TLSKey)
	e, program, err := o.find()
	if err != nil {
		return err
	}
	loc, err := storeloc.Find(e.Dir)
	if err != nil {
		return err
	}
	if NewService(loc.ID, ServiceOptions{}).Installed() {
		return errors.New("a kernel service runs the local kernel of this workspace; remove it first with up1x kernel install-service --uninstall")
	}
	logger := slog.New(slog.NewTextHandler(o.Stderr, nil))
	// The first signal lets the Runs end; another one ends the server at once.
	defer context.AfterFunc(ctx, func() { signal.Reset(os.Interrupt, syscall.SIGTERM) })()
	opts := o.options(e, program, logger)
	opts.Serve, opts.Listen = true, &listen
	run := func() error { return Run(ctx, opts) }
	if err = run(); !errors.Is(err, ErrRunning) {
		return err
	}
	stopCtx, cancel := context.WithTimeout(ctx, StartTimeout)
	defer cancel()
	c, derr := Dial(stopCtx, loc)
	if derr != nil {
		return errors.Join(err, derr)
	}
	if c.Status.Server {
		_ = c.Close()
		return errors.New("up1x serve runs for this workspace already")
	}
	logger.InfoContext(ctx, "stopping the local kernel of this workspace")
	if err := stopService(stopCtx, c, loc, ""); err != nil {
		return err
	}
	return run()
}

func restartKernel(ctx context.Context, e workspace.Entry, version, program string, stdout io.Writer) error {
	loc, err := storeloc.Find(e.Dir)
	if err != nil {
		return err
	}
	allow, err := envAllow()
	if err != nil {
		return err
	}
	c, err := Connect(ctx, loc, ConnectOptions{Version: version, Program: program, Entry: e.Name, Allow: allow, Restart: true})
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	_, err = fmt.Fprintf(stdout, "kernel %s started (pid %d)\n", c.Status.Version, c.Status.PID)
	return err
}

// envAllow returns the variables that env.allow of the user's
// configuration names.
func envAllow() ([]string, error) {
	cfg, err := readConfig()
	if err != nil {
		return nil, err
	}
	return cfg.EnvAllow, nil
}

// readConfig reads the configuration of the user.
func readConfig() (*userconfig.Config, error) {
	_, cfg, err := openConfig()
	return cfg, err
}

// openConfig returns the up1x folder of the user, with what is in it.
func openConfig() (*userconfig.Folder, *userconfig.Config, error) {
	cfgDir, err := userconfig.Dir()
	if err != nil {
		return nil, nil, err
	}
	folder, err := userconfig.Open(cfgDir)
	if err != nil {
		return nil, nil, err
	}
	cfg, err := folder.Config()
	return folder, cfg, err
}

// calledAs returns the path the user called the up1x program by, such as
// a link that an upgrade moves to the new version, when it leads to
// program; else program.
func calledAs(program string) string {
	p := os.Args[0]
	if !strings.Contains(p, "/") {
		found, err := exec.LookPath(p)
		if err != nil {
			return program
		}
		p = found
	}
	p, err := filepath.Abs(p)
	if err != nil {
		return program
	}
	a, err1 := os.Stat(p) //nolint:gosec // only compared with the running program
	b, err2 := os.Stat(program)
	if err1 != nil || err2 != nil || !os.SameFile(a, b) {
		return program
	}
	return p
}
