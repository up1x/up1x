package daemon

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/up1x/up1x/kernel/check"
	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/storeloc"
	"github.com/up1x/up1x/kernel/userconfig"
	"github.com/up1x/up1x/kernel/workspace"
)

// Command runs up1x kernel with args, the arguments after kernel:
//
//	up1x kernel [-C dir] [-f file] [-g]          run the kernel in the foreground
//	up1x kernel restart [-C dir] [-f file] [-g]  stop the kernel and start a new one
//	up1x kernel install-service [--uninstall] [-C dir] [-f file] [-g]
//	                                             run the kernel as a user service
//
// A kernel run with --service, as the service runs it, never stops for
// being idle.
//
// The kernel exits without error when another kernel holds the store.
//
// The kernel keeps the key of its store in keyring; nil means the keyring
// of the system. rules are those of Options.
func Command(ctx context.Context, args []string, version string, keyring secret.Keyring, rules []check.Rule, stdout, stderr io.Writer) error {
	var sub string
	if len(args) > 0 && (args[0] == "restart" || args[0] == "install-service") {
		sub, args = args[0], args[1:]
	}
	fs := flag.NewFlagSet("kernel", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dir := fs.String("C", "", "run as if up1x started in `dir`")
	file := fs.String("f", "", "use `file` as the entry file")
	global := fs.Bool("g", false, "use the user workspace")
	service := fs.Bool("service", false, "never stop for being idle, as a kernel service")
	uninstall := fs.Bool("uninstall", false, "remove the kernel service and stop the kernel")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *uninstall && sub != "install-service" || *service && sub != "" {
		return errors.New("kernel: --uninstall goes with install-service only, and --service with up1x kernel only")
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("kernel: unexpected argument %q", fs.Arg(0))
	}
	if *dir == "" {
		wd, err := os.Getwd()
		if err != nil {
			return err
		}
		*dir = wd
	}
	e, err := workspace.Find(workspace.Query{Dir: *dir, File: *file, Global: *global})
	if err != nil {
		return err
	}
	program, err := os.Executable()
	if err != nil {
		return fmt.Errorf("find the up1x program: %w", err)
	}
	switch sub {
	case "restart":
		return restartKernel(ctx, e, version, program, stdout)
	case "install-service":
		svc := InstallService{Entry: e, Version: version, Program: calledAs(program), Uninstall: *uninstall, Stdout: stdout, Stderr: stderr}
		return svc.Do(ctx)
	default:
	}
	logger := slog.New(slog.NewTextHandler(stderr, nil))
	err = Run(ctx, Options{Dir: e.Dir, Entry: e.Name, Version: version, Program: program, Logger: logger, Keyring: keyring, Service: *service, Rules: rules})
	// A kernel service that still finds the store held after a moment fails, so
	// that its manager starts it again.
	if errors.Is(err, ErrRunning) && !*service {
		logger.InfoContext(ctx, "another kernel holds the store of this workspace")
		return nil
	}
	return err
}

// ServeCommand runs up1x serve with args, the arguments after serve:
//
//	up1x serve [--listen host:port] [--tls-cert file --tls-key file] [-C dir] [-f file] [-g]
//
// It runs the kernel of the workspace in the foreground as that of a server,
// after the local kernel of it, if one runs, has stopped. Once ctx ends, by a
// signal, it stops when no Run is Running. The other parameters are those of
// Command.
func ServeCommand(ctx context.Context, args []string, version string, keyring secret.Keyring, rules []check.Rule, stderr io.Writer) error {
	cfg, err := readConfig()
	if err != nil {
		return err
	}
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dir := fs.String("C", ".", "run as if up1x started in `dir`")
	file := fs.String("f", "", "use `file` as the entry file")
	global := fs.Bool("g", false, "use the user workspace")
	var o ListenOptions
	fs.StringVar(&o.Addr, "listen", cmp.Or(cfg.Serve.Listen, DefaultListen), "listen on `host:port`")
	fs.StringVar(&o.CertFile, "tls-cert", cfg.Serve.TLSCert, "the certificate of the server, in PEM")
	fs.StringVar(&o.KeyFile, "tls-key", cfg.Serve.TLSKey, "the key of the certificate, in PEM")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("serve: unexpected argument %q", fs.Arg(0))
	}
	if *dir, err = filepath.Abs(*dir); err != nil {
		return err
	}
	e, err := workspace.Find(workspace.Query{Dir: *dir, File: *file, Global: *global})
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
	program, err := os.Executable()
	if err != nil {
		return fmt.Errorf("find the up1x program: %w", err)
	}
	logger := slog.New(slog.NewTextHandler(stderr, nil))
	// The first signal lets the Runs end; another one ends the server at once.
	defer context.AfterFunc(ctx, func() { signal.Reset(os.Interrupt, syscall.SIGTERM) })()
	run := func() error {
		return Run(ctx, Options{Dir: e.Dir, Entry: e.Name, Version: version, Program: program, Logger: logger, Keyring: keyring, Rules: rules, Serve: true, Listen: &o})
	}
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
	if err := stopService(stopCtx, c, loc); err != nil {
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

// openConfig returns the configuration folder of the user, with what is in it.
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
