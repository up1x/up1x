package policy

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/up1x/up1x/kernel/expr"
	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/overlay"
	"github.com/up1x/up1x/kernel/render"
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
	if attrs := unknownAttributes(c.Result.Spec); len(attrs) > 0 {
		s.Unknown = attrs
	}
	return s, nil
}

// Node is one pair of a target and an action in the tree of a Composition.
type Node struct {
	// Name names the node in a decision, such as the id of a child.
	Name    string
	Subject Subject
	// Context is the rendering of the target, whose digest the decision
	// freezes.
	Context *render.Result
}

// TreeDecision is the decision for the Run of a Composition: one for all of
// its tree.
type TreeDecision struct {
	Decision
	// Contexts holds the digest of the context of each node, by name, that
	// a Run of a child checks again before it is invoked.
	Contexts map[string]string
}

// EvaluateTree judges every node of the tree of a Composition with the
// principal and the surface of the Run of its parent. Any deny denies the
// whole Run, naming the node; the obligations of all nodes merge into one
// set. A decision that depends on a value not known yet is an *Error with
// the reason ReasonPolicyNeedsRuntimeValue.
func (set *Set) EvaluateTree(nodes []Node, req Request) (TreeDecision, error) {
	out := TreeDecision{Contexts: map[string]string{}}
	var requires []*Policy
	var defaults []*Obligation
	for _, n := range nodes {
		d, matched, def, err := set.evaluate(n.Subject, req)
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
		if def != nil {
			defaults = append(defaults, def)
		}
		if n.Context != nil {
			digest, err := ContextDigest(n.Context)
			if err != nil {
				return TreeDecision{}, err
			}
			out.Contexts[n.Name] = digest
		}
	}
	out.Obligations = set.merge(dedupe(requires))
	if len(defaults) > 0 {
		def := *defaults[0]
		out.Obligations = append(out.Obligations, def)
	}
	return out, nil
}

// ContextDigest returns the digest of what a decision about the target
// rendered as res depends on: its effective spec, its labels and
// annotations with their origins, its contributions through the API, and
// the objects it refers to.
func ContextDigest(res *render.Result) (string, error) {
	return jcs.Digest(map[string]any{
		"spec":            res.Digest,
		"labels":          res.Labels,
		"annotations":     res.Annotations,
		"apiContribution": res.APIContribution,
		"refs":            res.References,
	})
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

// unknownAttributes returns, as attributes of the variable object, the
// values of spec not known yet.
func unknownAttributes(spec map[string]any) []expr.Attribute {
	var out []expr.Attribute
	var walk func(v any, path []string)
	walk = func(v any, path []string) {
		if _, ok := expr.Unknown(v); ok {
			out = append(out, append(expr.Attribute{"object"}, path...))
			return
		}
		if m, ok := v.(map[string]any); ok {
			for k, e := range m {
				walk(e, append(path, k))
			}
		}
	}
	walk(spec, []string{"spec"})
	return out
}
