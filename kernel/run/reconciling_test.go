package run_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
)

// heldReconcile is a file that holds a reconcile of the test plugin, and
// one that makes the object drift.
func heldReconcile(t *testing.T) (hold, drift string) {
	t.Helper()
	dir := t.TempDir()
	hold, drift = filepath.Join(dir, "go"), filepath.Join(dir, "drift")
	if err := os.WriteFile(drift, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return hold, drift
}

// refusedStale waits for the note of a reconcile that the kernel refused as
// the object changed since it was sent.
func (e *controllerEnv) refusedStale() {
	e.t.Helper()
	e.awaitNote("a reconcile that was refused", func(n reconcileNote) bool {
		return n.Code == json.Number("-32018") && n.Reason == run.ReasonObjectChanged
	})
}

func TestTheStatusOfAnObjectThatWasReplacedIsNotWrittenToTheNewOne(t *testing.T) {
	t.Parallel()
	e := newControllerEnv(t, time.Hour, 0)
	hold, drift := heldReconcile(t)
	old := e.machine("web", fmt.Sprintf(`{"test": {"hold": %q, "drift": %q}}`, hold, drift))
	e.keep()
	e.waitFor(hold + ".started")
	if err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		cur, err := tx.Get(t.Context(), old.Object.Key())
		if err != nil {
			return err
		}
		return tx.Delete(t.Context(), cur.Object.Key(), cur.Object.Metadata.ResourceVersion)
	}); err != nil {
		t.Fatal(err)
	}
	again := e.machine("web", `{"size": 2}`)
	if again.Object.Metadata.UID == old.Object.Metadata.UID {
		t.Fatal("the new object has the UID of the old one")
	}
	e.touch(hold)
	e.refusedStale()
	// The clock stands still, so the reconcile of the new object waits for no
	// retry.
	eventually(t, "the new object to be in sync", func() bool { s, _ := e.ready(again); return s == "True" })
	if _, reason := e.ready(again); reason != "InSync" {
		t.Errorf("reason of the new object = %s, want that of its own reconcile", reason)
	}
	if n := len(e.controllerRuns(again)); n != 0 {
		t.Errorf("%d Runs of the controller on the new object, want none", n)
	}
}

func TestAReconcileThatBeganBeforeAConvergeDoesNotTakeItsOutputsBack(t *testing.T) {
	t.Parallel()
	log := filepath.Join(t.TempDir(), "reconciles.jsonl")
	x := newExecEnvWith(t, execSetup{
		files: controllerFiles(), kinds: []string{"Machine"}, actions: execActionNames, controllers: []string{"Machine"},
		config: map[string]any{"controllers": []string{"Machine"}, "reconcileLog": log}, permissions: mayCreate,
		sourceRetry: time.Minute, resync: time.Hour, settle: true,
	})
	x.start()
	e := &controllerEnv{execEnv: x, log: log}
	a := &apply.Applier{Store: e.store, Catalog: e.ws.Catalog, Policies: e.set}
	hold, _ := heldReconcile(t)
	e.touch(hold)
	converge := func(name, spec string) {
		t.Helper()
		res, err := e.applyMachine(a, name, spec, true)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range res.Runs {
			e.executor.Submit(r)
			e.awaitPhase(r, kinds.PhaseSucceeded)
		}
	}
	web := func(host string) string {
		return fmt.Sprintf(`{"test": {"do": "status", "status": {"outputs": {"host": %q}}, "hold": %q, "keep": true}}`, host, hold)
	}
	key := func(name string) object.Key {
		return object.Key{APIVersion: "machines.example.com/v1", Kind: "Machine", Name: name}
	}
	host := func(v map[string]any, path string) any {
		m, _ := v[path].(map[string]any)
		return m["host"]
	}
	converge("web", web("one"))
	converge("reader", `{"test": {"host": "${refs['machine/web'].status.outputs.host}"}}`)
	if err := os.Remove(hold); err != nil {
		t.Fatal(err)
	}
	e.keep()
	e.waitFor(hold + ".started")
	converge("web", web("two"))
	reads := func(want string) func() bool {
		return func() bool { return host(e.objectRecord(key("reader")).Effective, "test") == want }
	}
	eventually(t, "the reader to read the new host", reads("two"))
	e.touch(hold)
	e.refusedStale()
	e.awaitNote("a reconcile of the new generation", func(n reconcileNote) bool { return n.Name == "web" && n.Generation == "2" && n.Code == "" })
	e.awaitIdle()
	if got := host(e.objectRecord(key("web")).Object.Status, "outputs"); got != "two" {
		t.Errorf("host of web = %v, want that of its last converge", got)
	}
	runs := 0
	for _, c := range e.runsOn(e.objectRecord(key("reader"))) {
		if c.Lifecycle() == run.LifecycleConverge {
			runs++
		}
	}
	if runs != 2 || !reads("two")() {
		t.Errorf("%d converges of the reader, want one for each host", runs)
	}
}

func TestAReconcileThatBeganBeforeASpecWasSavedAsksForNoRun(t *testing.T) {
	t.Parallel()
	e := newControllerEnv(t, time.Hour, 0)
	hold, drift := heldReconcile(t)
	web := e.machine("web", fmt.Sprintf(`{"test": {"hold": %q, "drift": %q, "createOnly": true, "repairInputs": {"do": "succeed"}}}`, hold, drift))
	e.keep()
	e.waitFor(hold + ".started")
	e.resize("web", 9)
	e.touch(hold)
	e.refusedStale()
	if n := len(e.controllerRuns(web)); n != 0 {
		t.Errorf("%d Runs of the controller, want none with a spec that was never converged", n)
	}
	saved := fmt.Sprint(web.Object.Metadata.Generation + 1)
	e.awaitNote("a reconcile of the saved spec", func(n reconcileNote) bool { return string(n.Generation) == saved && n.Code == "" })
}

func TestAReconcileMayWriteItsStatusTwice(t *testing.T) {
	t.Parallel()
	e := newControllerEnv(t, time.Hour, 0)
	_, drift := heldReconcile(t)
	web := e.machine("web", fmt.Sprintf(`{"test": {"drift": %q, "writes": 3, "repairInputs": {"do": "succeed"}}}`, drift))
	e.keep()
	n := e.notes(1)[0]
	if n.Code != "" || n.Run == "" {
		t.Fatalf("reconcile = %+v, want its statuses written and its Run made", n)
	}
	if s, r := e.ready(web); s != "False" || r != "Drift" {
		t.Errorf("web is Ready %q (%s), want False with Drift", s, r)
	}
	time.Sleep(100 * time.Millisecond)
	if notes := e.notes(0); len(notes) != 1 {
		t.Errorf("reconcile log = %+v, want one reconcile: it wrote all of that itself", notes)
	}
}

func TestARunIsJudgedByTheObjectWhoseReconcileAsksForItNotByItsTarget(t *testing.T) {
	t.Parallel()
	e := newControllerEnv(t, time.Hour, 0)
	hold, drift := heldReconcile(t)
	// web and asks are both reconciled when web changes, and asks changes later.
	web := e.machine("web", fmt.Sprintf(`{"test": {"hold": %q}}`, hold))
	asking := func(hold string) string {
		return fmt.Sprintf(`{"test": {"hold": %q, "drift": %q, "createOnly": true, "repairOn": "web", "repairInputs": {"do": "succeed"}}}`, hold, drift)
	}
	e.keep()
	e.waitFor(hold + ".started")
	e.resize("web", 2)
	other := filepath.Join(t.TempDir(), "go")
	e.touch(other)
	e.machine("asks", asking(other))
	n := e.awaitNote("a reconcile of asks", func(n reconcileNote) bool { return n.Name == "asks" })
	if n.Run == "" {
		t.Errorf("reconcile of asks = %+v, want a Run on web, though web changed since a reconcile of its own", n)
	}
	e.touch(hold)
	e.awaitNote("a reconcile of web refused", func(n reconcileNote) bool { return n.Name == "web" && n.Reason == run.ReasonObjectChanged })

	late := filepath.Join(t.TempDir(), "go")
	e.machine("late", asking(late))
	e.waitFor(late + ".started")
	before := len(e.runsOn(web))
	e.resize("late", 2)
	e.touch(late)
	e.awaitNote("a reconcile of late refused", func(n reconcileNote) bool {
		return n.Name == "late" && n.Code == "-32018" && n.Reason == run.ReasonObjectChanged
	})
	if after := len(e.runsOn(web)); after != before {
		t.Errorf("%d more Runs on web, want none on behalf of what late was", after-before)
	}
}

func TestAReconcileOfAnObjectThatChangedIsRefusedThoughItsConvergeIsPending(t *testing.T) {
	t.Parallel()
	e := newControllerEnv(t, time.Hour, 0)
	hold, drift := heldReconcile(t)
	web := e.machine("web", fmt.Sprintf(`{"test": {"hold": %q, "drift": %q, "createOnly": true}}`, hold, drift))
	e.keep()
	e.waitFor(hold + ".started")
	e.resize("web", 2)
	release := filepath.Join(t.TempDir(), "go")
	converge := e.submit(web, "apply", runOptions{inputs: map[string]any{"do": "wait", "file": release}})
	e.awaitPhase(converge, kinds.PhaseRunning)
	e.touch(hold)
	e.refusedStale()
	e.touch(release)
	e.awaitPhase(converge, kinds.PhaseSucceeded)
}
