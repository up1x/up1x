package daemon_test

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"testing"

	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/plugins"
)

// testPlugin is the program of the test plugin, built once for the tests
// of this package.
var testPlugin string

// versionEnv names the version a kernel run by the test binary reports.
const versionEnv = "UP1X_TEST_KERNEL_VERSION"

func TestMain(m *testing.M) {
	// The tests run their own binary as the Launcher's wrapper, and as the
	// up1x program that a client starts a kernel with.
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case plugin.WrapperCommand:
			os.Exit(plugin.RunWrapper(os.Args[2:]))
		case plugins.Command:
			os.Exit(plugins.Run("1.0.0", os.Args[2:], os.Stderr))
		case "kernel":
			ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
			// As Connect starts it.
			fs := flag.NewFlagSet("kernel", flag.ExitOnError)
			o := daemon.CommandOptions{Version: os.Getenv(versionEnv), Keyring: secret.NoKeyring{}, Stdout: os.Stdout, Stderr: os.Stderr}
			fs.StringVar(&o.Workspace.Dir, "C", "", "")
			fs.StringVar(&o.Workspace.File, "f", "", "")
			_ = fs.Parse(os.Args[2:])
			err := daemon.Command(ctx, o, false)
			stop()
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			os.Exit(0)
		}
	}
	os.Exit(runTests(m))
}

func runTests(m *testing.M) int {
	dir, err := os.MkdirTemp("", "up1x-daemon-test-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer func() { _ = os.RemoveAll(dir) }()
	testPlugin, err = kerneltest.BuildTestPlugin(context.Background(), dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return m.Run()
}
