package render

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/schema"
)

// StaticCall is an action that an orchestrating action of an object may
// run as a child Run, as the plugin of its kind names it from the spec. Name
// is empty when the target is not written literally. Retry marks a call
// that the orchestrator may run again after it fails, TimeoutMs is the timeout that it
// gives the child Run, or 0, and Field the JSON Pointer of the call within the object.
type StaticCall struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Name       string `json:"name,omitzero"`
	Action     string `json:"action"`
	Retry      bool   `json:"retry,omitzero"`
	TimeoutMs  int64  `json:"timeoutMs,omitzero"`
	Field      string `json:"field,omitzero"`
}

// Named returns sc, a static call as a plugin named it, with its target
// resolved from target, <kind>/<name> written as a reference is, when
// target is set in place of the kind and name of sc.
func Named(cat *catalog.Catalog, sc StaticCall, target string) (StaticCall, error) {
	if target == "" {
		return sc, nil
	}
	if sc.APIVersion != "" || sc.Kind != "" || sc.Name != "" {
		return sc, fmt.Errorf("the call names its target %s and also by kind and name", target)
	}
	kindName, name, ok := strings.Cut(target, "/")
	if !ok || name == "" || strings.Contains(name, "/") {
		return sc, fmt.Errorf("a target is <kind>/<name>, such as command/hello, not %s", target)
	}
	k, err := cat.Referred(kindName)
	if err != nil {
		return sc, fmt.Errorf("target %s: %w", target, err)
	}
	sc.APIVersion, sc.Kind, sc.Name = k.APIVersion(), k.Names.Kind, name
	return sc, nil
}

// Call is a static call as the kernel resolved it: the UID and the digest of
// the effective spec of its target, when it exists, and the effective traits
// of its action, the heaviest the Definition allows when the target is not
// known.
type Call struct {
	StaticCall
	UID    string       `json:"uid,omitzero"`
	Digest string       `json:"digest,omitzero"`
	Traits kinds.Traits `json:"traits"`
	// Assumed is Traits.Assumed, as in Action.
	Assumed bool `json:"reversibilityAssumed,omitzero"`
	// unknown is Action.CallsUnknown of its action, and callerDir Action.CallerDir, which
	// also holds for a target that is not known and may ask for it.
	unknown, callerDir bool
	// inputs is the JSON Schema of the inputs that the target writes in its spec, or nil, and
	// rendered whether that is known.
	inputs   map[string]any
	rendered bool
}

// specCall is a step that the action of that name takes from the spec.
type specCall struct {
	action string
	step   *catalog.ComposedCall
}

// staticCalls returns the static calls of calls, as Input takes them.
func staticCalls(calls []Call) []StaticCall {
	var out []StaticCall
	for _, c := range calls {
		out = append(out, c.StaticCall)
	}
	return out
}

// callTargets returns the objects that the calls of in name literally, other
// than the object itself: what the rendering of an orchestrator depends on.
func (r *Renderer) callTargets(in Input) []ObjectRef {
	var out []ObjectRef
	self := ObjectRef{APIVersion: in.Object.APIVersion, Kind: in.Object.Kind, Name: in.Object.Metadata.Name}
	for _, c := range in.Calls {
		ref := ObjectRef{APIVersion: c.APIVersion, Kind: c.Kind, Name: c.Name}
		if c.Name != "" && ref != self {
			out = append(out, ref)
		}
	}
	return out
}

// stepTargets returns the objects that the steps of the actions of k name as
// <kind>/<name>, sorted.
func stepTargets(k *catalog.Kind) []ObjectRef {
	comp := k.Composition()
	if comp == nil {
		return nil
	}
	var out []ObjectRef
	for _, a := range comp.Actions {
		for _, c := range a.Calls {
			if c.TargetName != "" {
				out = append(out, refTo(c.Target, c.TargetName))
			}
		}
	}
	slices.SortFunc(out, compareRefs)
	return slices.Compact(out)
}

// calls resolves the static calls of an orchestrator into res: they hold
// only when the plugin named them for the effective spec res has. A call
// that may be retried must call an idempotent action.
func (p *Prepared) calls(ctx context.Context, res *Result, ps *problems) error {
	for _, ref := range stepTargets(p.kind) {
		if !slices.Contains(res.DependsOn, ref) {
			// A converge waits only for those that its own steps run on, which run.CheckRefs tells.
			res.Called = append(res.Called, ref)
		}
	}
	if !p.kind.Orchestrates("") || p.in.CallsFor == "" && !p.fromSpec() {
		return nil
	}
	d, err := jcs.Digest(res.Spec)
	if err != nil {
		return fmt.Errorf("digest the effective spec: %w", err)
	}
	by, err := p.compileSteps(res, d, ps)
	if err != nil {
		return err
	}
	if d != p.in.CallsFor {
		// Named for another spec: none is known until the plugin names
		// them again.
		return nil
	}
	res.CallsFor = d
	res.Calls = []Call{}
	deps := map[ObjectRef]bool{}
	for _, ref := range res.DependsOn {
		deps[ref] = true
	}
	for i, sc := range p.in.Calls {
		at := cmp.Or(sc.Field, "/spec")
		c, err := p.resolveCall(ctx, sc)
		if err != nil {
			ps.add(at, "call %d: %v", i, err)
			continue
		}
		// While what it calls is not known, its traits say nothing: the plugins
		// name that before an apply stores it, or else a Run is not retried.
		if sc.Retry && !c.unknown && (c.Traits.Idempotent == nil || !*c.Traits.Idempotent) {
			if by != nil {
				at += "/retry"
			}
			ps.add(at, "call %d retries action %s of %s %q, which is not idempotent; only an idempotent action is retried", i, sc.Action, sc.Kind, sc.Name)
		}
		res.Calls = append(res.Calls, c)
		if by != nil {
			res.specCalls[by[i].action] = append(res.specCalls[by[i].action], c)
			by[i].step.CheckWritten(c.rendered, c.inputs, ps.add)
		}
	}
	for _, ref := range p.r.callTargets(p.in) {
		if (p.child != nil || p.kind.Lifecycle().Converge != "") && !deps[ref] {
			// What converges the object does not wait for it.
			res.Called = append(res.Called, ref)
			continue
		}
		deps[ref] = true
	}
	res.DependsOn = slices.SortedFunc(maps.Keys(deps), compareRefs)
	return nil
}

// fromSpec reports whether an action of the kind takes its steps from the spec.
func (p *Prepared) fromSpec() bool {
	return p.kind.Spec != nil && slices.ContainsFunc(p.kind.Spec.Actions, func(a kinds.Action) bool { return a.StepsFrom != nil })
}

// specCalls sets the calls of the object to those that its spec holds steps for, which no
// plugin names: what it depends on, before it is rendered.
func (p *Prepared) specCalls() {
	if !p.fromSpec() {
		return
	}
	p.in.Calls, p.in.CallsFor = nil, ""
	spec, _ := p.spec.Value().(map[string]any)
	for _, cc := range p.r.Catalog.SpecTargets(p.kind, spec) {
		p.in.Calls = append(p.in.Calls, StaticCall{APIVersion: cc.Target.APIVersion(), Kind: cc.Target.Names.Kind, Name: cc.TargetName, Action: cc.Action})
	}
}

// compileSteps compiles into res the steps that the actions of the kind take from its effective
// spec, whose digest is d, and sets the calls of the object to theirs. It returns each
// of them, or nil for a kind without such an action.
func (p *Prepared) compileSteps(res *Result, d string, ps *problems) ([]specCall, error) {
	if !p.fromSpec() {
		return nil, nil
	}
	res.specSteps, res.specCalls = map[string]*catalog.ComposedAction{}, map[string][]Call{}
	p.in.Calls, p.in.CallsFor = nil, d
	by := []specCall{}
	for i := range p.kind.Spec.Actions {
		a := &p.kind.Spec.Actions[i]
		if a.StepsFrom == nil {
			continue
		}
		s, err := p.r.Catalog.SpecSteps(p.kind, a, res.Spec, d, func() (*schema.Schema, error) {
			if a.InputsFrom == nil {
				return p.kind.Inputs(a.Name), nil
			}
			_, compiled, err := inputsOf(a, res.Spec)
			return compiled, err
		})
		if err != nil {
			return nil, err
		}
		if s.Steps == nil {
			if !p.left() {
				*ps = append(*ps, s.Problems...)
			}
			continue
		}
		res.specSteps[a.Name] = s.Steps
		for _, cc := range s.Steps.Calls {
			if cc.Target == nil {
				continue // It asks.
			}
			if cc.Target == p.kind && cc.TargetName == p.in.Object.Metadata.Name && cc.Action == a.Name {
				ps.add(cc.Pointer+"/target", "a %s never runs itself", p.kind.Names.Kind)
				continue
			}
			sc := StaticCall{
				APIVersion: cc.Target.APIVersion(), Kind: cc.Target.Names.Kind, Name: cc.TargetName, Action: cc.Action,
				Retry: cc.Step.Retry != nil, Field: cc.Pointer,
			}
			if cc.Step.Timeout != "" {
				// The steps were checked with their form.
				t, _ := kinds.ParseDuration(cc.Step.Timeout)
				sc.TimeoutMs = t.Milliseconds()
			}
			p.in.Calls, by = append(p.in.Calls, sc), append(by, specCall{a.Name, cc})
		}
	}
	return by, nil
}

// resolveCall resolves sc: its target, when it is literal and exists, and
// the traits of its action.
func (p *Prepared) resolveCall(ctx context.Context, sc StaticCall) (Call, error) {
	k, err := p.r.Catalog.ForObject(sc.APIVersion, sc.Kind)
	if err != nil {
		return Call{}, err
	}
	a := k.Action(sc.Action)
	if a == nil {
		return Call{}, fmt.Errorf("%s has no action %s%s", k.Name(), sc.Action, k.MeantAction(sc.Action))
	}
	if err := k.CheckTimeout(sc.Action, sc.TimeoutMs); err != nil {
		return Call{}, err
	}
	c := Call{StaticCall: sc, Traits: heaviestOf(a), callerDir: a.Orchestrates || k.Composition() != nil || mayWantCallerDir(k)}
	// The root files may say more of a target that is not known.
	c.Traits = c.Traits.Written()
	if sc.Name == "" {
		return c, nil
	}
	t, ok, err := p.r.Objects.Get(ctx, k, sc.Name)
	if err != nil || !ok {
		return c, err
	}
	c.UID, c.Digest = t.Object.Metadata.UID, t.Digest
	if ta, ok := t.Actions[sc.Action]; ok {
		c.Traits, c.Assumed, c.unknown, c.callerDir = ta.Traits, ta.Traits.Assumed, ta.CallsUnknown, ta.CallerDir
		c.inputs, c.rendered = ta.Inputs, true
	}
	return c, nil
}

// heaviestOf returns the heaviest traits that the Definition allows for a:
// its traits made heavier by every traitsWhen.
func heaviestOf(a *kinds.Action) kinds.Traits {
	out := a.Traits.Complete()
	for _, w := range a.TraitsWhen {
		out = out.Heavier(w.Set)
	}
	return out
}

// orchestratedTraits returns the traits of an orchestrating action: the
// heaviest of the traits of the actions it calls, made heavier by those the
// Definition writes, or the heaviest of all while its calls are not known.
func orchestratedTraits(res *Result, a *kinds.Action) kinds.Traits {
	calls := res.CallsOf(a.Name)
	ts := make([]kinds.Traits, 0, len(calls))
	for _, c := range calls {
		ts = append(ts, c.Traits)
	}
	out := kinds.Worst(ts...)
	if a.Traits != nil {
		out = out.Heavier(*a.Traits)
	}
	return out
}

// CallsOf returns those of the static calls of res that are of its action. Only a kind whose
// actions take their steps from the spec tells which are of which: a plugin does not say.
func (res *Result) CallsOf(action string) []Call {
	if res.specSteps != nil {
		return res.specCalls[action]
	}
	return res.Calls
}

// callsUnknown returns Action.CallsUnknown of the action a of res.
func (p *Prepared) callsUnknown(ctx context.Context, res *Result, a *kinds.Action) bool {
	if comp := p.kind.Composition(); comp != nil && !a.Orchestrates {
		ca := comp.Actions[a.Name]
		return ca != nil && slices.ContainsFunc(ca.Calls, func(c *catalog.ComposedCall) bool { return p.callee(ctx, res, c).CallsUnknown })
	}
	return a.Orchestrates && (res.CallsFor == "" || slices.ContainsFunc(res.CallsOf(a.Name), func(c Call) bool { return c.unknown }))
}

// callerDir returns Action.CallerDir of the action a of res. A step of the lifecycle never
// has it, as the kernel asks for its Runs.
func (p *Prepared) callerDir(ctx context.Context, res *Result, a *kinds.Action) bool {
	if lc := p.kind.Lifecycle(); a.Name == lc.Converge || a.Name == lc.Delete || a.Name == lc.Adopt {
		return false
	}
	if WantsCallerDir(p.kind, res.Spec) {
		return true
	}
	if comp := p.kind.Composition(); comp != nil && !a.Orchestrates {
		ca := comp.Actions[a.Name]
		return ca != nil && slices.ContainsFunc(ca.Calls, func(c *catalog.ComposedCall) bool { return p.callee(ctx, res, c).CallerDir })
	}
	return a.Orchestrates && (res.CallsFor == "" || slices.ContainsFunc(res.CallsOf(a.Name), func(c Call) bool { return c.callerDir }))
}
