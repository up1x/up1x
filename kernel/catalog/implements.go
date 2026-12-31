package catalog

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/up1x/up1x/kernel/expr"
	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/schema"
	"github.com/up1x/up1x/kernel/yamlval"
)

// secretSourceGroup is the group of the Interface whose implementors resolve
// the values of Secrets that are kept elsewhere. A Run that resolves a
// Secret is not judged by Policy, so the action that resolves one only
// reads.
const secretSourceGroup = "secretsource." + kinds.Group

// secretSourceAction is the action of that Interface that resolves a value.
const secretSourceAction = "resolve"

// Implementation is how a kind implements an Interface.
type Implementation struct {
	// Interface is the Interface.
	Interface *Kind
	// Actions maps the name of each action of the Interface to the name of
	// the action of the kind that implements it.
	Actions map[string]string
	// maps holds the expression of each output of the Interface that the
	// kind maps from itself, by the name of the output.
	maps map[string]*expr.Program
}

// Implementations returns the Interfaces that the kind implements, in the
// order its Definition lists them.
func (k *Kind) Implementations() []*Implementation {
	return slices.Clone(k.implementations)
}

// Implementation returns how the kind implements the Interface iface, or
// nil when it does not.
func (k *Kind) Implementation(iface *Kind) *Implementation {
	for _, im := range k.implementations {
		if im.Interface == iface {
			return im
		}
	}
	return nil
}

// Outputs returns the status.outputs of self, an object of the kind with
// its status, as the Interface shapes them: each output of the Interface
// that the map of the kind sets, from its expression over self, and each
// other output of the Interface that self has under the same name. Outputs
// that the Interface does not have are left out, and so is an optional one
// whose expression reads a key that self lacks. The outputs must fit the
// status schema of the Interface.
func (im *Implementation) Outputs(self map[string]any) (map[string]any, error) {
	own := map[string]any{}
	if status, ok := self["status"].(map[string]any); ok {
		if outputs, ok := status["outputs"].(map[string]any); ok {
			own = outputs
		}
	}
	out := map[string]any{}
	outputs := root(im.Interface.StatusOutputs)
	for _, name := range outputs.Properties() {
		if prg, ok := im.maps[name]; ok {
			v, err := prg.Eval(map[string]any{"self": self})
			if expr.IsNoSuchKey(err) && !slices.Contains(outputs.Required(), name) {
				// An optional output whose source the object lacks is left out.
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("output %s of Interface %s: %w", name, im.Interface.APIVersion(), err)
			}
			out[name] = v
			continue
		}
		if v, ok := own[name]; ok {
			out[name] = v
		}
	}
	if im.Interface.StatusOutputs != nil {
		if err := im.Interface.StatusOutputs.Validate(out); err != nil {
			return nil, fmt.Errorf("outputs of Interface %s: %w", im.Interface.APIVersion(), err)
		}
	}
	return out, nil
}

// implements checks each Interface that the kind k implements: the
// Interface is installed and implemented once; each output that the
// Interface requires is mapped from the kind or is a required output of
// the kind, of a type the Interface takes; and each action of the
// Interface is implemented by an action of the kind that takes its inputs,
// gives its required outputs and is no lighter.
func (in *installer) implements(k *Kind) {
	first := map[*Kind]int{}
	for i, im := range k.Spec.Implements {
		at := func(rest string) yamlval.Position {
			return k.Definition.Position(fmt.Sprintf("/spec/implements/%d%s", i, rest))
		}
		iface, err := in.c.Interface(im.Interface)
		if in.elsewhere(err) {
			continue
		}
		if err != nil {
			in.errs.Add(at("/interface"), err.Error())
			continue
		}
		if j, dup := first[iface]; dup {
			in.errs.Add(at("/interface"), fmt.Sprintf("the kind implements %s twice; it is first implemented by implements %d", im.Interface, j))
			continue
		}
		first[iface] = i
		if iface.Group == secretSourceGroup && k.Spec.Owner.Compose {
			// The Run of a child would keep the value in its outputs.
			in.errs.Add(at("/interface"), fmt.Sprintf("%s is a Composition, which cannot implement %s yet; only a kind of a plugin can", k.Name(), im.Interface))
			continue
		}
		impl := &Implementation{Interface: iface, Actions: map[string]string{}, maps: map[string]*expr.Program{}}
		in.outputMaps(k, im, impl, at)
		in.actionMaps(k, im, impl, at)
		k.implementations = append(k.implementations, impl)
	}
}

// outputMaps compiles the expressions of the map of im, which set outputs
// of the Interface from the kind k, and checks that each output that the
// Interface requires is set.
func (in *installer) outputMaps(k *Kind, im kinds.Implements, impl *Implementation, at func(string) yamlval.Position) {
	iface := impl.Interface
	outputs := root(iface.StatusOutputs)
	if k.Schema != nil {
		env := expr.Map(expr.Options{}, k.Schema, k.StatusOutputs)
		for _, key := range sortedKeys(im.Map) {
			mapAt := at("/map/" + escapeToken(key))
			name, ok := strings.CutPrefix(key, "status.outputs.")
			if !ok || name == "" || strings.Contains(name, ".") {
				in.errs.Add(mapAt, fmt.Sprintf("a key of map is status.outputs.<output>, an output of Interface %s, not %q", im.Interface, key))
				continue
			}
			target := outputs.Property(name)
			if !target.Known() {
				in.errs.Add(mapAt, fmt.Sprintf("Interface %s has no output %s", im.Interface, name))
				continue
			}
			p, err := env.Compile(im.Map[key])
			if err != nil {
				in.errs.Add(mapAt, fmt.Sprintf("map of output %s: %v", name, err))
				continue
			}
			if t, ok := p.JSONType(); ok && !allowsType(target, t) {
				in.errs.Add(mapAt, fmt.Sprintf("the expression gives %s, which output %s of Interface %s does not take", p.OutputType(), name, im.Interface))
				continue
			}
			impl.maps[name] = p
		}
	}
	own := root(k.StatusOutputs)
	for _, name := range outputs.Required() {
		if _, ok := impl.maps[name]; ok || k.Schema == nil {
			continue
		}
		if !slices.Contains(own.Required(), name) || !covers(outputs.Property(name), own.Property(name)) {
			in.errs.Add(at("/interface"), fmt.Sprintf("Interface %s requires output %s: map it as status.outputs.%s, or make it a required output of the kind, of a type the Interface takes", im.Interface, name, name))
		}
	}
}

// actionMaps checks the actions of im, which map actions of the Interface
// to actions of the kind k, and that each action of the Interface has an
// action of the kind that fits it.
func (in *installer) actionMaps(k *Kind, im kinds.Implements, impl *Implementation, at func(string) yamlval.Position) {
	iface := impl.Interface
	for _, name := range sortedKeys(im.Actions) {
		switch {
		case iface.Action(name) == nil:
			in.errs.Add(at("/actions/"+escapeToken(name)), fmt.Sprintf("Interface %s has no action %s", im.Interface, name))
		case k.Action(im.Actions[name]) == nil:
			in.errs.Add(at("/actions/"+escapeToken(name)), fmt.Sprintf("the kind has no action %s to implement action %s of Interface %s", im.Actions[name], name, im.Interface))
		}
	}
	for i := range iface.Spec.Actions {
		ia := &iface.Spec.Actions[i]
		name := ia.Name
		if mapped, ok := im.Actions[ia.Name]; ok {
			name = mapped
		}
		a := k.Action(name)
		if a == nil {
			if _, ok := im.Actions[ia.Name]; !ok {
				in.errs.Add(at("/interface"), fmt.Sprintf("Interface %s has action %s, which the kind does not have; name the action that implements it under actions", im.Interface, ia.Name))
			}
			continue
		}
		impl.Actions[ia.Name] = name
		msgs := fits(k, a, iface, ia)
		if in.alone == nil || k.traitsKnown(name, map[*kinds.Action]bool{}) {
			msgs = append(msgs, fitsTraits(k, a, iface, ia)...)
		}
		for _, msg := range msgs {
			in.errs.Add(k.Definition.Position(fmt.Sprintf("/spec/actions/%d", k.actionIndex(name))),
				fmt.Sprintf("action %s implements action %s of Interface %s, but it %s", name, ia.Name, im.Interface, msg))
		}
	}
}

// fits returns why the action a of the kind k does not fit the action ia
// of the Interface iface, which it implements, other than for its traits.
func fits(k *Kind, a *kinds.Action, iface *Kind, ia *kinds.Action) []string {
	var out []string
	if a.InputsFrom != nil {
		out = append(out, "takes the schema of its inputs from the spec of the object, so it cannot be shown to take the inputs of the Interface")
	} else {
		want, got := root(iface.Inputs(ia.Name)), root(k.Inputs(a.Name))
		for _, name := range want.Properties() {
			switch n := got.Property(name); {
			case !n.Known():
				out = append(out, "does not take input "+name)
			case !covers(n, want.Property(name)):
				out = append(out, "does not take every value of input "+name+" that the Interface allows")
			}
		}
		for _, name := range got.Required() {
			if !slices.Contains(want.Required(), name) {
				out = append(out, "requires input "+name+", which the Interface does not require")
			}
		}
	}
	if !k.Spec.Owner.Compose {
		want, got := root(iface.Outputs(ia.Name)), root(k.Outputs(a.Name))
		for _, name := range want.Required() {
			if !slices.Contains(got.Required(), name) || !covers(want.Property(name), got.Property(name)) {
				out = append(out, "does not always give output "+name+" of a type the Interface takes, which the Interface requires")
			}
		}
	}
	return out
}

// fitsTraits returns why the traits of the action a of the kind k do not fit
// those of the action ia of the Interface iface, which it implements.
func fitsTraits(k *Kind, a *kinds.Action, iface *Kind, ia *kinds.Action) []string {
	var out []string
	traits := a.Traits.Complete()
	if comp := k.Composition(); comp != nil {
		traits = comp.leastTraits(a, map[*kinds.Action]bool{})
	}
	for _, f := range traits.Lighter(ia.Traits.Complete()) {
		out = append(out, "has a lighter "+f+" than the Interface, whose traits are the least an implementation has")
	}
	if iface.Group == secretSourceGroup && ia.Name == secretSourceAction && traits.Effect == kinds.EffectWrite {
		out = append(out, "has effect write; a Run that resolves a Secret is not judged by Policy, so the action only reads")
	}
	return out
}

// actionIndex returns the index of the action named name in the
// Definition of the kind.
func (k *Kind) actionIndex(name string) int {
	return slices.IndexFunc(k.Spec.Actions, func(a kinds.Action) bool { return a.Name == name })
}

// root returns the Node of the values that s describes, or the zero Node,
// which describes nothing, when s is nil.
func root(s *schema.Schema) schema.Node {
	if s == nil {
		return schema.Node{}
	}
	return s.Root()
}

// escapeToken escapes a member name as a token of a JSON Pointer.
func escapeToken(name string) string {
	return strings.ReplaceAll(strings.ReplaceAll(name, "~", "~0"), "/", "~1")
}

// covers reports whether wide allows every value that narrow allows, as far
// as the type, enum and const keywords of their schemas say. A Node
// without any of them, such as one without schemas, allows any value.
func covers(wide, narrow schema.Node) bool {
	if values, limited := narrow.Enum(); limited {
		return !slices.ContainsFunc(values, func(v any) bool { return !allowsValue(wide, v) })
	}
	if _, limited := wide.Enum(); limited {
		return false
	}
	ts, typed := narrow.Types()
	if !typed {
		_, wideTyped := wide.Types()
		return !wideTyped
	}
	return !slices.ContainsFunc(ts, func(t string) bool { return !allowsType(wide, t) })
}

// allowsType reports whether n allows values of the JSON type t, as far as
// its type keywords say. An integer is a number.
func allowsType(n schema.Node, t string) bool {
	ts, typed := n.Types()
	if !typed {
		return true
	}
	return slices.Contains(ts, t) || (t == "integer" && slices.Contains(ts, "number"))
}

// allowsValue reports whether n allows v, as far as its type, enum and
// const keywords say.
func allowsValue(n schema.Node, v any) bool {
	if !allowsType(n, jsonType(v)) {
		return false
	}
	values, limited := n.Enum()
	return !limited || slices.ContainsFunc(values, func(e any) bool { return sameJSON(e, v) })
}

// jsonType returns the JSON type of v, a value in the value model. A number
// without a fraction is an integer.
func jsonType(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case string:
		return "string"
	case json.Number:
		if f, err := strconv.ParseFloat(string(x), 64); err == nil && f == math.Trunc(f) {
			return "integer"
		}
		return "number"
	case []any:
		return "array"
	default:
		return "object"
	}
}

// sameJSON reports whether a and b are the same JSON value.
func sameJSON(a, b any) bool {
	ja, errA := jcs.Marshal(a)
	jb, errB := jcs.Marshal(b)
	return errA == nil && errB == nil && bytes.Equal(ja, jb)
}
