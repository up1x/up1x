package kerneltest

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// Script writes the program named name, a script that ends by itself, into dir and
// returns its path. It ran once by then, for as long as that took, so that what runs it
// within a limit is not held up: macOS looks at each new program before it first runs, one
// at a time, and Linux refuses one that another test, which starts a program at the
// moment, still holds open.
func Script(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o700); err != nil { //nolint:gosec // a program that the test runs
		t.Fatal(err)
	}
	for {
		err := exec.CommandContext(t.Context(), p).Run() //nolint:gosec // the program above
		if errors.Is(err, syscall.ETXTBSY) {
			time.Sleep(10 * time.Millisecond)
			continue
		}
		if _, exited := errors.AsType[*exec.ExitError](err); err != nil && !exited {
			t.Fatal(err)
		}
		return p
	}
}
