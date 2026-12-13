package plugin_test

import (
	"context"
	"fmt"
	"os"
	"testing"

	"github.com/up1x/up1x/kernel/internal/kerneltest"
)

// testPlugin is the program of the test plugin, built once for the tests
// of this package.
var testPlugin string

func TestMain(m *testing.M) {
	os.Exit(runTests(m))
}

func runTests(m *testing.M) int {
	dir, err := os.MkdirTemp("", "up1x-plugin-test-")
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
