// Command up1x is the up1x program: the command line client and the local
// kernel.
package main

import (
	"context"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"

	"github.com/up1x/up1x/cmd/up1x/internal/cli"
	"github.com/up1x/up1x/kernel/plugin"
)

func main() {
	// Plugin programs start through this hidden command, before anything
	// else runs.
	if len(os.Args) > 1 && os.Args[1] == plugin.WrapperCommand {
		os.Exit(plugin.RunWrapper(os.Args[2:]))
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	// A second signal ends the program at once, whatever it waits for.
	context.AfterFunc(ctx, stop)
	code := run(ctx)
	stop()
	os.Exit(code)
}

func run(ctx context.Context) int {
	program, err := os.Executable()
	if err != nil {
		program = os.Args[0]
	}
	info, _ := debug.ReadBuildInfo()
	v, c := identity(info)
	return cli.Run(ctx, &cli.Env{
		Args: os.Args[1:], Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr,
		Environ: os.Environ(), Version: v, Commit: c, Program: program,
	})
}
