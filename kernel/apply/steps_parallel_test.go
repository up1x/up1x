package apply_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
)

// again are the traits of an action whose steps may run again, though exec of a Node does not
// say so itself.
const again = "      traits: { reversibility: reversible, idempotent: true }\n"

// openJobFiles are jobFiles without children, with the Node of openNode, whose Job has a
// field dir for the files that its steps wait for.
func openJobFiles(actions string) map[string]string {
	return openNode(jobFiles("dir: { type: string }", "", actions))
}

// newDirEnv is newJobEnv of openJobFiles, with the folder dir of the Job.
func newDirEnv(t *testing.T, actions string) (e *lcEnv, job object.Object, dir string) {
	t.Helper()
	dir = t.TempDir()
	e = newLifecycleEnvWith(t, openJobFiles(actions))
	job = e.object("Job", "shop", `{"dir": "`+dir+`"}`)
	e.converge(e.object("Node", "box", `{}`), job)
	return e, job, dir
}

// holds returns what follows the name of a step that runs action of box until the file name
// is in the folder of the Job.
func holds(name, action string) string {
	return fmt.Sprintf(", target: node/box, action: %s, with: { do: wait, file: \"${self.spec.dir}/%s\" }", action, name)
}

// flaky returns what follows the name of a step that fails until it ran n times.
func flaky(name string, n int) string {
	return fmt.Sprintf(", target: node/box, action: exec, with: { do: flaky, file: \"${self.spec.dir}/%s\", succeedAt: %d }", name, n)
}

// start asks for go of job and returns the name of the Run.
func (e *lcEnv) start(job object.Object) string {
	e.t.Helper()
	return e.request(job, "go")
}

// begun waits until the steps that wait for files in dir run.
func (e *lcEnv) begun(dir string, files ...string) {
	e.t.Helper()
	for _, f := range files {
		e.eventually("the step "+f+" to run", func() bool { return exists(filepath.Join(dir, f+".started")) })
	}
}

// keys returns the keys of the child Runs of the Run named parent, without its name, each
// with its phase, in the order they were made.
func (e *lcEnv) keys(parent string) string {
	e.t.Helper()
	var out []string
	for _, c := range e.childRuns(parent) {
		out = append(out, strings.TrimPrefix(c.Spec.IdempotencyKey, parent+"/")+" "+string(c.Status.Phase))
	}
	return strings.Join(out, ", ")
}

func TestStepsOfParallelRunSideBySideAndTheNextItemWaitsForAll(t *testing.T) {
	t.Parallel()
	e, job, dir := newDirEnv(t, "    - name: go\n      steps:\n"+
		"        - parallel:\n            - { name: a"+holds("a", "notify")+" }\n            - { name: b"+holds("b", "notify")+" }\n"+
		"        - { target: node/box, action: notify, with: { args: [\"${steps.a.phase}\", \"${steps.b.phase}\"] } }\n")
	name := e.start(job)
	e.begun(dir, "a", "b")
	touch(t, filepath.Join(dir, "b"))
	e.eventually("b to end", func() bool { return e.childRuns(name)[1].Status.Phase.Final() })
	if got := e.keys(name); got != "a Running, b Succeeded" {
		t.Errorf("while a runs the child Runs are %s, want no other step", got)
	}
	touch(t, filepath.Join(dir, "a"))
	c := e.settled(name)
	if want := "a Succeeded, b Succeeded, step-3 Succeeded"; c.Status.Phase != kinds.PhaseSucceeded || stepsRun(c) != want {
		t.Fatalf("go = %s %+v after %s, want it to succeed after %s", c.Status.Phase, c.Status.Error, stepsRun(c), want)
	}
	runs := e.childRuns(name)
	a, b := runs[0].Status, runs[1].Status
	if a.StartedAt >= b.FinishedAt || b.StartedAt >= a.FinishedAt {
		t.Errorf("a ran from %s to %s and b from %s to %s, want them to overlap", a.StartedAt, a.FinishedAt, b.StartedAt, b.FinishedAt)
	}
}

func TestAStepRunsAfterThoseThatItNeedsOrReads(t *testing.T) {
	t.Parallel()
	e, job, dir := newDirEnv(t, "    - name: go\n      steps:\n"+
		"        - { name: slow, target: node/box, action: notify, with: { do: wait, file: \"${self.spec.dir}/slow\", outputs: { value: 4 } } }\n"+
		"        - { name: free, needs: [], target: node/box, action: notify }\n"+
		"        - { name: next, target: node/box, action: notify }\n"+
		"        - { name: reads, needs: [], target: node/box, action: notify, with: { args: [\"${steps.slow.phase}\"] } }\n"+
		"        - { name: both, needs: [next, slow], target: node/box, action: notify }\n")
	name := e.start(job)
	e.begun(dir, "slow")
	e.eventually("the steps that do not wait for slow to end", func() bool {
		return e.keys(name) == "slow Running, free Succeeded, next Succeeded"
	})
	touch(t, filepath.Join(dir, "slow"))
	c := e.settled(name)
	if c.Status.Phase != kinds.PhaseSucceeded || len(c.Status.Calls) != 5 {
		t.Fatalf("go = %s %+v after %s, want it to succeed after 5 steps", c.Status.Phase, c.Status.Error, stepsRun(c))
	}
	if diff := cmp.Diff([]any{"Succeeded"}, e.toldBy(name, "reads")); diff != "" {
		t.Errorf("the phase that reads got (-want +got):\n%s", diff)
	}
}

func TestAStepThatFailsBesideAnotherLetsThatEndAndFinallyWaitsForBoth(t *testing.T) {
	t.Parallel()
	e, job, dir := newDirEnv(t, "    - name: go\n      steps:\n"+
		"        - parallel:\n            - { name: bad, target: node/box, action: notify, with: { do: fail } }\n            - { name: slow"+holds("slow", "notify")+" }\n"+
		"            - { name: late, needs: [slow], target: node/box, action: notify }\n"+
		"        - { name: after, target: node/box, action: notify }\n"+
		"      finally: [{ name: undo, target: node/box, action: notify, with: { args: [\"${steps.bad.phase}\", \"${steps.slow.phase}\", \"${steps.late.phase}\", \"${steps.after.phase}\"] } }]\n")
	name := e.start(job)
	e.begun(dir, "slow")
	e.eventually("bad to fail", func() bool { return e.keys(name) == "bad Failed, slow Running" })
	touch(t, filepath.Join(dir, "slow"))
	c := e.settled(name)
	if want := "bad Failed, slow Succeeded, undo Succeeded"; c.Status.Phase != kinds.PhaseFailed || stepsRun(c) != want || c.Status.Error.Message != "step bad failed: failed on purpose; the steps that succeeded: [slow]" {
		t.Errorf("go = %s %+v after %s, want it to fail at bad after %s", c.Status.Phase, c.Status.Error, stepsRun(c), want)
	}
	if diff := cmp.Diff([]any{"Failed", "Succeeded", "Skipped", "Skipped"}, e.toldBy(name, "undo")); diff != "" {
		t.Errorf("the phases that finally reads (-want +got):\n%s", diff)
	}
}

func TestNoneOfParallelStartsWhenOneOfThemCannotRun(t *testing.T) {
	t.Parallel()
	e, job, _ := newDirEnv(t, "    - name: go\n      steps:\n"+
		"        - { name: one, target: node/box, action: notify, with: { outputs: { value: 1 } } }\n"+
		"        - parallel: [{ name: fine, target: node/box, action: notify }, { name: odd, when: steps.one.outputs.ok, target: node/box, action: notify }]\n")
	c := e.runWith(job, "go", `{}`)
	if c.Status.Phase != kinds.PhaseFailed || c.Status.Error.Message != "step odd: when: no such key: ok; the steps that succeeded: [one]" || stepsRun(c) != "one Succeeded" {
		t.Errorf("go = %s %+v after %s, want it to fail at odd before fine runs", c.Status.Phase, c.Status.Error, stepsRun(c))
	}
}

func TestACancelStopsEachStepThatRuns(t *testing.T) {
	t.Parallel()
	e, job, dir := newDirEnv(t, "    - name: go\n      steps:\n"+
		"        - parallel: [{ name: a"+holds("a", "notify")+" }, { name: b"+holds("b", "notify")+" }]\n        - { name: after, target: node/box, action: notify }\n"+
		"      finally: [{ name: undo, target: node/box, action: notify }]\n")
	name := e.start(job)
	e.begun(dir, "a", "b")
	e.cancel(name)
	if c, want := e.settled(name), "a Cancelled, b Cancelled, undo Succeeded"; c.Status.Phase != kinds.PhaseCancelled || stepsRun(c) != want {
		t.Errorf("go = %s %+v after %s, want it Cancelled after %s", c.Status.Phase, c.Status.Error, stepsRun(c), want)
	}
}

func TestTheOthersGoOnAfterAStepThatMayFail(t *testing.T) {
	t.Parallel()
	// Both run one action, which is not idempotent, of one Node.
	e, job, _ := newDirEnv(t, "    - name: go\n      steps:\n"+
		"        - { name: bad, continueOnError: true, target: node/box, action: notify, with: { do: fail, outputs: { value: 1 } } }\n"+
		"        - { name: next, target: node/box, action: notify, with: { args: [\"${steps.bad.phase}\"] } }\n"+
		"        - { name: reads, target: node/box, action: notify, with: { args: [\"${steps.bad.outputs.value}\"] } }\n"+
		"      finally: [{ name: undo, continueOnError: true, target: node/box, action: notify, with: { do: fail } }]\n"+
		"      outputs: { bad: \"${steps.bad.phase}\", value: \"${steps.bad.outputs.value}\" }\n")
	c := e.runWith(job, "go", `{}`)
	if want := "bad Failed, next Succeeded, undo Failed"; c.Status.Phase != kinds.PhaseSucceeded || stepsRun(c) != want {
		t.Fatalf("go = %s %+v after %s, want it to succeed after %s", c.Status.Phase, c.Status.Error, stepsRun(c), want)
	}
	if diff := cmp.Diff(map[string]any{"bad": "Failed"}, c.Status.Outputs); diff != "" {
		t.Errorf("outputs (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff([]any{"Failed"}, e.toldBy(c.Record.Object.Metadata.Name, "next")); diff != "" {
		t.Errorf("the phase that next reads (-want +got):\n%s", diff)
	}
}

// remove deletes obj from the store alone.
func (e *lcEnv) remove(obj object.Object) {
	e.t.Helper()
	rec, _ := e.lookup(obj)
	if err := e.store.Tx(e.t.Context(), func(tx *store.Tx) error {
		return tx.Delete(e.t.Context(), obj.Key(), rec.Object.Metadata.ResourceVersion)
	}); err != nil {
		e.t.Fatal(err)
	}
}

func TestAStepThatCouldNotRunDoesNotRunLater(t *testing.T) {
	t.Parallel()
	e, job, dir := newDirEnv(t, "    - name: go\n      steps:\n"+
		"        - { name: hold"+holds("hold", "notify")+" }\n"+
		"        - { name: gone, continueOnError: true, target: node/other, action: notify }\n"+
		"        - { name: next"+holds("next", "notify")+" }\n"+
		"        - { name: end, target: node/box, action: notify, with: { args: [\"${steps.gone.phase}\"] } }\n")
	other := e.object("Node", "other", `{}`)
	e.converge(other)
	name := e.start(job)
	e.begun(dir, "hold")
	e.remove(other)
	touch(t, filepath.Join(dir, "hold"))
	e.begun(dir, "next")
	e.converge(other)
	touch(t, filepath.Join(dir, "next"))
	c := e.settled(name)
	if want := "hold Succeeded, next Succeeded, end Succeeded"; c.Status.Phase != kinds.PhaseSucceeded || stepsRun(c) != want {
		t.Errorf("go = %s %+v after %s, want it to succeed after %s", c.Status.Phase, c.Status.Error, stepsRun(c), want)
	}
	if diff := cmp.Diff([]any{"Failed"}, e.toldBy(name, "end")); diff != "" {
		t.Errorf("the phase of gone (-want +got):\n%s", diff)
	}
}

func TestAStepThatFailsRunsAgainAsOftenAsItsRetrySays(t *testing.T) {
	t.Parallel()
	e, job, dir := newDirEnv(t, "    - name: go\n      inputs: { type: object, properties: { file: { type: string }, secret: { type: string } } }\n"+again+"      steps:\n"+
		"        - { name: try, retry: { max: 2 }, target: node/box, action: exec, with: { do: flaky, file: \"${self.spec.dir}/${inputs.file}\", succeedAt: 3 } }\n"+
		"        - { name: after, target: node/box, action: notify, with: { args: [\"${steps.try.outputs.lines}\"] } }\n"+
		"      finally: [{ name: undo, retry: { max: 1 }"+strings.TrimSuffix(flaky("undo", 2), " }")+" } }]\n")
	c := e.runWith(job, "go", `{"file": "a"}`)
	if want := "try Succeeded, after Succeeded, undo Succeeded"; c.Status.Phase != kinds.PhaseSucceeded || stepsRun(c) != want {
		t.Fatalf("go = %s %+v after %s, want it to succeed after %s", c.Status.Phase, c.Status.Error, stepsRun(c), want)
	}
	name := c.Record.Object.Metadata.Name
	if got, want := e.keys(name), "try Failed, try/1 Failed, try/2 Succeeded, after Succeeded, undo Failed, undo/1 Succeeded"; got != want {
		t.Errorf("child Runs = %s, want %s", got, want)
	}
	runs := e.childRuns(name)
	if c.Status.Calls[0].Run != runs[2].Record.Object.Metadata.Name || runs[2].Record.Object.Metadata.Labels[run.LabelStep] != "try" {
		t.Errorf("status.calls = %+v, want the last try, which is the step try", c.Status.Calls)
	}
	if diff := cmp.Diff([]any{"3"}, e.toldBy(name, "after")); diff != "" {
		t.Errorf("what after reads (-want +got):\n%s", diff)
	}
	// Once it ran as often as it may, the Run fails.
	if err := os.WriteFile(filepath.Join(dir, "b"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	e, job, _ = newDirEnv(t, "    - name: go\n"+again+"      steps: [{ name: try, retry: { max: 1 }"+flaky("b", 9)+" }]\n")
	c = e.runWith(job, "go", `{}`)
	if got := e.keys(c.Record.Object.Metadata.Name); c.Status.Phase != kinds.PhaseFailed || got != "try Failed, try/1 Failed" {
		t.Errorf("go = %s %+v after %s, want it to fail after two tries", c.Status.Phase, c.Status.Error, got)
	}
}

func TestARetryOfAStepThatIsNotIdempotentThereIsRefusedBeforeAnyStep(t *testing.T) {
	t.Parallel()
	files := openJobFiles("    - { name: go, steps: [{ name: one, target: node/box, action: notify }, { name: two, continueOnError: true, retry: { max: 1 }, target: node/box, action: exec-root }] }\n")
	files["pkgs/svc/defs/node.yaml"] += "      traitsWhen: [{ when: \"has(self.spec.size) && self.spec.size > 5\", set: { idempotent: false } }]\n"
	e := newLifecycleEnvWith(t, files)
	job := e.object("Job", "shop", `{}`)
	e.converge(e.object("Node", "box", `{"size": 9}`), job)
	c := e.runWith(job, "go", `{}`)
	if c.Status.Phase != kinds.PhaseFailed || c.Status.Error.Reason != run.ReasonRetryNotIdempotent || !strings.HasPrefix(c.Status.Error.Message, "step two: it has a retry, but exec-root") || stepsRun(c) != "" {
		t.Errorf("go = %s %+v after %q, want it to fail with %s before any step", c.Status.Phase, c.Status.Error, stepsRun(c), run.ReasonRetryNotIdempotent)
	}
}

func TestAStepThatHasStepsRunsAgainFromItsFirst(t *testing.T) {
	t.Parallel()
	files := openJobFiles("    - name: go\n" + again + "      steps: [{ name: in, retry: { max: 2 }, target: team/all, action: tidy, with: { file: \"${self.spec.dir}/x\" } }]\n")
	files["pkgs/svc/defs/team.yaml"] = teamKind("    - name: tidy\n      inputs: { type: object, properties: { file: { type: string } } }\n" + again +
		"      steps: [{ name: first, target: node/box, action: exec }, { name: last, target: node/box, action: exec, with: { do: flaky, file: \"${inputs.file}\", succeedAt: 2 } }]\n" +
		"      finally: [{ name: undo, target: node/box, action: exec }]\n")
	e := newLifecycleEnvWith(t, files)
	job := e.object("Job", "shop", `{"dir": "`+t.TempDir()+`"}`)
	e.converge(e.object("Node", "box", `{}`), e.object("Team", "all", `{}`), job)
	c := e.runWith(job, "go", `{}`)
	name := c.Record.Object.Metadata.Name
	if got, want := e.keys(name), "in Failed, in/1 Succeeded"; c.Status.Phase != kinds.PhaseSucceeded || got != want {
		t.Fatalf("go = %s %+v after %s, want it to succeed after %s", c.Status.Phase, c.Status.Error, got, want)
	}
	if got, want := e.keys(e.childRuns(name)[1].Record.Object.Metadata.Name), "first Succeeded, last Succeeded, undo Succeeded"; got != want {
		t.Errorf("the second try ran %s, want %s", got, want)
	}
}

// ahead makes the next Executor of e look at a time that is ahead of now by what it returns
// holds, and only once it is woken.
func (e *lcEnv) ahead() (*atomic.Int64, *atomic.Int64) {
	e.t.Helper()
	var by, looks atomic.Int64
	e.restart(func(o *run.ExecutorOptions) {
		o.Tick = time.Hour
		o.Now = func() time.Time {
			looks.Add(1)
			return time.Now().Add(time.Duration(by.Load()))
		}
	})
	return &by, &looks
}

// retries are the actions of a Job whose step try runs again an hour after it failed.
func retries() string {
	return "    - name: go\n" + again + "      steps: [{ name: one, target: node/box, action: notify }, { name: try, retry: { max: 2, backoff: 1h }" + flaky("try", 2) + " }]\n" +
		"      finally: [{ name: undo, target: node/box, action: notify }]\n"
}

func TestAStepRunsAgainOnceItsBackoffPassedAlsoInTheNextKernel(t *testing.T) {
	t.Parallel()
	for _, killed := range []bool{true, false} {
		t.Run(fmt.Sprintf("killed %t", killed), func(t *testing.T) {
			t.Parallel()
			e, job, _ := newDirEnv(t, retries())
			e.stop()
			_, looks := e.ahead()
			name := e.start(job)
			e.eventually("the first try to fail", func() bool { return e.keys(name) == "one Succeeded, try Failed" })
			// It waits without a look at the time, and keeps the kernel alive but for a stop.
			seen := int64(-1)
			e.eventually("the Executor to rest", func() bool {
				before := seen
				seen = looks.Load()
				time.Sleep(100 * time.Millisecond)
				return before == seen
			})
			if !e.executor.Busy() {
				t.Error("the kernel may end for want of work, and nothing would make the next try")
			}
			if killed {
				e.dies()
			} else {
				e.executor.Drain()
				e.eventually("the Executor to end", e.executor.Ended)
				if e.executor.Running() {
					t.Error("a Run that waits for its next try holds back the stop of the kernel")
				}
				e.stop()
			}
			by, _ := e.ahead()
			by.Store(int64(59 * time.Minute))
			e.executor.Submit(name)
			time.Sleep(200 * time.Millisecond)
			if got := e.keys(name); got != "one Succeeded, try Failed" {
				t.Errorf("before the backoff passed the child Runs are %s", got)
			}
			by.Store(int64(time.Hour + time.Minute))
			e.executor.Submit(name)
			c := e.settled(name)
			if got, want := e.keys(name), "one Succeeded, try Failed, try/1 Succeeded, undo Succeeded"; c.Status.Phase != kinds.PhaseSucceeded || got != want {
				t.Errorf("go = %s %+v after %s, want it to succeed after %s", c.Status.Phase, c.Status.Error, got, want)
			}
		})
	}
}

func TestACancelEndsTheWaitForTheNextTry(t *testing.T) {
	t.Parallel()
	e, job, _ := newDirEnv(t, retries())
	name := e.start(job)
	e.eventually("the first try to fail", func() bool { return e.keys(name) == "one Succeeded, try Failed" })
	e.cancel(name)
	c := e.settled(name)
	if got, want := e.keys(name), "one Succeeded, try Failed, undo Succeeded"; c.Status.Phase != kinds.PhaseCancelled || got != want {
		t.Errorf("go = %s %+v after %s, want it Cancelled after %s", c.Status.Phase, c.Status.Error, got, want)
	}
}

func TestAStepIsNotRetriedOnceAnotherOneFailed(t *testing.T) {
	t.Parallel()
	for bad, want := range map[string]string{
		"with: { do: fail }":                   "try Failed, hold Succeeded, bad Failed, undo Succeeded",
		"when: steps.hold.outputs.text == 'x'": "try Failed, hold Succeeded, undo Succeeded",
	} {
		t.Run(bad, func(t *testing.T) {
			t.Parallel()
			wantNotRetried(t, bad, want)
		})
	}
}

// wantNotRetried checks that the Run ends with the child Runs want once the step bad, which
// has more, failed, and not after the backoff of the one beside it.
func wantNotRetried(t *testing.T, more, want string) {
	t.Helper()
	e, job, dir := newDirEnv(t, "    - name: go\n"+again+"      steps:\n        - parallel:\n            - { name: try, retry: { max: 2, backoff: 1h }"+flaky("try", 2)+" }\n"+
		"            - { name: hold"+holds("hold", "exec")+" }\n            - { name: bad, needs: [hold], target: node/box, action: exec, "+more+" }\n"+
		"      finally: [{ name: undo, target: node/box, action: notify, with: { args: [\"${steps.try.phase}\"] } }]\n")
	name := e.start(job)
	e.begun(dir, "hold")
	touch(t, filepath.Join(dir, "hold"))
	c := e.settled(name)
	if got := e.keys(name); c.Status.Phase != kinds.PhaseFailed || got != want {
		t.Fatalf("go = %s %+v after %s, want it to fail after %s", c.Status.Phase, c.Status.Error, got, want)
	}
	if diff := cmp.Diff([]any{"Failed"}, e.toldBy(name, "undo")); diff != "" {
		t.Errorf("the phase of try (-want +got):\n%s", diff)
	}
}

func TestStepsOfParallelGoOnAfterTheKernelDied(t *testing.T) {
	t.Parallel()
	e, job, dir := newDirEnv(t, "    - name: go\n"+again+"      steps:\n        - parallel: [{ name: a"+holds("a", "exec")+" }, { name: b"+holds("b", "exec")+" }, { name: c"+holds("c", "exec")+" }]\n"+
		"        - { name: after, target: node/box, action: notify }\n")
	name := e.start(job)
	e.begun(dir, "a", "b", "c")
	touch(t, filepath.Join(dir, "c"))
	e.eventually("c to end", func() bool { return strings.HasSuffix(e.keys(name), "c Succeeded") })
	e.dies()
	touch(t, filepath.Join(dir, "a"))
	touch(t, filepath.Join(dir, "b"))
	e.restart(func(o *run.ExecutorOptions) { o.Backoff = func(int) time.Duration { return 10 * time.Millisecond } })
	c := e.settled(name)
	if got, want := e.keys(name), "a Succeeded, b Succeeded, c Succeeded, after Succeeded"; c.Status.Phase != kinds.PhaseSucceeded || got != want {
		t.Errorf("go = %s %+v after %s, want it to succeed after %s", c.Status.Phase, c.Status.Error, got, want)
	}
	if n := e.childRuns(name)[2].Status.Attempt; n != 1 {
		t.Errorf("the step that had ended has attempt %d, want 1", n)
	}
}

func TestARetryOfARunReusesTheTryThatSucceeded(t *testing.T) {
	t.Parallel()
	e, job, _ := newDirEnv(t, "    - name: go\n"+again+"      steps:\n        - parallel: [{ name: a, retry: { max: 1 }"+flaky("a", 2)+" }, { name: b, retry: { max: 1 }"+flaky("b", 4)+" }]\n"+
		"        - { name: after, target: node/box, action: notify }\n")
	old := e.runWith(job, "go", `{}`)
	if got := stepsRun(old); got != "a Succeeded, b Failed" {
		t.Fatalf("steps = %s, want b to fail", got)
	}
	c := e.wantRetried(old.Record.Object.Metadata.Name, false, kinds.PhaseSucceeded)
	if got, want := e.keys(c.Record.Object.Metadata.Name), "b Failed, b/1 Succeeded, after Succeeded"; got != want || c.Status.Calls[0].Run != old.Status.Calls[0].Run {
		t.Errorf("the retry ran %s with %+v, want %s and the a of the Run before", got, c.Status.Calls, want)
	}
}

func TestTheApprovalNamesStepsThatRunSideBySideAndHowOftenOneRunsAgain(t *testing.T) {
	t.Parallel()
	e := newJudgedEnv(t, "", "", "    - name: go\n      inputs: { type: object, properties: { skip: { type: boolean, default: false } } }\n      traits: { idempotent: true }\n      steps:\n"+
		"        - { name: first, target: node/box, action: exec }\n"+
		"        - parallel: [{ name: a, retry: { max: 3 }, target: node/box, action: exec }, { name: b, target: node/box, action: exec }, { name: no, when: inputs.skip, target: node/box, action: exec }]\n"+
		"        - { name: free, needs: [first], target: node/box, action: exec }\n"+
		"      finally: [{ name: undo, target: node/box, action: exec }]\n")
	type node struct {
		Name      string
		Alongside []string
		Retries   int
	}
	data, err := json.Marshal(e.plan(e.ask(claude, nil).Record.Object.Metadata.Name)["nodes"])
	if err != nil {
		t.Fatal(err)
	}
	var got []node
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	want := []node{{Name: "first"}, {"a", []string{"b", "free"}, 3}, {"b", []string{"a", "free"}, 0}, {"free", []string{"a", "b"}, 0}, {Name: "undo"}}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("the approval shows (-want +got):\n%s", diff)
	}
}
