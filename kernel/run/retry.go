package run

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/store"
)

// Reasons with which a retry is refused.
const (
	// ReasonNotRetryable: the Run has not ended, it succeeded, or its
	// target is another object now.
	ReasonNotRetryable = "NotRetryable"
	// ReasonSpecChanged: the effective spec of the target of a Run that has
	// steps changed since the Run, so a retry that reuses them would not run
	// what it ran.
	ReasonSpecChanged = "SpecChanged"
	// ReasonStepChanged: a step that succeeded in an earlier Run that a
	// retry reuses would run otherwise now.
	ReasonStepChanged = "StepChanged"
	// ReasonChildNotSettled: a descendant of a Run that has steps, or of
	// another of its retries, or such a retry, has not ended, or its outcome
	// is not settled yet, so the retry could run a step a second time.
	ReasonChildNotSettled = "ChildNotSettled"
	// ReasonRetryChainGone: a Run whose steps a redrive reuses is gone, so
	// what its steps did is not known any more.
	ReasonRetryChainGone = "RetryChainGone"
	// ReasonRetriedSince: a later Run retries the Run already, so another
	// retry of it would run again what that one ran.
	ReasonRetriedSince = "RetriedSince"
)

// Retry fills in r, whose Target and Render are set, for a Run that
// retries old: the same action, inputs and dry run, with the internal key
// retry/<old>, so that asking again before the new Run ends returns it. A
// retry of a Run of an orchestrator, or on a Composition, reuses the steps
// that succeeded in old unless fromStart, and then needs the effective spec
// of its target to be the one old ran with. env renders what old called.
func (r *Request) Retry(ctx context.Context, tx *store.Tx, env Env, old Created, fromStart bool) error {
	name := old.Record.Object.Metadata.Name
	if p := old.Status.Phase; !p.Retry() {
		return errorf(CodeConflict, ReasonNotRetryable, "Run %s is %s; only a Run that ended other than Succeeded is retried", name, p)
	}
	if old.Spec.ParentRun != "" && (old.Spec.Surface == string(principal.Orchestrator) || isComposedChild(old)) {
		return errorf(CodeConflict, ReasonNotRetryable, "Run %s is a step of Run %s; retry the parent Run", name, old.Spec.ParentRun)
	}
	t := r.Target.Object
	if t.Metadata.UID != old.Spec.Target.UID {
		return errorf(CodeConflict, ReasonNotRetryable, "the target %s %s of Run %s is another object now; run the action anew", t.Kind, t.Metadata.Name, name)
	}
	fromStart = fromStart && old.hasSteps()
	key := "retry/" + name
	if fromStart {
		key += "/from-start"
	}
	if old.hasSteps() {
		if err := r.checkRedrive(ctx, tx, env.on(t.Metadata.UID), old, key, fromStart); err != nil {
			return err
		}
	}
	r.Action, r.Inputs, r.DryRun, r.CallerDir = old.Spec.Action, old.Spec.Inputs, old.Spec.DryRun, old.Spec.CallerDir
	r.Key, r.Internal, r.RetryOf, r.FromStart = "", key, name, fromStart
	return nil
}

// hasSteps reports whether the Run c runs others: the steps of an
// orchestrator, or the calls of a Composition.
func (c Created) hasSteps() bool {
	return c.Status.Orchestrator || c.Status.Composition
}

// checkRedrive refuses a retry of old, a Run that has steps, with key: while
// another Run of its family has not ended and settled; and unless fromStart, when
// a later Run retries it already, or redrivable refuses it. A retry with key that
// still stands is no new one: Create returns it, unless it only reads. The outcome
// of old itself need not be settled: the Executor writes it before that of any
// later Run.
func (r *Request) checkRedrive(ctx context.Context, tx *store.Tx, env Env, old Created, key string, fromStart bool) error {
	// shortcut: every Run is read to find the children; label the children of an orchestrator when retries get slow.
	runs, err := withLabels(ctx, tx, nil)
	if err != nil {
		return err
	}
	name := old.Record.Object.Metadata.Name
	for _, c := range runs {
		if c.Spec.RetryOf == name && c.Spec.IdempotencyKey == key && !c.Status.Phase.Retry() {
			return nil
		}
	}
	retries, family := familyOf(runs, name)
	latest := old
	for _, c := range runs {
		n := c.Record.Object.Metadata.Name
		if family[n] && n != name && (!c.Status.Phase.Final() || c.Unsettled() || c.changedOutputs()) {
			return errorf(CodeConflict, ReasonChildNotSettled,
				"Run %s, of the steps and the retries of Run %s, is %s and not settled; retry once it ended", n, name, c.Status.Phase)
		}
		if retries[n] && n > latest.Record.Object.Metadata.Name {
			latest = c
		}
	}
	if fromStart {
		return nil
	}
	if n := latest.Record.Object.Metadata.Name; n != name {
		hint := ""
		if latest.Status.Phase.Retry() {
			hint = "retry that one, "
		}
		return errorf(CodeConflict, ReasonRetriedSince,
			"Run %s was retried since, last by Run %s, which is %s; %sretry this one with --from-start, or run the action anew", name, n, latest.Status.Phase, hint)
	}
	return redrivable(ctx, tx, env, r.Target, r.Render, old, old.Spec.Inputs, runs)
}

// familyOf returns, by name, the retries among runs that the Run named name is
// one of, those that it retries and those that retry it, to any depth, and with
// those all their descendants: a child that has steps may still run some.
func familyOf(runs []Created, name string) (retries, family map[string]bool) {
	retries = map[string]bool{name: true}
	for grew := true; grew; {
		grew = false
		for _, c := range runs {
			if n, of := c.Record.Object.Metadata.Name, c.Spec.RetryOf; of != "" && retries[n] != retries[of] {
				retries[n], retries[of], grew = true, true, true
			}
		}
	}
	family = maps.Clone(retries)
	for grew := true; grew; {
		grew = false
		for _, c := range runs {
			if n := c.Record.Object.Metadata.Name; family[c.Spec.ParentRun] && !family[n] {
				family[n], grew = true, true
			}
		}
	}
	return retries, family
}

// redrivable refuses a redrive of old, a Run that has steps on the object rec,
// rendered as res, before it has any effect: when the effective spec of rec is
// not the one old ran with, when a call of a Composition that succeeded cannot be
// told to be what it would run now, and so in turn for each step that did not
// succeed and has steps of its own, which are redriven too. inputs are those of
// the new Run, which an orchestrator may give a step otherwise than before, and
// runs are all Runs.
func redrivable(ctx context.Context, tx *store.Tx, env Env, rec store.Record, res *render.Result, old Created, inputs map[string]any, runs []Created) error {
	if res == nil {
		// It does not render, so no Run is made on it.
		return nil
	}
	name, t := old.Record.Object.Metadata.Name, rec.Object
	changed := t.Metadata.Generation != old.Status.Generation
	if old.Status.EffectiveDigest != "" {
		d, err := effectiveDigest(res)
		if err != nil {
			return err
		}
		changed = d != old.Status.EffectiveDigest
	}
	if old.Status.Composition && old.Status.EffectiveDigest == "" {
		return errorf(CodeConflict, ReasonSpecChanged,
			"Run %s, of an older kernel, does not tell the spec of %s %s that it ran with; retry it with --from-start, or run the action anew", name, t.Kind, t.Metadata.Name)
	}
	if changed {
		return errorf(CodeConflict, ReasonSpecChanged,
			"the spec of %s %s changed since Run %s, whose steps a retry reuses; retry it with --from-start, or run the action anew", t.Kind, t.Metadata.Name, name)
	}
	chain, err := redrives(ctx, tx, old)
	if err != nil {
		return err
	}
	chain = append([]string{name}, chain...)
	if old.Status.Composition {
		return redrivableCalls(ctx, tx, env, rec, res, old, inputs, chain, runs)
	}
	for _, c := range runs {
		if !slices.Contains(chain, c.Spec.ParentRun) || !c.hasSteps() {
			continue
		}
		step, _ := stepOf(c.Spec)
		if next, ok := nestedStep(runs, chain, step, c.Spec); !ok || next.Record.Object.Metadata.Name != c.Record.Object.Metadata.Name {
			continue
		}
		ref := c.Spec.Target
		rec, err := tx.Get(ctx, object.Key{APIVersion: ref.APIVersion, Kind: ref.Kind, Namespace: object.DefaultNamespace, Name: ref.Name})
		if errors.Is(err, store.ErrNotFound) || (err == nil && rec.Object.Metadata.UID != ref.UID) {
			return stepChanged(step, c.Spec.ParentRun)
		}
		if err != nil {
			return err
		}
		own := env.on(ref.UID)
		res, err := own.Render(ctx, rec)
		if render.Reason(err) != "" {
			return stepChanged(step, c.Spec.ParentRun)
		}
		if err != nil {
			return err
		}
		// Which inputs the step gets is not known before the orchestrator asks for
		// it; the new Run is checked with them.
		if err := redrivable(ctx, tx, own, rec, res, c, c.Spec.Inputs, runs); err != nil {
			return err
		}
	}
	return nil
}

// stepChanged refuses a redrive that would run step, which ran in the Run
// named old, otherwise now.
func stepChanged(step, old string) error {
	return errorf(CodeConflict, ReasonStepChanged,
		"step %s ran in Run %s, and would run otherwise now; retry with --from-start, or run the action anew", step, old)
}

// redrivableCalls is redrivable for the calls of old, a Run on a Composition
// rendered as res, whose chain is it and the Runs that it retries, for a new Run
// with inputs.
func redrivableCalls(ctx context.Context, tx *store.Tx, env Env, rec store.Record, res *render.Result, old Created, inputs map[string]any, chain []string, runs []Created) error {
	earlier, err := earlierCalls(ctx, tx, chain)
	if err != nil {
		return err
	}
	outputs := map[string]map[string]any{}
	for i := 0; ; i++ {
		// The inputs of a call may read what those before it gave.
		cs, err := calls(ctx, tx, env, res, old.Spec.Action, inputs, outputs)
		if errors.Is(err, errCallInputs) {
			return errorf(CodeConflict, ReasonStepChanged, "a call of Run %s would run otherwise now: %v; retry with --from-start, or run the action anew", old.Record.Object.Metadata.Name, err)
		}
		if err != nil {
			return err
		}
		if i >= len(cs) {
			break
		}
		c, ok := earlier[cs[i].id]
		if !ok {
			continue
		}
		if err := redrivableCall(ctx, tx, env, rec, cs[i], c, runs); err != nil {
			return err
		}
		delete(earlier, cs[i].id)
		if c.Status.Phase == kinds.PhaseSucceeded {
			outputs[cs[i].id] = c.Status.Outputs
		}
	}
	for id, c := range earlier {
		if c.Status.Phase == kinds.PhaseSucceeded || c.hasSteps() {
			// The Composition no longer makes the call.
			return stepChanged(id, c.Spec.ParentRun)
		}
	}
	return nil
}

// redrivableCall is redrivable for the child Run c of the call cl of the
// Composition parent: when c succeeded, one that cl makes now has the same digest.
//
// shortcut: a call of a Composition whose own children read an output that this
// call changed counts as changed; keep its digest without those to reuse it too.
func redrivableCall(ctx context.Context, tx *store.Tx, env Env, parent store.Record, cl call, c Created, runs []Created) error {
	if c.Status.Phase != kinds.PhaseSucceeded && !c.hasSteps() {
		// It runs again, whatever it is now.
		return nil
	}
	changed := stepChanged(cl.id, c.Spec.ParentRun)
	rec, res := cl.rec, cl.res
	if cl.child != nil {
		var ok bool
		var err error
		if rec, ok, err = childRecord(ctx, tx, cl.child, parent); err != nil || !ok {
			return cmp.Or(err, changed)
		}
		res = cl.child.Result
	} else {
		env = env.on(c.Spec.Target.UID)
	}
	if res == nil || rec.Object.Metadata.UID != c.Spec.Target.UID || cl.action != c.Spec.Action {
		return changed
	}
	inputs, err := checkInputs(res.Inputs(cl.action), cl.inputs)
	if err != nil {
		return changed
	}
	if c.Status.Phase != kinds.PhaseSucceeded {
		return redrivable(ctx, tx, env, rec, res, c, inputs, runs)
	}
	s, err := SubjectOf(rec, res, cl.action, inputs, "", env.Policies.Digest())
	if err != nil {
		return changed
	}
	// The new Run has the folder of the caller of the one that it retries.
	s.CallerDir = c.Spec.CallerDir
	if d, err := s.Digest(); err != nil || d != c.Status.Digest {
		return cmp.Or(err, changed)
	}
	return nil
}

// earlierCalls returns the child Runs of the calls that the Runs named chain, on
// a Composition, made, by the id of the call: the one that succeeded, which a
// redrive reuses, or else the one of the first of chain that made any. One that
// is gone is a conflict: what it did is not known any more.
func earlierCalls(ctx context.Context, tx *store.Tx, chain []string) (map[string]Created, error) {
	out := map[string]Created{}
	for _, name := range chain {
		c, err := Get(ctx, tx, name)
		if err != nil {
			return nil, err
		}
		for _, rc := range c.Status.Calls {
			if _, err := Get(ctx, tx, rc.Run); errors.Is(err, store.ErrNotFound) {
				return nil, errorf(CodeConflict, ReasonRetryChainGone,
					"Run %s of call %s of Run %s is gone, so what it did is not known; retry with --from-start, or run the action anew", rc.Run, rc.ID, name)
			} else if err != nil {
				return nil, err
			}
		}
		children, err := childRuns(ctx, tx, name)
		if err != nil {
			return nil, err
		}
		for key, child := range children {
			id := strings.TrimPrefix(key, name+"/")
			if first, ok := out[id]; !ok || (first.Status.Phase != kinds.PhaseSucceeded && child.Status.Phase == kinds.PhaseSucceeded) {
				out[id] = child
			}
		}
	}
	return out, nil
}

// effectiveDigest returns the digest of the effective spec of the object
// rendered as res: for a Composition also of those of its children, to any
// depth, without the values that one reads from another, which a Run on it may
// change itself.
func effectiveDigest(res *render.Result) (string, error) {
	d, err := jcs.Digest(res.Spec)
	if err != nil {
		return "", err
	}
	return withChildren(d, res)
}

// withChildren returns digest, that of the effective spec of res, with those of
// its children, as effectiveDigest has them.
func withChildren(digest string, res *render.Result) (string, error) {
	if len(res.Children) == 0 {
		return digest, nil
	}
	children := map[string]string{}
	for _, c := range res.Children {
		d, err := contentDigest(refOf(c.Object), &render.Result{Spec: c.Result.Spec}, c.Given)
		if err != nil {
			return "", err
		}
		if children[c.ID], err = withChildren(d, c.Result); err != nil {
			return "", err
		}
	}
	return jcs.Digest([]any{digest, children})
}

// redrives returns the earlier Runs whose steps that succeeded the Run c,
// which has steps, reuses, nearest first: the Run it retries, and so on back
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
				return Created{}, false, stepChanged(step, old)
			}
			c.Existing = true
			return c, true, nil
		}
	}
	return Created{}, false, nil
}

// nestedStep returns the Run of step, on the target and action of spec, among
// runs that a redrive of the first of chain redrives in turn: the last one that
// the first of chain that ran the step made, when it has steps of its own and did
// not succeed.
func nestedStep(runs []Created, chain []string, step string, spec kinds.RunSpec) (Created, bool) {
	for _, old := range chain {
		var last Created
		for _, c := range runs {
			if c.Spec.ParentRun == old && c.Spec.Action == spec.Action && c.Spec.Target.UID == spec.Target.UID && !c.Spec.DryRun &&
				sameStep(c.Spec.IdempotencyKey, old+"/"+step) && c.Record.Object.Metadata.Name > last.Record.Object.Metadata.Name {
				last = c
			}
		}
		if last.Record.Object.Metadata.Name != "" {
			return last, last.hasSteps() && last.Status.Phase != kinds.PhaseSucceeded
		}
	}
	return Created{}, false
}

// redriveOf returns the name of the Run that the new Run spec retries, or "":
// the one req names or, for a child of an orchestrator that redrives earlier
// Runs, the one that nestedStep finds in them. A new try of a step in the same
// parent runs from the start.
func redriveOf(ctx context.Context, tx *store.Tx, req Request, spec kinds.RunSpec) (string, error) {
	step, again := stepOf(spec)
	if len(req.Redrives) == 0 || again {
		return spec.RetryOf, nil
	}
	runs, err := withLabels(ctx, tx, map[string]string{LabelTarget: spec.Target.UID})
	if err != nil {
		return "", err
	}
	if c, ok := nestedStep(runs, req.Redrives, step, spec); ok {
		return c.Record.Object.Metadata.Name, nil
	}
	return "", nil
}

// stepOf returns the step of its parent that the child Run spec of an orchestrator
// runs, and whether it is a new try of it.
func stepOf(spec kinds.RunSpec) (string, bool) {
	step := strings.TrimPrefix(spec.IdempotencyKey, spec.ParentRun+"/")
	if i := strings.LastIndex(step, "/"); i > 0 && sameStep(step, step[:i]) {
		return step[:i], true
	}
	return step, false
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
