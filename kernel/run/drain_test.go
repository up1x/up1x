package run_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/run"
)

// drained waits until the Executor, which drains, has ended by itself.
func (e *execEnv) drained() {
	e.t.Helper()
	for deadline := time.Now().Add(patience); ; {
		select {
		case <-e.ended:
			e.stop()
			return
		case <-time.After(5 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			e.t.Fatal("the Executor that drains does not end")
		}
	}
}

// waitFor moves the clock on until file is there.
func (e *execEnv) waitFor(file string) {
	e.t.Helper()
	for deadline := time.Now().Add(patience); ; time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(file); err == nil {
			return
		}
		e.clock.add(5 * time.Millisecond)
		if time.Now().After(deadline) {
			e.t.Fatalf("%s is not written", file)
		}
	}
}

func (e *execEnv) touch(file string) {
	e.t.Helper()
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		e.t.Fatal(err)
	}
}

func TestADrainEndsWithTheRunThatIsRunningAndLeavesTheOthersToTheNextKernel(t *testing.T) {
	e := newExecEnv(t)
	e.start()
	file := filepath.Join(t.TempDir(), "go")
	m := e.machine("m1", "")
	running := e.submit(m, "run", runOptions{inputs: map[string]any{"do": "wait", "file": file}})
	e.waitFor(file + ".started")
	next := e.submit(m, "run", runOptions{})
	e.awaitLock(next)
	e.executor.Drain()
	// Nothing holds this one up but the drain.
	late := e.submit(e.machine("m2", ""), "run", runOptions{})
	select {
	case <-e.ended:
		t.Fatal("the Executor ended with a Run Running")
	case <-time.After(100 * time.Millisecond):
	}
	// Work that keeps coming, as from the Triggers of a busy server, holds up
	// nothing either.
	go func(x *run.Executor, ended <-chan struct{}) {
		for {
			select {
			case <-ended:
				return
			default:
				x.Submit(late)
			}
		}
	}(e.executor, e.ended)
	e.touch(file)
	e.drained()
	if c := e.get(running); c.Status.Phase != kinds.PhaseSucceeded || c.Status.Attempt != 1 {
		t.Errorf("the Run that was Running is %s at attempt %d, want Succeeded at 1", c.Status.Phase, c.Status.Attempt)
	}
	for _, name := range []string{next, late} {
		if c := e.get(name); c.Status.Phase != kinds.PhasePending || e.ran(name) {
			t.Errorf("a Run that waited is %s %v, want it Pending as it was", c.Status.Phase, e.phases(name))
		}
	}
	e.restart()
	for _, name := range []string{next, late} {
		if c := e.awaitPhase(name, kinds.PhaseSucceeded); c.Status.Attempt != 1 {
			t.Errorf("the next kernel ran it at attempt %d, want 1: %v", c.Status.Attempt, e.phases(name))
		}
	}
}

func TestADrainDoesNotWaitForAPluginThatPlansARunThatWaits(t *testing.T) {
	e := newExecEnv(t)
	e.start()
	dir := t.TempDir()
	plan := filepath.Join(dir, "plan")
	e.touch(plan)
	// The approval of the Run is about the plan of its plugin, which takes its time.
	name := e.submit(e.machine("m1", ""), "diffed", runOptions{inputs: map[string]any{"do": "savedplan", "file": plan, "wait": filepath.Join(dir, "go")}})
	e.waitFor(filepath.Join(dir, "go.started"))
	e.executor.Drain()
	e.drained()
	if s := run.StateOf(e.get(name).Status); s.Phase != kinds.PhasePending || s.Condition != "" {
		t.Errorf("the Run is %+v, want it not judged yet", s)
	}
	e.touch(filepath.Join(dir, "go"))
	e.restart()
	e.awaitPhase(name, kinds.PhaseAwaitingInput)
}

func TestADrainThatBeginsRightBeforeARunIsJudgedEndsThat(t *testing.T) {
	e := newExecEnv(t)
	dir := t.TempDir()
	plan := filepath.Join(dir, "plan")
	e.touch(plan)
	name := e.submit(e.machine("m1", ""), "diffed", runOptions{inputs: map[string]any{"do": "savedplan", "file": plan, "wait": filepath.Join(dir, "go")}})
	e.executor.Drain()
	judged := make(chan error, 1)
	go func() { judged <- e.executor.JudgeUntilDrain(t.Context(), name, false) }()
	select {
	case err := <-judged:
		if s := run.StateOf(e.get(name).Status); err != nil || s.Phase != kinds.PhasePending || s.Condition != "" {
			t.Errorf("the Run is %+v (%v), want it not judged yet", s, err)
		}
	case <-time.After(10 * time.Second):
		e.touch(filepath.Join(dir, "go"))
		t.Error("the drain waits for the plan of a Run that nothing waits for")
	}
}

func TestTheTimeUntilTheNextKernelIsNoWaitForALease(t *testing.T) {
	e := newExecEnv(t)
	e.start()
	file := filepath.Join(t.TempDir(), "go")
	m := e.machine("m1", "")
	e.submit(m, "run", runOptions{inputs: map[string]any{"do": "wait", "file": file}})
	e.waitFor(file + ".started")
	queue := []string{e.submit(m, "run", runOptions{}), e.submit(m, "run", runOptions{})}
	for _, name := range queue {
		e.awaitLock(name)
	}
	e.executor.Drain()
	e.touch(file)
	e.drained()
	e.clock.add(2 * run.DefaultLockWait)
	e.restart()
	for _, name := range queue {
		e.awaitPhase(name, kinds.PhaseSucceeded)
	}
}

func TestADrainDoesNotWaitForARunThatCannotGoOnUntilAnApply(t *testing.T) {
	e := newExecEnv(t)
	e.start()
	file := filepath.Join(t.TempDir(), "go")
	name := e.submit(e.machine("m1", ""), "apply", runOptions{inputs: map[string]any{"do": "wait", "file": file}})
	e.waitFor(file + ".started")
	// The kernel dies with the plugin, and the files change before the next one.
	inst, err := e.plugins.Get(t.Context(), "machines")
	if err != nil {
		t.Fatal(err)
	}
	inst.Kill("the kernel dies")
	<-inst.Gone()
	e.stop()
	e.unloaded.Store(true)
	e.restart()
	e.awaitPhase(name, kinds.PhaseRunning)
	e.clock.add(time.Minute) // Past its backoff.
	e.executor.Drain()
	e.drained()
	if c := e.get(name); c.Status.Phase != kinds.PhaseRunning {
		t.Errorf("the Run is %s %+v, want it left as it was", c.Status.Phase, c.Status.Error)
	}
}

func TestADrainLeavesAnOrchestratorThatWaitsToTheNextKernel(t *testing.T) {
	t.Run("while its child is Running", func(t *testing.T) {
		e, a := newFlowEnv(t, "")
		e.start()
		file := filepath.Join(t.TempDir(), "go")
		first := e.step("a", `{"do": "wait", "file": "`+file+`"}`)
		second := e.step("b", `{"do": "succeed"}`)
		parent := e.submit(e.mustFlow(a, steps("", "one:a:do", "two:b:do")), "run", runOptions{})
		e.waitFor(file + ".started")
		e.waiting(parent)
		e.executor.Drain()
		e.touch(file)
		e.drained()
		if runs := e.runsOn(first); len(runs) != 1 || runs[0].Status.Phase != kinds.PhaseSucceeded {
			t.Errorf("the child that was Running is %+v, want it Succeeded", runs)
		}
		e.waiting(parent)
		if runs := e.runsOn(second); len(runs) != 0 {
			t.Errorf("the orchestrator went on to %+v while the kernel stopped", runs)
		}
		e.restart()
		if c := e.awaitPhase(parent, kinds.PhaseSucceeded); c.Status.Attempt != 1 {
			t.Errorf("attempt = %d, want 1: nothing of it was invoked when the kernel stopped", c.Status.Attempt)
		}
		if ones, twos := e.runsOn(first), e.runsOn(second); len(ones) != 1 || len(twos) != 1 {
			t.Errorf("the steps ran %d and %d times, want once each", len(ones), len(twos))
		}
	})
	t.Run("asked right before it goes on", func(t *testing.T) {
		e, a := newFlowEnv(t, "")
		e.start()
		file := filepath.Join(t.TempDir(), "go")
		e.step("a", `{"do": "wait", "file": "`+file+`"}`)
		second := e.step("b", `{"do": "succeed"}`)
		parent := e.submit(e.mustFlow(a, steps("", "one:a:do", "two:b:do")), "run", runOptions{})
		e.waitFor(file + ".started")
		e.waiting(parent)
		e.executor.Drain()
		e.touch(file)
		e.drained()
		// As an Executor does that looked whether it drains just before Drain.
		if err := e.executor.Resume(t.Context(), parent); err != nil {
			t.Fatal(err)
		}
		if s := run.StateOf(e.get(parent).Status); s.Condition != run.WaitingForChildren {
			t.Errorf("the orchestrator is %+v, want it to wait for the next kernel", s)
		}
		if runs := e.runsOn(second); len(runs) != 0 {
			t.Errorf("the orchestrator went on to %+v while the kernel stopped", runs)
		}
		e.restart()
		if c := e.awaitPhase(parent, kinds.PhaseSucceeded); c.Status.Attempt != 1 {
			t.Errorf("attempt = %d, want 1: nothing of it was invoked when the kernel stopped", c.Status.Attempt)
		}
		if runs := e.runsOn(second); len(runs) != 1 {
			t.Errorf("the second step ran %d times, want once", len(runs))
		}
	})
	t.Run("while its child awaits an approval", func(t *testing.T) {
		e, a := newFlowEnv(t, "---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: ask }\nspec:\n"+
			"  match: { kinds: [flows.example.com/Step], actions: [do] }\n  decision: require\n  require: { input: { type: approval, from: [group:owner] } }\n")
		e.start()
		e.step("a", `{"do": "succeed"}`)
		parent := e.submit(e.mustFlow(a, steps("", "one:a:do")), "run", runOptions{})
		e.waiting(parent)
		child := e.children(parent)[0].Record.Object.Metadata.Name
		e.awaitPhase(child, kinds.PhaseAwaitingInput)
		e.executor.Drain()
		e.drained()
		e.waiting(parent)
		e.restart()
		e.approve(child)
		if c := e.awaitPhase(parent, kinds.PhaseSucceeded); c.Status.Attempt != 1 {
			t.Errorf("attempt = %d, want 1: nothing of it was invoked when the kernel stopped", c.Status.Attempt)
		}
	})
}

func TestADrainRunsWhatARunThatIsRunningWaitsFor(t *testing.T) {
	t.Run("the calls of a Composition, with those of an orchestrator in it", func(t *testing.T) {
		files := flowFiles("")
		files["pkgs/machines/defs/crew.yaml"] = crewDefinition("do")
		e, _ := newFlowEnvOf(t, files)
		e.start()
		file := filepath.Join(t.TempDir(), "go")
		last := e.step("a", `{"do": "succeed"}`)
		flow := strings.TrimSuffix(strings.TrimPrefix(steps("", "one:a:do"), `{"test": `), "}")
		crew := e.objectOf("flows.example.com/Crew", "c", `{"own": {"do": "wait", "file": "`+file+`"}, "flow": `+flow+`}`)
		name := e.submit(crew, "go", runOptions{})
		e.waitFor(file + ".started")
		e.executor.Drain()
		e.touch(file)
		e.drained()
		if c := e.get(name); c.Status.Phase != kinds.PhaseSucceeded {
			t.Errorf("the Run on the Composition is %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
		}
		if runs := e.runsOn(last); len(runs) != 1 || runs[0].Status.Phase != kinds.PhaseSucceeded {
			t.Errorf("the step of the orchestrator is %+v, want it Succeeded", runs)
		}
	})
	t.Run("the child that an invoke waits for", func(t *testing.T) {
		e := newCreateEnv(t, mayCreate, nil)
		web, busy, effect := e.machine("web", ""), filepath.Join(t.TempDir(), "busy"), filepath.Join(t.TempDir(), "effect")
		first := e.submit(web, "run", runOptions{inputs: map[string]any{"do": "wait", "file": busy}})
		e.waitFor(busy + ".started")
		// The invoke ends once its child, which waits until web is free, took effect.
		child := map[string]any{"target": webRef(), "action": "run", "inputs": map[string]any{"do": "flaky", "file": effect}}
		parent := e.submit(e.machine("host", ""), "run", runOptions{inputs: map[string]any{"do": "create", "create": child, "wait": effect}})
		e.awaitPhase(parent, kinds.PhaseRunning)
		e.eventuallyMade(parent)
		e.executor.Drain()
		e.touch(busy)
		e.drained()
		for _, name := range []string{first, parent, e.children(parent)[0].Record.Object.Metadata.Name} {
			if c := e.get(name); c.Status.Phase != kinds.PhaseSucceeded {
				t.Errorf("a Run is %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
			}
		}
	})
}
