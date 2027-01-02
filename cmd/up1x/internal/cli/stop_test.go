package cli_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/daemon"
)

// waitingRun asks the kernel of w for a Run of m1 that ends once the file gate is there, and
// returns when the plugin has it. No client waits for it.
func (w *ws) waitingRun() (gate, name string) {
	t := w.t
	t.Helper()
	loc, err := w.location()
	if err != nil {
		t.Fatal(err)
	}
	c, err := daemon.Dial(t.Context(), loc)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if err := c.Call(t.Context(), api.MethodHello, api.HelloParams{Surface: "cli"}, nil); err != nil {
		t.Fatal(err)
	}
	gate = filepath.Join(t.TempDir(), "gate")
	// A kernel does not stop before the Run ends, also in a test that failed.
	t.Cleanup(func() { _ = os.WriteFile(gate, nil, 0o600) })
	var res api.RunResult
	if err := c.Call(t.Context(), api.MethodRun, api.RunParams{
		Target: api.Ref{APIVersion: "machines.example.com/v1", Kind: "Machine", Name: "m1"}, Action: "run", Inputs: map[string]any{"do": "wait", "file": gate},
	}, &res); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(gate + ".started"); err == nil {
			return gate, res.Run.Metadata.Name
		}
		if time.Now().After(deadline) {
			t.Fatal("the Run does not start")
		}
	}
}

func TestWhatAStoppingKernelDoesNotTakeGoesToTheNextOne(t *testing.T) {
	t.Parallel()
	w := applied(t)
	loc, info, _ := w.kernelInfo()
	gate, _ := w.waitingRun()
	c, err := daemon.Dial(t.Context(), loc)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if err := c.Call(t.Context(), daemon.MethodShutdown, nil, nil); err != nil {
		t.Fatal(err)
	}

	done := make(chan result, 1)
	go func() { done <- w.up1x(opts{}, "run", "machine/m1", "run") }()
	// The kernel that is stopping still answers what asks for no Run.
	w.must("get", "runs")
	select {
	case r := <-done:
		t.Fatalf("a Run asked for while the kernel stops = %+v, want it to wait for the next kernel", r)
	case <-time.After(500 * time.Millisecond):
	}
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if r := <-done; r.code != 0 || !strings.Contains(r.stderr, "✓ machine/m1 succeeded") {
		t.Errorf("run = %d %q %q, want 0", r.code, r.stdout, r.stderr)
	}
	if next, _, err := daemon.ReadInfo(loc.Dir); err != nil || next.PID == info.PID {
		t.Errorf("the kernel is still %+v (%v), want the next one", next, err)
	}
}

func TestARunIsWaitedForThoughItsKernelEndsMeanwhile(t *testing.T) {
	t.Parallel()
	w := applied(t)
	loc, err := w.location()
	if err != nil {
		t.Fatal(err)
	}
	info, _, err := daemon.ReadInfo(loc.Dir)
	if err != nil {
		t.Fatal(err)
	}
	// The command goes through a socket that ends the connection as it first asks
	// for the Run, as a kernel that stops just then does.
	kernel := info.Socket
	info.Socket = kernel + "x"
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", info.Socket)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	data, err := json.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(loc.Dir, daemon.InfoFile)
	was, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	// The kernel is stopped through its own socket again, before its store goes.
	t.Cleanup(func() { _ = os.WriteFile(file, was, 0o600) })
	if err := os.WriteFile(file, data, 0o600); err != nil {
		t.Fatal(err)
	}
	var cut atomic.Bool
	go func() {
		for {
			from, err := ln.Accept()
			if err != nil {
				return
			}
			to, err := (&net.Dialer{}).DialContext(t.Context(), "unix", kernel)
			if err != nil {
				_ = from.Close()
				return
			}
			go func() { _, _ = io.Copy(from, to) }()
			go func() {
				defer func() { _, _ = from.Close(), to.Close() }()
				for r := bufio.NewReader(from); ; {
					line, err := r.ReadBytes('\n')
					if err != nil || (bytes.Contains(line, []byte(`"`+api.MethodGet+`"`)) && cut.CompareAndSwap(false, true)) {
						return
					}
					if _, err := to.Write(line); err != nil {
						return
					}
				}
			}()
		}
	}()
	r := w.up1x(opts{}, "run", "machine/m1", "run")
	if r.code != 0 || !strings.Contains(r.stderr, "✓ machine/m1 succeeded") || !cut.Load() {
		t.Errorf("run = %d %q %q, cut %t, want 0", r.code, r.stdout, r.stderr, cut.Load())
	}
}
