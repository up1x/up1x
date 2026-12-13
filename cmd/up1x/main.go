// Command up1x is the up1x program: the command line client and the local
// kernel.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/plugin"
)

// version is the version of up1x, set when a release is built.
var version = "0.1.0-dev"

func main() {
	// Plugin programs start through this hidden command, before anything
	// else runs.
	if len(os.Args) > 1 && os.Args[1] == plugin.WrapperCommand {
		os.Exit(plugin.RunWrapper(os.Args[2:]))
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:])
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "up1x:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] != "kernel" {
		return errors.New("usage: up1x kernel [restart] [-C dir] [-f file] [-g]")
	}
	return daemon.Command(ctx, args[1:], version, os.Stdout, os.Stderr)
}
