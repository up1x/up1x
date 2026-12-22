package daemon

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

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
	cfgDir, err := userconfig.Dir()
	if err != nil {
		return nil, err
	}
	folder, err := userconfig.Open(cfgDir)
	if err != nil {
		return nil, err
	}
	cfg, err := folder.Config()
	if err != nil {
		return nil, err
	}
	return cfg.EnvAllow, nil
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
