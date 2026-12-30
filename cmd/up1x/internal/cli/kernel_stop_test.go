package cli_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/up1x/up1x/cmd/up1x/internal/cli"
	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/storeloc"
)

// listed returns what up1x workspace list says of the one workspace of w, from the column
// KERNEL on.
func (w *ws) listed() string {
	w.t.Helper()
	out := w.must("workspace", "list").stdout
	head, row, _ := strings.Cut(strings.TrimSpace(out), "\n")
	at := strings.Index(head, "KERNEL")
	if at < 0 || len(row) < at || strings.Contains(row, "\n") {
		w.t.Fatalf("workspace list =\n%s\nwant one workspace, with its KERNEL", out)
	}
	return strings.Join(strings.Fields(row[at:]), " ")
}

// kernelInfo returns the location of the store of w and the discovery file in it.
func (w *ws) kernelInfo() (*storeloc.Location, daemon.Info, bool) {
	w.t.Helper()
	loc, err := w.location()
	if err != nil {
		w.t.Fatal(err)
	}
	info, there, err := daemon.ReadInfo(loc.Dir)
	if err != nil {
		w.t.Fatal(err)
	}
	return loc, info, there
}

// loaded reports the summary of a workspace that loads: that of a kernel from before its
// first apply is written again within a second.
func loaded(s storeloc.Summary) bool { return s.NotLoaded == "" }

func ended(pid int) bool { return syscall.Kill(pid, 0) == syscall.ESRCH }

// killLeft kills the kernel pid when the test failed: without the folder of its workspace,
// the end of the test does not find it.
func (w *ws) killLeft(pid int) {
	w.t.Cleanup(func() {
		if w.t.Failed() {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
}

func TestTheListOfWorkspacesFollowsTheKernelAsItStopsAndIsKilled(t *testing.T) {
	t.Parallel()
	w := applied(t)
	w.summary(loaded)
	if got := w.listed(); got != "running" {
		t.Errorf("with a kernel the list says %q, want running", got)
	}
	_, info, _ := w.kernelInfo()
	if err := syscall.Kill(info.PID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(time.Minute); !ended(info.PID); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the kernel does not end")
		}
	}
	if _, _, there := w.kernelInfo(); !there {
		t.Fatal("a killed kernel leaves no discovery file, so this test shows nothing")
	}
	if got := w.listed(); got != "stopped" {
		t.Errorf("after SIGKILL the list says %q, want stopped", got)
	}
	w.must("get", "runs")
	if got := w.listed(); got != "running" {
		t.Errorf("with the next kernel the list says %q, want running", got)
	}
	w.must("kernel", "stop")
	if got := w.listed(); got != "stopped" {
		t.Errorf("after kernel stop the list says %q, want stopped", got)
	}
}

func TestAStoppedKernelIsGoneWithItsHoldOnTheStore(t *testing.T) {
	t.Parallel()
	w := applied(t)
	_, info, _ := w.kernelInfo()
	r := w.must("kernel", "stop")
	if !strings.Contains(r.stdout, "stopped") || !ended(info.PID) {
		t.Errorf("kernel stop says %q, process gone: %v; want it to end first", r.stdout, ended(info.PID))
	}
	// It takes the lock of the store at once, and fails while another process has it.
	w.must("store", "relink", w.id())
	if r := w.must("kernel", "stop"); !strings.Contains(r.stdout, "no kernel runs") {
		t.Errorf("a second kernel stop says %q", r.stdout)
	}
	if _, info, there := w.kernelInfo(); there {
		t.Errorf("kernel stop without a kernel started %+v", info)
	}
}

func TestStoppingTheKernelOfAWorkspaceNeverUsedMakesNoStore(t *testing.T) {
	t.Parallel()
	w := newWS(t)
	if r := w.must("kernel", "stop"); !strings.Contains(r.stdout, "no kernel runs") {
		t.Errorf("kernel stop says %q", r.stdout)
	}
	if _, err := os.Stat(filepath.Join(w.dir, storeloc.MetaFolder)); !os.IsNotExist(err) {
		t.Errorf("kernel stop made %s: %v", storeloc.MetaFolder, err)
	}
}

func TestStoppingTheKernelWaitsForTheRunThatIsRunning(t *testing.T) {
	t.Parallel()
	w := applied(t)
	gate, name := w.waitingRun()
	done := make(chan result, 1)
	go func() { done <- w.up1x(opts{}, "kernel", "stop") }()
	select {
	case r := <-done:
		t.Fatalf("kernel stop = %+v while a Run is Running, want it to wait", r)
	case <-time.After(500 * time.Millisecond):
	}
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if r := <-done; r.code != 0 || !strings.Contains(r.stdout, "stopped") {
		t.Errorf("kernel stop = %+v, want 0", r)
	}
	if phase, _ := w.runPhase(name); phase != "Succeeded" {
		t.Errorf("the Run is %s, want it Succeeded", phase)
	}
}

func TestARunThatAwaitsAnApprovalStillDoesAfterTheKernelWasStopped(t *testing.T) {
	t.Parallel()
	w := applied(t)
	name := w.awaited(w.up1x(opts{}, "run", "machine/m1", "risky"))
	w.must("kernel", "stop")
	if phase, _ := w.runPhase(name); phase != "AwaitingInput" {
		t.Errorf("the Run is %s in the next kernel, want AwaitingInput", phase)
	}
	w.must("approve", name)
	if phase, _ := w.runPhase(name); phase != "Succeeded" {
		t.Errorf("the Run is %s once approved, want Succeeded", phase)
	}
}

func TestListingWorkspacesNeverKeepsAKernelFromStarting(t *testing.T) {
	t.Parallel()
	w := applied(t)
	w.summary(loaded)
	loc, _, _ := w.kernelInfo()
	ctx, cancel := context.WithCancel(t.Context())
	var lists sync.WaitGroup
	defer func() { cancel(); lists.Wait() }()
	// What the list asks of each store, much more often than a command can: a kernel takes
	// its lock in an instant.
	lists.Go(func() {
		for ctx.Err() == nil {
			daemon.Runs(ctx, loc.Dir)
		}
	})
	for range 2 {
		lists.Go(func() {
			for ctx.Err() == nil {
				if r := w.up1x(opts{}, "workspace", "list"); r.code != 0 && ctx.Err() == nil {
					t.Errorf("workspace list = %+v", r)
				}
			}
		})
	}
	for n := range 8 {
		// Half of them start beside the discovery file of a kernel that was killed.
		if n%2 == 0 {
			w.must("kernel", "stop")
		} else {
			_, info, _ := w.kernelInfo()
			if err := syscall.Kill(info.PID, syscall.SIGKILL); err != nil {
				t.Error(err)
			}
		}
		w.must("get", "runs")
	}
	log, err := os.ReadFile(filepath.Join(loc.Dir, daemon.LogFile))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(log), "another kernel holds the store") {
		t.Errorf("a kernel found its store held as it started:\n%s", log)
	}
}

func TestAWorkspaceThatDoesNotLoadIsMarkedWhetherItsKernelRunsOrNot(t *testing.T) {
	t.Parallel()
	w := applied(t)
	w.must("kernel", "stop")
	w.write("up1x.yaml", files()["up1x.yaml"]+"  : [\n", 0o600)
	w.must("status")
	w.summary(func(s storeloc.Summary) bool { return s.NotLoaded != "" })
	if got := w.listed(); got != "running does not load" {
		t.Errorf("the list says %q, want that the kernel runs and the workspace does not load", got)
	}
	w.must("kernel", "stop")
	if got := w.listed(); got != "stopped does not load" {
		t.Errorf("the list says %q, want that the kernel stopped and the workspace does not load", got)
	}
}

func TestTheKernelOfAFolderThatIsGoneIsStoppedByItsPath(t *testing.T) {
	t.Parallel()
	w := applied(t)
	w.summary(loaded)
	_, info, _ := w.kernelInfo()
	w.killLeft(info.PID)
	if err := os.RemoveAll(w.dir); err != nil {
		t.Fatal(err)
	}
	if got := w.listed(); got != "running folder missing" {
		t.Errorf("the list says %q, want that the kernel runs and the folder is missing", got)
	}
	if r := w.must("kernel", "stop"); !strings.Contains(r.stdout, "stopped") || !ended(info.PID) {
		t.Errorf("kernel stop says %q, process gone: %v", r.stdout, ended(info.PID))
	}
	if got := w.listed(); got != "stopped folder missing" {
		t.Errorf("the list says %q, want that the kernel stopped and the folder is missing", got)
	}
}

func TestTheKernelOfAWorkspaceThatLostItsPointersIsStopped(t *testing.T) {
	t.Parallel()
	w := applied(t)
	w.summary(loaded)
	_, info, _ := w.kernelInfo()
	w.killLeft(info.PID)
	// As git clean -xdf leaves them. The copy is no workspace that has a store.
	c := w.copyTo("shop-copy")
	meta := filepath.Join(w.dir, storeloc.MetaFolder)
	for _, p := range []string{meta, filepath.Join(c.dir, storeloc.MetaFolder)} {
		if err := os.RemoveAll(p); err != nil {
			t.Fatal(err)
		}
	}
	if r := c.must("kernel", "stop"); !strings.Contains(r.stdout, "no kernel runs") || ended(info.PID) {
		t.Errorf("kernel stop in a copy says %q, process gone: %v", r.stdout, ended(info.PID))
	}
	if r := w.must("kernel", "stop"); !strings.Contains(r.stdout, "stopped") || !ended(info.PID) {
		t.Errorf("kernel stop says %q, process gone: %v", r.stdout, ended(info.PID))
	}
	missing(t, meta)
}

func TestACopyOfAWorkspaceDoesNotStopTheKernelOfTheOriginal(t *testing.T) {
	t.Parallel()
	w := applied(t)
	_, info, _ := w.kernelInfo()
	w.killLeft(info.PID)
	c := w.copyTo("shop-copy")
	r := c.up1x(opts{}, "kernel", "stop")
	if r.code != cli.ExitFailed || !strings.Contains(r.stderr, "up1x store fork") {
		t.Errorf("kernel stop in a copy = %+v, want it refused with up1x store fork", r)
	}
	if ended(info.PID) {
		t.Error("the kernel of the original is gone")
	}
	// One that was moved is the same workspace.
	if err := os.RemoveAll(w.dir); err != nil {
		t.Fatal(err)
	}
	if r := c.up1x(opts{}, "kernel", "stop"); r.code != 0 || !ended(info.PID) {
		t.Errorf("kernel stop in a moved workspace = %+v, process gone: %v", r, ended(info.PID))
	}
}
