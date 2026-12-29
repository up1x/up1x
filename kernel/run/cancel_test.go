package run_test

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/store"
)

// newDeafFlowEnv is newFlowEnv whose plugin never sees action/cancel, as though its
// answers always come first, and whose Steps wait for an approval.
func newDeafFlowEnv(t *testing.T) *execEnv {
	t.Helper()
	return newExecEnvWith(t, execSetup{
		files: flowFiles("policies: [{ name: asks, kind: Step, action: do, approve: owner }]\n"), kinds: []string{"Step", "Flow"}, actions: []string{"do", "look", "run"},
		permissions: []string{"runs:create:flows.example.com/Step"}, config: map[string]any{"calls": []any{"Flow"}, "ignoreCancel": true},
		cancelGrace: time.Second,
	})
}

func TestACancelBetweenTheOutcomeOfAnInvokeAndItsEndStopsTheRun(t *testing.T) {
	t.Parallel()
	t.Run("an orchestrator that waits", func(t *testing.T) {
		t.Parallel()
		e := newDeafFlowEnv(t)
		e.start()
		e.step("b", `{"do": "succeed"}`)
		parent := e.submit(e.objectOf("flows.example.com/Flow", "f", steps("", "one:b:do")), "run", runOptions{})
		e.waiting(parent)
		child := e.children(parent)[0].Record.Object.Metadata.Name
		e.awaitPhase(child, kinds.PhaseAwaitingInput)
		inst, err := e.plugins.Get(t.Context(), "machines")
		if err != nil {
			t.Fatal(err)
		}
		defer e.invoker.Rebind(parent, inst, 1)()
		if _, err := e.executor.Cancel(t.Context(), parent); err != nil {
			t.Fatal(err)
		}
		if c := e.get(parent); c.Status.Phase != kinds.PhaseCancelled {
			t.Errorf("the Run is %s once it was cancelled, want Cancelled", c.Status.Phase)
		}
		e.awaitPhase(child, kinds.PhaseCancelled)
		if n := len(e.children(parent)); n != 1 {
			t.Errorf("the Run made %d children, want 1", n)
		}
	})
	t.Run("a Run between two attempts", func(t *testing.T) {
		t.Parallel()
		e := newExecEnv(t)
		e.start()
		name := e.submit(e.machine("m1", ""), "read", runOptions{inputs: map[string]any{"do": "crash"}})
		e.await(name, "at its second attempt", func(run.State) bool { return e.get(name).Status.Attempt == 2 })
		inst, err := e.plugins.Get(t.Context(), "machines")
		for deadline := time.Now().Add(patience); err != nil; inst, err = e.plugins.Get(t.Context(), "machines") {
			if time.Now().After(deadline) {
				t.Fatal(err)
			}
			time.Sleep(10 * time.Millisecond)
		}
		defer e.invoker.Rebind(name, inst, 1)()
		if _, err := e.executor.Cancel(t.Context(), name); err != nil {
			t.Fatal(err)
		}
		if c := e.get(name); c.Status.Phase != kinds.PhaseCancelled {
			t.Errorf("the Run is %s once it was cancelled, want Cancelled", c.Status.Phase)
		}
	})
}

func TestTheInvokeKnowsOfACancelAsSoonAsItIsTaken(t *testing.T) {
	t.Parallel()
	e := newExecEnv(t)
	e.start()
	m := e.machine("m1", "")
	for range 10 {
		hold := filepath.Join(t.TempDir(), "go")
		name := e.submit(m, "run", runOptions{inputs: map[string]any{"do": "succeed", "holdAnswer": hold}})
		e.waitFor(hold + ".started")
		if _, err := e.executor.Cancel(t.Context(), name); err != nil {
			t.Fatal(err)
		}
		if !e.invoker.Cancelling(name) {
			t.Error("the invoke does not know that its Run is cancelled")
		}
		e.touch(hold)
		e.awaitPhase(name, kinds.PhaseSucceeded)
	}
}

func TestTheAnswerToAnInvokeThatWasCancelledEndsTheRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		action string
		inputs map[string]any
		want   kinds.Phase
	}{
		{"it asks for an Input", "read", map[string]any{"do": "ask", "input": map[string]any{"type": "text", "prompt": "which?"}}, kinds.PhaseCancelled},
		{"it failed and may be tried again", "read", map[string]any{"do": "fail", "reason": "Busy", "retryable": true}, kinds.PhaseCancelled},
		{"it failed for good", "read", map[string]any{"do": "fail", "reason": "Broken"}, kinds.PhaseFailed},
		{"it succeeded", "read", map[string]any{"do": "succeed"}, kinds.PhaseSucceeded},
		{"it succeeded at what cannot run again by itself", "run", map[string]any{"do": "succeed"}, kinds.PhaseSucceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newExecEnvWith(t, execSetup{config: map[string]any{"ignoreCancel": true}})
			e.start()
			hold := filepath.Join(t.TempDir(), "go")
			tc.inputs["holdAnswer"] = hold
			name := e.submit(e.machine("m1", ""), tc.action, runOptions{inputs: tc.inputs})
			e.waitFor(hold + ".started")
			if _, err := e.executor.Cancel(t.Context(), name); err != nil {
				t.Fatal(err)
			}
			for !e.invoker.Cancelling(name) {
				time.Sleep(time.Millisecond)
			}
			e.touch(hold)
			c := e.await(name, "ended", func(s run.State) bool { return s.Phase.Final() || e.get(name).Status.Attempt > 1 })
			if c.Status.Phase != tc.want || c.Status.Attempt != 1 {
				t.Errorf("the Run is %s at attempt %d (%+v), want %s at 1", c.Status.Phase, c.Status.Attempt, c.Status.Error, tc.want)
			}
		})
	}
	t.Run("an orchestrator waits", func(t *testing.T) {
		t.Parallel()
		e := newDeafFlowEnv(t)
		e.start()
		e.step("b", `{"do": "succeed"}`)
		hold := filepath.Join(t.TempDir(), "go")
		parent := e.submit(e.objectOf("flows.example.com/Flow", "f", steps(`"holdAnswer": "`+hold+`"`, "one:b:do")), "run", runOptions{})
		e.waitFor(hold + ".started")
		child := e.children(parent)[0].Record.Object.Metadata.Name
		e.awaitPhase(child, kinds.PhaseAwaitingInput)
		if _, err := e.executor.Cancel(t.Context(), parent); err != nil {
			t.Fatal(err)
		}
		for !e.invoker.Cancelling(parent) {
			time.Sleep(time.Millisecond)
		}
		e.touch(hold)
		c := e.await(parent, "ended", func(s run.State) bool { return s.Phase.Final() || e.get(parent).Status.Attempt > 1 })
		if c.Status.Phase != kinds.PhaseCancelled || c.Status.Attempt != 1 {
			t.Fatalf("the Run is %s at attempt %d, want Cancelled at 1", c.Status.Phase, c.Status.Attempt)
		}
		e.awaitPhase(child, kinds.PhaseCancelled)
		if n := len(e.children(parent)); n != 1 {
			t.Errorf("the Run made %d children, want 1", n)
		}
	})
}

func TestACancelledRunThatHadToBeKilledDoesNotRunAgain(t *testing.T) {
	t.Parallel()
	for action, want := range map[string]kinds.Phase{
		"run":   kinds.PhaseAwaitingInput,
		"apply": kinds.PhaseAwaitingInput, // idempotent
		"read":  kinds.PhaseCancelled,
	} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			e := newExecEnvWith(t, execSetup{config: map[string]any{"ignoreCancel": true}, cancelGrace: 300 * time.Millisecond})
			e.start()
			file := filepath.Join(t.TempDir(), "never")
			name := e.submit(e.machine("m1", ""), action, runOptions{inputs: map[string]any{"do": "wait", "file": file}})
			e.killedOnceCancelled(name, file, want)
		})
	}
	t.Run("an orchestrator", func(t *testing.T) {
		t.Parallel()
		e := newDeafFlowEnv(t)
		e.start()
		file := filepath.Join(t.TempDir(), "never")
		// What it calls writes, and so does it.
		e.step("b", `{"do": "succeed"}`)
		f := e.objectOf("flows.example.com/Flow", "f", `{"test": {"do": "wait", "file": "`+file+`", "steps": [{"id": "one", "target": {"apiVersion": "flows.example.com/v1", "kind": "Step", "name": "b"}, "action": "do"}]}}`)
		e.killedOnceCancelled(e.submit(f, "run", runOptions{}), file, kinds.PhaseAwaitingInput)
	})
}

// killedOnceCancelled cancels the Run named name, whose plugin waits for file and has to
// be killed, and checks that it is then in the phase want and never invoked again.
func (e *execEnv) killedOnceCancelled(name, file string, want kinds.Phase) {
	e.t.Helper()
	e.waitFor(file + ".started")
	if err := os.Remove(file + ".started"); err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.executor.Cancel(e.t.Context(), name); err != nil {
		e.t.Fatal(err)
	}
	e.await(name, "not Running at its first attempt", func(s run.State) bool {
		return s.Phase != kinds.PhaseRunning || e.get(name).Status.Attempt > 1
	})
	e.clock.add(time.Hour)
	e.awaitIdle()
	c := e.get(name)
	if c.Status.Phase != want || c.Status.Attempt != 1 {
		e.t.Errorf("the Run is %s at attempt %d (%+v), want %s at 1", c.Status.Phase, c.Status.Attempt, c.Status.Error, want)
	}
	if want == kinds.PhaseAwaitingInput && run.StateOf(c.Status).Awaiting != run.AwaitingUnknown {
		e.t.Errorf("the Run awaits %s, want what became of it", run.StateOf(c.Status).Awaiting)
	}
	if _, err := os.Stat(file + ".started"); err == nil {
		e.t.Error("the plugin was asked again")
	}
}

// leave is a Stop that leaves the Run to its invoke.
func leave(*store.Tx, int) error { return nil }

func TestARunCancelledBeforeItsPluginIsAskedNeverRuns(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"run", "read"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			var e *invokeEnv
			var name string
			var once sync.Once
			// The Invoker reads the clock for the deadline, after it took the Run and
			// before it asks the plugin.
			e = newInvokeEnv(t, invokeOptions{now: func() time.Time {
				if name != "" && e.invoker.Invoking(name) {
					once.Do(func() {
						if err := e.invoker.Stop(t.Context(), name, leave); err != nil {
							t.Error(err)
						}
					})
				}
				return time.Now()
			}})
			file := filepath.Join(t.TempDir(), "effect")
			name = e.start(e.object("Widget", "w"), action, map[string]any{"do": "flaky", "file": file})
			c := e.invoke(name)
			wantPhase(t, c, kinds.PhaseCancelled, "")
			if _, err := os.Stat(file); err == nil {
				t.Error("the action ran")
			}
			if e.invoker.HasMask(name) {
				t.Error("the Run kept its mask")
			}
		})
	}
}

// cancelledWhileAnswering invokes the Run that run starts, whose plugin does what inputs
// say, and cancels it before the plugin, which never hears of it, answers.
func (e *invokeEnv) cancelledWhileAnswering(w store.Record, action string, inputs map[string]any) run.Created {
	e.t.Helper()
	hold := filepath.Join(e.t.TempDir(), "go")
	inputs["holdAnswer"] = hold
	name := e.start(w, action, inputs)
	done := make(chan run.Created, 1)
	go func() { done <- e.invoke(name) }()
	awaitFile(e.t, hold+".started")
	if err := e.invoker.Stop(e.t.Context(), name, leave); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(hold, nil, 0o600); err != nil {
		e.t.Fatal(err)
	}
	return <-done
}

func TestACancelledRunWhoseOutcomeCannotBeKeptDoesNotRunAgain(t *testing.T) {
	t.Parallel()
	t.Run("without the key of the store", func(t *testing.T) {
		t.Parallel()
		notDir := filepath.Join(t.TempDir(), "file")
		if err := os.WriteFile(notDir, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		e := newInvokeEnv(t, invokeOptions{
			files: sensitiveFiles(), actions: []string{"run", "once"}, config: map[string]any{"ignoreCancel": true},
			secrets: func(s *store.Store) run.SecretValues {
				return secret.New(secret.Options{Store: s, Dir: notDir, Keyring: secret.NoKeyring{}})
			},
		})
		c := e.cancelledWhileAnswering(e.object("Widget", "w"), "run", map[string]any{"outputs": map[string]any{"token": "cancelled-output-1"}})
		e.unknownInput(c)
		if c.Status.Attempt != 1 {
			t.Errorf("attempt = %d, want 1", c.Status.Attempt)
		}
	})
	t.Run("in a store that fails", func(t *testing.T) {
		t.Parallel()
		e := newInvokeEnv(t, invokeOptions{
			files: sensitiveFiles(), actions: []string{"run", "once"}, config: map[string]any{"ignoreCancel": true},
			secrets: func(s *store.Store) run.SecretValues {
				return secret.New(secret.Options{Store: s, Dir: t.TempDir(), Keyring: secret.NoKeyring{}})
			},
		})
		db, err := sql.Open("sqlite", filepath.Join(e.store.Workspace(), "store.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = db.Close() }()
		if _, err := db.ExecContext(t.Context(), `CREATE TRIGGER refuse_values BEFORE INSERT ON secret_values
			BEGIN SELECT RAISE(ABORT, 'injected failure'); END`); err != nil {
			t.Fatal(err)
		}
		c := e.cancelledWhileAnswering(e.object("Widget", "w"), "run", map[string]any{
			"do": "ask", "input": map[string]any{"type": "text", "prompt": "which?"}, "outputs": map[string]any{"token": "cancelled-output-2"},
		})
		e.unknownInput(c)
		if c.Status.Attempt != 1 {
			t.Errorf("attempt = %d, want 1", c.Status.Attempt)
		}
		// What the plugin asked for before is answered no more.
		page, err := e.store.List(t.Context(), store.ListOptions{APIVersion: kinds.APIVersion, Kind: kinds.Input})
		if err != nil || len(page.Items) != 2 {
			t.Fatalf("Inputs = %d, %v; want the one of the plugin and the one about the outcome", len(page.Items), err)
		}
		pending := 0
		for _, rec := range page.Items {
			if rec.Object.Status["phase"] == string(kinds.InputPending) {
				pending++
			}
		}
		if pending != 1 {
			t.Errorf("%d Inputs are Pending, want the one about the outcome alone", pending)
		}
	})
}

// cancelling is the Secrets of a Run that is cancelled as soon as one is read.
type cancelling struct {
	run.SecretValues
	cancel func()
}

func (c cancelling) Read(ctx context.Context, key object.Key, k string) (secret.Value, error) {
	c.cancel()
	return c.SecretValues.Read(ctx, key, k)
}

func TestARunThatIsCancelledMakesNoRunThatResolvesASecret(t *testing.T) {
	t.Parallel()
	var e *sourceEnv
	var name string
	// The plugin never sees action/cancel, so it always hears of the refusal.
	e = newSourceEnvWith(t, "", map[string]any{"ignoreCancel": true}, func(v run.SecretValues) run.SecretValues {
		return cancelling{v, func() {
			if err := e.invoker.Stop(t.Context(), name, leave); err != nil {
				t.Error(err)
			}
		}}
	})
	w := e.sourceWorld()
	name = e.start(w, "run", map[string]any{"do": "secret", "refs": []any{ref("vaulted", "value")}})
	c := e.invoke(name)
	wantPhase(t, c, kinds.PhaseFailed, run.ReasonParentEnding)
	if c.Status.Attempt != 1 {
		t.Errorf("attempt = %d, want 1", c.Status.Attempt)
	}
	if calls := e.secretCalls(name); len(calls) != 1 || calls[0].Refused != run.ReasonParentEnding {
		t.Errorf("calls = %+v, want one refused with %s", calls, run.ReasonParentEnding)
	}
	if n := len(e.runsWith(map[string]string{run.LabelResolvesFor: name})); n != 0 {
		t.Errorf("%d child Runs, want none", n)
	}
}

// timedOutAndCancelled returns the Run of an action that stopped at its timeout, as inputs
// say, and that was cancelled before its plugin said so.
func timedOutAndCancelled(t *testing.T, e *invokeEnv, inputs map[string]any) run.Created {
	t.Helper()
	hold := filepath.Join(t.TempDir(), "go")
	inputs["holdAnswer"] = hold
	name := e.start(e.object("Widget", "w"), "slow", inputs)
	done := make(chan run.Created, 1)
	go func() { done <- e.invoke(name) }()
	// The action stopped at its timeout of 1s, which its plugin says only later.
	awaitFile(t, hold+".started")
	for deadline := time.Now().Add(patience); !e.invoker.Cancelling(name); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the kernel does not stop the action at its timeout")
		}
	}
	if err := e.invoker.Stop(t.Context(), name, leave); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hold, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return <-done
}

func TestARunThatTimedOutStaysUnknownWhenItIsCancelledToo(t *testing.T) {
	t.Parallel()
	e := newInvokeEnv(t, invokeOptions{})
	c := timedOutAndCancelled(t, e, map[string]any{"do": "wait", "file": filepath.Join(t.TempDir(), "never")})
	e.unknownInput(c)
	if c.Status.Attempt != 1 {
		t.Errorf("attempt = %d, want 1", c.Status.Attempt)
	}
}

func TestARunThatIsCancelledAsItRunsOutOfTimeIsCancelledOnceItSurelyEnded(t *testing.T) {
	t.Parallel()
	c := timedOutAndCancelled(t, newInvokeEnv(t, invokeOptions{}), map[string]any{"do": "hang", "ended": true})
	wantPhase(t, c, kinds.PhaseCancelled, "")
}

func TestACancelThatMeetsAnInvokeThatCannotStartIsKept(t *testing.T) {
	t.Parallel()
	var e *invokeEnv
	var name string
	var once sync.Once
	ready, fail := make(chan struct{}), make(chan struct{})
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	// The invoke gets ready until the cancel is under way, and then fails, as its
	// context ends.
	e = newInvokeEnv(t, invokeOptions{now: func() time.Time {
		if name != "" && e.invoker.Invoking(name) {
			once.Do(func() {
				close(ready)
				<-fail
				stop()
			})
		}
		return time.Now()
	}})
	name = e.start(e.object("Widget", "w"), "run", map[string]any{"do": "succeed"})
	done := make(chan error, 1)
	go func() {
		_, err := e.invoker.Invoke(ctx, name)
		done <- err
	}()
	<-ready
	err := e.invoker.Stop(t.Context(), name, func(*store.Tx, int) error {
		close(fail)
		for deadline := time.Now().Add(patience); e.invoker.Invoking(name); time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Error("the invoke does not end")
				return nil
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Errorf("Invoke: %v, want the Run ended", err)
	}
	wantPhase(t, e.get(name), kinds.PhaseCancelled, "")
}

func TestACancelIsNotLeftToAnInvokeThatHasEnded(t *testing.T) {
	t.Parallel()
	e := newInvokeEnv(t, invokeOptions{})
	name := e.start(e.object("Widget", "w"), "run", map[string]any{"do": "succeed"})
	inst, err := e.plugins.Get(t.Context(), "widgets")
	if err != nil {
		t.Fatal(err)
	}
	defer e.invoker.Rebind(name, inst, 1)()
	e.invoker.LetGo(name)
	left := -1
	if err := e.invoker.Stop(t.Context(), name, func(_ *store.Tx, attempt int) error {
		left = attempt
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Errorf("the cancel is left to the invoke of attempt %d, which has ended", left)
	}
}
