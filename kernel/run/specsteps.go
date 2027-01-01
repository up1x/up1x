package run

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"time"

	"github.com/up1x/up1x/kernel/expr"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/rbac"
	"github.com/up1x/up1x/kernel/store"
)

// stepsFromSpec does for the Running Run c, of an action that takes its steps from the spec of
// its target, which v holds, what is not for one whose steps its Definition writes: it ends a
// dry run with the plan, and stops c once what it was judged by changed or it ran past its
// bound. It reports whether there is no more to do.
func (x *Executor) stepsFromSpec(ctx context.Context, tx *store.Tx, c *Created, v view, children map[string]Created, now time.Time) (moved, bool, error) {
	if x.Draining() && StateOf(c.Status).Condition == WaitingForChildren {
		// Drain may have come after the Executor looked whether it did.
		if left, err := nothingWaits(ctx, tx, *c); err != nil || left {
			return moved{}, true, err
		}
	}
	event, why := Event(""), ""
	switch {
	case c.Status.Cancelling:
		return moved{}, false, nil
	case v.changed != "":
		event, why = DigestChanged, v.changed
	case c.Spec.DryRun:
		return moved{}, true, planCalls(ctx, tx, c, v.res.CallsOf(c.Spec.Action), true, v.env.Catalog, now)
	case remaining(*c, boundOf(*c, v.res), now) <= 0:
		event, why = TimedOut, pastBound
	default:
		return moved{}, false, nil
	}
	if stops, err := stopSteps(ctx, tx, c, event, why, now); err != nil || stops {
		if err == nil {
			err = c.Save(ctx, tx)
		}
		return moved{again: true}, true, err
	}
	var open []string
	for _, child := range children {
		if !child.Status.Phase.Final() {
			open = append(open, child.Record.Object.Metadata.Name)
		}
	}
	slices.Sort(open)
	if event == DigestChanged {
		return moved{cancel: open}, true, stale(ctx, tx, c, v, now)
	}
	if err := c.Advance(event, "", why, now); err != nil {
		return moved{}, true, err
	}
	return moved{cancel: open}, true, c.Save(ctx, tx)
}

// stopSteps makes c, of an action that takes its steps from the spec, stop them and run those
// of finally before it ends by e, because of why, and reports whether it does. It does not when
// there is no finally, or no step ran: then c ends at once. The caller saves c, and ends the
// Inputs that it waited for.
func stopSteps(ctx context.Context, tx *store.Tx, c *Created, e Event, why string, now time.Time) (bool, error) {
	if !c.Status.Orchestrator || !c.keepsSpec() || c.Status.Cancelling {
		return false, nil
	}
	if ran, _, err := stepRuns(ctx, tx, *c); err != nil || !ran {
		return false, err
	}
	if err := c.unask(now); err != nil {
		return false, err
	}
	c.Status.Cancelling, c.Status.EndsAs = true, &kinds.RunEnding{Event: string(e), Message: why}
	return true, nil
}

// stopOr stops the steps of c as stopSteps does, or else ends c at once by e, because of why.
func stopOr(ctx context.Context, tx *store.Tx, c *Created, e Event, why string, now time.Time) error {
	if stops, err := stopSteps(ctx, tx, c, e, why, now); err != nil || stops {
		return err
	}
	return c.Advance(e, "", why, now)
}

// wake makes c, when it waits for its child Runs, wait no more: only then can it fail.
func (c *Created) wake(now time.Time) error {
	if StateOf(c.Status).Condition != WaitingForChildren {
		return nil
	}
	return c.Advance(Wake, "", "", now)
}

// unask makes c, when it waits for the answers to questions of its steps, wait no more.
func (c *Created) unask(now time.Time) error {
	if c.Status.Phase != kinds.PhaseAwaitingInput {
		return nil
	}
	c.Status.Obligations = nil
	return c.Advance(InputAnswered, "", "", now)
}

// makeStep makes the child Run of the step that cl calls of the Run c, whose target v holds
// and whose spec has the step, with the key key. It is a Run of its own, judged as it comes:
// one deeper than c, for the RunJudged.Principal of c.
func (x *Executor) makeStep(ctx context.Context, tx *store.Tx, c Created, v view, cl call, key string, now time.Time) (Created, error) {
	if expr.ContainsUnknown(cl.inputs) {
		return Created{}, errorf(CodeInvalidInput, ReasonCallFailed, "its inputs read a value that no step gave")
	}
	by, err := principal.Parse(c.Status.Judged.Principal)
	if err != nil {
		return Created{}, err
	}
	req := Request{
		Target: cl.rec, Render: cl.res, Step: cl.id, Action: cl.action, Inputs: cl.inputs,
		Internal: key, ParentRun: c.Record.Object.Metadata.Name, Orchestrated: true, RetryOf: cl.retryOf, TimeoutMs: cl.timeoutMs,
		Principal: by, CreatedBy: principal.Kernel, Surface: principal.Orchestrator, OnBehalfOf: c.Spec.OnBehalfOf,
		Depth: ChildDepth(c.Spec.Depth, false), PolicyDigest: v.env.Policies.Digest(), Now: now, Direct: true, Sealer: v.sealer,
	}
	err = mayCreate(ctx, tx, v.env, cl.res.Kind, req, object.Key{}, nil)
	if e, ok := errors.AsType[*rbac.Error](err); ok {
		err = errorf(CodeDenied, rbac.ReasonForbidden, "%s", e.Message)
	}
	if err != nil {
		return Created{}, err
	}
	child, err := Create(ctx, tx, req)
	if err != nil {
		return Created{}, err
	}
	switch text := cannotUndo(child); {
	case text == "":
	case c.Status.Logs != kinds.LogsEphemeral:
		_, err = tx.AppendLog(ctx, c.Record.Object.Metadata.UID, "stderr", []byte(text))
	case x.opts.Followed != nil:
		x.opts.Followed.Add(c.Record.Object.Metadata.Name, "stderr", text)
	}
	return child, err
}

// wait saves c while steps of it are open. One that takes them from the spec then waits for them
// as any orchestrator does, and for the time of the next try of one that failed. was is its
// status before this look, which stays when it waits for the same still.
func (r *stepRound) wait(ctx context.Context, tx *store.Tx, was kinds.RunStatus) error {
	c := r.c
	if !c.Status.Orchestrator {
		return c.Save(ctx, tx)
	}
	w := &kinds.RunWaiting{}
	var wake time.Time
	for _, cc := range r.p.steps.Calls {
		switch {
		case !r.open[cc.ID]:
		case r.runs[cc.ID] != "":
			w.Runs = append(w.Runs, r.runs[cc.ID])
		default:
			if at := retryAt(cc, r.ran[cc.ID]); wake.IsZero() || at.Before(wake) {
				wake = at
			}
		}
	}
	if !wake.IsZero() {
		w.WakeAt = wake.UTC().Format(time.RFC3339Nano)
	}
	if reflect.DeepEqual(was.Waiting, w) {
		c.Status.Conditions, c.Status.Waiting = was.Conditions, was.Waiting
		return c.Save(ctx, tx)
	}
	if err := c.Advance(Waits, "", "", r.now); err != nil {
		return err
	}
	c.Status.Waiting = w
	return c.Save(ctx, tx)
}

// ask asks the questions of the steps of r.asks, once nothing else of the Run is under way: it
// waits either for child Runs or for answers. Each Input names its step, and is written as
// the Run is, so that no kernel asks twice.
func (r *stepRound) ask(ctx context.Context, tx *store.Tx) error {
	c := r.c
	var obligations []kinds.Obligation
	for _, s := range r.asks {
		in := kinds.InputSpec{Type: s.ask.Type}
		in.Prompt, _ = s.inputs["prompt"].(string)
		if s.ask.Type == kinds.InputChoice {
			in.Schema = map[string]any{"enum": toAny(s.ask.Options)}
		}
		name, err := nextInputName(ctx, tx, c.Record.Object.Metadata.Name)
		if err != nil {
			return err
		}
		if err := writeRequest(ctx, tx, *c, name, s.cc.ID, in, r.now); err != nil {
			return err
		}
		obligations = append(obligations, kinds.Obligation{Input: name})
	}
	if err := c.Advance(InputRequested, "", "", r.now); err != nil {
		return err
	}
	c.Status.Obligations = obligations
	return c.Save(ctx, tx)
}

// answered notes the answers to the questions of the steps of p that the Run c asked, or one
// that it redrives did: a step that was answered succeeded.
func (p *progress) answered(ctx context.Context, tx *store.Tx, c Created) error {
	asks := map[string]bool{}
	for _, cc := range p.steps.Calls {
		if cc.Step.Ask != nil {
			asks[cc.ID] = true
		}
	}
	if len(asks) == 0 {
		return nil
	}
	chain, err := redrives(ctx, tx, c)
	if err != nil {
		return err
	}
	for _, run := range append([]string{c.Record.Object.Metadata.Name}, chain...) {
		ins, err := requestedInputs(ctx, tx, run)
		if err != nil {
			return err
		}
		for _, in := range ins {
			id := in.Record.Object.Metadata.Labels[LabelStep]
			if asks[id] && p.ended[id] == nil && in.Status.Phase == kinds.InputSatisfied && len(in.Status.Answers) > 0 {
				p.end(id, string(kinds.PhaseSucceeded), map[string]any{"value": in.Status.Answers[len(in.Status.Answers)-1].Value})
			}
		}
	}
	return nil
}
