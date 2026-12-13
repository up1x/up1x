package kerneltest

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

// BuildTestPlugin builds the plugin of sdk/internal/testplugin into dir and
// returns the path of the program. It is meant for TestMain, so that the
// tests of a package build it once.
func BuildTestPlugin(ctx context.Context, dir string) (string, error) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return "", fmt.Errorf("build test plugin: no caller")
	}
	path := filepath.Join(dir, "testplugin")
	cmd := exec.CommandContext(ctx, "go", "build", "-o", path, "./internal/testplugin") //nolint:gosec // path is under the folder of the test
	cmd.Dir = filepath.Join(filepath.Dir(file), "..", "..", "..", "sdk")
	if b, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("build test plugin: %w\n%s", err, b)
	}
	return path, nil
}

// TestPlugin copies the program built by BuildTestPlugin into a new
// temporary folder, next to a config file with cfg when cfg is not nil (see
// the doc of the program for its members), and returns the path of the
// copy.
func TestPlugin(t *testing.T, built string, cfg map[string]any) string {
	t.Helper()
	data, err := os.ReadFile(built) //nolint:gosec // the program the test built
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "testplugin")
	if err := os.WriteFile(path, data, 0o700); err != nil { //nolint:gosec // a program for the test to run
		t.Fatal(err)
	}
	if cfg != nil {
		b, err := json.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path+".json", b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return path
}
