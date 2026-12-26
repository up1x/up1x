package kerneltest

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
)

// BuildTestPlugin builds the plugin of sdk/internal/testplugin into dir and
// returns the path of the program. It is meant for TestMain, so that the
// tests of a package build it once.
func BuildTestPlugin(ctx context.Context, dir string) (string, error) {
	out, err := BuildProgram(ctx, "sdk", "./internal/testplugin", filepath.Join(dir, "testplugin"))
	if err != nil {
		return "", err
	}
	// Tests share the program, so one that writes to it must fail.
	return out, os.Chmod(out, 0o500) //nolint:gosec // a program for the tests to run
}

// BuildProgram builds the package pkg of the module in the folder module,
// relative to the root of the repository, into out.
func BuildProgram(ctx context.Context, module, pkg, out string) (string, error) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return "", fmt.Errorf("build %s: no caller", pkg)
	}
	cmd := exec.CommandContext(ctx, "go", "build", "-o", out, pkg) //nolint:gosec // a program of this repository
	cmd.Dir = filepath.Join(filepath.Dir(file), "..", "..", "..", module)
	if b, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("build %s: %w\n%s", pkg, err, b)
	}
	return out, nil
}

// WatchModule makes the result of the test that calls it depend on the files of
// the module in the folder module, relative to the root of the repository. Go
// does not see what a program that a test builds is made of, so without it a
// change there would leave the result cached. It reads the folders, which Go
// notes only while tests run, so TestMain is too early for it.
func WatchModule(module string) error {
	return filepath.WalkDir(RepoFile(module), func(_ string, _ fs.DirEntry, err error) error { return err })
}

// watchSDK watches what the test plugin is built from, once for all the tests
// of a package.
var watchSDK = sync.OnceValue(func() error { return WatchModule("sdk") })

// RepoFile returns the path of a file of the repository, from its root.
func RepoFile(path string) string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..", "..", path)
}

// TestPlugin puts the program built by BuildTestPlugin into a new temporary
// folder, next to a config file with cfg when cfg is not nil (see the doc of
// the program for its members), and returns its path there. A test must not
// change the program itself.
func TestPlugin(t *testing.T, built string, cfg map[string]any) string {
	t.Helper()
	if err := watchSDK(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "testplugin")
	if runtime.GOOS == "darwin" {
		// macOS scans each new program before it first runs, one after the
		// other, so copies that start together wait for each other for seconds.
		if err := os.Symlink(built, path); err != nil {
			t.Fatal(err)
		}
	} else {
		// The tests of runAs change the mode of the program.
		data, err := os.ReadFile(built) //nolint:gosec // the program the test built
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o700); err != nil { //nolint:gosec // a program for the test to run
			t.Fatal(err)
		}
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

// Self returns the absolute path of the running test binary, which tests
// use as the Launcher's wrapper.
func Self() string {
	p, err := os.Executable()
	if err != nil {
		panic(err)
	}
	return p
}
