package catalog

import (
	"fmt"
	"strings"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/schema"
)

// SpecSteps are the steps that an action takes from the spec of an object, compiled.
type SpecSteps struct {
	// Steps are nil when Problems are not.
	Steps *ComposedAction
	// Problems are at their JSON Pointers within the object.
	Problems []schema.Problem
}

// maxSpecSteps is how many compiled lists of steps a catalog keeps.
const maxSpecSteps = 1000

// SpecSteps compiles the steps that the action a of k, which has stepsFrom, takes from spec,
// the effective spec of an object, whose digest is digest. inputs returns the schema of the
// inputs of a for that spec, or nil, or what is wrong with it. An object renders far more often than its spec changes, so
// the catalog keeps the result by digest.
func (c *Catalog) SpecSteps(k *Kind, a *kinds.Action, spec map[string]any, digest string, inputs func() (*schema.Schema, error)) (*SpecSteps, error) {
	key := k.Name() + "/" + a.Name + "/" + digest
	c.mu.Lock()
	kept := c.fromSpec[key]
	c.mu.Unlock()
	if kept != nil {
		return kept, nil
	}
	out := &SpecSteps{}
	add := func(ptr, msg string) { out.Problems = append(out.Problems, schema.Problem{Pointer: ptr, Message: msg}) }
	fail := func(ptr, format string, args ...any) { add(ptr, fmt.Sprintf(format, args...)) }
	w := writtenSteps{action: a, fromSpec: true, stepsAt: fieldPointer(a.StepsFrom), finallyAt: fieldPointer(a.FinallyFrom), outputsAt: fieldPointer(a.OutputsFrom)}
	var lists [2][]kinds.StepItem
	for i, from := range []*kinds.FieldRef{a.StepsFrom, a.FinallyFrom} {
		v, ok := fieldOf(spec, from)
		if !ok {
			continue
		}
		var err error
		if lists[i], err = kinds.ReadSteps(v, fieldPointer(from), add); err != nil {
			return nil, err
		}
	}
	if v, ok := fieldOf(spec, a.OutputsFrom); ok {
		if w.outputs, ok = v.(map[string]any); !ok {
			fail(w.outputsAt, "it maps the names of outputs to ${...} expressions")
		}
	}
	in, err := inputs()
	if err != nil {
		add(fieldPointer(a.InputsFrom), err.Error())
	}
	if in == nil {
		in = noInputs()
	}
	if len(out.Problems) == 0 {
		w.all, w.inputs = kinds.PlaceSteps(lists[0], lists[1]), in
		if ca := (&installer{c: c}).compileSteps(k, k.composition, w, fail); len(out.Problems) == 0 {
			out.Steps = ca
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.fromSpec == nil || len(c.fromSpec) >= maxSpecSteps {
		// shortcut: it forgets all of them at once; keep those used last when a workspace has more.
		c.fromSpec = map[string]*SpecSteps{}
	}
	c.fromSpec[key] = out
	return out, nil
}

// SpecTargets returns what the steps that the actions of k take from spec run, as far as they
// are well formed: the kind and the name of each object, and the action. It is for what has to
// know before spec is rendered, and compiles nothing.
func (c *Catalog) SpecTargets(k *Kind, spec map[string]any) []ComposedCall {
	var out []ComposedCall
	var add func(v any)
	add = func(v any) {
		list, _ := v.([]any)
		for _, item := range list {
			m, _ := item.(map[string]any)
			add(m["parallel"])
			var s kinds.Step
			s.Target, _ = m["target"].(string)
			s.Action, _ = m["action"].(string)
			t, err := s.ParseTarget()
			if err != nil || t.Kind == "" {
				continue
			}
			if target, err := c.Referred(t.Kind); err == nil {
				out = append(out, ComposedCall{Target: target, TargetName: t.Name, Action: s.Action})
			}
		}
	}
	for i := range k.Spec.Actions {
		if a := &k.Spec.Actions[i]; a.StepsFrom != nil {
			for _, from := range []*kinds.FieldRef{a.StepsFrom, a.FinallyFrom} {
				v, _ := fieldOf(spec, from)
				add(v)
			}
		}
	}
	return out
}

// fieldOf returns the field of spec that from names, and false when it is not set.
func fieldOf(spec map[string]any, from *kinds.FieldRef) (any, bool) {
	if from == nil {
		return nil, false
	}
	v, ok := kinds.SpecField(spec, from.Path)
	return v, ok && v != nil
}

// fieldPointer returns the JSON Pointer of the field that from names within an object.
func fieldPointer(from *kinds.FieldRef) string {
	if from == nil {
		return ""
	}
	names, _ := kinds.SpecPath(from.Path)
	var ptr strings.Builder
	ptr.WriteString("/spec")
	for _, n := range names {
		ptr.WriteString("/" + escapeToken(n))
	}
	return strings.TrimSuffix(ptr.String(), "/")
}
