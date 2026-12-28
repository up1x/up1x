// Command up1x is the up1x program: the command line client and the local
// kernel.
package main

import (
	"context"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"

	"github.com/up1x/up1x/cmd/up1x/internal/bundled"
	"github.com/up1x/up1x/cmd/up1x/internal/cli"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/plugins"
)

func main() {
	// Plugin programs start through the first of these hidden commands, and the
	// plugins of up1x are the second, before anything else runs.
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case plugin.WrapperCommand:
			os.Exit(plugin.RunWrapper(os.Args[2:]))
		case plugins.Command:
			info, _ := debug.ReadBuildInfo()
			os.Exit(plugins.Run(build(info), os.Args[2:], os.Stderr))
		}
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
		Environ: os.Environ(), Version: v, Commit: c, Build: build(info), Bundles: bundled.Packages(), Program: program,
	})
}
