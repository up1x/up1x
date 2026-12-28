package daemon_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/run"
)

// newDeployWS is newWS with a Host web whose deploy takes inputs.
func newDeployWS(t *testing.T) *ws {
	t.Helper()
	w := newWS(t)
	w.write("up1x.yaml", entry+"---\napiVersion: dev.example.com/v1\nkind: Host\nmetadata: { name: web }\nspec: { image: web }\n")
	w.write("pkgs/dev/defs/host.yaml", strings.Replace(files["pkgs/dev/defs/host.yaml"], "    - name: deploy\n", "    - name: deploy\n      inputs: { type: object, additionalProperties: true }\n", 1))
	return w
}

// deploy asks the running kernel for a Run of deploy on web, and returns its name.
func (w *ws) deploy(inputs map[string]any) (string, error) {
	w.t.Helper()
	var res api.RunResult
	err := w.call(api.MethodRun, api.RunParams{Target: api.Ref{APIVersion: "dev.example.com/v1", Kind: "Host", Name: "web"}, Action: "deploy", Inputs: inputs}, &res)
	return res.Run.Metadata.Name, err
}

// deploying makes a Run of deploy that ends once file is there, and waits until
// its plugin has it.
func (w *ws) deploying(file string) string {
	w.t.Helper()
	name, err := w.deploy(map[string]any{"do": "wait", "file": file})
	if err != nil {
		w.t.Fatal(err)
	}
	w.await("the Run to start", func() bool { _, err := os.Stat(file + ".started"); return err == nil })
	return name
}

func (w *ws) awaitSucceeded(names ...string) {
	w.t.Helper()
	for _, name := range names {
		w.await("run "+name+" to succeed", func() bool { return w.runOf(name).Status.Phase == kinds.PhaseSucceeded })
	}
}

func TestAKernelAskedToStopEndsWithItsLastRunAndTakesNoMore(t *testing.T) {
	w := newDeployWS(t)
	converges := w.apply()
	k := w.start(daemon.Options{Tick: time.Hour})
	w.awaitSucceeded(converges...)
	file := filepath.Join(t.TempDir(), "go")
	running := w.deploying(file)
	// It waits for the lease that the one before holds.
	waits, err := w.deploy(nil)
	if err != nil {
		t.Fatal(err)
	}
	w.await("the second Run to wait", func() bool { return hasCondition(w.runOf(waits), run.WaitingForLock) })
	if err := w.call(daemon.MethodShutdown, nil, nil); err != nil {
		t.Fatal(err)
	}
	_, err = w.deploy(nil)
	if je, ok := errors.AsType[*jsonrpc.Error](err); !ok || je.Reason() != api.ReasonStopping || !je.Data.Retryable {
		t.Errorf("a new Run while the kernel stops = %v, want %s, retryable", err, api.ReasonStopping)
	}
	// What asks for no Run is still answered, such as what a person needs to see
	// or cancel the Run that the kernel waits for.
	if err := w.call(api.MethodGet, api.GetParams{APIVersion: kinds.APIVersion, Kind: kinds.Run, Name: running}, nil); err != nil {
		t.Errorf("get while the kernel stops: %v", err)
	}
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := k.stopped(t); err != nil {
		t.Fatal(err)
	}
	// deploy is the converge of a Host, so its outcome goes into web too.
	if c := w.runOf(running); c.Status.Phase != kinds.PhaseSucceeded || c.Lifecycle() == "" || c.Unsettled() {
		t.Errorf("the Run that was Running is %s %+v, unsettled %t; want Succeeded, with its outcome written", c.Status.Phase, c.Status.Error, c.Unsettled())
	}
	if c := w.runOf(waits); c.Status.Phase != kinds.PhasePending || c.Status.StartedAt != "" {
		t.Errorf("the Run that waited is %s, started at %q; want it left Pending", c.Status.Phase, c.Status.StartedAt)
	}
	w.start(daemon.Options{})
	w.awaitSucceeded(waits)
	if c := w.runOf(waits); c.Status.Attempt != 1 {
		t.Errorf("the next kernel ran it at attempt %d, want 1", c.Status.Attempt)
	}
}

// ownKernels returns the options of a client of version 2.0.0, whose program is a
// kernel of the version that versionEnv gives, and stops the kernels that such
// clients started once the test ends.
func (w *ws) ownKernels() daemon.ConnectOptions {
	w.t.Helper()
	pids := filepath.Join(w.t.TempDir(), "pids")
	program := filepath.Join(w.t.TempDir(), "up1x")
	script := fmt.Sprintf("#!/bin/sh\necho $$ >> '%s'\nexec '%s' \"$@\"\n", pids, kerneltest.Self())
	if err := os.WriteFile(program, []byte(script), 0o700); err != nil {
		w.t.Fatal(err)
	}
	w.t.Cleanup(func() {
		data, _ := os.ReadFile(pids)
		for line := range strings.Lines(string(data)) {
			pid := 0
			if _, err := fmt.Sscan(line, &pid); err != nil {
				w.t.Fatal(err)
			}
			w.await("a kernel that a client started to stop", func() bool {
				return errors.Is(syscall.Kill(pid, syscall.SIGTERM), syscall.ESRCH)
			})
		}
	})
	return daemon.ConnectOptions{Version: "2.0.0", Program: program, Entry: "up1x.yaml", Allow: []string{versionEnv}}
}

func TestTwoClientsThatReplaceTheKernelAtOnceReachTheSameNewOne(t *testing.T) {
	w := newWS(t)
	t.Setenv(versionEnv, "2.0.0")
	opts := w.ownKernels()
	old := w.start(daemon.Options{Version: "1.0.0"})
	var clients [2]*daemon.Client
	var wg sync.WaitGroup
	for i := range clients {
		wg.Go(func() {
			c, err := daemon.Connect(t.Context(), w.loc, opts)
			if err != nil {
				t.Errorf("client %d: %v", i, err)
				return
			}
			clients[i] = c
			t.Cleanup(func() { _ = c.Close() })
		})
	}
	wg.Wait()
	if err := old.stopped(t); !errors.Is(err, daemon.ErrReplaced) {
		t.Fatalf("the old kernel = %v, want that it stopped for another version", err)
	}
	if t.Failed() {
		return
	}
	a, b := clients[0].Status, clients[1].Status
	if a.Version != "2.0.0" || b.Version != "2.0.0" || a.PID != b.PID || a.PID == os.Getpid() {
		t.Errorf("the clients reach %s (%d) and %s (%d), want one new kernel of version 2.0.0", a.Version, a.PID, b.Version, b.PID)
	}
}

func TestAKernelThatAnotherClientReplacedIsNotWaitedFor(t *testing.T) {
	w := newWS(t)
	old := w.start(daemon.Options{Version: "1.0.0"})
	c, err := daemon.Dial(t.Context(), w.loc)
	if err != nil {
		t.Fatal(err)
	}
	// Before this client asks it to stop, another one did, and started the next.
	w.stop(old)
	w.start(daemon.Options{Version: "2.0.0"})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := daemon.Replace(ctx, c, w.loc); err != nil {
		t.Errorf("Replace = %v, want the old kernel taken for gone", err)
	}
}

func TestAClientTakesTheKernelThatItsProgramIsNow(t *testing.T) {
	w := newWS(t)
	// The program was upgraded since the client started.
	t.Setenv(versionEnv, "3.0.0")
	c, err := daemon.Connect(t.Context(), w.loc, w.ownKernels())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if c.Status.Version != "3.0.0" {
		t.Errorf("status = %+v, want the kernel of version 3.0.0", c.Status)
	}
}

func TestAClientThatComesAsTheKernelEndsItsPluginsGetsTheNextKernel(t *testing.T) {
	w := newWS(t)
	w.write("pkgs/dev/bin/plugin.json", `{"kinds": ["Host"], "actions": ["deploy", "remove"], "ignoreShutdown": true}`)
	runs := w.apply()
	t.Setenv(versionEnv, "1.0.0")
	opts := w.ownKernels()
	opts.Version = "1.0.0"
	old := w.start(daemon.Options{ShutdownGrace: 2 * time.Second})
	w.awaitSucceeded(runs...)
	if err := w.call(daemon.MethodShutdown, nil, nil); err != nil {
		t.Fatal(err)
	}
	// Its plugin takes its time, so the kernel holds the store and answers nobody.
	w.await("the kernel to close its socket", func() bool {
		c, err := daemon.Dial(t.Context(), w.loc)
		if err == nil {
			_ = c.Close()
		}
		return err != nil
	})
	if _, there, err := daemon.ReadInfo(w.loc.Dir); err != nil || !there {
		t.Fatalf("the kernel stopped before the client came: %v", err)
	}
	c, err := daemon.Connect(t.Context(), w.loc, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if c.Status.PID == os.Getpid() {
		t.Errorf("status = %+v, want the kernel that the client started", c.Status)
	}
	if err := old.stopped(t); err != nil {
		t.Errorf("the kernel that stopped = %v", err)
	}
}
