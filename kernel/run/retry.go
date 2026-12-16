package run

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/store"
)

// Reasons with which a retry is refused.
const (
	// ReasonNotRetryable: the Run has not ended, it succeeded, or its
	// target is another object now.
	ReasonNotRetryable = "NotRetryable"
	// ReasonSpecChanged: the effective spec of the target of a Run of an
	// orchestrator changed since the Run, so a retry that reuses its steps
	// would not run what it ran.
	ReasonSpecChanged = "SpecChanged"
	// ReasonStepChanged: a step that succeeded in an earlier Run that a
	// retry reuses would run otherwise now.
	ReasonStepChanged = "StepChanged"
	// ReasonChildNotSettled: a child of a Run of an orchestrator that a
	// retry would follow has not ended, or its outcome is not settled yet,
	// so the retry could run its step a second time.
	ReasonChildNotSettled = "ChildNotSettled"
	// ReasonRetryChainGone: a Run whose steps a redrive reuses is gone, so
	// what its steps did is not known any more.
	ReasonRetryChainGone = "RetryChainGone"
	// ReasonNestedRedrive: a step of a Run that a redrive would run again
	// orchestrates steps of its own, which would all run again.
	ReasonNestedRedrive = "NestedRedrive"
)

// Retry fills in r, whose Target and Render are set, for a Run that
// retries old: the same action, inputs and dry run, with the internal key
// retry/<old>, so that asking again before the new Run ends returns it. A
// retry of a Run of an orchestrator reuses the steps that succeeded in old
// unless fromStart, and then needs the effective spec of its target to be
// the one old ran with.
func (r *Request) Retry(ctx context.Context, tx *store.Tx, old Created, fromStart bool) error {
	name := old.Record.Object.Metadata.Name
	if p := old.Status.Phase; !p.Retry() {
		return errorf(CodeConflict, ReasonNotRetryable, "Run %s is %s; only a Run that ended other than Succeeded is retried", name, p)
	}
	if old.Spec.ParentRun != "" && old.Spec.Surface == string(principal.Orchestrator) {
		return errorf(CodeConflict, ReasonNotRetryable, "Run %s is a step of Run %s; retry the parent Run", name, old.Spec.ParentRun)
	}
	t := r.Target.Object
	if t.Metadata.UID != old.Spec.Target.UID {
		return errorf(CodeConflict, ReasonNotRetryable, "the target %s %s of Run %s is another object now; run the action anew", t.Kind, t.Metadata.Name, name)
	}
	if old.Status.Composition && !fromStart {
		// shortcut: the calls of a Run on a Composition that succeeded are not reused yet; reuse them as a redrive does when needed.
		return errorf(CodeConflict, ReasonNotRetryable, "Run %s is on a Composition, whose calls a retry does not reuse yet; retry it with --from-start", name)
	}
	fromStart = fromStart && old.Status.Orchestrator
	if old.Status.Orchestrator {
		if err := r.checkRedrive(ctx, tx, old, fromStart); err != nil {
			return err
		}
	}
	key := "retry/" + name
	if fromStart {
		key += "/from-start"
	}
	r.Action, r.Inputs, r.DryRun = old.Spec.Action, old.Spec.Inputs, old.Spec.DryRun
	r.Key, r.Internal, r.RetryOf, r.FromStart = "", key, name, fromStart
	return nil
}

// checkRedrive refuses a retry of old, a Run of an orchestrator: unless
// fromStart, when the effective spec of its target is not the one old ran
// with; either way, while a child of old, or of a Run whose steps the retry
// reuses, has not ended and settled.
func (r *Request) checkRedrive(ctx context.Context, tx *store.Tx, old Created, fromStart bool) error {
	name, t := old.Record.Object.Metadata.Name, r.Target.Object
	chain := []string{name}
	if !fromStart {
		changed := t.Metadata.Generation != old.Status.Generation
		if old.Status.EffectiveDigest != "" && r.Render != nil {
			d, err := jcs.Digest(r.Render.Spec)
			if err != nil {
				return err
			}
			changed = d != old.Status.EffectiveDigest
		}
		if changed {
			return errorf(CodeConflict, ReasonSpecChanged,
				"the spec of %s %s changed since Run %s, whose steps a retry reuses; retry it with --from-start, or run the action anew", t.Kind, t.Metadata.Name, name)
		}
		earlier, err := redrives(ctx, tx, old)
		if err != nil {
			return err
		}
		chain = append(chain, earlier...)
	}
	// shortcut: every Run is read to find the children; label the children of an orchestrator when retries get slow.
	runs, err := withLabels(ctx, tx, nil)
	if err != nil {
		return err
	}
	// Every descendant, not only the children: a child that orchestrates
	// may still run steps of its own.
	family := map[string]bool{}
	for _, n := range chain {
		family[n] = true
	}
	for grew := true; grew; {
		grew = false
		for _, c := range runs {
			if n := c.Record.Object.Metadata.Name; family[c.Spec.ParentRun] && !family[n] {
				family[n], grew = true, true
				if !c.Status.Phase.Final() || c.Unsettled() {
					return errorf(CodeConflict, ReasonChildNotSettled,
						"Run %s, a descendant of Run %s, is %s and not settled; retry once it ended", n, name, c.Status.Phase)
				}
			}
		}
	}
	if fromStart {
		return nil
	}
	for _, c := range runs {
		if slices.Contains(chain, c.Spec.ParentRun) && c.Status.Orchestrator && c.Status.Phase != kinds.PhaseSucceeded {
			// shortcut: a redrive does not redrive a child that orchestrates, which would run its steps that succeeded again.
			return errorf(CodeConflict, ReasonNestedRedrive,
				"Run %s, a step of Run %s, orchestrates steps of its own and did not succeed; retry with --from-start, or run the action anew", c.Record.Object.Metadata.Name, c.Spec.ParentRun)
		}
	}
	return nil
}

// redrives returns the earlier Runs whose steps that succeeded the Run c of
// an orchestrator reuses, nearest first: the Run it retries, and so on back
// to one that ran from the start. One that is gone is a conflict.
func redrives(ctx context.Context, tx *store.Tx, c Created) ([]string, error) {
	var out []string
	for c.Spec.RetryOf != "" && !c.Spec.FromStart {
		out = append(out, c.Spec.RetryOf)
		prev, err := Get(ctx, tx, c.Spec.RetryOf)
		if errors.Is(err, store.ErrNotFound) {
			return nil, errorf(CodeConflict, ReasonRetryChainGone,
				"Run %s, whose steps Run %s reuses, is gone; retry with --from-start, or run the action anew", c.Spec.RetryOf, c.Record.Object.Metadata.Name)
		}
		if err != nil {
			return nil, err
		}
		c = prev
	}
	return out, nil
}

// redriven returns the child that succeeded for the same step in one of
// the earlier Runs that the parent of req reuses: with its key, the name of
// that Run in place of the parent's, as it is or with /<try> after it. One
// that would run with another digest now is a conflict: the step is
// neither reused nor run again.
func redriven(ctx context.Context, tx *store.Tx, req Request, spec kinds.RunSpec, digest string) (Created, bool, error) {
	step, ok := strings.CutPrefix(spec.IdempotencyKey, req.ParentRun+"/")
	if len(req.Redrives) == 0 || !ok {
		return Created{}, false, nil
	}
	runs, err := withLabels(ctx, tx, map[string]string{LabelTarget: spec.Target.UID})
	if err != nil {
		return Created{}, false, err
	}
	for _, old := range req.Redrives {
		for _, c := range runs {
			if c.Spec.ParentRun != old || c.Spec.Action != spec.Action || c.Spec.DryRun ||
				c.Status.Phase != kinds.PhaseSucceeded || !sameStep(c.Spec.IdempotencyKey, old+"/"+step) {
				continue
			}
			if c.Status.Digest != digest {
				return Created{}, false, errorf(CodeConflict, ReasonStepChanged,
					"step %s succeeded in Run %s, and would run otherwise now; retry with --from-start, or run the action anew", step, old)
			}
			c.Existing = true
			return c, true, nil
		}
	}
	return Created{}, false, nil
}

// sameStep reports whether key is base, or base/<try> with try only
// digits.
func sameStep(key, base string) bool {
	rest, ok := strings.CutPrefix(key, base)
	if !ok || rest == "" {
		return ok
	}
	try, ok := strings.CutPrefix(rest, "/")
	return ok && try != "" && strings.Trim(try, "0123456789") == ""
}

// ownChild reports whether the Run c of an orchestrator is the parent of
// child, or reuses it from an earlier Run it retries.
func ownChild(ctx context.Context, tx *store.Tx, c, child Created) (bool, error) {
	if child.Spec.ParentRun == c.Record.Object.Metadata.Name {
		return true, nil
	}
	earlier, err := redrives(ctx, tx, c)
	return slices.Contains(earlier, child.Spec.ParentRun), err
}
