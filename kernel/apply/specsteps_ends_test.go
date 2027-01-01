package apply_test

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
)

func TestEachStepOfASpecIsJudgedAsItComes(t *testing.T) {
	t.Parallel()
	e := newPlanEnv(t, "policies:\n  - { name: no-far, kind: Node, action: exec, via: orchestrator, deny: \"not this one\" }\n  - { name: asks, kind: Node, action: again, via: orchestrator, approve: owner }\n")
	// What denies a step denies it alone, once those before it ran.
	c := e.ends(e.planOn(`{"steps": [{"name": "a", "target": "node/box", "action": "notify"}, {"name": "b", "target": "node/far", "action": "exec"}]}`), `{}`)
	e.wantFailed(c, "step b failed: denied by Policy no-far: not this one", "a Succeeded, b Denied")
	// The approval is of the step, and comes after the one before it ended.
	obj := e.planOn(`{"steps": [{"name": "a", "target": "node/box", "action": "notify"}, {"name": "b", "target": "node/box", "action": "again", "with": {"args": ["x"]}}]}`)
	name := e.goes(obj, `{}`)
	e.eventually("b to ask", func() bool { return e.ran(name) == "a Succeeded, b AwaitingInput" })
	if c := e.run(name); len(c.Status.Obligations) > 0 || c.Status.Phase != kinds.PhaseRunning {
		t.Errorf("the Run above it = %+v, want it to ask nothing itself", c.Status)
	}
	e.eventually("the kernel to have no work", func() bool { return !e.executor.Busy() })
	step := e.stepRuns(name)[1].Record.Object.Metadata.Name
	if err := e.answer(step, "approve"); err != nil {
		t.Fatal(err)
	}
	e.wantDone(e.settled(name), "a Succeeded, b Succeeded")
	// A person who rejects one fails the Run.
	name = e.goes(obj, `{}`)
	e.eventually("b to ask", func() bool { return e.ran(name) == "a Succeeded, b AwaitingInput" })
	e.reject(e.stepRuns(name)[1].Record.Object.Metadata.Name)
	e.wantFailed(e.settled(name), "step b failed: rejected by", "a Succeeded, b Denied")
}

func TestAStepThatCannotBeUndoneIsWarnedOf(t *testing.T) {
	t.Parallel()
	e := newPlanEnv(t, "policies: [{ name: free, kind: Node, action: wipe, allow: true }]\n")
	obj := e.planOn(`{"steps": [{"name": "a", "target": "node/box", "action": "wipe"}, {"name": "b", "target": "node/box", "action": "exec"}]}`)
	c := e.ends(obj, `{}`)
	e.wantDone(c, "a Succeeded, b Succeeded")
	if log := e.logOf(c.Record.Object.Metadata.UID); log != "up1x: step a runs wipe of Node box, which cannot be undone\n" {
		t.Errorf("log = %q, want the warning of a alone", log)
	}
	// A dry run names the steps, and runs none.
	c = e.dryRun(obj, "run")
	e.wantDone(c, "")
	if changes, _ := c.Status.Plan["changes"].([]any); len(changes) != 2 {
		t.Errorf("plan = %v, want both steps", c.Status.Plan)
	}
}

// dryRun returns the dry run of action on obj once it ended.
func (e planned) dryRun(obj object.Object, action string) run.Created {
	e.t.Helper()
	name := ""
	if err := e.store.Tx(e.t.Context(), func(tx *store.Tx) error {
		rec, err := tx.Get(e.t.Context(), obj.Key())
		if err != nil {
			return err
		}
		r, err := apply.NewRenderer(e.t.Context(), tx, e.cat, e.applier.Project)
		if err != nil {
			return err
		}
		res, err := r.Render(e.t.Context(), rec)
		if err != nil {
			return err
		}
		c, err := run.Create(e.t.Context(), tx, run.Request{
			Target: rec, Render: res, Action: action, DryRun: true, Principal: upik, CreatedBy: upik.String(), Surface: "cli", PolicyDigest: e.applier.Policies.Digest(), Direct: true, Now: time.Now(),
		})
		name = c.Record.Object.Metadata.Name
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
	e.executor.Submit(name)
	return e.settled(name)
}

func TestTheStepsOfASpecThatAnAgentWroteRunAsTheAgent(t *testing.T) {
	t.Parallel()
	e := newPlanEnv(t, "")
	obj := e.object("Plan", "shop", `{"steps": [{"name": "a", "target": "node/box", "action": "notify"}, {"name": "b", "target": "node/box", "action": "exec", "with": {"args": ["rm"]}}]}`)
	if _, err := e.try(apply.Request{Objects: []object.Object{obj}, Principal: claude, FieldManager: "mcp", Surface: "mcp"}); err != nil {
		t.Fatal(err)
	}
	name := e.goes(obj, `{}`)
	e.eventually("b to ask", func() bool { return e.ran(name) == "a Succeeded, b AwaitingInput" })
	for _, c := range e.stepRuns(name) {
		if c.Spec.Principal != claude.String() {
			t.Errorf("step %s runs for %s, want the agent that wrote it", c.Spec.IdempotencyKey, c.Spec.Principal)
		}
	}
	if p := e.run(name).Spec.Principal; p != upik.String() {
		t.Errorf("the Run above runs for %s, want who asked for it", p)
	}
}

func TestNoStepRunsOnceTheSpecThatHasItChanged(t *testing.T) {
	t.Parallel()
	const approve = "policies: [{ name: asks, kind: Node, action: again, via: orchestrator, approve: owner }]\n"
	spec := func(more, last string) string {
		return `{"steps": [{"name": "a", "target": "node/box", "action": "notify"}, {"name": "b", "target": "node/box", "action": "again"}, {"name": "c", "target": "node/box", "action": "notify", "with": {"args": ["` + last + `"]}}]` + more + `}`
	}
	t.Run("without finally", func(t *testing.T) {
		t.Parallel()
		e := newPlanEnv(t, approve)
		name := e.goes(e.planOn(spec("", "old")), `{}`)
		e.eventually("b to ask", func() bool { return e.ran(name) == "a Succeeded, b AwaitingInput" })
		e.planOn(spec("", "new"))
		e.executor.Submit(name)
		if c := e.settled(name); c.Status.Phase != kinds.PhaseStale {
			t.Errorf("run = %s %+v, want Stale", c.Status.Phase, c.Status.Error)
		}
		e.eventually("the approval of b to go", func() bool { return e.ran(name) == "a Succeeded, b Cancelled" })
	})
	t.Run("with finally, as it was judged", func(t *testing.T) {
		t.Parallel()
		e := newPlanEnv(t, approve)
		undo := func(what string) string {
			return `, "finally": [{"name": "undo", "target": "node/box", "action": "notify", "with": {"args": ["` + what + `", "${steps.b.phase}"]}}]`
		}
		name := e.goes(e.planOn(spec(undo("old"), "old")), `{}`)
		e.eventually("b to ask", func() bool { return e.ran(name) == "a Succeeded, b AwaitingInput" })
		e.planOn(spec(undo("new"), "new"))
		e.executor.Submit(name)
		c := e.settled(name)
		if got := e.ran(name); c.Status.Phase != kinds.PhaseStale || got != "a Succeeded, b Cancelled, undo Succeeded" {
			t.Errorf("run = %s %+v after %s, want Stale after undo", c.Status.Phase, c.Status.Error, got)
		}
		if diff := cmp.Diff([]any{"old", "Cancelled"}, e.stepRuns(name)[2].Spec.Inputs["args"]); diff != "" {
			t.Errorf("what undo got (-want +got):\n%s", diff)
		}
	})
	t.Run("an agent wrote what finally does", func(t *testing.T) {
		t.Parallel()
		e := newPlanEnv(t, approve)
		obj := e.object("Plan", "shop", spec(`, "finally": [{"name": "undo", "target": "node/box", "action": "exec", "with": {"args": ["rm"]}}]`, "old"))
		if _, err := e.try(apply.Request{Objects: []object.Object{obj}, Principal: claude}); err != nil {
			t.Fatal(err)
		}
		name := e.goes(obj, `{}`)
		e.eventually("b to ask", func() bool { return e.ran(name) == "a Succeeded, b AwaitingInput" })
		e.planOn(spec("", "new"))
		e.executor.Submit(name)
		e.eventually("undo to ask", func() bool { return e.ran(name) == "a Succeeded, b Cancelled, undo AwaitingInput" })
		if p := e.stepRuns(name)[2].Spec.Principal; p != claude.String() {
			t.Errorf("undo runs for %s, want the agent that wrote it, though a person wrote the spec since", p)
		}
	})
}

func TestFinallyOfASpecRunsHoweverTheStepsEnded(t *testing.T) {
	t.Parallel()
	const finally = `, "finally": [{"name": "undo", "target": "node/box", "action": "notify", "with": {"do": "wait", "file": "DIR/undo", "args": ["${steps.b.phase}"]}}]`
	const hold = `{"timeout": "1h", "steps": [{"name": "a", "target": "node/box", "action": "notify"}, {"name": "b", "target": "node/box", "action": "again", "with": {"do": "wait", "file": "DIR/b"}}, {"name": "c", "target": "node/box", "action": "notify"}]` + finally + `}`
	const asks = `{"timeout": "1h", "steps": [{"name": "a", "target": "node/box", "action": "notify"}, {"name": "b", "ask": {"type": "text", "prompt": "Why?"}}, {"name": "c", "target": "node/box", "action": "notify"}]` + finally + `}`
	var late func(e planned, name string) // the time is then past the bound
	for what, tt := range map[string]struct {
		spec   string
		stop   func(e planned, name string)
		phase  kinds.Phase
		reason string
		ran, b string
	}{
		"past the bound of it all": {hold, late, kinds.PhaseFailed, run.ReasonTimeout, "a Succeeded, b Cancelled, undo Succeeded", "Cancelled"},
		"cancelled": {
			hold, func(e planned, name string) { e.cancel(name) },
			kinds.PhaseCancelled, "Cancelled", "a Succeeded, b Cancelled, undo Succeeded", "Cancelled",
		},
		"past the bound while it asks": {asks, late, kinds.PhaseFailed, run.ReasonTimeout, "a Succeeded, undo Succeeded", "Skipped"},
		"cancelled while it asks": {
			asks, func(e planned, name string) { e.cancel(name) },
			kinds.PhaseCancelled, "Cancelled", "a Succeeded, undo Succeeded", "Skipped",
		},
		"the question rejected": {
			asks, func(e planned, name string) { e.say(name, "") },
			kinds.PhaseDenied, run.ReasonRejected, "a Succeeded, undo Succeeded", "Skipped",
		},
		"the question expired": {asks, func(e planned, name string) {
			if err := e.store.Tx(e.t.Context(), func(tx *store.Tx) error {
				_, err := run.ExpireInputs(e.t.Context(), tx, time.Now().Add(25*time.Hour))
				return err
			}); err != nil {
				e.t.Fatal(err)
			}
			e.executor.Submit(name)
		}, kinds.PhaseExpired, run.ReasonExpired, "a Succeeded, undo Succeeded", "Skipped"},
		"the spec changed while it asks": {asks, func(e planned, name string) {
			e.planOn(strings.Replace(asks, `"Why?"`, `"Why not?"`, 1))
			if err := e.executor.Recheck(e.t.Context()); err != nil {
				e.t.Fatal(err)
			}
			e.executor.Submit(name)
		}, kinds.PhaseStale, run.ReasonDigestChanged, "a Succeeded, undo Succeeded", "Skipped"},
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			e := newPlanEnv(t, "")
			obj := e.planOn(tt.spec)
			if tt.stop == nil {
				e.stop()
				by, _ := e.ahead()
				tt.stop = func(e planned, name string) {
					by.Store(int64(61 * time.Minute))
					e.executor.Submit(name)
				}
			}
			name := e.goes(obj, `{}`)
			if tt.spec == asks {
				e.asked(name)
			} else {
				e.begun(e.dir, "b")
			}
			tt.stop(e, name)
			// Those of finally have bounds of their own alone.
			e.begun(e.dir, "undo")
			touch(t, filepath.Join(e.dir, "undo"))
			c := e.settled(name)
			if got := e.ran(name); c.Status.Phase != tt.phase || c.Status.Error.Reason != tt.reason || got != tt.ran {
				t.Errorf("run = %s %+v after %s, want %s %s after %s", c.Status.Phase, c.Status.Error, got, tt.phase, tt.reason, tt.ran)
			}
			last := e.stepRuns(name)
			if diff := cmp.Diff([]any{tt.b}, last[len(last)-1].Spec.Inputs["args"]); diff != "" {
				t.Errorf("the phase of b that undo got (-want +got):\n%s", diff)
			}
			for _, in := range e.inputs(name) {
				if p := in.Object.Status["phase"]; p == "Pending" {
					t.Errorf("Input %s is %v, which nobody can answer any more", in.Object.Metadata.Name, p)
				}
			}
			if c.Status.Cancelling || c.Status.EndsAs != nil || c.Status.Judged != nil {
				t.Errorf("status = %+v, want nothing of how it was stopped", c.Status)
			}
		})
	}
}

// TestARunWhoseStepsAllSucceededEndsWithThat leaves the Run of a Plan to the next kernel once its
// last step succeeded, so that what comes then finds no step left to stop.
func TestARunWhoseStepsAllSucceededEndsWithThat(t *testing.T) {
	t.Parallel()
	spec := func(finally, out string) string {
		return `{"timeout": "1h", "steps": [{"name": "a", "target": "node/box", "action": "notify"}, {"name": "b", "target": "node/box", "action": "again", "with": {"do": "wait", "file": "DIR/b"}}]` +
			finally + `, "outputs": {"was": "${'` + out + ` ' + steps.b.phase}"}}`
	}
	const undo = `, "finally": [{"name": "undo", "target": "node/box", "action": "notify"}]`
	later := map[string]func(e planned) (ahead time.Duration){
		"another spec": func(e planned) time.Duration { e.planOn(spec("", "new")); return 0 },
		"no object": func(e planned) time.Duration {
			obj := e.object("Plan", "shop", `{}`)
			e.forget(obj.Key())
			return 0
		},
		"past the bound": func(planned) time.Duration { return 61 * time.Minute },
	}
	for what, then := range later {
		for with, finally := range map[string]string{"without finally": "", "with finally": undo} {
			t.Run(what+" "+with, func(t *testing.T) {
				t.Parallel()
				e := newPlanEnv(t, "")
				name := e.goes(e.planOn(spec(finally, "old")), `{}`)
				e.begun(e.dir, "b")
				e.executor.Drain()
				touch(t, filepath.Join(e.dir, "b"))
				e.eventually("the Executor to end", e.executor.Ended)
				e.stop()
				if got := e.ran(name); got != "a Succeeded, b Succeeded" || e.run(name).Status.Phase.Final() {
					t.Fatalf("the kernel left the Run %s after %s, want it to go on after both", e.run(name).Status.Phase, got)
				}
				ahead := then(e)
				e.restart(func(o *run.ExecutorOptions) { o.Now = func() time.Time { return time.Now().Add(ahead) } })
				e.executor.Submit(name)
				c := e.settled(name)
				want := "a Succeeded, b Succeeded"
				if finally != "" {
					want += ", undo Succeeded"
				}
				if got := e.ran(name); c.Status.Phase != kinds.PhaseSucceeded || got != want || c.Status.Outputs["was"] != "old Succeeded" {
					t.Errorf("run = %s %+v with %v after %s, want Succeeded with the outputs that were judged after %s", c.Status.Phase, c.Status.Error, c.Status.Outputs, got, want)
				}
			})
		}
	}
	t.Run("another spec while finally runs", func(t *testing.T) {
		t.Parallel()
		e := newPlanEnv(t, "")
		clean := func(what string) string {
			return `, "finally": [{"name": "undo", "target": "node/box", "action": "notify", "with": {"do": "wait", "file": "DIR/undo", "args": ["` + what + `"]}}]`
		}
		touch(t, filepath.Join(e.dir, "b"))
		name := e.goes(e.planOn(spec(clean("old"), "old")), `{}`)
		e.begun(e.dir, "undo")
		e.planOn(spec(clean("new"), "new"))
		e.recheck()
		e.executor.Submit(name)
		e.eventually("the kernel to see the other spec", func() bool { return e.run(name).Status.EndsAs != nil })
		touch(t, filepath.Join(e.dir, "undo"))
		c := e.settled(name)
		if c.Status.Phase != kinds.PhaseSucceeded || c.Status.Outputs["was"] != "old Succeeded" {
			t.Errorf("run = %s %+v with %v, want Succeeded with the outputs that were judged", c.Status.Phase, c.Status.Error, c.Status.Outputs)
		}
		if diff := cmp.Diff([]any{"old"}, e.stepRuns(name)[2].Spec.Inputs["args"]); diff != "" {
			t.Errorf("what undo got (-want +got):\n%s", diff)
		}
	})
}

func TestARetryOfARunKeepsItsStepsAndAnswers(t *testing.T) {
	t.Parallel()
	e := newPlanEnv(t, "")
	inner := e.object("Plan", "inner", strings.ReplaceAll(`{"inputs": {"properties": {"note": {"type": "string"}}}, "steps": [{"name": "one", "target": "node/box", "action": "notify", "with": {"args": ["${inputs.note}"]}},
		{"name": "two", "target": "node/box", "action": "notify", "with": {"do": "flaky", "file": "DIR/two", "succeedAt": 2}}]}`, "DIR", e.dir))
	e.apply(inner)
	obj := e.planOn(`{"steps": [{"name": "a", "target": "node/box", "action": "notify"}, {"name": "q", "ask": {"type": "text", "prompt": "Why?"}},
		{"name": "b", "target": "node/far", "action": "notify", "with": {"args": ["${steps.q.outputs.value}"]}},
		{"name": "in", "target": "plan/inner", "action": "run", "with": {"note": "${steps.q.outputs.value}"}}], "outputs": {"why": "${steps.q.outputs.value}"}}`)
	name := e.goes(obj, `{}`)
	e.asked(name)
	e.say(name, "because")
	c := e.settled(name)
	e.wantFailed(c, "step in failed: step two failed: failed", "a Succeeded, b Succeeded, in Failed")
	if msg := c.Status.Error.Message; !strings.HasSuffix(msg, "; the steps that succeeded: [one]; the steps that succeeded: [a, q, b]") {
		t.Errorf("message = %q, want the steps that succeeded, the question too", msg)
	}
	again, err := e.retry(name, false)
	if err != nil {
		t.Fatal(err)
	}
	e.executor.Submit(again)
	c = e.settled(again)
	e.wantDone(c, "in Succeeded")
	if c.Status.Outputs["why"] != "because" || len(e.inputs(again)) != 0 {
		t.Errorf("outputs = %v after %d questions, want the answer of before and no other question", c.Status.Outputs, len(e.inputs(again)))
	}
	in := e.stepRuns(again)[0]
	if got := e.ran(in.Record.Object.Metadata.Name); got != "two Succeeded" || in.Spec.Depth != 1 {
		t.Errorf("the steps below = %s at depth %d, want only the one that failed", got, in.Spec.Depth)
	}
	e.planOn(`{"steps": [{"name": "a", "target": "node/box", "action": "notify", "with": {"do": "fail"}}]}`)
	c = e.ends(obj, `{}`)
	e.planOn(`{"steps": [{"name": "a", "target": "node/box", "action": "notify"}]}`)
	if _, err := e.retry(c.Record.Object.Metadata.Name, false); err == nil || !strings.Contains(err.Error(), "--from-start") {
		t.Errorf("retry after the spec changed: err = %v, want a conflict", err)
	}
}

func TestStepsOfASpecGetThePasswordsOfItsInputsAlsoThroughAnother(t *testing.T) {
	t.Parallel()
	files := planFiles(passwordFiles("    - { name: go, steps: [{ target: node/box, action: notify }] }\n"), "")
	lc, _ := newPasswordEnv(t, files, `{"password": `+dbRef+`}`)
	e := planned{lc, t.TempDir()}
	const secret = `"inputs": {"properties": {"password": {"type": "string", "x-up1x-sensitive": true}, "note": {"type": "string"}}}`
	with := func(from string) string {
		return `{"do": "secret", "secret": "` + from + `", "refs": [["secret"]], "lines": ["it is {v}, or {b64}"], "outputs": {"text": "{sum}"}}`
	}
	e.apply(e.object("Plan", "inner", `{`+secret+`, "steps": [{"name": "it", "target": "node/box", "action": "notify", "with": `+with("${inputs.password}")+`}], "outputs": {"got": "${steps.it.outputs.text}"}}`))
	outer := e.planOn(`{` + secret + `, "password": ` + dbRef + `, "steps": [
		{"name": "own", "target": "node/box", "action": "notify", "with": ` + with("${inputs.password}") + `},
		{"name": "below", "target": "plan/inner", "action": "run", "with": {"password": "${inputs.password}"}}], "outputs": {"own": "${steps.own.outputs.text}", "got": "${steps.below.outputs.got}"}}`)
	sealed := func(in map[string]any) run.Created {
		t.Helper()
		name, err := e.tryRequestWith(outer, "run", in)
		if err != nil {
			t.Fatal(err)
		}
		e.executor.Submit(name)
		return e.settled(name)
	}
	c := sealed(map[string]any{"password": typedPassword})
	if want := digestOf(typedPassword); c.Status.Outputs["own"] != want || c.Status.Outputs["got"] != want {
		t.Errorf("run = %s %+v with outputs %v, want the password in both", c.Status.Phase, c.Status.Error, c.Status.Outputs)
	}
	e.wantNowhere()
	if left := e.temporary(); len(left) > 0 {
		t.Errorf("temporary Secrets %v are left", left)
	}
	// A reference that the spec does not hold, nor an input gave, is refused.
	e.planOn(`{"steps": [{"name": "x", "target": "node/box", "action": "notify", "with": ` + strings.Replace(with("REF"), `"REF"`, `{"secret": "other", "key": "value"}`, 1) + `}]}`)
	c = e.ends(outer, `{}`)
	if c.Status.Phase != kinds.PhaseFailed {
		t.Fatalf("run = %s, want it to fail", c.Status.Phase)
	}
	wantRun(t, e.stepRuns(c.Record.Object.Metadata.Name)[0], run.ReasonSecretNotReferenced)
}

func TestTheRightToRunTheObjectOfASpecIsNotThatToRunItsSteps(t *testing.T) {
	t.Parallel()
	e := newPlanEnv(t, "")
	obj := e.planOn(`{"steps": [{"name": "a", "target": "node/box", "action": "notify"}, {"name": "b", "target": "node/far", "action": "notify"}]}`)
	kerneltest.Grant(t, e.store, "user:upik", `{"kinds": ["svc.example.com/Plan"], "verbs": ["run"]},{"kinds": ["svc.example.com/Node"], "verbs": ["run"], "when": "object.metadata.name == 'box'"}`)
	e.wantFailed(e.ends(obj, `{}`), "step b: ", "a Succeeded")
}

func TestAStepRunsOnlyOnTheObjectThatWasJudged(t *testing.T) {
	t.Parallel()
	e := newPlanEnv(t, "")
	obj := e.planOn(`{"steps": [{"name": "a", "target": "node/box", "action": "notify", "with": {"do": "wait", "file": "DIR/a"}}, {"name": "b", "target": "node/far", "action": "notify"}]}`)
	name := e.goes(obj, `{}`)
	e.begun(e.dir, "a")
	far := e.object("Node", "far", `{}`)
	e.remove(far)
	e.converge(far)
	touch(t, filepath.Join(e.dir, "a"))
	c := e.settled(name)
	if got := e.ran(name); c.Status.Phase != kinds.PhaseStale || strings.Contains(got, "b ") {
		t.Errorf("run = %s %+v after %s, want it Stale before b", c.Status.Phase, c.Status.Error, got)
	}
}

func TestTheStepsOfASpecAreCompiledOnce(t *testing.T) {
	t.Parallel()
	e := newPlanEnv(t, "")
	steps := make([]map[string]any, 200)
	for i := range steps {
		steps[i] = map[string]any{"target": "node/box", "action": "notify", "with": map[string]any{"file": "${project.name}"}}
	}
	data, err := json.Marshal(map[string]any{"steps": steps})
	if err != nil {
		t.Fatal(err)
	}
	obj := e.planOn(string(data))
	compiled := func() any {
		t.Helper()
		var out any
		if err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
			rec, err := tx.Get(t.Context(), obj.Key())
			if err != nil {
				return err
			}
			r, err := apply.NewRenderer(t.Context(), tx, e.cat, e.applier.Project)
			if err != nil {
				return err
			}
			res, err := r.Render(t.Context(), rec)
			if err == nil {
				out = res.Steps("run")
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	before := compiled()
	if before != compiled() {
		t.Error("the steps were compiled again though the spec is the same")
	}
	obj = e.planOn(strings.Replace(string(data), "project.name", "project.profile", 1))
	if before == compiled() {
		t.Error("the steps are those of the spec before")
	}
}

func TestAKindWhoseStepsRunOneOfASpecShowsNoStepOfThat(t *testing.T) {
	t.Parallel()
	files := planFiles(openNode(jobFiles("", "", "    - { name: go, steps: [{ name: outer, target: plan/shop, action: run }], outputs: { got: \"${steps.outer.outputs.got}\" } }\n")),
		"policies: [{ name: asks, kind: Node, action: notify, via: orchestrator, approve: owner }]\n")
	e := planned{newLifecycleEnvWith(t, files), t.TempDir()}
	e.converge(e.object("Node", "box", `{}`))
	e.planOn(`{"steps": [{"name": "a", "target": "node/box", "action": "notify", "with": {"outputs": {"text": "hi"}}}], "outputs": {"got": "${steps.a.outputs.text}"}}`)
	job := e.object("Job", "shop", `{}`)
	e.apply(job)
	name := e.request(job, "go")
	e.eventually("outer to run", func() bool { return len(e.stepRuns(name)) == 1 })
	outer := e.stepRuns(name)[0].Record.Object.Metadata.Name
	e.eventually("a to ask", func() bool { return e.ran(outer) == "a AwaitingInput" })
	if err := e.answer(e.stepRuns(outer)[0].Record.Object.Metadata.Name, "approve"); err != nil {
		t.Fatal(err)
	}
	c := e.settled(name)
	if c.Status.Phase != kinds.PhaseSucceeded || c.Status.Outputs["got"] != "hi" {
		t.Errorf("go = %s %+v with %v, want hi", c.Status.Phase, c.Status.Error, c.Status.Outputs)
	}
	rec, _ := e.lookup(job)
	if !slices.ContainsFunc(rec.Calls, func(k object.Key) bool { return k.Kind == "Plan" }) {
		t.Errorf("the Job calls %v, want the Plan", rec.Calls)
	}
}

func TestACheckJudgesAStepOfASpecAsTheKernelRunsIt(t *testing.T) {
	t.Parallel()
	e := newPlanEnv(t, "policies: [{ name: asks, kind: Node, when: \"run.createdBy == 'kernel' && run.depth == 1\", via: orchestrator, approve: owner }]\n")
	obj := e.planOn(`{"steps": [{"name": "a", "target": "node/box", "action": "notify"}]}`)
	box := e.object("Node", "box", `{}`)
	if err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		r, err := apply.NewRenderer(t.Context(), tx, e.cat, e.applier.Project)
		if err != nil {
			return err
		}
		env := r.Env(run.Env{Policies: e.applier.Policies, Owner: "upik", Catalog: e.cat})
		u := run.Unattended{By: box.Key(), OnBehalfOf: "node/box", Steps: []run.UnattendedStep{{Target: obj.Key(), Action: "run"}, {Target: box.Key(), Action: "notify"}}}
		d, err := u.Evaluate(t.Context(), tx, env, upik)
		if err == nil && len(d.Obligations) != 1 {
			t.Errorf("decision = %+v, want the approval that the Policy asks for", d)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	name := e.goes(obj, `{}`)
	e.eventually("a to ask", func() bool { return e.ran(name) == "a AwaitingInput" })
}

func TestARetryWhoseEarlierRunIsGoneFailsWhileItWaits(t *testing.T) {
	t.Parallel()
	e := newPlanEnv(t, "")
	obj := e.planOn(`{"steps": [{"name": "a", "target": "node/box", "action": "notify", "with": {"do": "flaky", "file": "DIR/a", "succeedAt": 2}},
		{"name": "b", "target": "node/box", "action": "notify", "with": {"do": "wait", "file": "DIR/b"}}]}`)
	old := e.ends(obj, `{}`).Record.Object.Metadata.Name
	name, err := e.retry(old, false)
	if err != nil {
		t.Fatal(err)
	}
	e.begun(e.dir, "b")
	e.eventually("the Run to wait for b", func() bool { return e.run(name).Status.Waiting != nil })
	gone := e.run(old).Record.Object
	e.forget(gone.Key())
	touch(t, filepath.Join(e.dir, "b"))
	if c := e.settled(name); c.Status.Phase != kinds.PhaseFailed || c.Status.Error.Reason != run.ReasonRetryChainGone {
		t.Errorf("run = %s %+v, want Failed %s", c.Status.Phase, c.Status.Error, run.ReasonRetryChainGone)
	}
}

// forget deletes the object of key from the store, and nothing else.
func (e planned) forget(key object.Key) {
	e.t.Helper()
	if err := e.store.Tx(e.t.Context(), func(tx *store.Tx) error {
		rec, err := tx.Get(e.t.Context(), key)
		if err != nil {
			return err
		}
		return tx.Delete(e.t.Context(), key, rec.Object.Metadata.ResourceVersion)
	}); err != nil {
		e.t.Fatal(err)
	}
}

func TestACancelledRunWhoseObjectIsGoneEndsThoughItWaited(t *testing.T) {
	t.Parallel()
	e := newPlanEnv(t, "")
	obj := e.planOn(`{"steps": [{"name": "a", "target": "node/box", "action": "again", "with": {"do": "wait", "file": "DIR/a"}}, {"name": "b", "target": "node/box", "action": "notify"}]}`)
	name := e.goes(obj, `{}`)
	e.begun(e.dir, "a")
	e.eventually("the Run to wait for a", func() bool { return e.run(name).Status.Waiting != nil })
	// The kernel dies right after it wrote the cancel, and the object goes.
	e.dies()
	e.markCancelled(name, false)
	e.forget(obj.Key())
	touch(t, filepath.Join(e.dir, "a"))
	e.restart()
	e.executor.Submit(name)
	if c := e.settled(name); c.Status.Phase == kinds.PhaseSucceeded || strings.Contains(e.ran(name), "b ") {
		t.Errorf("run = %s after %s, want it to end without b", c.Status.Phase, e.ran(name))
	}
}

func TestWhoWroteTheStepsIsWhoDidWhenTheRunWasJudged(t *testing.T) {
	t.Parallel()
	e := newPlanEnv(t, "policies: [{ name: asks, kind: Node, action: again, via: orchestrator, approve: owner }]\n")
	const spec = `{"steps": [{"name": "a", "target": "node/box", "action": "again"}, {"name": "b", "target": "node/box", "action": "exec", "with": {"args": ["rm"]}}]}`
	obj := e.object("Plan", "shop", spec)
	if _, err := e.try(apply.Request{Objects: []object.Object{obj}, Principal: claude}); err != nil {
		t.Fatal(err)
	}
	// The one runs, and the other waits for the lease.
	name, next := e.goes(obj, `{}`), ""
	e.eventually("a to ask", func() bool { return e.ran(name) == "a AwaitingInput" })
	next = e.goes(obj, `{}`)
	e.eventually("the other Run to be judged", func() bool { return run.StateOf(e.run(next).Status).Condition == run.WaitingForLock })
	e.stop()
	e.planOn(strings.Replace(spec, "rm", "ls", 1))
	e.planOn(spec)
	e.restart()
	for _, name := range []string{name, next} {
		e.executor.Submit(name)
		e.eventually("a to ask", func() bool { return e.ran(name) == "a AwaitingInput" })
		if err := e.answer(e.stepRuns(name)[0].Record.Object.Metadata.Name, "approve"); err != nil {
			t.Fatal(err)
		}
		e.eventually("b to come", func() bool { return len(e.stepRuns(name)) == 2 })
		b := e.stepRuns(name)[1]
		if b.Spec.Principal != claude.String() {
			t.Errorf("b runs for %s, want the agent that wrote it as the Run was judged", b.Spec.Principal)
		}
		e.eventually("b to ask", func() bool { return e.ran(name) == "a Succeeded, b AwaitingInput" })
		e.reject(b.Record.Object.Metadata.Name)
		if c := e.settled(name); c.Status.Phase != kinds.PhaseFailed {
			t.Errorf("run = %s, want Failed", c.Status.Phase)
		}
	}
}

func TestAnAnsweredQuestionCountsAsAStepThatRan(t *testing.T) {
	t.Parallel()
	const spec = `{"timeout": "1h", "steps": [{"name": "q", "ask": {"type": "text", "prompt": "Why?"}}, {"name": "r", "ask": {"type": "text", "prompt": "Sure?"}}],
		"finally": [{"name": "undo", "target": "node/box", "action": "notify", "with": {"args": ["${steps.q.outputs.value}"]}}]}`
	for what, tt := range map[string]struct {
		first bool // the first question is open still
		stop  func(e planned, name string)
		phase kinds.Phase
		ran   string
	}{
		"the next one rejected":  {false, func(e planned, name string) { e.say(name, "") }, kinds.PhaseDenied, "undo Succeeded"},
		"cancelled":              {false, func(e planned, name string) { e.cancel(name) }, kinds.PhaseCancelled, "undo Succeeded"},
		"past the bound":         {false, nil, kinds.PhaseFailed, "undo Succeeded"},
		"the first one rejected": {true, func(e planned, name string) { e.say(name, "") }, kinds.PhaseDenied, ""},
		"cancelled at the first": {true, func(e planned, name string) { e.cancel(name) }, kinds.PhaseCancelled, ""},
		"the object is gone": {false, func(e planned, name string) {
			e.remove(e.object("Plan", "shop", `{}`))
			e.recheck()
			e.executor.Submit(name)
		}, kinds.PhaseStale, "undo Succeeded"},
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			e := newPlanEnv(t, "")
			obj := e.planOn(spec)
			if tt.stop == nil {
				e.stop()
				by, _ := e.ahead()
				tt.stop = func(e planned, name string) {
					by.Store(int64(61 * time.Minute))
					e.executor.Submit(name)
				}
			}
			name := e.goes(obj, `{}`)
			e.asked(name)
			if !tt.first {
				e.say(name, "because")
				e.eventually("r to ask", func() bool { return len(e.inputs(name)) == 2 })
			}
			tt.stop(e, name)
			c := e.settled(name)
			if got := e.ran(name); c.Status.Phase != tt.phase || got != tt.ran {
				t.Fatalf("run = %s %+v after %q, want %s after %q", c.Status.Phase, c.Status.Error, got, tt.phase, tt.ran)
			}
			if tt.ran == "" {
				return
			}
			if diff := cmp.Diff([]any{"because"}, e.stepRuns(name)[0].Spec.Inputs["args"]); diff != "" {
				t.Errorf("the answer that undo got (-want +got):\n%s", diff)
			}
		})
	}
}

func TestFinallyOfAPersonsOwnStepsAsksNobodyAgain(t *testing.T) {
	t.Parallel()
	spec := func(more string) string {
		return `{"steps": [{"name": "a", "target": "node/box", "action": "notify"}, {"name": "q", "ask": {"type": "text", "prompt": "Why` + more + `?"}}],
			"finally": [{"name": "undo", "target": "node/box", "action": "exec", "with": {"args": ["rm"]}}]}`
	}
	for what, tt := range map[string]struct {
		by    apply.Request
		stop  func(e planned, name string)
		phase kinds.Phase
		ran   string
	}{
		"rejected": {
			stop: func(e planned, name string) { e.say(name, "") }, phase: kinds.PhaseDenied, ran: "a Succeeded, undo Succeeded",
		},
		"the spec changed by themselves": {
			stop: func(e planned, _ string) { e.planOn(spec(" not")); e.recheck() }, phase: kinds.PhaseStale, ran: "a Succeeded, undo Succeeded",
		},
		// What the steps were made from is what counts, whoever wrote the spec since.
		"written through the API, and by a person since": {
			by:   apply.Request{FieldManager: "web", Surface: principal.Web},
			stop: func(e planned, _ string) { e.takeOver(spec(" not")) }, ran: "a Succeeded, undo AwaitingInput",
		},
		"written by an agent, and by a person since": {
			by:   apply.Request{Principal: claude},
			stop: func(e planned, _ string) { e.takeOver(spec(" not")) }, ran: "a Succeeded, undo AwaitingInput",
		},
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			e := newPlanEnv(t, "")
			obj := e.object("Plan", "shop", spec(""))
			tt.by.Objects = []object.Object{obj}
			if _, err := e.try(tt.by); err != nil {
				t.Fatal(err)
			}
			name := e.goes(obj, `{}`)
			e.asked(name)
			tt.stop(e, name)
			e.executor.Submit(name)
			e.eventually("undo to run or to ask", func() bool { got := e.ran(name); return got == tt.ran || strings.Contains(got, "undo AwaitingInput") })
			if got := e.ran(name); got != tt.ran {
				t.Fatalf("steps = %s, want %s", got, tt.ran)
			}
			if tt.phase != "" {
				if c := e.settled(name); c.Status.Phase != tt.phase {
					t.Errorf("run = %s %+v, want %s", c.Status.Phase, c.Status.Error, tt.phase)
				}
			}
		})
	}
}

// recheck looks again at each Run that waits, as the kernel does after an apply.
func (e planned) recheck() {
	e.t.Helper()
	if err := e.executor.Recheck(e.t.Context()); err != nil {
		e.t.Fatal(err)
	}
}

// takeOver applies the Plan shop with spec from the root files, whoever holds its fields.
func (e planned) takeOver(spec string) {
	e.t.Helper()
	if _, err := e.try(apply.Request{Objects: []object.Object{e.object("Plan", "shop", spec)}, Force: true}); err != nil {
		e.t.Fatal(err)
	}
	e.recheck()
}

func TestARunIsJudgedByTheStepsOfItsOwnActionAlone(t *testing.T) {
	t.Parallel()
	files := planFiles(openNode(jobFiles("", "", "    - { name: go, steps: [{ target: node/box, action: notify }] }\n")), "policies: [{ name: asks, kind: Node, action: exec-root, approve: owner }]\n")
	files["pkgs/svc/defs/plan.yaml"] = strings.Replace(planKind, "          properties:\n", "          properties:\n            checks: { type: array, x-up1x-template: false }\n", 1) +
		"    - { name: inspect, stepsFrom: { path: spec.checks } }\n"
	e := planned{newLifecycleEnvWith(t, files), t.TempDir()}
	e.converge(e.object("Node", "box", `{}`), e.object("Node", "far", `{}`))
	obj := e.planOn(`{"steps": [{"name": "deploy", "target": "node/far", "action": "wipe"}], "checks": [{"name": "look", "target": "node/box", "action": "notify", "with": {"do": "wait", "file": "DIR/look"}}, {"name": "more", "target": "node/box", "action": "notify"}]}`)
	plan := e.dryRun(obj, "inspect").Status.Plan
	if changes, _ := plan["changes"].([]any); len(changes) != 2 || plan["warnings"] != nil {
		t.Errorf("plan of inspect = %v, want its two steps alone, and no warning of deploy", plan)
	}
	if plan := e.dryRun(obj, "run").Status.Plan; plan["warnings"] == nil {
		t.Errorf("plan of run = %v, want the warning of deploy", plan)
	}
	name := e.request(obj, "inspect")
	e.begun(e.dir, "look")
	e.converge(e.object("Node", "far", `{"size": 3}`))
	touch(t, filepath.Join(e.dir, "look"))
	e.wantDone(e.settled(name), "look Succeeded, more Succeeded")
}

func TestAQuestionIsText(t *testing.T) {
	t.Parallel()
	e := newPlanEnv(t, "")
	obj := e.planOn(`{"inputs": {"properties": {"any": {}}}, "steps": [{"name": "q", "ask": {"type": "text", "prompt": "${inputs.any}"}}]}`)
	for _, any := range []string{`["red", "blue"]`, `{"a": "b"}`, `null`, `" "`} {
		c := e.ends(obj, `{"any": `+any+`}`)
		e.wantFailed(c, "step q: the question ", "")
		if n := len(e.inputs(c.Record.Object.Metadata.Name)); n != 0 {
			t.Errorf("%d questions of %s, want none", n, any)
		}
	}
	for any, want := range map[string]string{`3`: "3", `true`: "true", `"Why?"`: "Why?"} {
		name := e.goes(obj, `{"any": `+any+`}`)
		if ins := e.asked(name); ins[0].Object.Spec["prompt"] != want {
			t.Errorf("prompt of %s = %v, want %q", any, ins[0].Object.Spec["prompt"], want)
		}
		e.say(name, "x")
		e.settled(name)
	}
}

func TestACallThatAnotherActionMakesAndNobodyCanNameFailsNoRun(t *testing.T) {
	t.Parallel()
	files := planFiles(openNode(jobFiles("", "", "    - { name: go, steps: [{ target: node/box, action: notify }] }\n")), "")
	files["pkgs/svc/defs/plan.yaml"] = strings.Replace(planKind, "          properties:\n", "          properties:\n            checks: { type: array, x-up1x-template: false }\n", 1) +
		"    - { name: inspect, stepsFrom: { path: spec.checks } }\n"
	files["pkgs/svc/defs/flow.yaml"] = flowFiles()["pkgs/svc/defs/flow.yaml"]
	files["pkgs/svc/up1x-package.yaml"] = strings.Replace(files["pkgs/svc/up1x-package.yaml"], "[Db, App, Node]", "[Db, App, Node, Flow]", 1)
	e := planned{newLifecycleEnvWith(t, files), t.TempDir()}
	e.apply(e.object("Flow", "good", `{"test": {"do": "orchestrate", "steps": []}}`), e.object("Flow", "bad", `{"test": {"calls": [{"target": "nope/x", "action": "run"}]}}`))
	obj := e.planOn(`{"steps": [{"name": "deploy", "target": "flow/bad", "action": "notify"}], "checks": [{"name": "look", "target": "flow/good", "action": "notify"}]}`)
	e.wantDone(e.settled(e.request(obj, "inspect")), "look Succeeded")
	if c := e.ends(obj, `{}`); c.Status.Phase != kinds.PhaseFailed || !strings.Contains(c.Status.Error.Message, "nope") {
		t.Errorf("run = %s %+v, want it to fail for the call of its own step", c.Status.Phase, c.Status.Error)
	}
}
