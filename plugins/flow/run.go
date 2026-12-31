package flow

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/up1x/up1x/sdk"
)

// Phases of a step as expressions read them in steps.<name>.phase: the
// phase of its child Run, or Skipped for one whose when was false.
const (
	phaseSucceeded = "Succeeded"
	phaseSkipped   = "Skipped"
)

// retried are the phases of a child Run after which a step with retry
// runs again.
var retried = []string{"Failed", "Cancelled", "Expired"}

// ended are the phases in which a child Run never changes again.
var ended = []string{"Succeeded", "Failed", "Cancelled", "Expired", "Denied", "Stale", "Compensated"}

// checkpoint is what a Run of a Workflow keeps between its invokes. What
// its steps gave is not kept: each invoke learns it again from run/create,
// which returns the child Run of the same key.
type checkpoint struct {
	started map[string]bool      // the steps whose child Run was asked for
	asks    map[string]string    // the Input each step that asks asked for
	tries   map[string]int       // the retries of each step so far
	retryAt map[string]time.Time // when a step that failed runs again
}

func readCheckpoint(m map[string]any) checkpoint {
	cp := checkpoint{started: map[string]bool{}, asks: map[string]string{}, tries: map[string]int{}, retryAt: map[string]time.Time{}}
	for _, s := range asSlice(m["started"]) {
		name, _ := s.(string)
		cp.started[name] = true
	}
	asks, _ := m["asks"].(map[string]any)
	for k, v := range asks {
		cp.asks[k], _ = v.(string)
	}
	tries, _ := m["tries"].(map[string]any)
	for k, v := range tries {
		cp.tries[k] = number(v)
	}
	at, _ := m["retryAt"].(map[string]any)
	for k, v := range at {
		s, _ := v.(string)
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			cp.retryAt[k] = t
		}
	}
	return cp
}

func (cp checkpoint) value() map[string]any {
	at := map[string]string{}
	for k, v := range cp.retryAt {
		at[k] = v.UTC().Format(time.RFC3339Nano)
	}
	return map[string]any{"started": slices.Sorted(maps.Keys(cp.started)), "asks": cp.asks, "tries": cp.tries, "retryAt": at}
}

// kernel is what a Run of a Workflow asks of the kernel.
type kernel interface {
	CreateRun(ctx context.Context, n sdk.NewRun) (sdk.CreatedRun, error)
	SaveCheckpoint(ctx context.Context, cp map[string]any) error
	RequestInput(ctx context.Context, in sdk.InputRequest) (string, error)
}

// runner is one invoke of the action run of a Workflow.
type runner struct {
	k       kernel
	run     string // the name of the Run
	inputs  map[string]any
	answers map[string]any
	now     time.Time
	cp      checkpoint
	// What the invoke learned of each step that ended: its phase and
	// outputs.
	done    map[string]map[string]any
	waiting []string  // the child Runs that have not ended
	wakeAt  time.Time // when a step runs again, or zero
	retry   []*step   // the steps that failed and run again
	toAsk   []*step   // the steps whose question is to be asked
	asked   []string  // the Inputs asked for and not answered
	failed  []string  // the steps that failed and stop the Workflow
	// why says why each of failed did.
	why map[string]string
}

// runWorkflow runs the Workflow of r: each step whose steps before it
// ended, as a child Run, until every step ended, a step waits, or one
// failed.
func runWorkflow(ctx context.Context, r *sdk.Request) (*sdk.Result, error) {
	wf, ps := compile(r.Object)
	if len(ps) > 0 {
		return nil, &sdk.Error{Code: sdk.CodeInvalidInput, Reason: "InvalidSpec", Message: fmt.Sprintf("%s: %s", ps[0].Field, ps[0].Message)}
	}
	return (&runner{k: r, run: r.Run, inputs: r.Inputs, answers: r.Answers, now: time.Now()}).do(ctx, wf, r.Checkpoint)
}

// do learns first how every step already started went, and only when none
// failed retries steps and starts new ones. A question is asked only when
// nothing else runs: an invoke ends either waiting for child Runs or
// awaiting Inputs, never both.
func (x *runner) do(ctx context.Context, wf *workflow, checkpoint map[string]any) (*sdk.Result, error) {
	x.cp = readCheckpoint(checkpoint)
	x.done, x.why = map[string]map[string]any{}, map[string]string{}
	for _, start := range []bool{false, true} {
		if start && len(x.failed) > 0 {
			break
		}
		for _, s := range wf.steps {
			if err := x.step(ctx, s, start); err != nil {
				return nil, err
			}
		}
	}
	if len(x.failed) == 0 && len(x.waiting) == 0 && x.wakeAt.IsZero() {
		for _, s := range x.toAsk {
			if err := x.ask(ctx, s); err != nil {
				return nil, err
			}
		}
	}
	switch {
	case len(x.asked) > 0:
		return nil, sdk.AwaitingInput(x.asked...)
	case len(x.waiting) > 0 || !x.wakeAt.IsZero():
		return nil, sdk.Waiting(sdk.Wait{Runs: x.waiting, WakeAt: x.wakeAt})
	case len(x.failed) > 0:
		return nil, x.failure(wf)
	}
	outputs, err := fill(wf.outputs, x.vars())
	if err != nil {
		return nil, &sdk.Error{Code: sdk.CodeInvalidInput, Reason: "InvalidOutput", Message: "outputs: " + err.Error()}
	}
	out, _ := outputs.(map[string]any)
	return &sdk.Result{Outputs: out}, nil
}

// failure is the error of a Workflow that a step stopped.
func (x *runner) failure(wf *workflow) error {
	ok := []any{}
	for _, s := range wf.steps {
		if x.done[s.name]["phase"] == phaseSucceeded {
			ok = append(ok, s.name)
		}
	}
	each := make([]string, len(x.failed))
	for i, name := range x.failed {
		each[i] = fmt.Sprintf("step %s failed: %s", name, x.why[name])
	}
	msg := strings.Join(each, "; ")
	if len(ok) > 0 {
		msg += fmt.Sprintf("; the steps that succeeded: %v", ok)
	}
	return &sdk.Error{
		Code: sdk.CodeInternalError, Reason: "StepFailed", Message: msg,
		Details: map[string]any{"failed": toAny(x.failed), "succeeded": ok},
	}
}

// step learns how s went, once the steps it depends on ended. With start
// it also retries s or starts it; without, only a step already started is
// followed, and whether a step runs at all is judged.
func (x *runner) step(ctx context.Context, s *step, start bool) error {
	if start && len(x.failed) > 0 {
		// Nothing starts or runs again once a step stopped the Workflow.
		return nil
	}
	if x.done[s.name] != nil || slices.Contains(x.retry, s) && !start {
		return nil
	}
	for _, d := range s.deps {
		if x.done[d] == nil {
			return nil
		}
	}
	vars := x.vars()
	run := !s.skip
	if run && s.when != nil {
		v, err := eval(s.when, vars)
		if err != nil {
			x.fail(s, "when", err)
			return nil
		}
		b, ok := v.(bool)
		if !ok {
			x.fail(s, "when", fmt.Errorf("gives %T, not a bool", v))
			return nil
		}
		run = b
	}
	if !run {
		x.end(s, phaseSkipped, nil)
		return nil
	}
	if s.ask != nil {
		x.answer(s, start)
		return nil
	}
	return x.actionStep(ctx, s, vars, start)
}

// answer takes the answer to the question of s, or notes that it is to be
// asked.
func (x *runner) answer(s *step, start bool) {
	in := x.cp.asks[s.name]
	switch {
	case in == "":
		if start {
			x.toAsk = append(x.toAsk, s)
		}
	case x.answers[in] != nil:
		x.end(s, phaseSucceeded, map[string]any{"value": x.answers[in]})
	case !start:
		// Asked before and not answered yet: the Run still awaits it.
		x.asked = append(x.asked, in)
	}
}

// ask asks the question of s.
func (x *runner) ask(ctx context.Context, s *step) error {
	prompt, err := fill(s.ask.prompt, x.vars())
	if err != nil {
		x.fail(s, "ask.prompt", err)
		return nil
	}
	req := sdk.InputRequest{Type: s.ask.typ, Prompt: fmt.Sprint(prompt)}
	if s.ask.typ == askChoice {
		req.Schema = map[string]any{"enum": toAny(s.ask.options)}
	}
	// shortcut: input/request takes no idempotency key, so a plugin that
	// dies before the checkpoint below asks again on its next invoke.
	in, err := x.k.RequestInput(ctx, req)
	if err != nil {
		x.fail(s, "ask", err)
		return nil
	}
	x.cp.asks[s.name] = in
	x.asked = append(x.asked, in)
	return x.k.SaveCheckpoint(ctx, x.cp.value())
}

// actionStep runs the action of s as a child Run, with its key, or learns
// how the child Run of that key went, and retries it as retry says. Only
// with start does it make a child Run that was not asked for yet.
func (x *runner) actionStep(ctx context.Context, s *step, vars map[string]any, start bool) error {
	if !x.cp.started[s.name] && !start {
		return nil
	}
	with, err := fill(s.with, vars)
	if err != nil {
		x.fail(s, "with", err)
		return nil
	}
	inputs, _ := with.(map[string]any)
	if !x.cp.started[s.name] {
		x.cp.started[s.name] = true
		if err := x.k.SaveCheckpoint(ctx, x.cp.value()); err != nil {
			return err
		}
	}
	for {
		try := x.cp.tries[s.name]
		key := x.run + "/" + s.name
		if try > 0 {
			key += "/" + strconv.Itoa(try)
		}
		child, err := x.k.CreateRun(ctx, sdk.NewRun{TargetRef: s.target, Action: s.action, Inputs: inputs, IdempotencyKey: key, Timeout: s.timeout})
		if err != nil {
			x.fail(s, "run", err)
			return nil
		}
		phase, _ := child.Run.Status["phase"].(string)
		switch {
		case phase == phaseSucceeded:
			outputs, _ := child.Run.Status["outputs"].(map[string]any)
			x.end(s, phase, outputs)
			return nil
		case !slices.Contains(ended, phase):
			x.waiting = append(x.waiting, child.Run.Name())
			return nil
		case slices.Contains(retried, phase) && try < s.retries:
			if !start {
				// Retried only once no other step failed.
				x.retry = append(x.retry, s)
				return nil
			}
			if later, err := x.retryLater(ctx, s, try); later || err != nil {
				return err
			}
		default:
			x.stop(s, phase, whyEnded(child.Run.Status))
			return nil
		}
	}
}

// retryLater counts the next try of s, after try, once its backoff passed,
// or reports that it runs later.
func (x *runner) retryLater(ctx context.Context, s *step, try int) (bool, error) {
	at, ok := x.cp.retryAt[s.name]
	if !ok && s.backoff > 0 {
		at = x.now.Add(s.backoff)
		x.cp.retryAt[s.name] = at
		if err := x.k.SaveCheckpoint(ctx, x.cp.value()); err != nil {
			return false, err
		}
	}
	if x.now.Before(at) {
		if x.wakeAt.IsZero() || at.Before(x.wakeAt) {
			x.wakeAt = at
		}
		return true, nil
	}
	x.cp.tries[s.name] = try + 1
	delete(x.cp.retryAt, s.name)
	return false, x.k.SaveCheckpoint(ctx, x.cp.value())
}

// fail records that s failed, with no Run or after its Run was refused,
// because of err in field: the Workflow stops unless the step may fail.
func (x *runner) fail(s *step, field string, err error) {
	x.stop(s, "Failed", fmt.Sprintf("%s: %v", field, err))
}

// stop records that s ended in phase, other than phaseSucceeded, because of why, which
// stops the Workflow unless the step may fail.
func (x *runner) stop(s *step, phase, why string) {
	x.end(s, phase, nil)
	if !s.continueOnError {
		x.failed = append(x.failed, s.name)
		x.why[s.name] = why
	}
}

// whyEnded says why a Run with the status st ended other than Succeeded.
func whyEnded(st map[string]any) string {
	e, _ := st["error"].(map[string]any)
	for _, v := range []any{e["message"], e["reason"], st["phase"]} {
		if text, _ := v.(string); text != "" {
			return text
		}
	}
	return ""
}

// end records that s ended in phase with outputs.
func (x *runner) end(s *step, phase string, outputs map[string]any) {
	if outputs == nil {
		outputs = map[string]any{}
	}
	x.done[s.name] = map[string]any{"phase": phase, "outputs": outputs}
}

// vars are the variables of the expressions: inputs, and steps with the
// steps that ended.
func (x *runner) vars() map[string]any {
	steps := make(map[string]any, len(x.done))
	for k, v := range x.done {
		steps[k] = celValue(v)
	}
	inputs := x.inputs
	if inputs == nil {
		inputs = map[string]any{}
	}
	return map[string]any{"inputs": celValue(inputs), "steps": steps}
}

func toAny(s []string) []any {
	out := make([]any, len(s))
	for i, v := range s {
		out[i] = v
	}
	return out
}
