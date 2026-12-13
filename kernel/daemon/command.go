package daemon

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"

	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/storeloc"
	"github.com/up1x/up1x/kernel/userconfig"
	"github.com/up1x/up1x/kernel/workspace"
)

// Command runs up1x kernel with args, the arguments after kernel:
//
//	up1x kernel [-C dir] [-f file] [-g]          run the kernel in the foreground
//	up1x kernel restart [-C dir] [-f file] [-g]  stop the kernel and start a new one
//
// The kernel exits without error when another kernel holds the store.
//
// The kernel keeps the key of its store in keyring; nil means the keyring
// of the system.
func Command(ctx context.Context, args []string, version string, keyring secret.Keyring, stdout, stderr io.Writer) error {
	restart := len(args) > 0 && args[0] == "restart"
	if restart {
		args = args[1:]
	}
	fs := flag.NewFlagSet("kernel", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dir := fs.String("C", "", "run as if up1x started in `dir`")
	file := fs.String("f", "", "use `file` as the entry file")
	global := fs.Bool("g", false, "use the user workspace")
	if err := fs.Parse(args); err != nil {
		return err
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
	if restart {
		return restartKernel(ctx, e, version, program, stdout)
	}
	logger := slog.New(slog.NewTextHandler(stderr, nil))
	err = Run(ctx, Options{Dir: e.Dir, Entry: e.Name, Version: version, Program: program, Logger: logger, Keyring: keyring})
	if errors.Is(err, ErrRunning) {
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
	cfgDir, err := userconfig.Dir()
	if err != nil {
		return err
	}
	folder, err := userconfig.Open(cfgDir)
	if err != nil {
		return err
	}
	cfg, err := folder.Config()
	if err != nil {
		return err
	}
	c, err := Connect(ctx, loc, ConnectOptions{Version: version, Program: program, Entry: e.Name, Allow: cfg.EnvAllow, Restart: true})
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	_, err = fmt.Fprintf(stdout, "kernel %s started (pid %d)\n", c.Status.Version, c.Status.PID)
	return err
}
