package policy

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/up1x/up1x/kernel/expr"
	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/overlay"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/value"
)

// Target is an object, rendered, as Policy reads it.
type Target struct {
	// Object is the object with its declared spec and its status.
	Object object.Object
	// Result is its rendering.
	Result *render.Result
	// DeclaredBy is the field manager that declared it, and NamedByRoot
	// reports a built-in object of a Package that the root files name.
	DeclaredBy  string
	NamedByRoot bool
}

// SubjectOf returns the subject of a Run of action on t. The action is the
// one the kind runs, after an action of an Interface is resolved to it.
func SubjectOf(t Target, action string, implements *kinds.RunImplements) (Subject, error) {
	res := t.Result
	info, ok := res.Actions[action]
	if !ok {
		// The converge and the delete of a Composition are derived from
		// those of its children, and are not actions of its own.
		lt, isStep := res.Lifecycle[action]
		if !isStep {
			return Subject{}, fmt.Errorf("%s has no action %q", t.Object.Kind, action)
		}
		info = render.Action{Traits: lt}
	}
	obj := t.Object
	obj.Spec = res.Spec
	obj.Metadata.Labels, obj.Metadata.Annotations = values(res.Labels), values(res.Annotations)
	s := Subject{
		Kind:            res.Kind,
		Object:          obj,
		RootLabels:      rootValues(res.Labels),
		RootAnnotations: rootValues(res.Annotations),
		NameFromRoot:    t.DeclaredBy == render.FieldManagerRootFiles || (strings.HasPrefix(t.DeclaredBy, "package/") && t.NamedByRoot),
		APIContribution: len(res.APIContribution) > 0,
		Action:          action,
		Implements:      implements,
		Traits:          info.Traits,
		Agentic:         info.Agentic,
	}
	if a := res.Kind.Action(action); a != nil {
		s.Orchestrates = a.Orchestrates
	}
	return s, nil
}

// ChildSubject returns the subject of a Run of action on the child c of a
// Composition whose own subject is parent. A child takes what of its name
// and labels counts for allow from its parent, which declares it.
func ChildSubject(parent Subject, c *render.Child, action string) (Subject, error) {
	t := Target{Object: c.Object, Result: c.Result}
	s, err := SubjectOf(t, action, nil)
	if err != nil {
		return Subject{}, err
	}
	s.NameFromRoot = parent.NameFromRoot
	s.RootLabels = parent.RootLabels
	s.RootAnnotations = nil
	s.APIContribution = s.APIContribution || parent.APIContribution
	if attrs := unknownAttributes(c.Result.Spec, "object", "spec"); len(attrs) > 0 {
		s.Unknown = attrs
	}
	return s, nil
}

// Node is one pair of a target and an action in the tree of a Composition.
type Node struct {
	// Name names the node in a decision, such as the path of a child.
	Name    string
	Subject Subject
	// Context is the rendering of the target, whose digest the decision
	// freezes, or nil for a node whose context is not frozen.
	Context *render.Result
	// Inputs are the inputs of the action of the node, when they are not
	// those of the Run of the parent: the inputs of a call. A value of
	// them not known yet is marked as expr.Unknown marks it.
	Inputs    map[string]any
	HasInputs bool
	// Slot reports a target that fills a slot: an object of its own rather
	// than a child of the Composition.
	Slot bool
	// Pending are the JSON Pointers, within the effective spec of the
	// target, of values known now that the Run gives again before it
	// reaches the node: those a child reads from the outputs of the other
	// children. They count as not known yet.
	Pending []string
}

// TreeDecision is the decision for the Run of a Composition: one for all of
// its tree.
type TreeDecision struct {
	Decision
	// Contexts holds the context of each node, by name, that a Run of a
	// child checks again before it is invoked.
	Contexts map[string]kinds.RunContext
	// Requires holds, by name, the Policies whose require matched each node
	// that has any, and an empty name for a default obligation.
	Requires map[string][]string
}

// judged returns what Policy judges for n in a Run that req is of.
func (n *Node) judged(req Request) (Subject, Request) {
	s := n.Subject
	for _, ptr := range n.Pending {
		s.Unknown = append(slices.Clip(s.Unknown), append(expr.Attribute{"object", "spec"}, splitPointer(ptr)...))
	}
	if n.HasInputs {
		req.Inputs = n.Inputs
		s.Unknown = append(slices.Clip(s.Unknown), unknownAttributes(n.Inputs, "run", "inputs")...)
	}
	return s, req
}

// NeedRuntimeValue returns the names of the Policies that cannot judge n in
// a Run that req is of, for a value not known yet.
func (set *Set) NeedRuntimeValue(n *Node, req Request) []string {
	s, req := n.judged(req)
	var out []string
	for _, p := range set.Policies {
		_, err := set.matches(p, s, req, p.Spec.Decision == kinds.DecisionAllow)
		if pe, ok := errors.AsType[*Error](err); ok && pe.Reason == ReasonPolicyNeedsRuntimeValue {
			out = append(out, p.Name)
		}
	}
	return out
}

// EvaluateTree judges every node of the tree of a Composition with the
// principal and the surface of the Run of its parent. Any deny denies the
// whole Run, naming the node; the obligations of all nodes merge into one
// set. A decision that depends on a value not known yet is an *Error with
// the reason ReasonPolicyNeedsRuntimeValue.
func (set *Set) EvaluateTree(nodes []Node, req Request) (TreeDecision, error) {
	out := TreeDecision{Contexts: map[string]kinds.RunContext{}, Requires: map[string][]string{}}
	var requires []*Policy
	var defaults []Obligation
	for _, n := range nodes {
		s, r := n.judged(req)
		d, matched, def, err := set.evaluate(s, r)
		if err != nil {
			if pe, ok := errors.AsType[*Error](err); ok {
				pe.Policy = n.Name + ": " + pe.Policy
			}
			d.Denied, d.Node = true, n.Name
			return TreeDecision{Decision: d}, err
		}
		if d.Denied {
			d.Node = n.Name
			return TreeDecision{Decision: d}, nil
		}
		out.Matched = append(out.Matched, d.Matched...)
		requires = append(requires, matched...)
		for _, p := range matched {
			out.Requires[n.Name] = append(out.Requires[n.Name], p.Name)
		}
		if def != nil {
			// The profile may ask one approval of a node that is not that of
			// another: both have to be met.
			if !slices.ContainsFunc(defaults, func(o Obligation) bool {
				return slices.Equal(o.From, def.From) && o.SelfApprove == def.SelfApprove
			}) {
				defaults = append(defaults, *def)
			}
			out.Requires[n.Name] = append(out.Requires[n.Name], "")
		}
		if n.Context != nil {
			unknown := UnknownPaths(n.Context.Spec)
			unknown = append(unknown, n.Pending...)
			slices.Sort(unknown)
			unknown = slices.Compact(unknown)
			digest, err := ContextDigest(n.Context, unknown)
			if err != nil {
				return TreeDecision{}, err
			}
			out.Contexts[n.Name] = kinds.RunContext{Digest: digest, Unknown: unknown}
		}
	}
	out.Obligations = append(set.merge(dedupe(requires)), defaults...)
	return out, nil
}

// ContextDigest returns the digest of what a decision about the target
// rendered as res depends on: its effective spec, with each value at the
// JSON Pointers unknown replaced by one marker, its labels and annotations
// with their origins, its contributions through the API, and the objects it
// refers to. A value not known when the decision was made thus changes
// nothing once it is known.
func ContextDigest(res *render.Result, unknown []string) (string, error) {
	spec := any(map[string]any(nil))
	if res.Spec != nil {
		spec = value.Clone(res.Spec)
	}
	for _, ptr := range unknown {
		spec = setPointer(spec, splitPointer(ptr), unknownMarker)
	}
	return jcs.Digest(map[string]any{
		"spec":            spec,
		"labels":          res.Labels,
		"annotations":     res.Annotations,
		"apiContribution": res.APIContribution,
		"refs":            res.References,
	})
}

// unknownMarker stands for a value not known when a decision was made.
const unknownMarker = "\x00unknown"

// UnknownPaths returns the JSON Pointers of the values of spec not known
// yet, sorted.
func UnknownPaths(spec map[string]any) []string {
	var out []string
	var walk func(v any, ptr string)
	walk = func(v any, ptr string) {
		if _, ok := expr.Unknown(v); ok {
			out = append(out, ptr)
			return
		}
		switch val := v.(type) {
		case map[string]any:
			for k, e := range val {
				walk(e, ptr+"/"+escapeToken(k))
			}
		case []any:
			for i, e := range val {
				walk(e, ptr+"/"+strconv.Itoa(i))
			}
		}
	}
	walk(spec, "")
	slices.Sort(out)
	return out
}

func escapeToken(k string) string {
	return strings.ReplaceAll(strings.ReplaceAll(k, "~", "~0"), "/", "~1")
}

func splitPointer(ptr string) []string {
	if ptr == "" {
		return nil
	}
	parts := strings.Split(ptr[1:], "/")
	for i, p := range parts {
		parts[i] = strings.ReplaceAll(strings.ReplaceAll(p, "~1", "/"), "~0", "~")
	}
	return parts
}

// setPointer returns v with the value at the path set to x, creating the
// members it needs.
func setPointer(v any, path []string, x any) any {
	if len(path) == 0 {
		return x
	}
	switch val := v.(type) {
	case []any:
		i, err := strconv.Atoi(path[0])
		if err == nil && i >= 0 && i < len(val) {
			val[i] = setPointer(val[i], path[1:], x)
			return val
		}
		return val
	case map[string]any:
		val[path[0]] = setPointer(val[path[0]], path[1:], x)
		return val
	default:
		return map[string]any{path[0]: setPointer(nil, path[1:], x)}
	}
}

// dedupe drops the Policies listed twice, keeping the first.
func dedupe(ps []*Policy) []*Policy {
	var out []*Policy
	for _, p := range ps {
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

// values returns the values of entries.
func values(entries map[string]render.Entry) map[string]string {
	if len(entries) == 0 {
		return nil
	}
	out := make(map[string]string, len(entries))
	for k, e := range entries {
		out[k] = e.Value
	}
	return out
}

// rootValues returns the values of entries that the root files own, or that
// the kernel adds. A label of a Package or of a write through the API is
// not among them.
func rootValues(entries map[string]render.Entry) map[string]string {
	out := map[string]string{}
	for k, e := range entries {
		root := e.Origin.Kernel || (e.Origin.Overlay == "" && e.Origin.FieldManager == render.FieldManagerRootFiles) ||
			(e.Origin.Overlay != "" && e.Origin.OverlayOrigin == overlay.OriginRootFile)
		if root {
			out[k] = e.Value
		}
	}
	return out
}

// unknownAttributes returns, as attributes under root, the values of v not
// known yet.
func unknownAttributes(v map[string]any, root ...string) []expr.Attribute {
	var out []expr.Attribute
	var walk func(v any, path []string)
	walk = func(v any, path []string) {
		if _, ok := expr.Unknown(v); ok {
			out = append(out, append(expr.Attribute{}, path...))
			return
		}
		if m, ok := v.(map[string]any); ok {
			for k, e := range m {
				walk(e, append(slices.Clip(path), k))
			}
		}
	}
	walk(v, root)
	return out
}
