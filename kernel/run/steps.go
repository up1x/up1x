package run

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/expr"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/rbac"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/schema"
	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/store"
)

// phaseSkipped is the phase of a step that did not run, as expressions read it.
const phaseSkipped = "Skipped"

// stepsOf returns the steps of action of the kind k, or nil when that has none.
func stepsOf(k *catalog.Kind, action string) *catalog.ComposedAction {
	if comp := k.Composition(); comp != nil {
		return comp.Actions[action]
	}
	return nil
}

// progress is how far the steps of a Run are. It is told from the child Runs alone, so that
// a kernel that starts again, a retry, and the judgement before the first step find the
// same: what a step gives is not known until end tells it.
type progress struct {
	steps *catalog.ComposedAction
	vars  map[string]any
	// ended holds what the variable steps gives of each step that ended, by its id, and
	// without those that gave no outputs, as they did not succeed.
	ended   map[string]any
	without map[string]bool
	// claim is the render.Action.Claim of the action, for what its steps leave open.
	claim kinds.Traits
	// secrets are the references to Secrets that the steps may read, those of the spec, of
	// the sensitive inputs and of what earlier steps gave, and makers the UID of the target
	// of the step that gave each of the last, by its name and key alone.
	secrets []render.SecretRef
	makers  map[givenRef]string
}

// newProgress returns the progress of a Run of action, which has steps, with inputs, on obj,
// rendered as res, before any of them ran.
func newProgress(tx *store.Tx, env Env, obj object.Object, res *render.Result, action string, inputs map[string]any) *progress {
	k, project := res.Kind, env.Policies.Project
	ended := map[string]any{}
	secrets := render.SecretRefs(k, res.Spec)
	if s := res.Inputs(action); s != nil {
		for _, g := range givenRefs(s.Root(), inputs) {
			secrets = append(secrets, render.SecretRef{Secret: g.secret, Key: g.key})
		}
	}
	return &progress{
		steps: stepsOf(k, action), ended: ended, secrets: secrets, without: map[string]bool{}, makers: map[givenRef]string{}, claim: res.Actions[action].Claim,
		vars: map[string]any{
			"inputs": orEmpty(inputs), "steps": ended,
			"project": map[string]any{"name": project.Name, "timezone": project.Timezone, "profile": string(project.Profile)},
			"self": map[string]any{
				"apiVersion": k.APIVersion(), "kind": k.Names.Kind, "spec": orEmpty(res.Spec), "dir": objectDir(tx, k, obj.Metadata.Name),
				"metadata": map[string]any{"name": obj.Metadata.Name, "uid": obj.Metadata.UID},
			},
		},
	}
}

// makeDir makes the folder of the object that has the steps, self.dir, for what reads it,
// unless it is there already, as when an object of this name was deleted.
func (p *progress) makeDir() error {
	self, _ := p.vars["self"].(map[string]any)
	dir, _ := self["dir"].(string)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return errorf(CodeInvalidInput, ReasonCallFailed, "make self.dir: %v", err)
	}
	return nil
}

// objectDir returns the path of the folder of the object name of the kind k, self.dir.
func objectDir(tx *store.Tx, k *catalog.Kind, name string) string {
	return filepath.Join(tx.ObjectsDir(), k.Names.Plural+"."+k.Group, name)
}

// end notes that the step id ended in phase, and what it gave when it succeeded.
func (p *progress) end(id, phase string, outputs map[string]any) {
	p.ended[id] = map[string]any{"phase": phase, "outputs": orEmpty(outputs)}
	p.without[id] = phase != string(kinds.PhaseSucceeded)
}

// gave notes the Secrets among the outputs of child, the Run of a step that ended, of a kind
// that cat holds.
func (p *progress) gave(cat *catalog.Catalog, child Created) {
	for _, g := range givenOutputs(cat, child) {
		p.secrets = append(p.secrets, render.SecretRef{Secret: g.secret, Key: g.key})
		p.makers[givenRef{secret: g.secret, key: g.key}] = child.Spec.Target.UID
	}
}

// errStepSkipped reports an expression that reads an output of a step that gave none.
var errStepSkipped = errors.New("it reads an output of a step that did not succeed")

// eval returns what f, the Eval of an expression, gives now, or errStepSkipped.
func (p *progress) eval(f func(vars map[string]any, unknown ...expr.Attribute) (any, error)) (any, error) {
	var open, without []expr.Attribute
	for _, cc := range p.steps.Calls {
		if p.ended[cc.ID] == nil {
			open = append(open, expr.Attribute{"steps", cc.ID})
		} else if p.without[cc.ID] {
			without = append(without, expr.Attribute{"steps", cc.ID, "outputs"})
		}
	}
	v, err := f(p.vars, open...)
	if err == nil || len(without) == 0 {
		return v, err
	}
	// One with a default, or that asks with has, gave a value. One that does not fail once
	// those outputs count as not known failed for want of them.
	if again, aerr := f(p.vars, append(open, without...)...); aerr == nil && expr.ContainsUnknown(again) {
		return nil, errStepSkipped
	}
	return nil, err
}

// call returns the call of the step cc of the Composition rendered as res, and false when it
// is skipped: its when says so, or it reads what a step that did not succeed did not give.
// A step of which that is not known yet counts as one that runs. An *Error is of the step, and
// comes with the call as far as it is known, its target at least.
func (p *progress) call(ctx context.Context, tx *store.Tx, env Env, res *render.Result, cc *catalog.ComposedCall) (call, bool, error) {
	c := call{id: cc.ID, action: cc.Action, step: true, claim: p.claim, finally: cc.Finally, chosen: cc.Slot != ""}
	if cc.Step.When == false {
		return c, false, nil
	}
	if cc.Child != nil {
		c.child = res.ChildByID(cc.Child.ID)
	} else if err := otherCall(ctx, tx, env, res, cc, &c); err != nil {
		return c, false, err
	}
	if cc.When != nil {
		v, err := p.eval(cc.When.Eval)
		if errors.Is(err, errStepSkipped) {
			return c, false, nil
		}
		if err != nil {
			return c, false, errorf(CodeInvalidInput, ReasonCallFailed, "when: %v", err)
		}
		runs, isBool := v.(bool)
		if _, unknown := expr.Unknown(v); unknown {
			c.when, _ = cc.Step.When.(string)
		} else if !isBool {
			return c, false, errorf(CodeInvalidInput, ReasonCallFailed, "when gives %v, not a bool", v)
		} else if !runs {
			return c, false, nil
		}
	}
	// What a slot takes is what its Interface says, whichever object fills it.
	var takes, own *schema.Schema
	if target := c.result(); target != nil {
		own = target.Inputs(c.action)
		takes = own
	}
	if cc.Interface != nil {
		takes = cc.Interface.Inputs(cc.Action)
	}
	v, err := p.eval(func(vars map[string]any, unknown ...expr.Attribute) (any, error) {
		return cc.With.Eval(takes, vars, unknown...)
	})
	if errors.Is(err, errStepSkipped) {
		return c, false, nil
	}
	if err != nil {
		return c, false, errorf(CodeInvalidInput, ReasonCallFailed, "with: %v", err)
	}
	if own != nil {
		// Its own steps, if any, read the defaults too.
		v = own.Normalize(v, func(v any) bool { _, unknown := expr.Unknown(v); return unknown })
	}
	if in, _ := v.(map[string]any); len(in) > 0 {
		c.inputs = in
	}
	if own != nil {
		if at, ok := refIn(blankSensitive(own.Root(), c.inputs), p.secrets, ""); ok {
			return c, false, errorf(CodeInvalidInput, ReasonInvalidInputs,
				"with: %s holds a reference to a Secret, which only an input that the action marks %s takes", at, catalog.KeywordSensitive)
		}
	}
	if err := c.mayRepeat(cc.Step.Retry); err != nil {
		return c, false, err
	}
	return c, true, c.bound(cc.Step.Timeout)
}

// mayRepeat notes in the call c of a step how often retry, if any, runs it again, which only
// an idempotent action takes.
func (c *call) mayRepeat(retry *kinds.StepRetry) error {
	target := c.result()
	if retry == nil || target == nil {
		return nil
	}
	c.retries = retry.Max
	if info, ok := actionOf(target, c.action); ok && !*info.Traits.Filled(c.claim).Idempotent {
		return errorf(CodeDenied, ReasonRetryNotIdempotent, "it has a retry, but %s of %s is not idempotent there, and only such an action is retried", c.action, target.Kind.Name())
	}
	return nil
}

// bound sets the timeout of the call c of a step, unless timeout is empty.
func (c *call) bound(timeout string) error {
	if timeout == "" {
		return nil
	}
	d, err := kinds.ParseDuration(timeout)
	if err != nil {
		return err
	}
	c.timeoutMs = d.Milliseconds()
	if target := c.result(); target != nil {
		if err := target.Kind.CheckTimeout(c.action, c.timeoutMs); err != nil {
			return errorf(CodeInvalidInput, ReasonTimeoutTooLong, "%v", err)
		}
	}
	return nil
}

// judgedSteps returns the calls of the steps that a Run may make, as far as that is known
// before the first one ran. With the *Error of the first step that cannot be told, they hold
// each of those too.
func (p *progress) judgedSteps(ctx context.Context, tx *store.Tx, env Env, res *render.Result, prefix string) ([]call, error) {
	var out []call
	var failed error
	for _, cc := range p.steps.Calls {
		c, runs, err := p.call(ctx, tx, env, res, cc)
		if e, ok := errors.AsType[*Error](err); ok {
			if failed == nil {
				failed = errorf(e.Code, e.Reason, "step %s: %s", prefix+cc.ID, e.Message)
			}
			out = append(out, c)
			continue
		}
		if err != nil {
			return nil, err
		}
		if !runs {
			p.end(cc.ID, phaseSkipped, nil)
			continue
		}
		out = append(out, c)
	}
	for i, c := range out {
		cc := p.steps.Calls[slices.IndexFunc(p.steps.Calls, func(cc *catalog.ComposedCall) bool { return cc.ID == c.id })]
		for _, other := range out {
			if slices.Contains(cc.Alongside, other.id) {
				out[i].alongside = append(out[i].alongside, other.id)
			}
		}
	}
	return out, failed
}

// runsOn adds to on the objects that the steps of a Run of action on the Composition obj,
// rendered as res, run on, other than its children, and those of the actions with steps that
// these steps run in turn, as far as that is known before the first one ran. A step whose when
// or inputs it cannot tell, which fails the Run once that is judged, counts as one that runs.
// above holds the actions on the way from the top.
func runsOn(ctx context.Context, tx *store.Tx, env Env, obj object.Object, res *render.Result, action string, inputs map[string]any, above []calledAction, on *[]store.Record) error {
	this := calledAction{refOf(obj), action}
	if res.Kind.Composition() == nil || slices.Contains(above, this) {
		return nil
	}
	above = append(slices.Clip(above), this)
	calls := lifecycleCalls(res, action)
	if stepsOf(res.Kind, action) != nil {
		var err error
		calls, err = newProgress(tx, env, obj, res, action, inputs).judgedSteps(ctx, tx, env, res, "")
		if _, ok := errors.AsType[*Error](err); err != nil && !ok {
			return err
		}
	}
	for _, c := range calls {
		target := c.rec.Object
		switch {
		case c.action == "" || c.result() == nil && target.Metadata.UID == "":
			continue
		case c.result() == nil:
			// It does not render, so what its own steps run on is not known.
			*on = append(*on, c.rec)
			continue
		case c.child != nil:
			target = c.child.Object
		default:
			*on = append(*on, c.rec)
		}
		if err := runsOn(ctx, tx, env, target, c.result(), c.action, c.inputs, above, on); err != nil {
			return err
		}
	}
	return nil
}

// outputs returns the outputs that the action, one of k, gives once its steps ended, without
// those that read what a step did not give.
func (p *progress) outputs(k *catalog.Kind, action string) (map[string]any, error) {
	into := k.Outputs(action)
	if action == k.Spec.Lifecycle.Converge {
		into = k.StatusOutputs
	}
	templates, _ := p.steps.Outputs.Value().(map[string]any)
	var out map[string]any
	for _, name := range slices.Sorted(maps.Keys(templates)) {
		one := p.steps.Outputs.Only(name)
		v, err := p.eval(func(vars map[string]any, unknown ...expr.Attribute) (any, error) {
			return one.Eval(into, vars, unknown...)
		})
		if errors.Is(err, errStepSkipped) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if out == nil {
			out = map[string]any{}
		}
		m, _ := v.(map[string]any)
		out[name] = m[name]
	}
	return out, nil
}

// keepOutputs returns outputs, what the Run c of an action with steps gives, whose target v
// holds, with each value that is sensitive in a Secret that the kernel keeps for that output
// of the target, as those that a plugin gives: the Secret of what a step gave changes with the
// next Run of that action, and that of an input goes with c. One that the spec of the target
// refers to stays that reference. An *Error says what is wrong with outputs.
func (p *progress) keepOutputs(ctx context.Context, tx *store.Tx, c Created, v view, outputs map[string]any) (map[string]any, error) {
	k, obj := v.res.Kind, v.rec.Object
	schemas := []*schema.Schema{k.Outputs(c.Spec.Action)}
	if s := k.StatusOutputs; c.Lifecycle() == LifecycleConverge && s != nil && s != schemas[0] {
		// Its Definition may say that what a program gave in the clear is secret.
		schemas = append(schemas, s)
	}
	held, refs, plain := []heldValue(nil), []string(nil), outputs
	keep := func(ptr string, val any) (any, error) {
		if val == nil || val == "" || slices.Contains(refs, ptr) {
			return val, nil
		}
		refs = append(refs, ptr)
		var err error
		h := heldValue{ptr: ptr, name: SensitiveSecretName(obj.Kind, obj.Metadata.Name, ptr)}
		if render.IsSecretRef(val) {
			var own bool
			if h.value, own, err = p.valueOf(ctx, tx, c, v, ptr, val.(map[string]any)); own || err != nil {
				return val, err
			}
		} else if h.value, err = sensitiveValue(val); err != nil {
			return nil, err
		}
		h.ref = secretRef(h.name)
		held = append(held, h)
		return h.ref, nil
	}
	for _, s := range schemas {
		if s == nil {
			continue
		}
		plain = blankSensitive(s.Root(), plain)
		out, err := render.ReplaceSensitive(s.Root(), outputs, keep)
		if err != nil {
			return nil, err
		}
		outputs, _ = out.(map[string]any)
	}
	if at, ok := refIn(plain, p.secrets, ""); ok {
		return nil, errorf(CodeInvalidInput, ReasonInvalidOutput, "output %s holds a reference to a Secret, which only one that is marked %s takes", at, catalog.KeywordSensitive)
	}
	for _, s := range schemas {
		if err := checkOutputs(outputs, s, refs); err != nil {
			return nil, errorf(CodeInvalidInput, ReasonInvalidOutput, "%v", err)
		}
	}
	if len(held) > 0 && obj.Metadata.UID != c.Spec.Target.UID {
		return nil, errorf(CodeInvalidInput, ReasonInvalidOutput, "%s %s, whose Secrets would keep them, is gone", obj.Kind, obj.Metadata.Name)
	}
	return outputs, keepSecrets(ctx, tx, v.sealer, obj, "/outputs", "", held)
}

// valueOf returns the value of the Secret that ref, the output at ptr of the Run c, refers to,
// or reports that the target of c, which v holds, refers to it itself. Any other than one
// that the kernel keeps for c or for what a step gave is refused.
func (p *progress) valueOf(ctx context.Context, tx *store.Tx, c Created, v view, ptr string, ref map[string]any) (val secret.Value, own bool, err error) {
	name, _ := ref["secret"].(string)
	key, _ := ref["key"].(string)
	err = checkGivenRefs(ctx, tx, v.res.Kind, store.Record{Object: v.rec.Object, Effective: v.res.Spec}, []givenRef{{ptr: ptr, secret: name, key: key}})
	if _, refused := errors.AsType[*Error](err); !refused {
		return val, err == nil, err
	}
	rec, gerr := tx.Get(ctx, secretKeyOf(v.rec.Object, name))
	if errors.Is(gerr, store.ErrNotFound) {
		return val, false, err
	}
	if gerr != nil {
		return val, false, gerr
	}
	maker, gave := p.makers[givenRef{secret: name, key: key}]
	kept := rec.DeleteWith == c.Record.Object.Metadata.UID || gave && rec.DeleteWith == maker
	if !kept || rec.Owners.Object != render.FieldManagerKernel || key != kinds.DefaultSecretKey {
		return val, false, err
	}
	if v.sealer == nil {
		return val, false, ErrNeedsSealer
	}
	val, err = v.sealer.Open(ctx, tx, rec.Object.Metadata.UID, key)
	return val, false, err
}

// ending is how the steps of a Run ended.
type ending struct {
	// failed is the first step that failed, and why says of each what went wrong.
	failed string
	why    []string
	// cancelled reports a step that did not run, or not to its end, as the Run was
	// cancelled.
	cancelled bool
}

func (e *ending) fail(id, why string) {
	e.failed = cmp.Or(e.failed, id)
	e.why = append(e.why, "step "+id+why)
}

// writtenSteps is stepsIn once the children of the target of c are written, as writeInner does
// before the first step. kept is that of composeIn.
func (x *Executor) writtenSteps(ctx context.Context, tx *store.Tx, c *Created, v view, children map[string]Created, earlier map[string]string, kept map[render.ObjectRef]bool, now time.Time) (moved, error) {
	self := refOf(v.rec.Object)
	if v.res == nil || len(v.res.Children) == 0 || len(children) > 0 || kept[self] ||
		c.Lifecycle() != LifecycleConverge || !render.IsChild(v.rec) {
		return x.stepsIn(ctx, tx, c, v, children, earlier, now)
	}
	if err := writeInner(ctx, tx, *c, v, now); err != nil {
		return moved{}, err
	}
	kept[self] = true
	return x.composeIn(ctx, tx, c.Record.Object.Metadata.Name, kept, v.sealer)
}

// stepsIn is composeIn for the Running Run c of an action with steps, whose target v holds:
// it makes the child Run of each step whose turn has come, waits for those under way to end,
// or ends c. Once a step failed, or c was cancelled, only those of finally still run. earlier
// holds, by step, the Runs that c redrives in turn.
func (x *Executor) stepsIn(ctx context.Context, tx *store.Tx, c *Created, v view, children map[string]Created, earlier map[string]string, now time.Time) (moved, error) {
	was, err := judgedView(ctx, tx, *c, v)
	if err != nil {
		return moved{}, err
	}
	if was.res == nil || stepsOf(was.res.Kind, c.Spec.Action) == nil {
		return moved{}, failUnrendered(ctx, tx, c, children, cmp.Or(was.changed, v.changed), now)
	}
	// A step that is no longer as it was judged does not run, so that all read what was.
	p := newProgress(tx, was.env, was.rec.Object, was.res, c.Spec.Action, c.Spec.Inputs)
	r := &stepRound{
		x: x, c: c, v: v, was: was, p: p, now: now, earlier: earlier,
		ran: lastTries(children, c.Record.Object.Metadata.Name), open: map[string]bool{}, again: map[string]bool{}, rests: true,
	}
	n := slices.IndexFunc(p.steps.Calls, func(cc *catalog.ComposedCall) bool { return cc.Finally })
	if n < 0 {
		n = len(p.steps.Calls)
	}
	for _, calls := range [][]*catalog.ComposedCall{p.steps.Calls[:n], p.steps.Calls[n:]} {
		r.follow(calls)
		for {
			ready, err := r.ready(ctx, tx, calls)
			if err != nil {
				return moved{}, err
			}
			if len(ready) == 0 {
				break
			}
			if err := r.run(ctx, tx, ready); err != nil {
				return moved{}, err
			}
		}
		if len(r.open) > 0 {
			return moved{made: r.made, rests: r.rests}, c.Save(ctx, tx)
		}
	}
	return moved{}, endSteps(ctx, tx, c, was, p, r.end, now)
}

// stepTry is the child Run of a try of a step, the first one with try 0.
type stepTry struct {
	Created
	try int
}

// lastTries returns the last try of each step among children, the child Runs of the Run
// named parent by key, by the step.
func lastTries(children map[string]Created, parent string) map[string]stepTry {
	out := map[string]stepTry{}
	for key, c := range children {
		step, _ := stepOf(kinds.RunSpec{IdempotencyKey: key, ParentRun: parent})
		try, _ := strconv.Atoi(strings.TrimPrefix(key, parent+"/"+step+"/"))
		if last, ok := out[step]; !ok || try > last.try {
			out[step] = stepTry{c, try}
		}
	}
	return out
}

// stepRound is one look at the steps of the Running Run c.
type stepRound struct {
	x *Executor
	c *Created
	// v holds the target of c as it is, and was as it was judged, which finally goes by.
	v, was  view
	p       *progress
	end     ending
	earlier map[string]string
	now     time.Time
	// ran are the last tries of the steps that ran, and made the names of the child Runs
	// that this look made.
	ran  map[string]stepTry
	made []string
	// open are the steps that have not ended, and again those of which the last try failed
	// and another one is to come. rests is whether nothing of those open is under way: each
	// waits for the time of its next try.
	open, again map[string]bool
	rests       bool
}

// stopped reports whether a cancel keeps the step cc from running.
func (r *stepRound) stopped(cc *catalog.ComposedCall) bool {
	return r.c.Status.Cancelling && !cc.Finally
}

// over reports whether the step cc does not run as another one failed, or c was cancelled.
func (r *stepRound) over(cc *catalog.ComposedCall) bool {
	return !cc.Finally && (r.end.failed != "" || r.end.cancelled)
}

// failed notes that the step cc ended in phase, and why. The others go on when it may fail.
func (r *stepRound) failed(cc *catalog.ComposedCall, phase kinds.Phase, why string) {
	r.p.end(cc.ID, string(phase), nil)
	if !cc.Step.ContinueOnError {
		r.end.fail(cc.ID, why)
	}
}

// ended notes how the step cc ended, whose last try t is final.
func (r *stepRound) ended(cc *catalog.ComposedCall, t stepTry) {
	switch phase := t.Status.Phase; {
	case phase == kinds.PhaseSucceeded:
		r.p.end(cc.ID, string(phase), t.Status.Outputs)
	case r.stopped(cc) && (phase == kinds.PhaseCancelled || r.again[cc.ID]):
		r.p.end(cc.ID, string(phase), nil)
		r.end.cancelled = true
	default:
		r.failed(cc, phase, " failed: "+whyEnded(t.Status))
	}
}

// follow notes how each of calls that ran stands. One that failed runs again, if it is to,
// only while none of the others ended the Run.
func (r *stepRound) follow(calls []*catalog.ComposedCall) {
	stop := false
	for _, cc := range calls {
		t, ok := r.ran[cc.ID]
		if !ok {
			continue
		}
		noteCall(r.c, cc.ID, t.Created)
		switch phase := t.Status.Phase; {
		case !phase.Final() || t.Unsettled():
			r.open[cc.ID], r.rests = true, false
		case cc.Step.Retry != nil && t.try < cc.Step.Retry.Max && (phase == kinds.PhaseFailed || phase == kinds.PhaseCancelled || phase == kinds.PhaseExpired):
			r.again[cc.ID] = true
		case phase != kinds.PhaseSucceeded && !cc.Step.ContinueOnError:
			stop = true
		default:
		}
	}
	for _, cc := range calls {
		t, ok := r.ran[cc.ID]
		if !ok || r.open[cc.ID] {
			continue
		}
		if !r.again[cc.ID] || !cc.Finally && (stop || r.stopped(cc)) {
			r.p.gave(r.was.env.Catalog, t.Created)
			r.ended(cc, t)
			delete(r.again, cc.ID)
		}
	}
}

// readyStep is a step whose turn has come, and what it calls.
type readyStep struct {
	cc *catalog.ComposedCall
	call
}

// ready returns those of calls whose turn has come. It tells each before the first one runs,
// so that none starts once it is known that another one fails, and notes those that are
// skipped or fail.
func (r *stepRound) ready(ctx context.Context, tx *store.Tx, calls []*catalog.ComposedCall) ([]readyStep, error) {
	var out []readyStep
	waits := false
	for _, cc := range calls {
		switch {
		case r.p.ended[cc.ID] != nil:
			continue
		case r.again[cc.ID] && r.over(cc):
			r.ended(cc, r.ran[cc.ID])
			delete(r.open, cc.ID)
			continue
		case r.open[cc.ID]:
			continue
		case r.again[cc.ID] && r.now.Before(retryAt(cc, r.ran[cc.ID])):
			r.open[cc.ID], waits = true, true
			continue
		case r.over(cc):
			r.p.end(cc.ID, phaseSkipped, nil)
			continue
		case slices.ContainsFunc(cc.After, func(id string) bool { return r.p.ended[id] == nil }):
			continue
		}
		at := r.v
		if cc.Finally {
			at = r.was
		}
		cl, runs, err := nextStep(ctx, tx, *r.c, at, r.p, cc)
		e, failed := errors.AsType[*Error](err)
		switch {
		case err != nil && !failed:
			return nil, err
		case r.stopped(cc):
			// The cancel changed nothing about a step that is skipped anyway.
			r.end.cancelled = runs || failed
			r.p.end(cc.ID, phaseSkipped, nil)
		case failed:
			r.failed(cc, kinds.PhaseFailed, ": "+e.Message)
		case !runs:
			r.p.end(cc.ID, phaseSkipped, nil)
		case r.passed(cc):
			r.failed(cc, kinds.PhaseFailed, ": it could not run when its turn came")
		default:
			out = append(out, readyStep{cc, cl})
		}
	}
	if (len(out) > 0 || waits) && r.over(calls[0]) {
		// One after it failed: now all that are left are skipped.
		return r.ready(ctx, tx, calls)
	}
	return out, nil
}

// passed reports whether the turn of the step cc, which has no child Run, is over, as one
// that waits for it ran: it failed then, as its target was not there, and no longer runs
// though it could now.
func (r *stepRound) passed(cc *catalog.ComposedCall) bool {
	if r.again[cc.ID] {
		return false
	}
	return slices.ContainsFunc(r.p.steps.Calls, func(other *catalog.ComposedCall) bool {
		t, ok := r.ran[other.ID]
		return ok && t.Spec.ParentRun == r.c.Record.Object.Metadata.Name &&
			(slices.Contains(other.After, cc.ID) || other.Finally && !cc.Finally)
	})
}

// retryAt returns when the step cc, whose last try t failed, runs again.
func retryAt(cc *catalog.ComposedCall, t stepTry) time.Time {
	// The kernel wrote the one, and install checked the other.
	ended, _ := time.Parse(time.RFC3339Nano, t.Status.FinishedAt)
	wait, _ := time.ParseDuration(cc.Step.Retry.Backoff)
	return ended.Add(wait)
}

// run makes the child Run of each of steps, until one fails.
func (r *stepRound) run(ctx context.Context, tx *store.Tx, steps []readyStep) error {
	for _, s := range steps {
		cc := s.cc
		if r.over(cc) {
			return nil
		}
		at := r.v
		if cc.Finally {
			at = r.was
		}
		key := r.c.Record.Object.Metadata.Name + "/" + cc.ID
		if r.again[cc.ID] {
			key = fmt.Sprintf("%s/%d", key, r.ran[cc.ID].try+1)
		} else {
			s.retryOf = r.earlier[cc.ID]
		}
		var err error
		if cc.ReadsDir() {
			err = r.p.makeDir()
		}
		var child Created
		var gone bool
		if err == nil {
			child, gone, err = r.x.makeChild(ctx, tx, *r.c, at, s.call, key, r.now)
		}
		e, failed := errors.AsType[*Error](err)
		switch {
		case err != nil && !failed:
			return err
		case failed:
			r.failed(cc, kinds.PhaseFailed, ": "+e.Message)
		case gone:
			r.p.end(cc.ID, phaseSkipped, nil)
		default:
			noteCall(r.c, cc.ID, child)
			r.made = append(r.made, child.Record.Object.Metadata.Name)
			r.open[cc.ID], r.rests = true, false
			delete(r.again, cc.ID)
		}
	}
	return nil
}

// writeInner writes the children of the target of the Run c, which v holds, a converge by steps
// of a child of a Composition: an apply writes those of the Composition at the top alone. The
// target may render otherwise then.
func writeInner(ctx context.Context, tx *store.Tx, c Created, v view, now time.Time) error {
	author, err := authorOf(ctx, tx, c, v.rec)
	if err != nil {
		return err
	}
	by, err := principal.Parse(author)
	if err != nil {
		return err
	}
	var j *rbac.Judge
	if v.env.Rights != nil {
		req, err := requestOf(ctx, tx, c, v.env)
		if err != nil {
			return err
		}
		j = v.env.Rights.For(req.Principal, req.Surface)
	}
	_, err = KeepChildren(ctx, tx, v.env, v.rec, by, j, now)
	return err
}

// nextStep is progress.call for the step cc of the Run c, which has no child Run yet. No step
// reads, nor is skipped by, a spec that was not judged.
func nextStep(ctx context.Context, tx *store.Tx, c Created, v view, p *progress, cc *catalog.ComposedCall) (call, bool, error) {
	if v.res == nil {
		return call{}, false, errorf(CodeInvalidInput, ReasonCallFailed, "%s", v.changed)
	}
	if err := asJudged(c, v); err != nil {
		return call{}, false, err
	}
	if t := v.rec.Object; cc.Child != nil && t.Metadata.ResourceVersion == "" {
		return call{}, false, errorf(CodeInvalidInput, ReasonCallFailed, "%s %s, whose child it runs on, is gone", t.Kind, t.Metadata.Name)
	}
	cl, runs, err := p.call(ctx, tx, v.env, v.res, cc)
	if err == nil && runs && cl.missing != "" {
		err = errorf(CodeInvalidInput, ReasonCallFailed, "%s", cl.missing)
	}
	return cl, runs, err
}

// endSteps ends the Run c, whose steps, those of finally too, ended as end says. v holds its
// target as they read it.
func endSteps(ctx context.Context, tx *store.Tx, c *Created, v view, p *progress, end ending, now time.Time) error {
	switch {
	case end.cancelled:
		// What failed of finally may have left something behind.
		if err := c.Advance(Cancel, "", strings.Join(append([]string{"cancelled"}, end.why...), "; "), now); err != nil {
			return err
		}
		return c.Save(ctx, tx)
	case end.failed != "":
		return failCompose(ctx, tx, c, end.failed, strings.Join(end.why, "; "), now)
	}
	outputs, err := p.outputs(v.res.Kind, c.Spec.Action)
	if err == nil && p.steps.Outputs.Reads("self", "dir") {
		err = p.makeDir()
	}
	if err != nil {
		return failCompose(ctx, tx, c, "", "outputs: "+err.Error(), now)
	}
	outputs, err = p.keepOutputs(ctx, tx, *c, v, outputs)
	if e, ok := errors.AsType[*Error](err); ok {
		return failCompose(ctx, tx, c, "", "outputs: "+e.Message, now)
	}
	if err != nil {
		return err
	}
	c.Status.Outputs = outputs
	if err := c.Advance(Succeeded, "", "", now); err != nil {
		return err
	}
	if err := c.Save(ctx, tx); err != nil || c.Lifecycle() != LifecycleConverge {
		return err
	}
	return writeConverged(ctx, tx, *c, now)
}

// writeConverged writes into the target of the Run c, a converge by steps that succeeded,
// what a plugin writes itself: that it is ready, and the outputs of c as its own.
func writeConverged(ctx context.Context, tx *store.Tx, c Created, now time.Time) error {
	t := c.Spec.Target
	rec, err := tx.Get(ctx, object.Key{APIVersion: t.APIVersion, Kind: t.Kind, Namespace: object.DefaultNamespace, Name: t.Name})
	if errors.Is(err, store.ErrNotFound) || err == nil && rec.Object.Metadata.UID != t.UID {
		return nil
	}
	if err != nil {
		return err
	}
	outputs, _ := c.Record.Object.Status["outputs"].(map[string]any)
	status := map[string]any{}
	maps.Copy(status, rec.Object.Status)
	status["outputs"] = orEmpty(outputs)
	if !render.Waits(rec) {
		// Otherwise it says why it does not render, until it does.
		status = object.SetCondition(status, object.Condition{Type: render.ConditionReady, Status: object.ConditionTrue}, now)
	}
	rec.Object.Status = status
	if _, err = tx.Update(ctx, rec, nil); err != nil {
		return fmt.Errorf("write the outputs of %s: %w", describe(rec), err)
	}
	return nil
}

// ofFinally reports whether the step id of action of the kind k is one of finally.
func ofFinally(k *catalog.Kind, action, id string) bool {
	a := stepsOf(k, action)
	return a != nil && slices.ContainsFunc(a.Calls, func(cc *catalog.ComposedCall) bool { return cc.Finally && cc.ID == id })
}

// stepRuns reports whether a step of the Running Run c ran, and returns the child Runs of its
// steps that have not ended. Those that the converge or the delete of a Composition makes for
// its children are no steps.
func stepRuns(ctx context.Context, tx *store.Tx, c Created) (ran bool, open []string, err error) {
	if c.Status.Phase != kinds.PhaseRunning || !c.Status.Composition {
		return false, nil, nil
	}
	children, err := childRuns(ctx, tx, c.Record.Object.Metadata.Name)
	for _, child := range children {
		if child.Record.Object.Metadata.Labels[LabelStep] == "" {
			continue
		}
		ran = true
		if !child.Status.Phase.Final() {
			open = append(open, child.Record.Object.Metadata.Name)
		}
	}
	return ran, open, err
}

// unwantedSteps returns the child Runs of the steps that still run of the Run named name,
// when that was cancelled. A step of finally runs on, and one whose outcome is unknown is left to
// the person who tells it. Each look at the Run asks, so that a kernel that starts stops the
// steps as well when the one that took the cancel did not come to them.
func (x *Executor) unwantedSteps(ctx context.Context, tx *store.Tx, name string) ([]string, error) {
	c, err := Get(ctx, tx, name)
	if err != nil || !c.Status.Cancelling {
		return nil, err
	}
	v, err := x.look(ctx, tx, c)
	if err != nil {
		return nil, err
	}
	k, err := v.env.Catalog.ForObject(c.Spec.Target.APIVersion, c.Spec.Target.Kind)
	if err != nil {
		return nil, nil //nolint:nilerr // composeIn ends a Run whose kind is gone
	}
	children, err := childRuns(ctx, tx, name)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, child := range children {
		s := StateOf(child.Status)
		id, _ := stepOf(child.Spec)
		if !s.Phase.Final() && !child.Status.Cancelling && s.Phase != kinds.PhaseUnknown && s.Awaiting != AwaitingUnknown && !ofFinally(k, c.Spec.Action, id) {
			out = append(out, child.Record.Object.Metadata.Name)
		}
	}
	slices.Sort(out)
	return out, nil
}

// needsJudged reports whether a Run of action of the kind k keeps what its target was as it
// was judged: it has finally, or a step on a child whose action does, which the child
// cannot tell without its parent.
func needsJudged(k *catalog.Kind, action string) bool {
	a := stepsOf(k, action)
	return a != nil && slices.ContainsFunc(a.Calls, func(cc *catalog.ComposedCall) bool {
		return cc.Finally || cc.Child != nil && needsJudged(cc.Child.Kind, cc.Action)
	})
}

// judgedAs returns the RunStatus.Judged of a Run whose target renders as res.
func judgedAs(res *render.Result) (*kinds.RunJudged, error) {
	m, err := toMap(render.Rendered{Labels: res.Labels, Annotations: res.Annotations, APIContribution: res.APIContribution})
	return &kinds.RunJudged{Spec: orEmpty(res.Spec), Rendered: m}, err
}

// judgedView returns v, which holds the target of the Run c, as the steps of finally of c go
// by it: as it was as c was judged, also when it is gone since. It has no res, and says why in
// changed, when even that does not render, as its kind changed.
func judgedView(ctx context.Context, tx *store.Tx, c Created, v view) (view, error) {
	if c.Status.Judged == nil {
		return v, nil
	}
	env, err := v.env.ofStep(ctx, tx, c, "", true)
	if err != nil {
		return view{}, err
	}
	t := c.Spec.Target
	was := view{env: env.on(t.UID), rec: v.rec, sealer: v.sealer}
	if was.rec.Object.Metadata.UID != t.UID {
		was.rec = store.Record{Object: object.Object{APIVersion: t.APIVersion, Kind: t.Kind, Metadata: object.Meta{Name: t.Name, UID: t.UID}}}
	}
	_, _, root, err := nodePath(ctx, tx, was.env, c)
	if err != nil {
		return view{}, err
	}
	was.res, err = was.env.renderOf(c, root)(ctx, was.rec)
	if render.Reason(err) != "" {
		was.changed = fmt.Sprintf("%s %s does not render: %v", t.Kind, t.Name, err)
		return was, nil
	}
	return was, err
}

// asJudged refuses another step of the Run c once the spec of its target, which v holds and
// the inputs of the steps read, is not the one that c was judged with.
func asJudged(c Created, v view) error {
	d, err := effectiveDigest(v.res)
	if err != nil || d == c.Status.EffectiveDigest {
		return err
	}
	t := v.rec.Object
	return errorf(CodeConflict, ReasonSpecChanged, "the spec of %s %s changed since the Run was judged, so it makes no more steps", t.Kind, t.Metadata.Name)
}

// redrivableSteps is redrivable for the steps of old, a Run on the object rec, rendered as
// res, for a new Run with inputs. earlier holds the child Runs of old and of those that it
// retries, by step.
func redrivableSteps(ctx context.Context, tx *store.Tx, env Env, rec store.Record, res *render.Result, old Created, inputs map[string]any, earlier map[string]Created, runs []Created) error {
	p := newProgress(tx, env, rec.Object, res, old.Spec.Action, inputs)
	for _, cc := range p.steps.Calls {
		if c, ran := earlier[cc.ID]; ran && cc.Finally {
			return errorf(CodeConflict, ReasonStepChanged,
				"Run %s ran its finally steps, which may have undone what a retry reuses; retry it with --from-start, or run the action anew", c.Spec.ParentRun)
		}
	}
	for _, cc := range p.steps.Calls {
		cl, willRun, err := p.call(ctx, tx, env, res, cc)
		if _, ok := errors.AsType[*Error](err); ok {
			// It fails again in its turn.
			continue
		}
		if err != nil {
			return err
		}
		if !willRun {
			p.end(cc.ID, phaseSkipped, nil)
			continue
		}
		c, ok := earlier[cc.ID]
		if !ok {
			continue
		}
		if err := redrivableCall(ctx, tx, env, rec, cl, c, runs); err != nil {
			return err
		}
		delete(earlier, cc.ID)
		if c.Status.Phase == kinds.PhaseSucceeded {
			p.end(cc.ID, string(c.Status.Phase), c.Status.Outputs)
		}
	}
	return nil
}
