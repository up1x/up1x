package apply_test

import (
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
)

// tidyActions are the actions of a Job whose steps one and two do what the inputs say, and
// whose finally tells how they ended, does something once one failed, and tells how the
// first of its own ended. All run the same action of the same Node, which is not idempotent.
const tidyActions = "    - name: go\n      inputs: { type: object, properties: { one: { type: string, default: succeed }, two: { type: string, default: succeed }, undo: { type: string, default: succeed } } }\n" +
	"      steps:\n" +
	"        - { name: one, target: node/box, action: notify, with: { do: \"${inputs.one}\", file: \"${self.spec.file}\" } }\n" +
	"        - { name: no, target: node/box, action: notify, when: false }\n" +
	"        - { name: two, target: node/box, action: notify, with: { do: \"${inputs.two}\", file: \"${self.spec.file}\" } }\n" +
	"      finally:\n" +
	"        - { name: undo, target: node/box, action: notify, with: { do: \"${inputs.undo}\", file: \"${self.spec.file}.undo\", args: [\"${steps.one.phase}\", \"${steps.no.phase}\", \"${steps.two.phase}\"] } }\n" +
	"        - { name: failed, target: node/box, action: notify, when: steps.one.phase == 'Failed' }\n" +
	"        - { target: node/box, action: notify, with: { args: [\"${steps.undo.phase}\"] } }\n"

// newTidyEnv is newJobEnv of tidyActions, with the file that the steps wait for.
func newTidyEnv(t *testing.T) (e *lcEnv, job object.Object, file string) {
	t.Helper()
	file = filepath.Join(t.TempDir(), "go")
	e, job = newJobEnv(t, "file: { type: string }", `{"file": "`+file+`"}`, tidyActions)
	return e, job, file
}

// begin asks for a Run of go on job with inputs, and waits until the step that waits for
// file runs.
func (e *lcEnv) begin(job object.Object, inputs map[string]any, file string) string {
	e.t.Helper()
	name, err := e.tryRequestWith(job, "go", inputs)
	if err != nil {
		e.t.Fatal(err)
	}
	e.executor.Submit(name)
	e.eventually("the step to run", func() bool { return exists(file + ".started") })
	return name
}

// cancel cancels the Run named name, and returns how it stands then.
func (e *lcEnv) cancel(name string) run.Created {
	e.t.Helper()
	c, err := e.executor.Cancel(e.t.Context(), name)
	if err != nil {
		e.t.Fatal(err)
	}
	return c
}

// toldBy returns the args of the step of the Run named parent.
func (e *lcEnv) toldBy(parent, step string) []any {
	e.t.Helper()
	for _, c := range e.childRuns(parent) {
		if c.Record.Object.Metadata.Labels[run.LabelStep] == step {
			args, _ := c.Spec.Inputs["args"].([]any)
			return args
		}
	}
	return nil
}

func TestFinallyRunsHoweverTheStepsEnded(t *testing.T) {
	t.Parallel()
	e, job, _ := newTidyEnv(t)
	for _, tt := range []struct {
		inputs, steps, message string
		phase                  kinds.Phase
		told                   []any
	}{
		{`{}`, "one Succeeded, two Succeeded, undo Succeeded, finally-3 Succeeded", "", kinds.PhaseSucceeded, []any{"Succeeded", "Skipped", "Succeeded"}},
		{
			`{"one": "fail"}`, "one Failed, undo Succeeded, failed Succeeded, finally-3 Succeeded", "step one failed: failed on purpose",
			kinds.PhaseFailed,
			[]any{"Failed", "Skipped", "Skipped"},
		},
		{`{"two": "fail"}`, "one Succeeded, two Failed, undo Succeeded, finally-3 Succeeded", "step two failed: failed on purpose; the steps that succeeded: [one]", kinds.PhaseFailed, []any{"Succeeded", "Skipped", "Failed"}},
		{`{"undo": "fail"}`, "one Succeeded, two Succeeded, undo Failed, finally-3 Succeeded", "step undo failed: failed on purpose; the steps that succeeded: [one, two]", kinds.PhaseFailed, []any{"Succeeded", "Skipped", "Succeeded"}},
		{
			`{"one": "fail", "undo": "fail"}`, "one Failed, undo Failed, failed Succeeded, finally-3 Succeeded",
			"step one failed: failed on purpose; step undo failed: failed on purpose", kinds.PhaseFailed,
			[]any{"Failed", "Skipped", "Skipped"},
		},
	} {
		c := e.runWith(job, "go", tt.inputs)
		if c.Status.Phase != tt.phase || stepsRun(c) != tt.steps {
			t.Errorf("go with %s = %s %+v after %s, want %s after %s", tt.inputs, c.Status.Phase, c.Status.Error, stepsRun(c), tt.phase, tt.steps)
			continue
		}
		if e := c.Status.Error; tt.message != "" && (e.Reason != run.ReasonCallFailed || e.Message != tt.message) {
			t.Errorf("go with %s failed with %s %q, want %q", tt.inputs, e.Reason, e.Message, tt.message)
		}
		if diff := cmp.Diff(tt.told, e.toldBy(c.Record.Object.Metadata.Name, "undo")); diff != "" {
			t.Errorf("the phases that finally reads with %s (-want +got):\n%s", tt.inputs, diff)
		}
	}
}

func TestFinallyRunsWhenTheTargetOfAStepIsGone(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "go")
	e, job := newJobEnv(t, "file: { type: string }", `{"file": "`+file+`"}`,
		"    - name: go\n      steps: [{ name: wait, target: node/box, action: notify, with: { do: wait, file: \"${self.spec.file}\" } }, { name: last, target: node/other, action: notify }]\n"+
			"      finally: [{ name: undo, target: node/box, action: notify, with: { args: [\"${steps.last.phase}\"] } }, { name: gone, target: node/other, action: notify }, { name: end, target: node/box, action: notify }]\n")
	other := e.object("Node", "other", `{}`)
	e.converge(other)
	name := e.begin(job, nil, file)
	rec, _ := e.lookup(other)
	if err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		return tx.Delete(t.Context(), other.Key(), rec.Object.Metadata.ResourceVersion)
	}); err != nil {
		t.Fatal(err)
	}
	touch(t, file)
	c := e.settled(name)
	const gone = ": its target is Node other, which does not exist"
	if c.Status.Phase != kinds.PhaseFailed || c.Status.Error.Message != "step last"+gone+"; step gone"+gone+"; the steps that succeeded: [wait]" || stepsRun(c) != "wait Succeeded, undo Succeeded, end Succeeded" {
		t.Errorf("go = %s %+v after %q, want it to fail at last, then at gone", c.Status.Phase, c.Status.Error, stepsRun(c))
	}
	if diff := cmp.Diff([]any{"Failed"}, e.toldBy(name, "undo")); diff != "" {
		t.Errorf("the phase of last (-want +got):\n%s", diff)
	}
}

func TestACancelStopsTheStepThatRunsAndRunsFinally(t *testing.T) {
	t.Parallel()
	e, job, file := newTidyEnv(t)
	name := e.begin(job, map[string]any{"one": "wait"}, file)
	if c := e.cancel(name); c.Status.Phase != kinds.PhaseRunning || !c.Status.Cancelling {
		t.Errorf("the Run is %s, cancelling %t, once it was cancelled, want it Running and cancelling", c.Status.Phase, c.Status.Cancelling)
	}
	c := e.settled(name)
	if want := "one Cancelled, undo Succeeded, finally-3 Succeeded"; c.Status.Phase != kinds.PhaseCancelled || c.Status.Cancelling || c.Status.Error.Reason != run.ReasonCancelled || stepsRun(c) != want {
		t.Fatalf("go = %s %+v after %s, want it Cancelled after %s", c.Status.Phase, c.Status.Error, stepsRun(c), want)
	}
	if diff := cmp.Diff([]any{"Cancelled", "Skipped", "Skipped"}, e.toldBy(name, "undo")); diff != "" {
		t.Errorf("the phases that finally reads (-want +got):\n%s", diff)
	}
}

func TestACancelStopsTheStepThatRunsAlsoWithoutFinally(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "go")
	e, job := newJobEnv(t, "file: { type: string }", `{"file": "`+file+`"}`,
		"    - { name: go, steps: [{ name: one, target: node/box, action: notify, with: { do: wait, file: \"${self.spec.file}\" } }, { name: two, target: node/box, action: notify }] }\n")
	name := e.begin(job, nil, file)
	e.cancel(name)
	if c := e.settled(name); c.Status.Phase != kinds.PhaseCancelled || stepsRun(c) != "one Cancelled" {
		t.Errorf("go = %s %+v after %s, want it Cancelled after one was", c.Status.Phase, c.Status.Error, stepsRun(c))
	}
}

func TestTheFirstCancelLetsFinallyEndAndTheSecondDoesNot(t *testing.T) {
	t.Parallel()
	t.Run("the first comes once the steps ended", func(t *testing.T) {
		t.Parallel()
		for one, phase := range map[string]kinds.Phase{"succeed": kinds.PhaseSucceeded, "fail": kinds.PhaseFailed} {
			e, job, file := newTidyEnv(t)
			name := e.begin(job, map[string]any{"one": one, "undo": "wait"}, file+".undo")
			if c := e.cancel(name); c.Status.Phase != kinds.PhaseRunning {
				t.Errorf("the Run is %s once it was cancelled, want it Running", c.Status.Phase)
			}
			touch(t, file+".undo")
			if c := e.settled(name); c.Status.Phase != phase || !strings.HasSuffix(stepsRun(c), "finally-3 Succeeded") || strings.Contains(stepsRun(c), "Cancelled") {
				t.Errorf("go = %s %+v after %s, want it %s after all of finally", c.Status.Phase, c.Status.Error, stepsRun(c), phase)
			}
		}
	})
	t.Run("twice", func(t *testing.T) {
		t.Parallel()
		e, job, file := newTidyEnv(t)
		name := e.begin(job, map[string]any{"one": "wait", "undo": "wait"}, file)
		e.cancel(name)
		e.eventually("finally to run", func() bool { return exists(file + ".undo.started") })
		if c := e.cancel(name); c.Status.Phase != kinds.PhaseCancelled {
			t.Errorf("the Run is %s once it was cancelled again, want Cancelled", c.Status.Phase)
		}
		children := e.childRuns(name)
		if c := e.settled(children[len(children)-1].Record.Object.Metadata.Name); c.Status.Phase != kinds.PhaseCancelled || len(e.childRuns(name)) != 2 {
			t.Errorf("the step of finally that ran is %s, of %d child Runs; want it Cancelled, and none after it", c.Status.Phase, len(e.childRuns(name)))
		}
		_, err := e.executor.Cancel(t.Context(), name)
		wantConflict(t, err, run.ReasonFinished)
	})
}

// upActions are the actions of a Job whose steps and finally converge the Dbs a, b and c, of
// which each outcome is written into its target after the step ended.
const upActions = "    - name: go\n      steps: [{ name: a, target: db/a, action: up }, { name: b, target: db/b, action: up }]\n" +
	"      finally: [{ name: c, target: db/c, action: up }]\n"

// haltedAt runs go of a Job of upActions until the step whose target is the Db named db has
// ended, and stops the kernel before it writes that outcome, so before the next step.
func haltedAt(t *testing.T, db string) (e *lcEnv, name string) {
	t.Helper()
	var armed, halted atomic.Bool
	e, stop := newStoppableEnv(t, jobFiles("", "", upActions), func(c run.Created, halt func()) {
		if armed.Load() && c.Spec.Target.Name == db && halted.CompareAndSwap(false, true) {
			halt()
		}
	})
	job := e.object("Job", "shop", `{}`)
	if _, err := e.try(apply.Request{Objects: []object.Object{e.object("Db", "a", `{}`), e.object("Db", "b", `{}`), e.object("Db", "c", `{}`), job}, SaveOnly: true}); err != nil {
		t.Fatal(err)
	}
	armed.Store(true)
	name = e.request(job, "go")
	e.eventually("the kernel to stop", halted.Load)
	stop()
	return e, name
}

func TestStepsAndFinallyGoOnAfterTheKernelStopped(t *testing.T) {
	t.Parallel()
	for _, db := range []string{"a", "c"} {
		e, name := haltedAt(t, db)
		e.restart()
		c := e.settled(name)
		if want := "a Succeeded, b Succeeded, c Succeeded"; c.Status.Phase != kinds.PhaseSucceeded || stepsRun(c) != want || len(e.childRuns(name)) != 3 {
			t.Errorf("stopped at %s, go = %s %+v after %s in %d child Runs, want it to succeed after %s in 3", db, c.Status.Phase, c.Status.Error, stepsRun(c), len(e.childRuns(name)), want)
		}
	}
}

func TestACancelBetweenTwoStepsAndAfterTheLastOne(t *testing.T) {
	t.Parallel()
	for db, want := range map[string]struct {
		phase kinds.Phase
		steps string
	}{
		"a": {kinds.PhaseCancelled, "a Succeeded, c Succeeded"},
		"b": {kinds.PhaseSucceeded, "a Succeeded, b Succeeded, c Succeeded"},
	} {
		// The next kernel goes on with a Run that was cancelled before.
		e, name := haltedAt(t, db)
		if c := e.cancel(name); c.Status.Phase != kinds.PhaseRunning || !c.Status.Cancelling {
			t.Errorf("the Run is %s, cancelling %t, once it was cancelled, want it Running and cancelling", c.Status.Phase, c.Status.Cancelling)
		}
		e.restart()
		if c := e.settled(name); c.Status.Phase != want.phase || stepsRun(c) != want.steps {
			t.Errorf("cancelled after step %s, go = %s %+v after %s, want %s after %s", db, c.Status.Phase, c.Status.Error, stepsRun(c), want.phase, want.steps)
		}
	}
}

// dies stops the kernel while a step runs, whose plugin goes with it.
func (e *lcEnv) dies() {
	e.t.Helper()
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		e.stop()
	}()
	if _, err := plugin.KillLeftovers(e.t.Context(), e.store, time.Minute); err != nil {
		e.t.Error(err)
	}
	<-stopped
}

// markCancelled writes the cancel of the Run named name into the store, or with ended the
// second one, and nothing else, as a kernel does that stops right after.
func (e *lcEnv) markCancelled(name string, ended bool) {
	e.t.Helper()
	if err := e.store.Tx(e.t.Context(), func(tx *store.Tx) error {
		c, err := run.Get(e.t.Context(), tx, name)
		if err != nil {
			return err
		}
		c.Status.Cancelling = true
		if ended {
			if err := c.Advance(run.Cancel, "", "cancelled", time.Now()); err != nil {
				return err
			}
		}
		return c.Save(e.t.Context(), tx)
	}); err != nil {
		e.t.Fatal(err)
	}
}

func TestAKernelThatStartsStopsTheStepOfACancelledRun(t *testing.T) {
	t.Parallel()
	for _, ended := range []bool{false, true} {
		file := filepath.Join(t.TempDir(), "go")
		e := newLifecycleEnvWith(t, jobFiles("", "", upActions))
		job := e.object("Job", "shop", `{}`)
		// The Db a is idempotent, so the next kernel would run its step again by itself.
		if _, err := e.try(apply.Request{Objects: []object.Object{e.object("Db", "a", `{"test": {"do": "wait", "file": "`+file+`"}}`), e.object("Db", "b", `{}`), e.object("Db", "c", `{}`), job}, SaveOnly: true}); err != nil {
			t.Fatal(err)
		}
		name := e.begin(job, nil, file)
		e.dies()
		e.markCancelled(name, ended)
		e.restart(func(o *run.ExecutorOptions) { o.Backoff = func(int) time.Duration { return time.Hour } })
		if a := e.settled(e.childRuns(name)[0].Record.Object.Metadata.Name); a.Status.Phase != kinds.PhaseCancelled {
			t.Errorf("the step that ran is %s, want Cancelled", a.Status.Phase)
		}
		want := 2
		if ended {
			want = 1
		}
		if c := e.settled(name); c.Status.Phase != kinds.PhaseCancelled || len(e.childRuns(name)) != want {
			t.Errorf("go = %s %+v after %s, want it Cancelled after %d steps", c.Status.Phase, c.Status.Error, stepsRun(c), want)
		}
	}
}

func TestFinallyWaitsForThePersonWhoSaysHowAStepEnded(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		cancelled bool
		answer    string
		phase     kinds.Phase
		steps     string
	}{
		"it did not take effect":               {false, kinds.AnswerAssumeFailed, kinds.PhaseFailed, "one Failed, undo Succeeded, failed Succeeded, finally-3 Succeeded"},
		"it did":                               {false, kinds.AnswerAssumeSucceeded, kinds.PhaseSucceeded, "one Succeeded, two Succeeded, undo Succeeded, finally-3 Succeeded"},
		"it did, and the Run is cancelled too": {true, kinds.AnswerAssumeSucceeded, kinds.PhaseCancelled, "one Succeeded, undo Succeeded, finally-3 Succeeded"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, job, file := newTidyEnv(t)
			name := e.begin(job, map[string]any{"one": "wait"}, file)
			e.dies()
			if tt.cancelled {
				e.markCancelled(name, false)
			}
			e.restart()
			one := e.childRuns(name)[0].Record.Object.Metadata.Name
			e.eventually("the step to await a person", func() bool { return run.StateOf(e.run(one).Status).Awaiting == run.AwaitingUnknown })
			if n := len(e.childRuns(name)); n != 1 {
				t.Errorf("%d child Runs before the answer, want 1", n)
			}
			if err := e.answer(one, tt.answer); err != nil {
				t.Fatal(err)
			}
			if c := e.settled(name); c.Status.Phase != tt.phase || stepsRun(c) != tt.steps {
				t.Errorf("go = %s %+v after %s, want %s after %s", c.Status.Phase, c.Status.Error, stepsRun(c), tt.phase, tt.steps)
			}
		})
	}
}

func TestAKernelThatIsAskedToStopEndsFinallyFirst(t *testing.T) {
	t.Parallel()
	e, job, file := newTidyEnv(t)
	name := e.begin(job, map[string]any{"one": "fail", "undo": "wait"}, file+".undo")
	e.executor.Drain()
	touch(t, file+".undo")
	e.eventually("the Run to end", func() bool { return e.run(name).Status.Phase.Final() })
	if c := e.run(name); c.Status.Phase != kinds.PhaseFailed || stepsRun(c) != "one Failed, undo Succeeded, failed Succeeded, finally-3 Succeeded" {
		t.Errorf("go = %s %+v after %s, want it to fail after all of finally", c.Status.Phase, c.Status.Error, stepsRun(c))
	}
}

func TestNothingOfARunThatIsRejectedOrCancelledBeforeItStartsRuns(t *testing.T) {
	t.Parallel()
	files := jobFiles("file: { type: string }", "", tidyActions)
	files["up1x.yaml"] += "---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: ask-go }\nspec:\n" +
		"  match: { kinds: [svc.example.com/Job], actions: [go] }\n  decision: require\n  require: { input: { type: approval, from: [group:owner] } }\n"
	e := newLifecycleEnvWith(t, files)
	job := e.object("Job", "shop", `{"file": "x"}`)
	e.converge(e.object("Node", "box", `{}`), job)
	rejected, cancelled := e.request(job, "go"), e.request(job, "go")
	e.reject(rejected)
	e.awaiting(cancelled)
	if c := e.cancel(cancelled); c.Status.Phase != kinds.PhaseCancelled {
		t.Errorf("the Run that awaits its approval is %s once it was cancelled, want Cancelled", c.Status.Phase)
	}
	for _, name := range []string{rejected, cancelled} {
		if n := len(e.childRuns(name)); n != 0 {
			t.Errorf("run %s made %d child Runs, want none", name, n)
		}
	}
}

func TestARetryIsRefusedOnceFinallyRan(t *testing.T) {
	t.Parallel()
	e, job := newJobEnv(t, "", `{}`,
		"    - name: go\n      inputs: { type: object, properties: { tidy: { type: boolean } } }\n"+
			"      steps: [{ name: one, target: node/box, action: notify }, { name: two, target: node/box, action: notify, with: { do: fail } }]\n"+
			"      finally: [{ name: undo, target: node/box, action: notify, when: inputs.tidy }]\n")
	// Those of finally that were skipped undid nothing.
	kept := e.runWith(job, "go", `{"tidy": false}`).Record.Object.Metadata.Name
	if c := e.wantRetried(kept, false, kinds.PhaseFailed); stepsRun(c) != "one Succeeded, two Failed" || len(e.childRuns(c.Record.Object.Metadata.Name)) != 1 {
		t.Errorf("the retry ran %s, want the step that failed alone", stepsRun(c))
	}
	old := e.runWith(job, "go", `{"tidy": true}`).Record.Object.Metadata.Name
	_, err := e.retry(old, false)
	wantConflict(t, err, run.ReasonStepChanged)
	if err == nil || !strings.Contains(err.Error(), "--from-start") {
		t.Errorf("retry = %v, want it to name --from-start", err)
	}
	if c := e.wantRetried(old, true, kinds.PhaseFailed); stepsRun(c) != "one Succeeded, two Failed, undo Succeeded" || len(e.childRuns(c.Record.Object.Metadata.Name)) != 3 {
		t.Errorf("the retry from the start ran %s, want each step again", stepsRun(c))
	}
}

// nestedFiles are the files of a Job whose step and whose finally each run the action tidy
// of a Team, which has steps and finally of its own.
func nestedFiles() map[string]string {
	files := jobFiles("file: { type: string }", "", "    - name: go\n      steps: [{ name: in, target: team/all, action: tidy, with: { file: \"${self.spec.file}\" } }, { name: after, target: node/box, action: notify }]\n"+
		"      finally: [{ name: out, target: team/all, action: tidy, with: { file: \"${self.spec.file}.out\" } }]\n")
	files["pkgs/svc/defs/team.yaml"] = strings.Replace(strings.TrimSuffix(composedKind("Team", "teams", "", ""), "  compose:\n"), "plural: teams", "plural: teams, singular: team", 1) +
		"  actions:\n    - name: tidy\n      inputs: { type: object, properties: { file: { type: string } } }\n" +
		"      steps: [{ name: hold, target: node/box, action: notify, with: { do: wait, file: \"${inputs.file}\" } }, { name: more, target: node/box, action: notify }]\n" +
		"      finally: [{ name: undo, target: node/box, action: notify, with: { do: wait, file: \"${inputs.file}.undo\" } }]\n"
	return files
}

func TestACancelReachesTheStepsBelowAStep(t *testing.T) {
	t.Parallel()
	start := func(t *testing.T) (e *lcEnv, name, file string) {
		t.Helper()
		file = filepath.Join(t.TempDir(), "go")
		e = newLifecycleEnvWith(t, nestedFiles())
		job := e.object("Job", "shop", `{"file": "`+file+`"}`)
		e.converge(e.object("Node", "box", `{}`), e.object("Team", "all", `{}`), job)
		name = e.begin(job, nil, file)
		e.cancel(name)
		e.eventually("the finally of the step", func() bool { return exists(file + ".undo.started") })
		return e, name, file
	}
	t.Run("once", func(t *testing.T) {
		t.Parallel()
		e, name, file := start(t)
		// What waits runs on however often the Executor looks at the Run.
		time.Sleep(50 * time.Millisecond)
		touch(t, file+".undo")
		touch(t, file+".out")
		touch(t, file+".out.undo")
		c := e.settled(name)
		if c.Status.Phase != kinds.PhaseCancelled || stepsRun(c) != "in Cancelled, out Succeeded" {
			t.Errorf("go = %s %+v after %s, want it Cancelled after in was and out ran", c.Status.Phase, c.Status.Error, stepsRun(c))
		}
		for i, want := range []string{"hold Cancelled, undo Succeeded", "hold Succeeded, more Succeeded, undo Succeeded"} {
			if got := stepsRun(e.run(c.Status.Calls[i].Run)); got != want {
				t.Errorf("%s ran %s, want %s", c.Status.Calls[i].ID, got, want)
			}
		}
	})
	t.Run("twice", func(t *testing.T) {
		t.Parallel()
		e, name, _ := start(t)
		if c := e.cancel(name); c.Status.Phase != kinds.PhaseCancelled {
			t.Errorf("the Run is %s once it was cancelled again, want Cancelled", c.Status.Phase)
		}
		in := e.run(e.childRuns(name)[0].Record.Object.Metadata.Name)
		if in.Status.Phase != kinds.PhaseCancelled || len(e.childRuns(name)) != 1 {
			t.Errorf("its step is %s, of %d, want it Cancelled at once, and none after it", in.Status.Phase, len(e.childRuns(name)))
		}
		undo := e.childRuns(in.Record.Object.Metadata.Name)[1]
		if c := e.settled(undo.Record.Object.Metadata.Name); c.Status.Phase != kinds.PhaseCancelled {
			t.Errorf("the finally of the step is %s, want Cancelled", c.Status.Phase)
		}
	})
}

func TestACancelledOrchestratorLetsTheFinallyOfItsStepRun(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "go")
	files := jobFiles("file: { type: string }", "", tidyActions)
	r := flowFiles()
	files["pkgs/svc/defs/flow.yaml"] = r["pkgs/svc/defs/flow.yaml"]
	files["pkgs/svc/up1x-package.yaml"] = strings.Replace(r["pkgs/svc/up1x-package.yaml"], "Flow]", "Flow, Node]", 1)
	e := newLifecycleEnvWith(t, files)
	job := e.object("Job", "shop", `{"file": "`+file+`"}`)
	flow := e.object("Flow", "f", `{"test": {"do": "orchestrate", "steps": [`+step("in", "Job", "shop", "go", `{"one": "wait", "undo": "wait"}`)+`]}}`)
	e.converge(e.object("Node", "box", `{}`), job, flow)
	name := e.request(flow, "notify")
	e.eventually("the step of the Job to run", func() bool {
		if c := e.run(name); c.Status.Phase.Final() {
			t.Fatalf("the Flow = %s %+v", c.Status.Phase, c.Status.Error)
		}
		return exists(file + ".started")
	})
	if c := e.cancel(name); c.Status.Phase != kinds.PhaseCancelled {
		t.Errorf("the Flow is %s once it was cancelled, want Cancelled", c.Status.Phase)
	}
	e.eventually("the finally of the Job", func() bool { return exists(file + ".undo.started") })
	// The Executor looks at what an orchestrator left behind again and again.
	time.Sleep(50 * time.Millisecond)
	touch(t, file+".undo")
	runs := e.runsOn(job)
	c := e.settled(runs[len(runs)-1].Record.Object.Metadata.Name)
	if want := "one Cancelled, undo Succeeded, finally-3 Succeeded"; c.Status.Phase != kinds.PhaseCancelled || stepsRun(c) != want {
		t.Errorf("go of the Job = %s %+v after %s, want it Cancelled after %s", c.Status.Phase, c.Status.Error, stepsRun(c), want)
	}
}

// changedFiles are the files of a Job whose first step waits, and whose finally cleans up
// what the spec names: a file through the Node that it names, and its child.
func changedFiles() map[string]string {
	return jobFiles("file: { type: string }, folder: { type: string }, box: { type: string, x-up1x-ref: { kind: svc.example.com/Node } }, keep: { type: boolean }, host: { type: string }",
		"    - { id: app, template: { apiVersion: svc.example.com/v1, kind: App, spec: { host: \"${self.spec.folder}\" } } }\n",
		"    - name: go\n      concurrency: none\n      steps: [{ name: pack, target: node/box, action: notify, with: { do: wait, file: \"${self.spec.file}\" } }, { name: next, target: node/box, action: notify }]\n"+
			"      finally:\n        - { name: clean, target: \"${self.spec.box}\", action: notify, when: \"!self.spec.keep\", with: { args: [\"${self.spec.folder}\", \"${steps.pack.phase}\", \"${steps.next.phase}\"] } }\n"+
			"        - { name: child, target: compose/app, action: up }\n")
}

func TestFinallyGoesByTheSpecThatWasJudged(t *testing.T) {
	t.Parallel()
	const last = "the spec of Job shop changed since the Run was judged, so it makes no more steps"
	for name, tt := range map[string]struct {
		change func(e *lcEnv, file string)
		dies   bool
		// message is what the Run fails with, and steps those that ran.
		message, steps string
	}{
		"another spec": {
			change: func(e *lcEnv, file string) {
				e.saves(`{"file": "` + file + `", "folder": "/srv/b", "box": "node/other", "keep": true}`)
			},
			message: "step next: " + last, steps: "pack Succeeded, clean Succeeded, child Succeeded",
		},
		"another spec, and the kernel dies": {
			change: func(e *lcEnv, file string) {
				e.saves(`{"file": "` + file + `", "folder": "/srv/b", "box": "node/other", "keep": true}`)
			},
			dies: true, message: "step next: " + last, steps: "pack Succeeded, clean Succeeded, child Succeeded",
		},
		"a spec that does not render": {
			change: func(e *lcEnv, file string) {
				e.saves(`{"file": "` + file + `", "folder": "/srv/b", "box": "node/other", "keep": true, "host": "${refs['app/none'].status.outputs.host}"}`)
			},
			message: "step next: Job shop does not render: the objects it reads the outputs of have none yet: app/none", steps: "pack Succeeded, clean Succeeded, child Succeeded",
		},
		"the object is gone": {
			change: func(e *lcEnv, _ string) {
				rec, _ := e.lookup(e.object("Job", "shop", `{}`))
				if err := e.store.Tx(e.t.Context(), func(tx *store.Tx) error {
					return tx.Delete(e.t.Context(), rec.Object.Key(), rec.Object.Metadata.ResourceVersion)
				}); err != nil {
					e.t.Fatal(err)
				}
			},
			message: "step next: Job shop is gone; step child: Job shop, whose child it runs on, is gone", steps: "pack Succeeded, clean Succeeded",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			file := filepath.Join(t.TempDir(), "go")
			e := newLifecycleEnvWith(t, changedFiles())
			job := e.object("Job", "shop", `{"file": "`+file+`", "folder": "/srv/a", "box": "node/box", "keep": false}`)
			if _, err := e.try(apply.Request{Objects: []object.Object{e.object("Node", "box", `{}`), e.object("Node", "other", `{}`), job}, SaveOnly: true}); err != nil {
				t.Fatal(err)
			}
			name := e.begin(job, nil, file)
			tt.change(e, file)
			if tt.dies {
				// The step ends as far as the tool goes, and a person says so.
				e.dies()
				e.restart()
				pack := e.childRuns(name)[0].Record.Object.Metadata.Name
				e.eventually("the step to await a person", func() bool { return run.StateOf(e.run(pack).Status).Awaiting == run.AwaitingUnknown })
				if err := e.answer(pack, kinds.AnswerAssumeSucceeded); err != nil {
					t.Fatal(err)
				}
			}
			touch(t, file)
			c := e.settled(name)
			if c.Status.Phase != kinds.PhaseFailed || c.Status.Error.Message != tt.message+"; the steps that succeeded: [pack]" || stepsRun(c) != tt.steps || c.Status.Judged != nil {
				t.Fatalf("go = %s %+v after %q, want it to fail with %q after %q", c.Status.Phase, c.Status.Error, stepsRun(c), tt.message, tt.steps)
			}
			if diff := cmp.Diff([]any{"/srv/a", "Succeeded", "Failed"}, e.toldBy(name, "clean")); diff != "" {
				t.Errorf("what finally cleans up (-want +got):\n%s", diff)
			}
			if app, ok := e.child("App", "app"); ok && app.Effective["host"] != "/srv/a" {
				t.Errorf("the child that finally ran on has the spec %v, want that of before", app.Effective)
			}
			for _, child := range e.childRuns(name) {
				if child.Spec.Target.Name == "other" {
					t.Error("finally ran on the Node of the new spec")
				}
			}
		})
	}
}

// saves stores the Job shop with spec, without a Run.
func (e *lcEnv) saves(spec string) {
	e.t.Helper()
	if _, err := e.try(apply.Request{Objects: []object.Object{e.object("Job", "shop", spec)}, SaveOnly: true}); err != nil {
		e.t.Fatal(err)
	}
}

func TestTheFinallyOfAStepOnAChildGoesByTheSpecThatWasJudged(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "go")
	files := jobFiles("file: { type: string }, folder: { type: string }", "    - { id: in, template: { apiVersion: svc.example.com/v1, kind: Team, spec: { folder: \"${self.spec.folder}\" } } }\n",
		"    - { name: go, concurrency: none, steps: [{ name: in, target: compose/in, action: tidy, with: { file: \"${self.spec.file}\" } }] }\n")
	files["pkgs/svc/defs/team.yaml"] = composedKind("Team", "teams", "folder: { type: string }", "    - { id: app, template: { apiVersion: svc.example.com/v1, kind: App, spec: { host: \"${self.spec.folder}\" } } }\n") +
		"  actions:\n    - name: tidy\n      inputs: { type: object, properties: { file: { type: string } } }\n" +
		"      steps: [{ name: hold, target: node/box, action: notify, with: { do: wait, file: \"${inputs.file}\" } }]\n" +
		"      finally: [{ name: undo, target: node/box, action: notify, with: { args: [\"${self.spec.folder}\"] } }, { name: child, target: compose/app, action: up }]\n"
	e := newLifecycleEnvWith(t, files)
	job := e.object("Job", "shop", `{"file": "`+file+`", "folder": "/srv/a"}`)
	e.converge(e.object("Node", "box", `{}`), job)
	name := e.begin(job, nil, file)
	e.saves(`{"file": "` + file + `", "folder": "/srv/b"}`)
	touch(t, file)
	c := e.settled(name)
	in := e.run(c.Status.Calls[0].Run)
	if want := "hold Succeeded, undo Succeeded, child Succeeded"; stepsRun(in) != want {
		t.Errorf("tidy = %s %+v after %s, want %s", in.Status.Phase, in.Status.Error, stepsRun(in), want)
	}
	if diff := cmp.Diff([]any{"/srv/a"}, e.toldBy(in.Record.Object.Metadata.Name, "undo")); diff != "" {
		t.Errorf("what finally cleans up (-want +got):\n%s", diff)
	}
}

func TestAStepThatMayFailDoesNotHideThatTheSpecChanged(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct{ finally, spec, message, steps string }{
		"another spec":                {"", `{"file": "FILE", "folder": "/srv/b"}`, "the spec of Job shop changed since the Run was judged", "pack Succeeded"},
		"another spec, with finally":  {"      finally: [{ name: undo, target: node/box, action: notify }]\n", `{"file": "FILE", "folder": "/srv/b"}`, "the spec of Job shop changed since the Run was judged", "pack Succeeded, undo Succeeded"},
		"a spec that does not render": {"      finally: [{ name: undo, target: node/box, action: notify }]\n", `{"file": "FILE", "folder": "${refs['app/none'].status.outputs.host}"}`, "Job shop does not render", "pack Succeeded, undo Succeeded"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			file := filepath.Join(t.TempDir(), "go")
			spec := strings.ReplaceAll(tt.spec, "FILE", file)
			e, job := newJobEnv(t, "file: { type: string }, folder: { type: string }", `{"file": "`+file+`", "folder": "/srv/a"}`,
				"    - name: go\n      steps: [{ name: pack, target: node/box, action: notify, with: { do: wait, file: \"${self.spec.file}\" } }, { name: next, continueOnError: true, target: node/box, action: notify }]\n"+tt.finally)
			name := e.begin(job, nil, file)
			e.saves(spec)
			touch(t, file)
			c := e.settled(name)
			if c.Status.Phase != kinds.PhaseFailed || !strings.HasPrefix(c.Status.Error.Message, "step next: "+tt.message) || stepsRun(c) != tt.steps {
				t.Errorf("go = %s %+v after %s, want it to fail with %q after %s", c.Status.Phase, c.Status.Error, stepsRun(c), tt.message, tt.steps)
			}
		})
	}
}
