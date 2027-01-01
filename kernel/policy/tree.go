package policy

import (
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/up1x/up1x/kernel/expr"
	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/overlay"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/value"
)

// Target is an object, rendered, as Policy reads it.
type Target struct {
	// Object is the object with its declared spec and its status.
	Object object.Object
	// Result is its rendering.
	Result *render.Result
	// Owners are the field managers that own its parts, or for a child of a
	// Composition those of the Composition at the top, which declares it.
	Owners store.Owners
	// StoredContribution reports a child that is stored with what writes through
	// the API gave, which Result, of its parents as they are now, may not tell.
	StoredContribution bool
	// FromCommandLine is Subject.FromCommandLine.
	FromCommandLine bool
	// Agents is Subject.Agents.
	Agents []string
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
		NameFromRoot:    t.Owners.Object == render.FieldManagerRootFiles || ofPackage(t.Owners.Object),
		PackageSpec:     slices.ContainsFunc(slices.Collect(maps.Values(t.Owners.Spec)), ofPackage),
		APIContribution: len(res.APIContribution) > 0 || t.StoredContribution,
		Contributions:   res.APIContribution,
		FromCommandLine: t.FromCommandLine,
		Agents:          t.Agents,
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

// ofPackage reports whether the field manager m is that of the built-in objects
// of a Package.
func ofPackage(m string) bool { return strings.HasPrefix(m, "package/") }

// ChildSubject returns the subject of a Run of action on the child c of a
// Composition whose own subject is parent. A child takes what of its name,
// labels and spec counts for allow, and who wrote it, from its parent, which declares it.
func ChildSubject(parent Subject, c *render.Child, action string) (Subject, error) {
	t := Target{Object: c.Object, Result: c.Result}
	s, err := SubjectOf(t, action, nil)
	if err != nil {
		return Subject{}, err
	}
	if judged, ok := c.Judged[action]; ok {
		s.Traits = judged
	}
	s.NameFromRoot, s.PackageSpec = parent.NameFromRoot, parent.PackageSpec
	s.RootLabels = parent.RootLabels
	s.RootAnnotations = nil
	s.APIContribution = s.APIContribution || parent.APIContribution
	if s.Contributions == nil {
		s.Contributions = parent.Contributions
	}
	s.Agents = parent.Agents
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
	// Step marks a step of the action of the node above. Inputs are then its inputs, where
	// a value not known yet is marked as expr.Unknown marks it, When is its when, unless
	// that is known, and Finally tells that it is one of finally. Retries is how often it
	// runs again at most when it fails, and Alongside are the steps of its action that may run
	// while it does.
	Step      bool
	Inputs    map[string]any
	When      string
	Finally   bool
	Retries   int
	Alongside []string
	// Slot reports a target that is an object of its own rather than a child of the
	// Composition, and Chosen one that the spec of the Composition names, not its
	// Definition: whoever runs the action needs the right to run that of the target too.
	Slot, Chosen bool
	// Pending are the JSON Pointers, within the effective spec of the
	// target, of values known now that the Run gives again before it
	// reaches the node: those a child reads from the outputs of the other
	// children. They count as not known yet.
	Pending []string
	// Tree holds the children of the Composition in whose tree the target
	// is.
	Tree Tree
}

// Tree holds the children in the tree of a Composition, to any depth.
type Tree map[render.ObjectRef]TreeChild

// TreeChild is a child in the tree of a Composition.
type TreeChild struct {
	// Parent is the Composition whose child it is.
	Parent render.ObjectRef
	// Digest is the digest of its effective spec, or empty for a child that is
	// a node of the tree that was judged: a Run of its own checks its context
	// again, and it may not exist yet when the tree is judged. Nothing else
	// checks the others, so theirs also covers how writes through the API shaped
	// them from outside the tree.
	Digest string
	// Reads are the children whose outputs it reads, itself or by way of its
	// parents, that the Run writes without a Run of their own. As those outputs
	// do not count, the digests of these children do in their place.
	Reads []render.ObjectRef
}

// ViaChild reports whether c, a way in which writes through the API shaped
// target, came by way of a child in tree. What target has from its parent, and
// that from its own, does not.
func (tree Tree) ViaChild(target render.ObjectRef, c *render.Contribution) bool {
	for ; c != nil && c.Ref != nil; c = c.Via {
		child, ok := tree[target]
		if !ok || *c.Ref != child.Parent {
			break
		}
		target = child.Parent
	}
	for ; c != nil && c.Ref != nil; c = c.Via {
		if _, ok := tree[*c.Ref]; ok {
			return true
		}
	}
	return false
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
	if len(n.Pending) > 0 {
		// The marker stands in the value itself, as a pointer does not tell the
		// index of a list from the name of a member.
		var spec any
		if s.Object.Spec != nil {
			spec = value.Clone(s.Object.Spec)
		}
		for _, ptr := range n.Pending {
			spec = setPointer(spec, splitPointer(ptr), map[string]any{expr.UnknownKey: []any{"object.spec"}})
		}
		s.Object.Spec, _ = spec.(map[string]any)
	}
	if n.Step {
		req.Inputs = n.Inputs
		s.Unknown = append(slices.Clip(s.Unknown), unknownAttributes(n.Inputs, "run", "inputs")...)
	}
	return s, req
}

// lightest are the lightest traits of all.
func lightest() kinds.Traits {
	return kinds.Traits{Effect: kinds.EffectNone, Reversibility: kinds.Reversible, Idempotent: new(true), DryRun: new(true), Privilege: kinds.PrivilegeUser, RunsPrograms: new(false)}
}

// ownTraits returns Subject.own of the node i of nodes: of an orchestrator the
// lightest traits, of a Composition those that its kind and the root files write
// for the action, whatever their conditions say, made heavier by those of the
// nodes below it, and nil of another node.
func ownTraits(nodes []Node, i int) *kinds.Traits {
	out := lightest()
	written := func(s Subject) {
		if a := s.Kind.Action(s.Action); a != nil && a.Traits != nil {
			out = out.Heavier(*a.Traits)
		}
		out = s.Kind.MostTraits(s.Action, out)
	}
	s := nodes[i].Subject
	switch {
	case s.Orchestrates:
		return &out
	case s.Kind.Composition() == nil:
		return nil
	}
	written(s)
	prefix := nodes[i].Name + "/"
	for j, n := range nodes {
		// The first node is the Composition at the top, above every other.
		if j == i || (i > 0 && !strings.HasPrefix(n.Name, prefix)) || n.Subject.Orchestrates {
			continue
		}
		if n.Subject.Kind.Composition() != nil {
			written(n.Subject)
			continue
		}
		out = out.Heavier(n.Subject.Traits.Complete())
	}
	return &out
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

// EvaluateTree judges every node of the tree of a Composition, itself first,
// with the
// principal and the surface of the Run of its parent. Any deny denies the
// whole Run, naming the node; the obligations of all nodes merge into one
// set. An allow that frees an action frees its steps with it, but for what is asked of root.
// What the profile serve denies an agent is not judged of an orchestrator,
// nor of what a Composition has from one: its steps are judged as they come. A decision that depends on a value not known yet is an *Error with
// the reason ReasonPolicyNeedsRuntimeValue.
func (set *Set) EvaluateTree(nodes []Node, req Request) (TreeDecision, error) {
	out := TreeDecision{Contexts: map[string]kinds.RunContext{}, Requires: map[string][]string{}}
	var requires []*Policy
	var defaults []Obligation
	var causes []Cause
	allows := map[string][]*Policy{}
	for i, n := range nodes {
		s, r := n.judged(req)
		s.own = ownTraits(nodes, i)
		if n.Step {
			s.above = allows[parentOf(n.Name)]
		}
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
		allows[n.Name] = d.allows
		out.Matched = append(out.Matched, d.Matched...)
		for _, c := range d.Causes {
			if i > 0 {
				c.Target = s.Object.Kind + "/" + s.Object.Metadata.Name
			}
			causes = append(causes, c)
		}
		requires = append(requires, matched...)
		for _, p := range matched {
			out.Requires[n.Name] = append(out.Requires[n.Name], p.Name)
		}
		if def != nil {
			defaults = append(defaults, *def)
			out.Requires[n.Name] = append(out.Requires[n.Name], "")
		}
		if n.Context != nil {
			unknown := expr.UnknownPaths(n.Context.Spec)
			unknown = append(unknown, n.Pending...)
			slices.Sort(unknown)
			unknown = slices.Compact(unknown)
			obj := n.Subject.Object
			target := render.ObjectRef{APIVersion: obj.APIVersion, Kind: obj.Kind, Name: obj.Metadata.Name}
			slot := ""
			if n.Slot {
				slot = obj.Metadata.UID
			}
			digest, err := ContextDigest(target, slot, n.Context, unknown, n.Tree)
			if err != nil {
				return TreeDecision{}, err
			}
			out.Contexts[n.Name] = kinds.RunContext{Digest: digest, Unknown: unknown}
		}
	}
	out.Obligations = set.obligations(dedupe(requires), defaults)
	out.Causes = ofTree(causes)
	return out, nil
}

// parentOf returns the name of the node above that named name: a path, or "." for the
// Composition at the top.
func parentOf(name string) string {
	if above, _, ok := strings.CutLast(name, "/"); ok {
		return above
	}
	return "."
}

// ofTree returns causes, those of the nodes of a tree, each once, without those of the
// Composition at the top that it has from another node, which tells more, and with who asks
// for the Run and who chose its inputs once, whichever nodes that is about.
func ofTree(causes []Cause) []Cause {
	var out []Cause
	for _, c := range causes {
		switch {
		case c.ID == PromptAgent || c.ID == PromptInputs:
			if slices.ContainsFunc(out, func(o Cause) bool { return o.ID == c.ID }) {
				continue
			}
			c.Target = ""
		case c.Target == "" && slices.ContainsFunc(causes, func(o Cause) bool {
			// That an action below is only assumed to be irreversible does not tell what is
			// written of the one at the top.
			return o.Target != "" && o.ID == c.ID && o.Policy == c.Policy && (c.Assumed || !o.Assumed)
		}):
			continue
		}
		if !slices.ContainsFunc(out, func(o Cause) bool { return reflect.DeepEqual(o, c) }) {
			out = append(out, c)
		}
	}
	return out
}

// ContextDigest returns the digest of what a decision about target, rendered
// as res, depends on: its effective spec, with each value at the
// JSON Pointers unknown replaced by one marker, its labels and annotations
// with their origins, its contributions through the API, and the objects it
// refers to. A value not known when the decision was made thus changes
// nothing once it is known, and neither does a child in tree once it exists: it
// counts by its name, with the digest that tree has for it, and what writes
// through the API shaped by way of it does not count but in that digest. One in
// a slot counts as an object outside tree does.
//
// slot is the UID of a target that fills a slot, which may come to hold another
// object, and empty for a child, which its Composition alone names.
func ContextDigest(target render.ObjectRef, slot string, res *render.Result, unknown []string, tree Tree) (string, error) {
	spec := any(map[string]any(nil))
	if res.Spec != nil {
		spec = value.Clone(res.Spec)
	}
	for _, ptr := range unknown {
		spec = setPointer(spec, splitPointer(ptr), unknownMarker)
	}
	var refs []render.Reference
	for _, ref := range res.References {
		if child, ok := tree[ref.Object]; ok && ref.Via != render.ViaSlot {
			if child.Digest == "" && within(unknown, ref.Path) {
				// A field not known yet refers to nothing.
				continue
			}
			ref.UID, ref.Digest, ref.Missing = "", child.Digest, false
		}
		refs = append(refs, ref)
	}
	for _, read := range tree[target].Reads {
		refs = append(refs, render.Reference{Object: read, Digest: tree[read].Digest})
	}
	contribution := slices.DeleteFunc(slices.Clone(res.APIContribution), func(c render.Contribution) bool {
		return tree.ViaChild(target, &c)
	})
	doc := map[string]any{
		"spec":            spec,
		"labels":          res.Labels,
		"annotations":     res.Annotations,
		"apiContribution": contribution,
		"refs":            refs,
	}
	if slot != "" {
		doc["target"], doc["uid"] = target, slot
	}
	return jcs.Digest(doc)
}

// within reports whether the value at the JSON Pointer ptr is at or in one of
// those at ptrs.
func within(ptrs []string, ptr string) bool {
	return slices.ContainsFunc(ptrs, func(p string) bool { return p == ptr || strings.HasPrefix(ptr, p+"/") })
}

// unknownMarker stands for a value not known when a decision was made.
const unknownMarker = "\x00unknown"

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
