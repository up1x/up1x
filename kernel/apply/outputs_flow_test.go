package apply_test

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
)

// flowFiles are rotateFiles whose App has the action notify too, with a Flow,
// whose action notify runs the steps of its spec, and a Site whose action swap
// gives its db another host and then calls web, which reads it.
func flowFiles() map[string]string {
	f := rotateFiles()
	f["pkgs/svc/defs/app.yaml"] += "    - name: notify\n      inputs: { type: object, additionalProperties: true }\n" +
		"      traits: { effect: write, reversibility: reversible, idempotent: true, privilege: user }\n"
	f["pkgs/svc/up1x-package.yaml"] = strings.NewReplacer("[Db, App]", "[Db, App, Flow]", "actions: true }", "actions: true }, permissions: [\""+strings.Join(mayRun, `", "`)+"\"]").
		Replace(f["pkgs/svc/up1x-package.yaml"])
	f["pkgs/svc/defs/flow.yaml"] = "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: flows.svc.example.com }\nspec:\n" +
		"  group: svc.example.com\n  names: { kind: Flow, plural: flows, singular: flow }\n  owner: { plugin: svc }\n" +
		"  versions: [{ name: v1, served: true, storage: true, schema: { spec: { type: object, properties: { test: { type: object } } }, status: { type: object } } }]\n" +
		"  actions: [{ name: notify, orchestrates: true }]\n"
	f["pkgs/svc/defs/site.yaml"] += "    - name: swap\n      steps:\n" +
		"        - { name: first, target: compose/db, action: notify, with: { do: secret, status: { outputs: { host: db.swapped } } } }\n" +
		"        - { name: second, target: compose/web, action: notify, with: { do: succeed } }\n"
	return f
}

// flowEnv is a Db that gives a host, an App solo that reads it, both converged,
// and Flows.
type flowEnv struct {
	*lcEnv
	db, app object.Object
}

func newFlowEnv(t *testing.T) *flowEnv {
	t.Helper()
	e := &flowEnv{lcEnv: newLifecycleEnvWith(t, flowFiles())}
	e.db = e.object("Db", "main", `{"test": {"do": "status", "status": {"outputs": {"host": "db.local"}}}}`)
	e.app = e.object("App", "solo", `{"host": "${refs['db/main'].status.outputs.host}"}`)
	e.converge(e.db, e.app)
	return e
}

// step is a step of a Flow: action on <kind>/<name> with inputs, as JSON.
func step(id, kind, name, action, inputs string) string {
	return fmt.Sprintf(`{"id": %q, "target": {"apiVersion": "svc.example.com/v1", "kind": %q, "name": %q}, "action": %q, "inputs": %s}`, id, kind, name, action, inputs)
}

// gives is the step that makes the Db give host.
func gives(id, host string) string {
	return step(id, "Db", "main", "notify", `{"do": "secret", "status": {"outputs": {"host": "`+host+`"}}}`)
}

// flow applies the Flow name of steps and returns it.
func (e *flowEnv) flow(name string, steps ...string) object.Object {
	e.t.Helper()
	f := e.object("Flow", name, `{"test": {"do": "orchestrate", "steps": [`+strings.Join(steps, ", ")+`]}}`)
	e.apply(f)
	return f
}

// runsOn returns every Run on obj, whatever its lifecycle.
func (e *lcEnv) runsOn(obj object.Object) []run.Created {
	e.t.Helper()
	rec, _ := e.lookup(obj)
	var out []run.Created
	err := e.store.Tx(e.t.Context(), func(tx *store.Tx) error {
		page, err := tx.List(e.t.Context(), store.ListOptions{APIVersion: kinds.APIVersion, Kind: kinds.Run, Labels: map[string]string{run.LabelTarget: rec.Object.Metadata.UID}})
		if err != nil {
			return err
		}
		for _, r := range page.Items {
			c, err := run.Decode(r)
			if err != nil {
				return err
			}
			out = append(out, c)
		}
		return nil
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return out
}

// wantConvergedAfter waits until the App reads host, by one converge alone, which
// began once the Run flow had ended.
func (e *flowEnv) wantConvergedAfter(flow run.Created, host string) {
	e.t.Helper()
	e.eventually("the converge of the App", func() bool {
		cs := e.runs(e.app, run.LifecycleConverge)
		return len(cs) > 1 && cs[1].Status.Phase.Final()
	})
	cs := e.runs(e.app, run.LifecycleConverge)
	if len(cs) != 2 || cs[1].Status.Phase != kinds.PhaseSucceeded || at(e.t, cs[1].Status.StartedAt).Before(at(e.t, flow.Status.FinishedAt)) {
		e.t.Errorf("%d converges of the App, the last %+v; want one more, after the Flow ended at %s", len(cs), cs[len(cs)-1].Status, flow.Status.FinishedAt)
	}
	if rec, _ := e.lookup(e.app); rec.Effective["host"] != host {
		e.t.Errorf("host of the App = %v, want %s", rec.Effective["host"], host)
	}
	e.eventually("every Run on the Db to settle", func() bool {
		return !slices.ContainsFunc(e.runsOn(e.db), func(c run.Created) bool { return c.Record.Object.Metadata.Labels[run.LabelSettle] != "" })
	})
	if n := len(e.runs(e.app, run.LifecycleConverge)); n != 2 {
		e.t.Errorf("%d converges of the App once all settled, want 2", n)
	}
}

// ended waits until the Run named name has ended, and checks its phase.
func (e *flowEnv) ended(name string, phase kinds.Phase) run.Created {
	e.t.Helper()
	e.eventually("run "+name+" to end", func() bool { return e.run(name).Status.Phase.Final() })
	c := e.run(name)
	if c.Status.Phase != phase {
		e.t.Fatalf("Flow = %s %+v, want %s", c.Status.Phase, c.Status.Error, phase)
	}
	return c
}

func TestOutputsThatStepsOfAFlowChangeReachTheirReadersOnceItHasEnded(t *testing.T) {
	t.Parallel()
	restart := step("restart", "App", "solo", "notify", `{"do": "succeed"}`)
	for name, tt := range map[string]struct {
		steps []string
		inner []string
		phase kinds.Phase
		host  string
	}{
		"a Flow":            {steps: []string{gives("one", "db.second"), restart, gives("two", "db.third")}, phase: kinds.PhaseSucceeded, host: "db.third"},
		"a Flow that fails": {steps: []string{gives("one", "db.second"), step("restart", "App", "solo", "notify", `{"do": "secret", "fail": "boom"}`)}, phase: kinds.PhaseFailed, host: "db.second"},
		"a Flow in another": {steps: []string{step("in", "Flow", "inner", "notify", `{}`), restart}, inner: []string{gives("one", "db.second"), restart}, phase: kinds.PhaseSucceeded, host: "db.second"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newFlowEnv(t)
			if tt.inner != nil {
				e.flow("inner", tt.inner...)
			}
			c := e.ended(e.request(e.flow("f", tt.steps...), "notify"), tt.phase)
			e.wantConvergedAfter(c, tt.host)
		})
	}
}

// untilWaiting starts a Flow that changes the output of the Db and then waits for
// the file it returns, with the name of its Run.
func (e *flowEnv) untilWaiting() (name, file string) {
	e.t.Helper()
	file = filepath.Join(e.t.TempDir(), "go")
	name = e.request(e.flow("f", gives("one", "db.second"), step("wait", "App", "solo", "notify", `{"do": "wait", "file": "`+file+`"}`)), "notify")
	e.eventually("the second step", func() bool {
		_, err := os.Stat(file + ".started")
		return err == nil
	})
	if n := len(e.runs(e.app, run.LifecycleConverge)); n != 1 {
		e.t.Fatalf("%d converges of the App while the Flow runs, want none more", n)
	}
	return name, file
}

func TestOutputsThatAFlowChangedReachTheirReadersWhateverBecameOfTheFlow(t *testing.T) {
	t.Parallel()
	quick := func(o *run.ExecutorOptions) { o.Backoff = func(int) time.Duration { return 10 * time.Millisecond } }
	t.Run("cancelled", func(t *testing.T) {
		t.Parallel()
		e := newFlowEnv(t)
		name, _ := e.untilWaiting()
		// A cancel is lost when it comes just as the invoke of the Flow ends, so it is
		// asked for until the Flow has ended.
		e.eventually("the Flow to be cancelled", func() bool {
			_, _ = e.executor.Cancel(t.Context(), name)
			return e.run(name).Status.Phase.Final()
		})
		e.wantConvergedAfter(e.ended(name, kinds.PhaseCancelled), "db.second")
	})
	t.Run("the kernel stopped meanwhile", func(t *testing.T) {
		t.Parallel()
		e := newFlowEnv(t)
		name, file := e.untilWaiting()
		// The step ends, or its outcome is unknown and it runs again.
		if err := os.WriteFile(file, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		e.stop()
		e.restart(quick)
		e.wantConvergedAfter(e.ended(name, kinds.PhaseSucceeded), "db.second")
	})
	t.Run("its Run is gone", func(t *testing.T) {
		t.Parallel()
		e := newFlowEnv(t)
		name, file := e.untilWaiting()
		if err := os.WriteFile(file, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		e.stop()
		gone := e.run(name)
		if err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
			return tx.Delete(t.Context(), gone.Record.Object.Key(), gone.Record.Object.Metadata.ResourceVersion)
		}); err != nil {
			t.Fatal(err)
		}
		e.restart(quick)
		gone.Status.FinishedAt = time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano)
		e.wantConvergedAfter(gone, "db.second")
	})
}

func TestARunIsKeptUntilItIsSettledHoweverOldItIs(t *testing.T) {
	t.Parallel()
	for name, gone := range map[string]bool{"its target is there": false, "its target is gone": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var once sync.Once
			halted := make(chan struct{})
			// The kernel dies before it writes the outcome of the converge.
			e, stop := newStoppableEnv(t, svcFiles(), func(_ run.Created, halt func()) {
				once.Do(func() { halt(); close(halted) })
			})
			db := e.object("Db", "main", `{"size": 1}`)
			name := e.apply(db).Runs[0]
			<-halted
			stop()
			c := e.run(name)
			if c.Status.Phase != kinds.PhaseSucceeded || !c.Unsettled() {
				t.Fatalf("converge = %+v, want it Succeeded and not settled", c.Status)
			}
			if err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
				rec := c.Record
				rec.Object.Status = maps.Clone(rec.Object.Status)
				rec.Object.Status["finishedAt"] = time.Now().Add(-2 * run.LongRetention).UTC().Format(time.RFC3339Nano)
				if _, err := tx.Update(t.Context(), rec, nil); err != nil || !gone {
					return err
				}
				obj, err := tx.Get(t.Context(), db.Key())
				if err != nil {
					return err
				}
				return tx.Delete(t.Context(), db.Key(), obj.Object.Metadata.ResourceVersion)
			}); err != nil {
				t.Fatal(err)
			}
			e.restart()
			e.settled(name)
			if rec, ok := e.lookup(db); ok == gone || !gone && converged(rec) != rec.Object.Metadata.Generation {
				t.Errorf("Db there %t, convergedGeneration %d; want the outcome of the converge in it", ok, converged(rec))
			}
			// Settled, it goes as any other.
			n := 0
			if err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
				var err error
				n, err = run.PruneRuns(t.Context(), tx, time.Now())
				return err
			}); err != nil || n != 1 {
				t.Errorf("pruned %d Runs, %v; want the one that is settled", n, err)
			}
		})
	}
}

func TestAChildReadsTheOutputsThatACallOfItsCompositionChangedWithinAFlow(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, flowFiles())
	site := e.site("{"+dbGivesHost+`, "webTest": {}}`, nil)
	e.converge(site)
	name := e.request((&flowEnv{lcEnv: e}).flow("f", step("swap", "Site", "shop", "swap", `{}`)), "notify")
	// The Flow itself goes Stale, as a Run on a Composition settles at once.
	e.eventually("the Flow to end", func() bool { return e.run(name).Status.Phase.Final() })
	swaps := e.runsOn(site)
	if n := len(swaps); n == 0 || e.settled(swaps[n-1].Record.Object.Metadata.Name).Status.Phase != kinds.PhaseSucceeded {
		t.Fatalf("the last of %d Runs on the Site = %+v, want swap Succeeded; the Flow is %+v", n, swaps[max(0, n-1)].Status, e.run(name).Status)
	}
	if web, _ := e.child("App", "web"); web.Effective["host"] != "db.swapped" {
		t.Errorf("host of web = %v, want what the call before gave", web.Effective["host"])
	}
}
