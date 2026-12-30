package run_test

import (
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
)

// replaced makes every plugin from now on one of another up1x.
func (r *routes) replaced() {
	r.refused(plugin.ErrReplaced)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.unchecked = nil
}

func (r *routes) refused(why error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.refuse = fmt.Errorf("start plugin machines: %w", why)
}

// updated starts the kernel of another up1x on the store of e, whose Package machines, of
// files, has another plugin.
func (e *execEnv) updated(files map[string]string) {
	e.t.Helper()
	const manifest = "pkgs/machines/up1x-package.yaml"
	next := maps.Clone(files)
	next[manifest] = strings.Replace(files[manifest], "version: 1.0.0", "version: 1.0.1", 1)
	was := map[string]string{"machines": e.ws.Packages[0].Digest}
	e.ws = kerneltest.Install(e.t, next)
	if e.ws.Packages[0].Digest == was["machines"] {
		e.t.Fatal("the Package has the same digest")
	}
	if err := e.store.Tx(e.t.Context(), func(tx *store.Tx) error {
		r, err := apply.NewRenderer(e.t.Context(), tx, e.ws.Catalog, render.Project{})
		if err != nil {
			return err
		}
		return run.Rebind(e.t.Context(), tx, r.Env(run.Env{Policies: e.set, Owner: "budi", Catalog: e.ws.Catalog}), was)
	}); err != nil {
		e.t.Fatal(err)
	}
	e.restart()
}

func TestARunWhosePluginIsOfAnotherUp1xStaysPendingForTheNextKernel(t *testing.T) {
	for action, then := range map[string]kinds.Phase{"run": kinds.PhaseSucceeded, "diffed": kinds.PhaseAwaitingInput} {
		t.Run(action, func(t *testing.T) {
			e := newExecEnv(t)
			e.routes.replaced()
			e.start()
			name := e.submit(e.machine("m1", ""), action, runOptions{})
			time.Sleep(50 * time.Millisecond)
			e.executor.Drain()
			e.drained()
			if c := e.get(name); run.StateOf(c.Status) != (run.State{Phase: kinds.PhasePending}) || c.Status.Attempt > 1 || e.ran(name) {
				t.Errorf("the Run is %s, attempt %d, %+v; want it Pending and not judged", c.Status.Phase, c.Status.Attempt, c.Status.Error)
			}
			e.updated(machineFiles())
			if c := e.awaitPhase(name, then); c.Status.Attempt > 1 {
				t.Errorf("attempt = %d, want no other one", c.Status.Attempt)
			}
		})
	}
}

func TestARunThatWaitsForALeaseGoesOnWithAnotherUp1x(t *testing.T) {
	e := newExecEnv(t)
	e.start()
	file := filepath.Join(t.TempDir(), "go")
	m := e.machine("m1", "")
	e.submit(m, "run", runOptions{inputs: map[string]any{"do": "wait", "file": file}})
	e.waitFor(file + ".started")
	name := e.submit(m, "run", runOptions{})
	e.awaitLock(name)
	e.executor.Drain()
	e.touch(file)
	e.drained()
	e.updated(machineFiles())
	e.awaitPhase(name, kinds.PhaseSucceeded)
}

func TestARunThatWouldRetryOnAnotherUp1xIsStaleAndTellsOfItsAttempt(t *testing.T) {
	e := newExecEnv(t)
	e.start()
	file := filepath.Join(t.TempDir(), "go")
	name := e.submit(e.machine("m1", ""), "apply", runOptions{inputs: map[string]any{"do": "wait", "file": file}})
	e.waitFor(file + ".started")
	inst, err := e.plugins.Get(t.Context(), "machines")
	if err != nil {
		t.Fatal(err)
	}
	e.routes.replaced()
	inst.Kill("the plugin dies")
	<-inst.Gone()
	e.await(name, "a retry", func(run.State) bool { e.clock.add(time.Second); return e.get(name).Status.Attempt == 2 })
	e.executor.Drain()
	c := e.await(name, "an end", func(s run.State) bool {
		// The Executor may not have seen yet that the attempt needs a backoff.
		e.clock.add(time.Second)
		return s.Phase.Final()
	})
	e.drained()
	if c.Status.Phase != kinds.PhaseStale || !strings.Contains(c.Status.Error.Message, "not invoked again after attempt 1: up1x was updated") {
		t.Errorf("the Run is %s %+v, want it Stale after its attempt 1", c.Status.Phase, c.Status.Error)
	}
}

func TestARunWhosePluginEndsBeforeItsFirstInvokeIsStaleNotUnknown(t *testing.T) {
	e := newExecEnv(t)
	// It ran when the kernel looked.
	e.routes.replaced()
	e.routes.unchecked = new(false)
	e.start()
	name := e.submit(e.machine("m1", ""), "batch", runOptions{})
	e.await(name, "an end", func(s run.State) bool { return s.Phase.Final() })
	if c := e.get(name); c.Status.Phase != kinds.PhaseStale || !strings.Contains(c.Status.Error.Message, "nothing was invoked") {
		t.Errorf("the Run is %s %+v, want it not invoked, and told so", c.Status.Phase, c.Status.Error)
	}
}

func TestADrainLeavesACompositionWhoseChildNeedsAnotherUp1xToTheNextKernel(t *testing.T) {
	files := flowFiles("")
	files["pkgs/machines/defs/crew.yaml"] = crewDefinition("do")
	e, _ := newFlowEnvOf(t, files)
	e.start()
	file := filepath.Join(t.TempDir(), "go")
	last := e.step("a", `{"do": "succeed"}`)
	flow := strings.TrimSuffix(strings.TrimPrefix(steps("", "one:a:do"), `{"test": `), "}")
	crew := e.objectOf("flows.example.com/Crew", "c", `{"own": {"do": "wait", "file": "`+file+`"}, "flow": `+flow+`}`)
	name := e.submit(crew, "go", runOptions{})
	// Neither is judged by this kernel.
	other := e.objectOf("flows.example.com/Crew", "d", `{"own": {"do": "succeed"}, "flow": `+flow+`}`)
	e.waitFor(file + ".started")
	e.routes.replaced()
	e.executor.Drain()
	late := e.submit(other, "go", runOptions{})
	e.touch(file)
	e.drained()
	if c := e.get(name); c.Status.Phase != kinds.PhaseRunning {
		t.Fatalf("the Run on the Composition is %s %+v, want it Running", c.Status.Phase, c.Status.Error)
	}
	e.updated(files)
	for _, n := range []string{name, late} {
		if c := e.awaitPhase(n, kinds.PhaseSucceeded); c.Status.Attempt != 1 || slices.Contains(e.phases(n), string(kinds.PhaseUnknown)) {
			t.Errorf("attempt = %d, phases %v; want one attempt that was never Unknown", c.Status.Attempt, e.phases(n))
		}
	}
	if runs := e.runsOn(last); len(runs) != 2 {
		t.Errorf("the last step ran %d times, want once for each", len(runs))
	}
}

func TestAnOrchestratorThatWaitsGoesOnWithAnotherUp1x(t *testing.T) {
	for name, wake := range map[string]bool{"whose child ended": true, "whose child needs it too": false} {
		t.Run(name, func(t *testing.T) {
			files := flowFiles("")
			e, a := newFlowEnvOf(t, files)
			e.start()
			file := filepath.Join(t.TempDir(), "go")
			e.step("a", `{"do": "wait", "file": "`+file+`"}`)
			second := e.step("b", `{"do": "succeed"}`)
			parent := e.submit(e.mustFlow(a, steps("", "one:a:do", "two:b:do")), "run", runOptions{})
			e.waitFor(file + ".started")
			e.waiting(parent)
			e.routes.replaced()
			if wake {
				e.touch(file)
				e.awaitPhase(e.children(parent)[0].Record.Object.Metadata.Name, kinds.PhaseSucceeded)
				e.awaitIdle()
			}
			e.executor.Drain()
			e.touch(file)
			e.drained()
			e.waiting(parent)
			e.updated(files)
			if c := e.awaitPhase(parent, kinds.PhaseSucceeded); c.Status.Attempt != 1 {
				t.Errorf("attempt = %d, want 1", c.Status.Attempt)
			}
			if runs := e.runsOn(second); len(runs) != 1 {
				t.Errorf("the second step ran %d times, want once", len(runs))
			}
		})
	}
}

func TestAPluginOfUp1xThatDoesNotStartIsStartedOnce(t *testing.T) {
	for name, judged := range map[string]bool{"as the Run is judged": false, "once the Run was judged": true} {
		t.Run(name, func(t *testing.T) {
			e := newExecEnv(t)
			e.start()
			m := e.machine("m1", "")
			file := filepath.Join(t.TempDir(), "go")
			id := ""
			if judged {
				e.submit(m, "run", runOptions{inputs: map[string]any{"do": "wait", "file": file}})
				e.waitFor(file + ".started")
				id = e.submit(m, "run", runOptions{})
				e.awaitLock(id)
			}
			e.routes.refused(errors.New("it ends at once"))
			e.routes.mu.Lock()
			e.routes.gets, e.routes.unchecked = 0, new(true)
			e.routes.mu.Unlock()
			if judged {
				e.touch(file)
			} else {
				id = e.submit(m, "run", runOptions{})
			}
			c := e.awaitPhase(id, kinds.PhaseFailed)
			e.routes.mu.Lock()
			defer e.routes.mu.Unlock()
			if e.routes.gets != 1 || c.Status.Error.Reason != run.ReasonPluginNotStarted {
				t.Errorf("the plugin was started %d times, and the Run failed with %+v; want once, and why", e.routes.gets, c.Status.Error)
			}
		})
	}
}

func TestARunWhosePluginWaitsForABackoffStaysPending(t *testing.T) {
	t.Run("until that ends", func(t *testing.T) {
		e := newExecEnv(t)
		e.routes.backoff(e.clock.Now().Add(time.Minute))
		e.start()
		name := e.submit(e.machine("m1", ""), "run", runOptions{})
		time.Sleep(50 * time.Millisecond)
		if s := run.StateOf(e.get(name).Status); s != (run.State{Phase: kinds.PhasePending}) {
			t.Errorf("the Run is %+v, want it Pending", s)
		}
		// up1x is updated meanwhile.
		e.routes.replaced()
		e.clock.add(2 * time.Minute)
		time.Sleep(50 * time.Millisecond)
		e.executor.Drain()
		e.drained()
		e.updated(machineFiles())
		if c := e.awaitPhase(name, kinds.PhaseSucceeded); c.Status.Attempt != 1 {
			t.Errorf("attempt = %d, want 1", c.Status.Attempt)
		}
	})
	t.Run("without holding up a drain", func(t *testing.T) {
		files := flowFiles("")
		files["pkgs/machines/defs/crew.yaml"] = crewDefinition("do")
		e, _ := newFlowEnvOf(t, files)
		e.start()
		file := filepath.Join(t.TempDir(), "go")
		e.step("a", `{"do": "succeed"}`)
		flow := strings.TrimSuffix(strings.TrimPrefix(steps("", "one:a:do"), `{"test": `), "}")
		crew := e.objectOf("flows.example.com/Crew", "c", `{"own": {"do": "wait", "file": "`+file+`"}, "flow": `+flow+`}`)
		name := e.submit(crew, "go", runOptions{})
		e.waitFor(file + ".started")
		e.routes.backoff(e.clock.Now().Add(time.Hour))
		e.touch(file)
		e.await(name, "its second call", func(run.State) bool { return len(e.children(name)) == 2 })
		time.Sleep(50 * time.Millisecond)
		e.executor.Drain()
		e.drained()
		e.updated(files)
		e.awaitPhase(name, kinds.PhaseSucceeded)
	})
}

// backoff makes every plugin wait for its backoff until then.
func (r *routes) backoff(until time.Time) {
	r.refused(&plugin.BackoffError{Plugin: "machines", Until: until, Cause: "it ended"})
	r.mu.Lock()
	defer r.mu.Unlock()
	r.unchecked = new(true)
}
