package run_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
)

// controllerFiles are machineFiles whose plugin serves Machines as a
// controller, with spec.test in their schema.
func controllerFiles() map[string]string {
	files := machineFiles()
	files["pkgs/machines/up1x-package.yaml"] = strings.Replace(files["pkgs/machines/up1x-package.yaml"],
		"roles: { kinds: [Machine], actions: true }", "roles: { kinds: [Machine], actions: true, controllers: [Machine] }", 1)
	files["pkgs/machines/defs/machine.yaml"] = strings.Replace(files["pkgs/machines/defs/machine.yaml"],
		"properties: { size: { type: integer } }", "properties: { size: { type: integer }, test: { type: object } }", 1)
	return files
}

// reconcileNote is a line of the reconcile log of the test plugin.
type reconcileNote struct {
	Name       string      `json:"name"`
	Generation json.Number `json:"generation"`
	PID        int         `json:"pid"`
	Run        string      `json:"run"`
	Existing   bool        `json:"existing"`
	Code       json.Number `json:"code"`
	Reason     string      `json:"reason"`
}

// controllerEnv is an execEnv whose plugin serves Machines as a controller
// and may create Runs on them, and the file it notes each reconcile in.
type controllerEnv struct {
	*execEnv
	log string
}

func newControllerEnv(t *testing.T, resync, idle time.Duration) *controllerEnv {
	t.Helper()
	log := filepath.Join(t.TempDir(), "reconciles.jsonl")
	e := newExecEnvWith(t, execSetup{
		files: controllerFiles(), kinds: []string{"Machine"}, actions: execActionNames, controllers: []string{"Machine"},
		config: map[string]any{"controllers": []string{"Machine"}, "reconcileLog": log}, permissions: mayCreate,
		sourceRetry: time.Minute, resync: resync, idle: idle,
	})
	e.start()
	return &controllerEnv{execEnv: e, log: log}
}

// keep runs KeepControllers, as a kernel that starts does, until the
// returned func or the test ends it.
func (e *controllerEnv) keep() (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.invoker.KeepControllers(ctx, 5*time.Millisecond, slog.New(slog.DiscardHandler))
	}()
	stop = func() {
		cancel()
		<-done
	}
	e.t.Cleanup(stop)
	return stop
}

// notes waits until the reconcile log holds n lines, and returns them.
func (e *controllerEnv) notes(n int) []reconcileNote {
	e.t.Helper()
	deadline := time.Now().Add(patience)
	for {
		data, _ := os.ReadFile(e.log)
		var notes []reconcileNote
		for line := range strings.Lines(string(data)) {
			var rn reconcileNote
			if err := json.Unmarshal([]byte(line), &rn); err != nil {
				e.t.Fatal(err)
			}
			notes = append(notes, rn)
		}
		if len(notes) >= n {
			return notes
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("reconcile log = %+v, want %d lines", notes, n)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// resynced moves the clock past the resync until the reconcile log holds
// n lines: the kernel sets the next resync only once a reconcile ended.
func (e *controllerEnv) resynced(n int, by time.Duration) {
	e.t.Helper()
	deadline := time.Now().Add(patience)
	for len(e.notes(0)) < n {
		if time.Now().After(deadline) {
			e.t.Fatalf("reconcile log = %+v, want %d lines", e.notes(0), n)
		}
		e.clock.add(by)
		time.Sleep(5 * time.Millisecond)
	}
}

// awaitNote waits for a note that ok accepts, and returns it.
func (e *controllerEnv) awaitNote(what string, ok func(reconcileNote) bool) reconcileNote {
	e.t.Helper()
	deadline := time.Now().Add(patience)
	for {
		for _, n := range e.notes(0) {
			if ok(n) {
				return n
			}
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("reconcile log = %+v, want %s", e.notes(0), what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// controllerRuns returns the Runs a controller made on rec.
func (e *controllerEnv) controllerRuns(rec store.Record) []run.Created {
	e.t.Helper()
	var out []run.Created
	for _, c := range e.runsOn(rec) {
		if c.Record.Object.Metadata.Labels[run.LabelController] != "" {
			out = append(out, c)
		}
	}
	return out
}

// ready returns the status and reason of the condition Ready of rec now.
func (e *controllerEnv) ready(rec store.Record) (string, string) {
	e.t.Helper()
	cur, err := e.store.Get(e.t.Context(), rec.Object.Key())
	if err != nil {
		e.t.Fatal(err)
	}
	conds, _ := cur.Object.Status["conditions"].([]any)
	for _, c := range conds {
		m, _ := c.(map[string]any)
		if m["type"] == "Ready" {
			s, _ := m["status"].(string)
			r, _ := m["reason"].(string)
			return s, r
		}
	}
	return "", ""
}

func countBy(notes []reconcileNote) map[string]int {
	out := map[string]int{}
	for _, n := range notes {
		out[n.Name]++
	}
	return out
}

func TestEveryObjectOfAControllerIsReconciledOnceWhenTheKernelStarts(t *testing.T) {
	t.Parallel()
	e := newControllerEnv(t, time.Hour, 0)
	a, b := e.machine("a", ""), e.machine("b", "")
	stop := e.keep()
	e.notes(2)
	// What the reconcile writes itself asks for no other.
	time.Sleep(100 * time.Millisecond)
	if got := countBy(e.notes(0)); got["a"] != 1 || got["b"] != 1 || len(got) != 2 {
		t.Fatalf("reconciles = %v, want a and b once", got)
	}
	if s, _ := e.ready(a); s != "True" {
		t.Errorf("a is Ready %q, want True", s)
	}
	stop()
	// A kernel that starts again reconciles every object once more.
	e.keep()
	e.notes(4)
	time.Sleep(100 * time.Millisecond)
	if got := countBy(e.notes(0)); got["a"] != 2 || got["b"] != 2 || len(got) != 2 {
		t.Fatalf("reconciles after the restart = %v, want a and b twice in all", got)
	}
	_ = b
}

func TestTheFirstReconcilesAreAwaitedWheneverTheWorkspaceIsLoaded(t *testing.T) {
	t.Parallel()
	e := newControllerEnv(t, time.Hour, 0)
	e.machine("web", "")
	var inst *plugin.Instance
	for n := range 6 {
		if n > 0 {
			e.stop()
			e.restart()
			// The restart killed it, which the Manager, that of the kernel before too, may
			// not know yet: it would give the dead one once more.
			select {
			case <-inst.Gone():
			case <-time.After(patience):
				t.Fatalf("start %d: the plugin of the kernel before goes on", n)
			}
		}
		// An object whose plugin is in its backoff, as after the restart, is not awaited.
		for deadline := time.Now().Add(patience); ; time.Sleep(5 * time.Millisecond) {
			var err error
			if inst, err = e.plugins.Get(t.Context(), "machines"); err == nil {
				break
			} else if time.Now().After(deadline) {
				t.Fatal(err)
			}
		}
		e.invoker.SetCatalog(nil)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			// It looks all the time, so that the workspace is loaded within a look.
			e.invoker.KeepControllers(ctx, time.Nanosecond, slog.New(slog.DiscardHandler))
		}()
		time.Sleep(time.Millisecond)
		before := len(e.notes(0))
		e.invoker.SetCatalog(e.ws.Catalog)
		e.invoker.AwaitReconciled(t.Context(), "", "")
		after := len(e.notes(0))
		cancel()
		<-done
		if after == before {
			t.Fatalf("start %d: nothing was reconciled when the first reconciles had ended", n)
		}
	}
}

func TestAnObjectOfAControllerIsReconciledAgainWhenItChangesOrAfterItsResync(t *testing.T) {
	t.Parallel()
	e := newControllerEnv(t, time.Hour, 0)
	e.machine("a", "")
	e.keep()
	e.notes(1)
	e.resize("a", 3)
	e.awaitNote("a reconcile of generation 2", func(n reconcileNote) bool { return n.Generation == "2" })
	time.Sleep(100 * time.Millisecond)
	e.resynced(len(e.notes(0))+1, 2*time.Hour)
}

func TestAnObjectThatChangesDuringItsReconcileIsReconciledAgain(t *testing.T) {
	t.Parallel()
	e := newControllerEnv(t, time.Hour, 0)
	hold := filepath.Join(t.TempDir(), "go")
	a := e.machine("a", fmt.Sprintf(`{"test": {"hold": %q}}`, hold))
	e.keep()
	e.waitFor(hold + ".started")
	e.resize("a", 3)
	rec, err := e.store.Get(t.Context(), a.Object.Key())
	if err != nil {
		t.Fatal(err)
	}
	// The plugin writes the status of what it was sent only now, after the change.
	e.touch(hold)
	want := fmt.Sprint(rec.Object.Metadata.Generation)
	e.awaitNote("a reconcile of generation "+want, func(n reconcileNote) bool { return string(n.Generation) == want })
}

func TestAnObjectThatChangesWhileItsPluginStartsIsReconciledOnce(t *testing.T) {
	t.Parallel()
	e := newControllerEnv(t, time.Hour, 0)
	web := e.machine("web", "")
	// KeepControllers asks for the plugin only once it listed the object.
	var once sync.Once
	e.routes.mu.Lock()
	e.routes.before = func() { once.Do(func() { e.resize("web", 3) }) }
	e.routes.mu.Unlock()
	e.keep()
	want := fmt.Sprint(web.Object.Metadata.Generation + 1)
	if first := e.notes(1)[0]; string(first.Generation) != want {
		t.Errorf("first reconcile = %+v, want generation %s", first, want)
	}
	time.Sleep(100 * time.Millisecond)
	if notes := e.notes(0); len(notes) != 1 {
		t.Errorf("reconcile log = %+v, want one reconcile", notes)
	}
}

func TestAControllerThatSeesADriftAsksForOneRunUntilItEnds(t *testing.T) {
	t.Parallel()
	e := newControllerEnv(t, 20*time.Millisecond, 0)
	dir := t.TempDir()
	drift, release := filepath.Join(dir, "drift"), filepath.Join(dir, "go")
	if err := os.WriteFile(drift, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	web := e.machine("web", fmt.Sprintf(`{"test": {"drift": %q, "repairInputs": {"do": "wait", "file": %q}}}`, drift, release))
	e.keep()
	first := e.awaitNote("a Run asked for", func(n reconcileNote) bool { return n.Run != "" })
	if first.Existing {
		t.Fatalf("first note = %+v, want a new Run", first)
	}
	if s, r := e.ready(web); s != "False" || r != "Drift" {
		t.Errorf("web is Ready %q (%s), want False with Drift", s, r)
	}
	// Each resync sees the drift again and gets the same Run back.
	for range 3 {
		e.resynced(len(e.notes(0))+1, time.Second)
	}
	for _, n := range e.notes(0) {
		if n.Run != "" && n.Run != first.Run {
			t.Fatalf("reconcile log = %+v, want only Run %s", e.notes(0), first.Run)
		}
	}
	if runs := e.controllerRuns(web); len(runs) != 1 {
		t.Fatalf("%d Runs of the controller, want 1", len(runs))
	}
	c := e.get(first.Run)
	if c.Spec.Surface != "controller" || c.Spec.CreatedBy != "plugin:machines" || c.Spec.OnBehalfOf != "machine/web" {
		t.Errorf("spec = %+v, want a controller Run of plugin:machines on behalf of machine/web", c.Spec)
	}
	if err := os.Remove(drift); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	e.awaitPhase(first.Run, kinds.PhaseSucceeded)
	deadline := time.Now().Add(patience)
	for s, _ := e.ready(web); s != "True"; s, _ = e.ready(web) {
		if time.Now().After(deadline) {
			t.Fatal("web did not become Ready again once the drift was gone")
		}
		e.clock.add(time.Second)
		time.Sleep(5 * time.Millisecond)
	}
}

func TestAReconcileDuringTheConvergeOfTheGenerationMakesNoRun(t *testing.T) {
	t.Parallel()
	e := newControllerEnv(t, time.Hour, 0)
	dir := t.TempDir()
	drift, release := filepath.Join(dir, "drift"), filepath.Join(dir, "go")
	if err := os.WriteFile(drift, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	web := e.machine("web", fmt.Sprintf(`{"test": {"drift": %q, "repairInputs": {"do": "succeed"}}}`, drift))
	converge := e.submit(web, "apply", runOptions{inputs: map[string]any{"do": "wait", "file": release}})
	e.awaitPhase(converge, kinds.PhaseRunning)
	e.keep()
	n := e.notes(1)[0]
	if n.Code != "-32012" || n.Reason != run.ReasonConvergePending || n.Run != "" {
		t.Fatalf("reconcile = %+v, want run/create refused with -32012 %s", n, run.ReasonConvergePending)
	}
	if runs := e.controllerRuns(web); len(runs) != 0 {
		t.Fatalf("%d Runs of the controller during the converge, want none", len(runs))
	}
	// Once the converge ended, the next reconcile corrects the drift; here
	// the resync brings it, as no apply writes the converged generation.
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	e.awaitPhase(converge, kinds.PhaseSucceeded)
	e.resynced(2, 2*time.Hour)
	e.awaitNote("a Run once the converge ended", func(n reconcileNote) bool { return n.Run != "" })
}

func TestAReconcileThatWritesASpecIsRefused(t *testing.T) {
	t.Parallel()
	e := newControllerEnv(t, time.Hour, 0)
	rec := e.machine("web", `{"test": {"writeSpec": {"size": 9}}}`)
	e.keep()
	if n := e.notes(1)[0]; n.Code != "-32601" {
		t.Fatalf("reconcile = %+v, want the write of the spec refused with -32601", n)
	}
	cur, err := e.store.Get(t.Context(), rec.Object.Key())
	if err != nil {
		t.Fatal(err)
	}
	if cur.Object.Metadata.Generation != rec.Object.Metadata.Generation || cur.Object.Spec["size"] != nil {
		t.Errorf("spec = %v at generation %d, want it unchanged", cur.Object.Spec, cur.Object.Metadata.Generation)
	}
}

func TestReconcilesNeverGoToThePrivilegedInstance(t *testing.T) {
	t.Parallel()
	e := newControllerEnv(t, time.Hour, 0)
	e.machine("web", "")
	e.keep()
	e.notes(1)
	inst, err := e.plugins.Get(t.Context(), "machines")
	if err != nil {
		t.Fatal(err)
	}
	if e.routes.roots() != 0 || inst.Root() {
		t.Errorf("the instance for Runs with privilege root was asked for %d times, want none", e.routes.roots())
	}
}

func TestAnInstanceWithAControllerIsNotStoppedAsIdle(t *testing.T) {
	t.Parallel()
	e := newControllerEnv(t, time.Hour, 50*time.Millisecond)
	e.machine("web", "")
	e.keep()
	e.notes(1)
	inst, err := e.plugins.Get(t.Context(), "machines")
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	e.plugins.Check(t.Context())
	again, err := e.plugins.Get(t.Context(), "machines")
	if err != nil || again != inst {
		t.Errorf("the instance of the controller was stopped as idle (%v)", err)
	}
}

func TestAFailedReconcileIsSentAgainOnlyAfterItsRetry(t *testing.T) {
	t.Parallel()
	e := newControllerEnv(t, time.Hour, 0)
	e.machine("web", `{"test": {"fail": true}}`)
	e.keep()
	e.notes(1)
	// What the failed reconcile wrote asks for no other before the retry.
	time.Sleep(100 * time.Millisecond)
	if notes := e.notes(0); len(notes) != 1 {
		t.Fatalf("reconcile log = %+v, want one reconcile before the retry", notes)
	}
	e.resynced(2, time.Minute)
}

// askDeletion marks rec as one whose deletion was asked for and waits.
func (e *controllerEnv) askDeletion(rec store.Record) {
	e.t.Helper()
	ctx := context.WithoutCancel(e.t.Context())
	if err := e.store.Tx(ctx, func(tx *store.Tx) error {
		cur, err := tx.Get(ctx, rec.Object.Key())
		if err != nil {
			return err
		}
		status := maps.Clone(cur.Object.Status)
		if status == nil {
			status = map[string]any{}
		}
		status[run.StatusDeletionRequested] = "run-delete"
		cur.Object.Status = status
		_, err = tx.Update(ctx, cur, nil)
		return err
	}); err != nil {
		e.t.Error(err)
	}
}

// What a plugin started for an object, such as a process, runs on until the
// deletion of the object is approved.
func TestAnInstanceWithAnObjectWhoseDeletionWaitsIsNotStoppedAsIdle(t *testing.T) {
	t.Parallel()
	for name, before := range map[string]bool{"asked for before the kernel started": true, "asked for later": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newControllerEnv(t, time.Hour, 50*time.Millisecond)
			web := e.machine("web", "")
			reconciles := 0
			if before {
				e.askDeletion(web)
				e.keep()
				time.Sleep(200 * time.Millisecond)
			} else {
				e.keep()
				e.notes(1)
				e.askDeletion(web)
				reconciles = 1
			}
			inst, err := e.plugins.Get(t.Context(), "machines")
			if err != nil {
				t.Fatal(err)
			}
			for range 10 {
				time.Sleep(20 * time.Millisecond)
				e.plugins.Check(t.Context())
			}
			select {
			case <-inst.Gone():
				t.Fatal("the instance was stopped while the deletion waits")
			default:
			}
			if notes := e.notes(0); len(notes) != reconciles {
				t.Errorf("reconcile log = %+v, want %d", notes, reconciles)
			}
			if err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
				cur, err := tx.Get(t.Context(), web.Object.Key())
				if err != nil {
					return err
				}
				return tx.Delete(t.Context(), cur.Object.Key(), cur.Object.Metadata.ResourceVersion)
			}); err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().Add(patience)
			for gone := false; !gone; {
				e.plugins.Check(t.Context())
				select {
				case <-inst.Gone():
					gone = true
				case <-time.After(20 * time.Millisecond):
				}
				if time.Now().After(deadline) {
					t.Fatal("the instance was not stopped as idle once the object was gone")
				}
			}
		})
	}
}

func TestAnObjectWhoseDeletionIsAskedForWhileItsPluginStartsIsNotReconciled(t *testing.T) {
	t.Parallel()
	e := newControllerEnv(t, time.Hour, 0)
	web := e.machine("web", "")
	var once sync.Once
	e.routes.mu.Lock()
	e.routes.before = func() { once.Do(func() { e.askDeletion(web) }) }
	e.routes.mu.Unlock()
	e.keep()
	if _, err := e.plugins.Get(t.Context(), "machines"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if notes := e.notes(0); len(notes) != 0 {
		t.Errorf("reconcile log = %+v, want none", notes)
	}
}

func TestAnObjectOfAControllerThatIsGoneLetsItsInstanceStopAsIdle(t *testing.T) {
	t.Parallel()
	e := newControllerEnv(t, time.Hour, 50*time.Millisecond)
	web := e.machine("web", "")
	e.keep()
	e.notes(1)
	inst, err := e.plugins.Get(t.Context(), "machines")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		cur, err := tx.Get(t.Context(), web.Object.Key())
		if err != nil {
			return err
		}
		return tx.Delete(t.Context(), cur.Object.Key(), cur.Object.Metadata.ResourceVersion)
	}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(patience)
	for {
		e.plugins.Check(t.Context())
		select {
		case <-inst.Gone():
			return
		case <-time.After(20 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			t.Fatal("the instance was not stopped as idle once the object was gone")
		}
	}
}

func TestAControllerReconcilesAgainOnTheInstanceAfterACrash(t *testing.T) {
	t.Parallel()
	e := newControllerEnv(t, time.Hour, 0)
	e.machine("web", "")
	e.keep()
	first := e.notes(1)[0]
	inst, err := e.plugins.Get(t.Context(), "machines")
	if err != nil {
		t.Fatal(err)
	}
	inst.Kill("test")
	<-inst.Gone()
	if again := e.notes(2)[1]; again.PID == first.PID {
		t.Fatalf("reconcile log = %+v, want a reconcile on a new instance", e.notes(0))
	}
	time.Sleep(100 * time.Millisecond)
	if notes := e.notes(0); len(notes) != 2 {
		t.Fatalf("reconcile log = %+v, want one reconcile on the new instance", notes)
	}
}
