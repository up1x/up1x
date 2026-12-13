package api_test

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"os"
	"testing"

	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/plugin"
)

// testPlugin is the program of the test plugin, built once for the tests
// of this package.
var testPlugin string

func TestMain(m *testing.M) {
	// The tests run their own binary as the Launcher's wrapper.
	if len(os.Args) > 1 && os.Args[1] == plugin.WrapperCommand {
		os.Exit(plugin.RunWrapper(os.Args[2:]))
	}
	// As another user, the test binary dials the socket it is given and
	// prints what the kernel answers.
	if len(os.Args) > 2 && os.Args[1] == "dial" {
		os.Exit(dial(os.Args[2]))
	}
	os.Exit(runTests(m))
}

func runTests(m *testing.M) int {
	dir, err := os.MkdirTemp("", "up1x-api-test-")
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

// dial calls api/hello on the socket at path and prints the answer, or
// the error.
func dial(path string) int {
	nc, err := (&net.Dialer{}).DialContext(context.Background(), "unix", path)
	if err != nil {
		_, _ = fmt.Fprintln(os.Stdout, "dial:", err)
		return 1
	}
	defer func() { _ = nc.Close() }()
	// The write fails when the kernel has already refused and closed;
	// the refusal is still there to read.
	_, _ = fmt.Fprintln(nc, `{"jsonrpc":"2.0","id":1,"method":"api/hello","params":{"surface":"cli"}}`)
	line, err := bufio.NewReader(nc).ReadString('\n')
	_, _ = fmt.Fprintf(os.Stdout, "answer: %q %v\n", line, err)
	return 0
}
