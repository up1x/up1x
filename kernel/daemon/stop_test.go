package daemon_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/kinds"
)

func TestAKernelThatStoppedForIdleRunsNoMore(t *testing.T) {
	w := newWS(t)
	k := w.start(daemon.Options{Idle: 500 * time.Millisecond})
	if !daemon.Runs(t.Context(), w.loc.Dir) {
		t.Error("the kernel is taken for stopped while it runs")
	}
	if err := k.stopped(t); err != nil {
		t.Fatal(err)
	}
	if daemon.Runs(t.Context(), w.loc.Dir) {
		t.Error("the kernel is taken for running after it stopped for being idle")
	}
}

func TestWhetherAKernelRunsIsAskedWithoutTheLockOfTheStore(t *testing.T) {
	w := newWS(t)
	// As a kernel that was killed leaves it. One that starts now fails to take the lock
	// while another has it, though for an instant.
	if err := daemon.WriteInfo(w.loc.Dir, daemon.Info{Socket: filepath.Join(shortDir(t), "gone.sock"), PID: os.Getpid(), Version: "1.0.0"}); err != nil {
		t.Fatal(err)
	}
	if daemon.Runs(t.Context(), w.loc.Dir) {
		t.Error("a kernel is taken for running by the file that it left")
	}
	// Whoever takes the lock makes its file.
	if _, err := os.Lstat(filepath.Join(w.loc.Dir, daemon.LockFile)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the file of the lock = %v, want it never opened", err)
	}
}

func TestStopWaitsForAKernelThatIsStoppingAlready(t *testing.T) {
	w := newWS(t)
	w.write("pkgs/dev/bin/plugin.json", `{"kinds": ["Host"], "actions": ["deploy", "remove"], "ignoreShutdown": true}`)
	runs := w.apply()
	w.start(daemon.Options{ShutdownGrace: 2 * time.Second})
	w.awaitSucceeded(runs...)
	if err := w.call(daemon.MethodShutdown, nil, nil); err != nil {
		t.Fatal(err)
	}
	// Its plugin takes its time, so the kernel holds the store and answers nobody.
	w.await("the kernel to close its socket", func() bool { return !daemon.Runs(t.Context(), w.loc.Dir) })
	if held, err := daemon.Held(w.loc.Dir); err != nil || !held {
		t.Fatalf("the kernel stopped before Stop was called: %v", err)
	}
	if _, stopped, err := daemon.Stop(t.Context(), w.loc); err != nil || stopped {
		t.Errorf("Stop = %v %v, want nothing left to stop", stopped, err)
	}
	if held, err := daemon.Held(w.loc.Dir); err != nil || held {
		t.Errorf("the store is still held: %v %v", held, err)
	}
}

func TestStopSaysThatTheKernelStopsLaterWhenARunTakesTooLong(t *testing.T) {
	w := newDeployWS(t)
	converges := w.apply()
	k := w.start(daemon.Options{})
	w.awaitSucceeded(converges...)
	file := filepath.Join(t.TempDir(), "go")
	name := w.deploying(file)
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	if _, stopped, err := daemon.Stop(ctx, w.loc); stopped || !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "stops once no Run is Running") {
		t.Errorf("Stop = %v %v, want that the kernel stops later", stopped, err)
	}
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := k.stopped(t); err != nil {
		t.Fatal(err)
	}
	if got := w.runOf(name).Status.Phase; got != kinds.PhaseSucceeded {
		t.Errorf("the Run is %s, want it Succeeded", got)
	}
}

func TestStopRefusesTheKernelOfAServer(t *testing.T) {
	w := newWS(t)
	w.serve()
	if _, stopped, err := daemon.Stop(t.Context(), w.loc); stopped || err == nil || !strings.Contains(err.Error(), "up1x serve") {
		t.Errorf("Stop = %v %v, want it refused", stopped, err)
	}
	if !daemon.Runs(t.Context(), w.loc.Dir) {
		t.Error("the server stopped")
	}
}
