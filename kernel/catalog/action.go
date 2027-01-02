package catalog

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/up1x/up1x/kernel/expr"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/schema"
)

// actionInfo is what install compiles for an action of a kind from a
// Package.
type actionInfo struct {
	// inputs and outputs are the schemas of the inputs and the outputs of a
	// Run of the action, or nil when the Definition writes none.
	inputs, outputs *schema.Schema
	// when holds the traitsWhen of the action with their conditions, in the
	// order they are written.
	when []condition
	// overrides are the traits that the root files set for the action, in
	// the order they are written.
	overrides []kinds.OverrideSet
}

// condition is a traitsWhen with its condition compiled.
type condition struct {
	program *expr.Program
	set     kinds.Traits
}

// info returns what install compiled for the action named name, adding an
// empty one when there is none yet.
func (k *Kind) info(name string) *actionInfo {
	if k.actions == nil {
		k.actions = map[string]*actionInfo{}
	}
	info, ok := k.actions[name]
	if !ok {
		info = &actionInfo{}
		k.actions[name] = info
	}
	return info
}

// Inputs returns the schema of the inputs of a Run of the action named
// action, or nil when its Definition writes none. An action whose inputs
// come from the spec of the object through inputsFrom has none here.
func (k *Kind) Inputs(action string) *schema.Schema {
	if info := k.actions[action]; info != nil {
		return info.inputs
	}
	return nil
}

// Outputs returns the schema of the outputs of a Run of the action named
// action, or nil when its Definition writes none.
func (k *Kind) Outputs(action string) *schema.Schema {
	if info := k.actions[action]; info != nil {
		return info.outputs
	}
	return nil
}

// TypedOutputs returns the outputs of the action named action whose types the caller
// writes, each with the name of the input that holds the type.
func (k *Kind) TypedOutputs(action string) map[string]string {
	s := k.Outputs(action)
	if s == nil {
		return nil
	}
	var out map[string]string
	for _, name := range s.Root().Properties() {
		for _, v := range s.Root().Property(name).Keyword(KeywordTypeFrom) {
			if input, ok := v.(string); ok {
				if out == nil {
					out = map[string]string{}
				}
				out[name] = input
			}
		}
	}
	return out
}

// CheckTimeout refuses ms, the timeout in milliseconds that what starts a Run of the
// action named action gives it, when that is longer than the action takes. An action of
// a Composition runs no plugin, so none bounds it.
func (k *Kind) CheckTimeout(action string, ms int64) error {
	a := k.Action(action)
	if a == nil || ms == 0 || k.Spec.Owner.Compose && a.TimeoutFrom == nil {
		return nil
	}
	longest, err := a.LongestTimeout()
	if err != nil {
		return err
	}
	if ms > longest.Milliseconds() {
		return fmt.Errorf("timeout %s is longer than %s, the longest that action %s of %s takes", kinds.DurationText(time.Duration(ms)*time.Millisecond), kinds.DurationText(longest), a.Name, k.Name())
	}
	return nil
}

// Traits returns the effective traits of the action named action for the
// object self, with its effective spec, in the shape the conditions of
// traitsWhen read it: apiVersion, kind, metadata and spec. They are base
// made heavier by each traitsWhen of the action whose condition holds for
// self, then by the traits that the root files set for it. base is the
// traits of the action as its Definition writes them, or, for an action of
// a Composition, the traits derived from its calls. A condition that fails
// to evaluate is an error, and one over a value not known yet counts as
// holding, so that traits are never guessed lighter.
func (k *Kind) Traits(action string, base kinds.Traits, self map[string]any) (kinds.Traits, error) {
	out := base.Complete()
	info := k.actions[action]
	if info == nil {
		return out, nil
	}
	for i, c := range info.when {
		v, err := c.program.Eval(map[string]any{"self": self})
		if err != nil {
			return kinds.Traits{}, fmt.Errorf("condition of traitsWhen %d of action %s of %s: %w", i, action, k.Name(), err)
		}
		holds, isBool := v.(bool)
		if _, unknown := expr.Unknown(v); unknown {
			// A condition over a value not known yet may hold.
			holds, isBool = true, true
		}
		if !isBool {
			return kinds.Traits{}, fmt.Errorf("condition of traitsWhen %d of action %s of %s gives %T, not a bool", i, action, k.Name(), v)
		}
		if holds {
			out = out.Heavier(c.set)
		}
	}
	for _, o := range info.overrides {
		out = out.Heavier(o.Traits)
	}
	// Who writes the Interface says it for every kind that implements it.
	for _, im := range k.implementations {
		for _, ia := range im.Interface.Spec.Actions {
			if im.Actions[ia.Name] == action && ia.Traits != nil {
				out.Assumed = out.Assumed && ia.Traits.Reversibility != kinds.Irreversible
				out.IdempotentAssumed = out.IdempotentAssumed && (ia.Traits.Idempotent == nil || *ia.Traits.Idempotent)
			}
		}
	}
	return out, nil
}

// MostTraits returns the heaviest traits that the action named action may
// have for any object of the kind: base made heavier by every traitsWhen of
// the action, whatever its condition, then by the traits that the root files
// set for it. base is as Traits takes it.
func (k *Kind) MostTraits(action string, base kinds.Traits) kinds.Traits {
	out := base.Complete()
	info := k.actions[action]
	if info == nil {
		return out
	}
	for _, c := range info.when {
		out = out.Heavier(c.set)
	}
	for _, o := range info.overrides {
		out = out.Heavier(o.Traits)
	}
	return out
}

// HeaviestTraits returns the heaviest traits that the action named action may
// have for any object of the kind, as MostTraits does. Those of an action of a
// Composition come from the actions it calls: what a slot or an orchestrator leads
// to is not known, and counts as the heaviest of all, whatever the action says of its steps.
func (k *Kind) HeaviestTraits(action string) kinds.Traits {
	return k.heaviestTraits(action, map[*kinds.Action]kinds.Traits{})
}

// heaviestTraits is HeaviestTraits. known holds what it found so far, as many
// calls may lead to one action.
func (k *Kind) heaviestTraits(action string, known map[*kinds.Action]kinds.Traits) kinds.Traits {
	a := k.Action(action)
	if a == nil {
		return kinds.Worst()
	}
	if t, ok := known[a]; ok {
		return t
	}
	// What leads back to the action is not known either.
	known[a] = kinds.Worst()
	base := a.Traits.Complete()
	switch {
	case a.Orchestrates:
		base = kinds.Worst()
	case k.composition != nil:
		var ts []kinds.Traits
		if ca := k.composition.Actions[action]; ca != nil {
			claim := k.MostTraits(action, a.Traits.Complete())
			for _, call := range ca.Calls {
				t := kinds.Worst()
				if call.Interface == nil {
					t = call.Callee().heaviestTraits(call.Action, known).Filled(claim)
				}
				ts = append(ts, t)
			}
		}
		base = kinds.Worst(ts...)
		if a.Traits != nil {
			base = base.Heavier(*a.Traits)
		}
	}
	known[a] = k.MostTraits(action, base)
	return known[a]
}

// OpenStep returns the path of the first step, or of one below it, of the action named action
// of which nobody wrote whether it can be undone: neither its action, nor the action that has
// the step. It is empty when there is none.
func (k *Kind) OpenStep(action string) string {
	return k.openStep(action, map[*kinds.Action]bool{})
}

// openStep is OpenStep. seen holds the actions that it looked at.
func (k *Kind) openStep(action string, seen map[*kinds.Action]bool) string {
	a := k.Action(action)
	if a == nil || k.composition == nil || k.composition.Actions[action] == nil || seen[a] {
		return ""
	}
	seen[a] = true
	claim := k.MostTraits(action, a.Traits.Complete())
	for _, call := range k.composition.Actions[action].Calls {
		if call.Interface != nil {
			continue
		}
		to := call.Callee()
		if below := to.openStep(call.Action, seen); below != "" {
			return call.ID + "/" + below
		}
		if t := to.HeaviestTraits(call.Action).Filled(claim); t.Assumed && t.Effect == kinds.EffectWrite {
			return call.ID
		}
	}
	return ""
}

// LightTrait is a trait that an action writes lighter than a step of it has, and that changes
// nothing so: Written is what the action writes, and Given what the step named Step has, or one
// below it, whose path that is then.
type LightTrait struct{ Name, Written, Step, Given string }

// LightTraits returns the effect, the privilege and runsPrograms of the action named action
// that a step makes heavier than they are written. Steps of which only a Run tells what they do
// do not count.
func (k *Kind) LightTraits(action string) []LightTrait {
	a := k.Action(action)
	if a == nil || a.Traits == nil {
		return nil
	}
	found := map[string]LightTrait{}
	k.eachStep(action, "", map[*kinds.Action]bool{}, func(path string, t kinds.Traits) {
		for _, name := range a.Traits.Lighter(t) {
			if _, ok := found[name]; ok {
				continue
			}
			switch lt := (LightTrait{Name: name, Step: path}); name {
			case "effect":
				lt.Written, lt.Given = string(a.Traits.Effect), string(t.Effect)
				found[name] = lt
			case "privilege":
				lt.Written, lt.Given = string(a.Traits.Privilege), string(t.Privilege)
				found[name] = lt
			case "runsPrograms":
				lt.Written, lt.Given = "false", "true"
				found[name] = lt
			}
		}
	})
	var out []LightTrait
	for _, name := range sortedKeys(found) {
		out = append(out, found[name])
	}
	return out
}

// eachStep calls fn with the path and the least traits of each step of the action named action
// and of those below. Of a step that has steps itself these are the ones that it writes. It
// leaves out an orchestrator, whose traits come from what it calls for an object. seen holds
// the actions that it looked at.
func (k *Kind) eachStep(action, path string, seen map[*kinds.Action]bool, fn func(path string, t kinds.Traits)) {
	a := k.Action(action)
	if a == nil || a.Orchestrates || seen[a] {
		return
	}
	seen[a] = true
	if k.composition == nil {
		fn(path, a.Traits.Complete())
		return
	}
	ca := k.composition.Actions[action]
	if ca == nil {
		return
	}
	if path != "" && a.Traits != nil {
		fn(path, kinds.Traits{Effect: kinds.EffectNone, Privilege: kinds.PrivilegeUser, RunsPrograms: new(false)}.Heavier(*a.Traits))
	}
	for _, call := range ca.Calls {
		if to := call.Callee(); to != nil {
			to.eachStep(call.Action, strings.TrimPrefix(path+"/"+call.ID, "/"), seen, fn)
		}
	}
}

// Agentic reports whether the action named action is agentic: its
// Definition says so, or the root files add it.
func (k *Kind) Agentic(action string) bool {
	if a := k.Action(action); a != nil && a.Agentic {
		return true
	}
	if info := k.actions[action]; info != nil {
		for _, o := range info.overrides {
			if o.Agentic != nil && *o.Agentic {
				return true
			}
		}
	}
	return false
}

// traitsWhen compiles the condition of each traitsWhen of each action over
// self, the object with its effective spec, and checks that its traits only
// make the action heavier.
func (d *definition) traitsWhen() {
	if d.kind.Schema == nil {
		// The spec schema does not compile, which is reported already.
		return
	}
	env := expr.TraitsWhen(expr.Options{}, d.kind.Schema)
	for i, a := range d.spec.Actions {
		base := a.Traits.Complete()
		for j, w := range a.TraitsWhen {
			at := fmt.Sprintf("/spec/actions/%d/traitsWhen/%d", i, j)
			ok := true
			for _, f := range w.Set.Lighter(base) {
				d.add(at+"/set/"+f, fmt.Sprintf("traitsWhen makes an action heavier, never lighter; %s of action %s is lighter than its traits", f, a.Name))
				ok = false
			}
			p, err := env.Compile(w.When)
			switch {
			case err != nil:
				d.add(at+"/when", fmt.Sprintf("condition of traitsWhen: %v", err))
				continue
			case !p.ReturnsBool():
				d.add(at+"/when", fmt.Sprintf("the condition of traitsWhen gives %s, not a bool", p.OutputType()))
				continue
			case !ok:
				continue
			}
			info := d.kind.info(a.Name)
			info.when = append(info.when, condition{program: p, set: w.Set})
		}
	}
}

// fieldRefs checks the fields of the spec that the actions take their
// timeout, logs and inputs schema from: each must be a field of the spec
// schema. An action that takes its inputs schema from the spec writes none
// of its own.
func (d *definition) fieldRefs() {
	if d.kind.Schema == nil {
		// The spec schema does not compile, which is reported already.
		return
	}
	for i, a := range d.spec.Actions {
		at := fmt.Sprintf("/spec/actions/%d", i)
		check := func(field, path string) {
			if _, ok := d.specField(path); !ok {
				d.add(at+"/"+field+"/path", fmt.Sprintf("%s.path %q names no field of the spec schema of the kind; write it spec.<field>", field, path))
			}
		}
		if a.TimeoutFrom != nil {
			check("timeoutFrom", a.TimeoutFrom.Path)
		}
		if a.LogsFrom != nil {
			check("logsFrom", a.LogsFrom.Path)
		}
		for _, f := range []struct {
			name string
			from *kinds.FieldRef
		}{{"stepsFrom", a.StepsFrom}, {"finallyFrom", a.FinallyFrom}, {"outputsFrom", a.OutputsFrom}} {
			if f.from == nil {
				continue
			}
			check(f.name, f.from.Path)
			if n, ok := d.specField(f.from.Path); ok && !slices.Contains(n.Keyword(KeywordTemplate), any(false)) {
				d.add(at+"/"+f.name+"/path", fmt.Sprintf("%s.path names a field whose ${...} read what the steps give, which the kernel leaves as they are written only where the schema marks the field %s: false", f.name, KeywordTemplate))
			}
		}
		if a.InputsFrom != nil {
			check("inputsFrom", a.InputsFrom.Path)
			if a.Inputs != nil {
				d.add(at+"/inputs", fmt.Sprintf("action %s takes the schema of its inputs from the spec through inputsFrom, so it writes no inputs of its own", a.Name))
			}
		}
	}
}

// specField returns the Node of the field at path in the spec schema of
// the kind.
func (d *definition) specField(path string) (schema.Node, bool) {
	names, ok := kinds.SpecPath(path)
	if !ok {
		return schema.Node{}, false
	}
	n := d.kind.Schema.Root()
	for _, name := range names {
		if n = n.Property(name); !n.Known() {
			return schema.Node{}, false
		}
	}
	return n, true
}

// ArgsInput returns the input of the action of the kind that takes the
// arguments after -- on the command line, the one that x-up1x-args marks,
// or "" when none does. It reads the inputs of the Definition; an action
// whose inputs come from the spec is looked up with ArgsInputOf.
func (k *Kind) ArgsInput(action string) string {
	info := k.actions[action]
	if info == nil || info.inputs == nil {
		return ""
	}
	root := info.inputs.Root()
	for _, name := range root.Properties() {
		if root.Property(name).Flag(KeywordArgs) {
			return name
		}
	}
	return ""
}

// ArgsInputOf returns the input that x-up1x-args marks at the top of the
// inputs schema s, as written, or "".
func ArgsInputOf(s map[string]any) string {
	props, _ := s["properties"].(map[string]any)
	for name, p := range props {
		if m, ok := p.(map[string]any); ok && m[KeywordArgs] == true {
			return name
		}
	}
	return ""
}
