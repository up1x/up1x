package render

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/expr"
	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/schema"
	"github.com/up1x/up1x/kernel/store"
)

// LabelParent is the label that the kernel gives each child of a
// Composition: <kind>/<name> of its parent, with the kind as refs writes
// it.
const LabelParent = kinds.Group + "/parent"

// FieldManagerComposition is the field manager of the records of the
// children of a Composition, which the kernel writes in the Runs of their
// parent.
const FieldManagerComposition = "composition"

// IsChild reports whether rec is the record of a child of a Composition.
func IsChild(rec store.Record) bool {
	return rec.Owners.Object == FieldManagerComposition && len(rec.Object.Metadata.OwnerReferences) == 1
}

// ParentKey returns the key of the parent of rec, the record of a child of
// a Composition, and its UID.
func ParentKey(rec store.Record) (object.Key, string) {
	o := rec.Object.Metadata.OwnerReferences[0]
	return object.Key{APIVersion: o.APIVersion, Kind: o.Kind, Namespace: object.DefaultNamespace, Name: o.Name}, o.UID
}

// ReasonChildrenNotReady is the reason of the condition Ready=False of a
// Composition whose children are not ready.
const ReasonChildrenNotReady = "ChildrenNotReady"

// ReasonSuspended is the reason of the condition Ready=False of an object that is
// stopped as its suspend says.
const ReasonSuspended = "Suspended"

// Child is an object that a Composition renders for one of its children.
type Child struct {
	// ID is the id of the child within the Composition.
	ID string
	// Object is the child as the Composition declares it: its apiVersion,
	// kind and name, its labels, the reference to its parent, its UID when it
	// exists, and its effective spec.
	Object object.Object
	// Result is the rendered child. What its rendering depends on counts
	// for its parent, which renders it, so its DependsOn is empty.
	//
	// Its effective spec may hold values not known yet (see
	// expr.ContainsUnknown), which it reads from other children that have
	// not written them. A Run of the child never takes such a spec: the
	// parent renders its children again, with the outputs of the children
	// they read, before it runs them.
	Result *Result
	// Pending are the JSON Pointers, sorted, of the values of its effective
	// spec that come from another child, or for a child of a Composition
	// within another, from a value of its parent that does, or from the UID of
	// a parent that does not exist yet: known now or not, a Run on the
	// Composition may give them again before it reaches the child.
	Pending []string
	// Given are the same with those that come from the UID of such a parent
	// whether it exists or not, so that they stay the same once it does.
	Given []string
	// Judged are the traits of each action as a Run on the Composition is judged
	// by them: a traitsWhen that reads a Pending value counts as holding.
	Judged map[string]kinds.Traits
	// Absent reports a child that does not exist, in a rendering for a delete:
	// there is nothing to delete, so only its ID, its object without a spec and
	// the kind of its Result are set.
	Absent bool
}

// ChildEntry is a child of a Composition, as /rendered shows it.
type ChildEntry struct {
	ID     string    `json:"id"`
	Object ObjectRef `json:"object"`
	Digest string    `json:"digest"`
	// Calls and CallsFor are those of Input for a child that is not stored yet;
	// one that is keeps its own.
	Calls    []StaticCall `json:"calls,omitzero"`
	CallsFor string       `json:"callsFor,omitzero"`
}

// childOf is what the rendering of a child knows of its parent.
type childOf struct {
	parent ObjectRef
	// contribution is how writes through the API shaped the parent.
	contribution []Contribution
	// labels are the labels of the child with their origins.
	labels map[string]Entry
	// known is the spec of the child as knownSpec gives it, and lasting the
	// same with the UID of a parent that is a child itself never known.
	known, lasting map[string]any
	// left is set for a child that no template gives any more, or that is one of such a
	// Composition. It is rendered for its delete alone, with what the store holds as it is,
	// whatever its schema says by now, and contributed is how writes through the API shaped
	// that when it was stored.
	left        bool
	contributed []Contribution
}

// left reports whether p is such a child: see childOf.left.
func (p *Prepared) left() bool { return p.child != nil && p.child.left }

// Child returns the child of the Composition res that is the object of
// apiVersion, kind and name, or nil.
func (res *Result) Child(apiVersion, kind, name string) *Child {
	for _, c := range res.Children {
		m := c.Object
		if m.APIVersion == apiVersion && m.Kind == kind && m.Metadata.Name == name {
			return c
		}
	}
	return nil
}

// Target returns the object that the call c, of no child of res, is on: the one that its
// step names, or that a field of the spec refers to. It is false when that names none.
func (res *Result) Target(c *catalog.ComposedCall) (ObjectRef, bool) {
	if c.TargetName != "" {
		return refTo(c.Target, c.TargetName), true
	}
	return res.Slot(c.Slot)
}

// Slot returns the object that field, a slot at the top of the spec of res or a field
// that refers to a kind, names, and false when it is empty or names no object.
func (res *Result) Slot(field string) (ObjectRef, bool) {
	at := appendToken("", field)
	i := slices.IndexFunc(res.References, func(r Reference) bool { return r.Via != ViaRefs && r.Path == at })
	if i < 0 || res.References[i].Missing {
		return ObjectRef{}, false
	}
	return res.References[i].Object, true
}

// ChildByID returns the child id of the Composition res, or nil.
func (res *Result) ChildByID(id string) *Child {
	for _, c := range res.Children {
		if c.ID == id {
			return c
		}
	}
	return nil
}

// childObject is the object that a child of a Composition is, as the store
// has it now.
type childObject struct {
	ref    ObjectRef
	target Target
	exists bool
}

// renderChildren renders the children of the Composition comp for the
// parent res, whose labels and contribution are known.
func (p *Prepared) renderChildren(ctx context.Context, res *Result, comp *catalog.Composition) error {
	parent := p.in.Object
	objs, err := p.childObjects(ctx, comp)
	if err != nil {
		return err
	}
	self := selfValue(p.metadataValue(), parent.APIVersion, parent.Kind, res.Spec)
	knownSelf, lastingSelf := self, self
	if p.child != nil {
		noUID := map[string]any{"name": parent.Metadata.Name, "uid": unknownUID()}
		meta := p.metadataValue()
		if parent.Metadata.UID == "" {
			meta = noUID
		}
		knownSelf = selfValue(meta, parent.APIVersion, parent.Kind, p.child.known)
		lastingSelf = selfValue(noUID, parent.APIVersion, parent.Kind, p.child.lasting)
	}
	var ps problems
	res.Children = make([]*Child, len(objs))
	errs := make([]error, len(objs))
	for _, i := range comp.Order {
		res.Children[i], errs[i] = p.renderOne(ctx, res, comp, objs, i, self, knownSelf, lastingSelf)
		if c := res.Children[i]; errs[i] == nil && c.Result.Status != nil && objs[i].exists && !p.r.ForDelete {
			// The kernel derives its outputs, so those that read them take what
			// they are now, not what they were when it was last written.
			objs[i].target.Object.Status = c.Result.Status.withOutputs(objs[i].target.Object.Status)
		}
	}
	for i, err := range errs {
		if err != nil {
			childProblems(&ps, comp.Children[i].ID, err)
		}
	}
	if err := ps.err(); err != nil {
		return withObserved(err, slices.ContainsFunc(errs, IsObservedChild))
	}
	if err := res.orderChildren(); err != nil && !p.r.Cycles && !res.holds(p.r.Stored) {
		// What is stored may hold one that the Definition no longer has, or that a
		// child has only with the others as they render now.
		return err
	}
	p.adoptChildren(res, objs)
	if !p.kind.ConvergesBySteps() {
		// Otherwise the Run of the converge writes it.
		res.Status = p.composeStatus(comp, objs, res.Children, self)
	}
	if p.left() {
		// Nothing converges it, and its templates may read what is not stored.
		return nil
	}
	stable, err := stableDigest(comp, childParent{name: parent.Metadata.Name, self: self}, res.Spec)
	if err != nil {
		return err
	}
	res.StableDigest = stable
	return nil
}

// IsObservedChild reports whether err is why a Composition does not render of which a child, or
// one of theirs in turn, is observed: neither a converge nor a delete may reach that one.
func IsObservedChild(err error) bool {
	e, ok := errors.AsType[*Error](err)
	return ok && e.observedChild
}

// withObserved sets in err, an *Error, what IsObservedChild reports.
func withObserved(err error, observed bool) error {
	if e, ok := errors.AsType[*Error](err); ok {
		e.observedChild = observed
	}
	return err
}

// renderOne renders the child i of comp for the parent self, or for its delete.
// knownSelf and lastingSelf are self as childOf.known and childOf.lasting take
// it.
func (p *Prepared) renderOne(ctx context.Context, res *Result, comp *catalog.Composition, objs []childObject, i int, self, knownSelf, lastingSelf map[string]any) (*Child, error) {
	t, o := comp.Children[i], objs[i]
	if o.exists && o.target.Object.Metadata.UID == p.r.Stored {
		return p.renderStored(ctx, res, t, o)
	}
	if p.r.ForDelete || p.left() {
		if !o.exists {
			return &Child{ID: t.ID, Object: object.Object{APIVersion: o.ref.APIVersion, Kind: o.ref.Kind, Metadata: object.Meta{Name: o.ref.Name}}, Result: &Result{Kind: t.Kind}, Absent: true}, nil
		}
		c, err := p.renderEffective(ctx, res, t, o)
		if _, ok := errors.AsType[*Error](err); !ok || p.left() {
			return c, err
		}
		// Its schema no longer takes what is stored, as after an upgrade. The
		// Run on it stores what is judged instead, before its plugin gets it.
	}
	vars, unknown := childVars(comp, objs, i, self, false)
	v, err := t.Spec.Eval(t.Kind.Schema, vars, unknown...)
	if err != nil {
		return nil, specError(err)
	}
	spec, _ := v.(map[string]any)
	if p.r.ForDelete {
		// What it reads from another child is deleted after it.
		return p.renderSpec(ctx, res, t, o, p.in.Files, spec, spec, spec)
	}
	known, err := knownSpec(t, knownSelf)
	if err != nil {
		return nil, specError(err)
	}
	lasting, err := knownSpec(t, lastingSelf)
	if err != nil {
		return nil, specError(err)
	}
	return p.renderSpec(ctx, res, t, o, p.in.Files, spec, known, lasting)
}

// renderEffective renders the child t, which is o, with the effective spec that
// the store holds.
func (p *Prepared) renderEffective(ctx context.Context, res *Result, t *catalog.ChildTemplate, o childObject) (*Child, error) {
	spec := o.target.Effective
	if !p.left() {
		var err error
		if spec, err = filePaths(t.Kind, spec); err != nil {
			return nil, err
		}
	}
	return p.renderSpec(ctx, res, t, o, o.target.Files, spec, spec, spec)
}

// renderStored is renderEffective of a child that has to render as it is stored,
// which it does not when its schema changed since, by a new default for one.
func (p *Prepared) renderStored(ctx context.Context, res *Result, t *catalog.ChildTemplate, o childObject) (*Child, error) {
	const converge = "converge its parent first"
	c, err := p.renderEffective(ctx, res, t, o)
	if e, ok := errors.AsType[*Error](err); ok {
		return nil, &Error{Problems: append(slices.Clone(e.Problems), schema.Problem{Message: "its schema does not take what is stored of it; " + converge})}
	}
	if err != nil {
		return nil, err
	}
	now, err := jcs.Digest(c.Result.Spec)
	if err != nil {
		return nil, err
	}
	stored, err := jcs.Digest(o.target.Effective)
	if err != nil {
		return nil, err
	}
	if now != stored {
		return nil, &Error{Problems: []schema.Problem{{Pointer: "/spec", Message: "its schema changed since it was stored; " + converge}}}
	}
	return c, nil
}

// renderSpec renders the child t, which is o, with spec, files being those read
// for it, and known and lasting as childOf has them.
func (p *Prepared) renderSpec(ctx context.Context, res *Result, t *catalog.ChildTemplate, o childObject, files, spec, known, lasting map[string]any) (*Child, error) {
	parent := p.in.Object
	labels := p.childLabels(res, t)
	if p.left() {
		labels = o.target.Labels
	}
	obj := object.Object{
		APIVersion: t.Kind.APIVersion(),
		Kind:       t.Kind.Names.Kind,
		Metadata: object.Meta{
			Name:            o.ref.Name,
			UID:             o.target.Object.Metadata.UID,
			Labels:          PlainValues(labels),
			OwnerReferences: []object.OwnerReference{{APIVersion: parent.APIVersion, Kind: parent.Kind, Name: parent.Metadata.Name, UID: parent.Metadata.UID}},
		},
		Spec: spec,
	}
	in := Input{Object: obj, Files: files, Calls: o.target.Calls, CallsFor: o.target.CallsFor, Composed: o.target.Composed}
	if i := slices.IndexFunc(p.in.Composed, func(e ChildEntry) bool { return e.Object == o.ref }); i >= 0 && !o.exists {
		in.Calls, in.CallsFor = p.in.Composed[i].Calls, p.in.Composed[i].CallsFor
	}
	cp, err := p.r.prepare(ctx, in, &childOf{
		parent: refTo(p.kind, parent.Metadata.Name), contribution: res.APIContribution, labels: labels, known: known, lasting: lasting,
		left: p.left(), contributed: o.target.Contribution,
	})
	if err != nil {
		return nil, err
	}
	cres, err := cp.Render(ctx)
	if err != nil {
		return nil, err
	}
	cp.keepContributed(cres)
	obj.Spec = cres.Spec
	judged, err := cp.judgedTraits(ctx, cres)
	if err != nil {
		return nil, err
	}
	return &Child{ID: t.ID, Object: obj, Result: cres, Pending: expr.UnknownPaths(known), Given: expr.UnknownPaths(lasting), Judged: judged}, nil
}

// RenderLeft renders rec, the record of a child that its Composition no longer has,
// for its delete: with the effective spec and the labels that the store holds, as
// there is no template that gives them. That spec is not made to fit a schema that has
// changed since: nothing could store another one, so the child could never be deleted.
func (r *Renderer) RenderLeft(ctx context.Context, rec store.Record) (*Result, error) {
	stored, _, err := ReadRendered(rec)
	if err != nil {
		return nil, err
	}
	of := childAs(rec, stored, rec.Effective)
	of.left, of.contributed = true, stored.APIContribution
	obj := rec.Object
	obj.Spec, obj.Status = rec.Effective, nil
	p, err := r.prepare(ctx, Input{Object: obj, Files: rec.Files, Calls: staticCalls(stored.Calls), CallsFor: stored.CallsFor, Composed: stored.Composed}, of)
	if err != nil {
		return nil, err
	}
	res, err := p.Render(ctx)
	if err != nil {
		return nil, err
	}
	p.keepContributed(res)
	return res, nil
}

// childAs returns the childOf of rec, the record of a child, with the effective spec spec
// and the rest as was has it, rather than as the parent gives it now.
func childAs(rec store.Record, was Rendered, spec map[string]any) *childOf {
	key, _ := ParentKey(rec)
	of := &childOf{parent: ObjectRef{APIVersion: key.APIVersion, Kind: key.Kind, Name: key.Name}, labels: was.Labels, known: spec, lasting: spec}
	for _, c := range was.APIContribution {
		if c.Ref != nil && *c.Ref == of.parent && c.Via != nil {
			of.contribution = append(of.contribution, *c.Via)
		}
	}
	return of
}

// RenderAs renders rec as it was once: with the effective spec spec, and with the labels,
// the annotations and what shaped it that was holds. The objects that it refers to, and its
// children, are those of now.
func (r *Renderer) RenderAs(ctx context.Context, rec store.Record, was Rendered, spec map[string]any) (*Result, error) {
	k, err := r.Catalog.ForObject(rec.Object.APIVersion, rec.Object.Kind)
	if err != nil {
		return nil, &Error{Problems: []schema.Problem{{Pointer: "/kind", Message: err.Error()}}}
	}
	in := Input{Object: rec.Object, Files: heldFiles(k, spec, rec.Files)}
	in.Object.Status = nil
	in.Object.Metadata.Labels, in.Object.Metadata.Annotations = PlainValues(was.Labels), PlainValues(was.Annotations)
	if in.Object.Spec, err = filePaths(k, spec); err != nil {
		return nil, err
	}
	var of *childOf
	if IsChild(rec) {
		of = childAs(rec, was, spec)
	} else {
		in.Stored = &was
	}
	p, err := r.prepare(ctx, in, of)
	if err != nil {
		return nil, err
	}
	return p.Render(ctx)
}

// childObjects returns the objects that the children of comp are now. A
// child is named as its template names it, or <parent>-<id>. Two children
// with the same name, and a child whose name an object other than a child
// of this parent has, are problems. So is a child that says that it is observed, as it can
// while its parent does not have it: rendered, it would be converged and deleted.
func (p *Prepared) childObjects(ctx context.Context, comp *catalog.Composition) ([]childObject, error) {
	parent := p.in.Object
	objs := make([]childObject, len(comp.Children))
	seen := map[ObjectRef]string{}
	var ps problems
	var observed bool
	for i, t := range comp.Children {
		name := childName(parent.Metadata.Name, t)
		if err := object.CheckName(name); err != nil {
			ps.add("/metadata/name", "child %s is named %s: %v", t.ID, name, err)
			continue
		}
		ref := refTo(t.Kind, name)
		if first, dup := seen[ref]; dup {
			ps.add("/metadata/name", "children %s and %s are both %s", first, t.ID, ref)
			continue
		}
		seen[ref] = t.ID
		tgt, ok, err := p.r.Objects.Get(ctx, t.Kind, name)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", ref, err)
		}
		if ok && !ownedBy(tgt.Object, parent.Metadata.UID) {
			ps.add("/metadata/name", "child %s is named %s, but another object already has that name; name the child in its template, or rename that object", t.ID, ref)
			continue
		}
		if ok && tgt.Object.Metadata.Observed() {
			observed = true
			ps.add("", "child %s is %s/%s, which is observed, so up1x only reads it; apply that object without the annotation %s first, and it is converged and deleted with its parent again",
				t.ID, ref.Kind, ref.Name, object.AnnotationOwnership)
			continue
		}
		objs[i] = childObject{ref: ref, target: tgt, exists: ok}
	}
	if err := ps.err(); err != nil {
		return nil, withObserved(err, observed)
	}
	return objs, nil
}

// childName returns the name of the child t of the parent named parent.
func childName(parent string, t *catalog.ChildTemplate) string {
	if t.Name != "" {
		return t.Name
	}
	return parent + "-" + t.ID
}

// ownedBy reports whether obj is a child of the object with the UID uid.
func ownedBy(obj object.Object, uid string) bool {
	return uid != "" && slices.ContainsFunc(obj.Metadata.OwnerReferences, func(r object.OwnerReference) bool { return r.UID == uid })
}

// childVars returns the variables of the templates of the child i of comp,
// with self the parent: self, and each other child that they read as objs has it,
// with its conditions when conditions is set. A child that does not exist yet is not
// known yet, and neither are the outputs of one that has written none. With
// i negative, the variables have every child.
func childVars(comp *catalog.Composition, objs []childObject, i int, self map[string]any, conditions bool) (map[string]any, []expr.Attribute) {
	vars := map[string]any{"self": self}
	var unknown []expr.Attribute
	for j, t := range comp.Children {
		if i >= 0 && !slices.Contains(comp.Children[i].After, t.ID) {
			continue
		}
		o := objs[j]
		if !o.exists {
			unknown = append(unknown, expr.Attribute{t.ID})
			continue
		}
		v := refValue(o.target.Object)
		if conditions {
			list, _ := o.target.Object.Status["conditions"].([]any)
			if list == nil {
				list = []any{}
			}
			v["status"].(map[string]any)["conditions"] = list
		}
		vars[t.ID] = v
		if outputsOf(o.target.Object) == nil {
			unknown = append(unknown, expr.Attribute{t.ID, "status", "outputs"})
		}
	}
	return vars, unknown
}

// childProblems adds the problems of err, an error of the child id, to ps.
func childProblems(ps *problems, id string, err error) {
	if e, ok := errors.AsType[*Error](err); ok {
		for _, prob := range e.Problems {
			ps.add("", "child %s: %s", id, prob.String())
		}
		return
	}
	ps.add("", "child %s: %v", id, err)
}

// childLabels returns the labels of the child t of the object of res, with
// their origins: the labels of its template, then those of the parent,
// which win, then the label that names the parent.
func (p *Prepared) childLabels(res *Result, t *catalog.ChildTemplate) map[string]Entry {
	out := map[string]Entry{}
	origin := Origin{FieldManager: packageManagerPrefix + p.kind.Package.Name()}
	for k, v := range t.Labels {
		out[k] = Entry{Value: v, Origin: origin}
	}
	maps.Copy(out, res.Labels)
	out[LabelParent] = Entry{Value: res.ParentLabel(p.in.Object.Metadata.Name), Origin: Origin{Kernel: true}}
	return out
}

// PlainValues returns the values of labels, or of annotations.
func PlainValues(labels map[string]Entry) map[string]string {
	out := make(map[string]string, len(labels))
	for k, e := range labels {
		out[k] = e.Value
	}
	return out
}

// judgedTraits returns Child.Judged of the child p, rendered as res.
func (p *Prepared) judgedTraits(ctx context.Context, res *Result) (map[string]kinds.Traits, error) {
	obj := p.in.Object
	meta := p.metadataValue()
	if obj.Metadata.UID == "" {
		meta["uid"] = unknownUID()
	}
	self := selfValue(meta, obj.APIVersion, obj.Kind, p.child.known)
	out := map[string]kinds.Traits{}
	for i := range p.kind.Spec.Actions {
		a := &p.kind.Spec.Actions[i]
		t, _, err := p.traits(ctx, res, a, self)
		if err != nil {
			return nil, err
		}
		out[a.Name] = t
	}
	return out, nil
}

// keepContributed adds to res, of a child that is left, each way in which writes through
// the API shaped what is stored of it that no longer shows: a field that refers to an object
// may not be one by now, and that object may be gone. It does nothing to another child.
func (p *Prepared) keepContributed(res *Result) {
	if !p.left() {
		return
	}
	for _, c := range p.child.contributed {
		if c.Ref == nil || res.Child(c.Ref.APIVersion, c.Ref.Kind, c.Ref.Name) != nil ||
			slices.ContainsFunc(res.References, func(r Reference) bool { return !r.Missing && r.Object == *c.Ref }) ||
			slices.ContainsFunc(res.APIContribution, func(have Contribution) bool { return have.Ref != nil && *have.Ref == *c.Ref }) {
			continue
		}
		res.APIContribution = append(res.APIContribution, c)
	}
}

// adoptChildren makes what the rendering of the children depends on count
// for the parent res, which renders them: the objects they refer to, and
// the children themselves, whose outputs and status the parent reads. How
// writes through the API shaped what a child refers to shapes the parent
// too.
func (p *Prepared) adoptChildren(res *Result, objs []childObject) {
	deps, called := map[ObjectRef]bool{}, map[ObjectRef]bool{}
	for _, d := range res.DependsOn {
		deps[d] = true
	}
	for _, d := range res.Called {
		called[d] = true
	}
	for i, c := range res.Children {
		deps[objs[i].ref] = true
		for _, d := range c.Result.DependsOn {
			deps[d] = true
		}
		for _, d := range c.Result.Called {
			called[d] = true
		}
		c.Result.DependsOn, c.Result.Called = nil, nil
		for _, entry := range c.Result.APIContribution {
			if entry.Ref != nil && *entry.Ref == refTo(p.kind, p.in.Object.Metadata.Name) {
				continue
			}
			res.APIContribution = append(res.APIContribution, Contribution{Ref: new(objs[i].ref), Via: new(entry)})
			break
		}
		entry := ChildEntry{ID: c.ID, Object: objs[i].ref, Digest: c.Result.Digest}
		if !objs[i].exists {
			entry.Calls, entry.CallsFor = staticCalls(c.Result.Calls), c.Result.CallsFor
		}
		res.Composed = append(res.Composed, entry)
	}
	for _, c := range res.Children {
		// The children of a child are the concern of that child alone, which
		// converges them, whichever other child refers to them.
		c.Result.WalkTree(func(ref ObjectRef, _ *Result) {
			delete(deps, ref)
			delete(called, ref)
		})
	}
	// A child may refer to the Composition that it is in, or call it.
	self := refTo(p.kind, p.in.Object.Metadata.Name)
	delete(deps, self)
	delete(called, self)
	maps.DeleteFunc(called, func(ref ObjectRef, _ bool) bool { return deps[ref] })
	res.Called = slices.SortedFunc(maps.Keys(called), compareRefs)
	res.DependsOn = slices.SortedFunc(maps.Keys(deps), compareRefs)
}

// WalkTree calls fn with each of the children of the Composition res, and with
// theirs in turn.
func (res *Result) WalkTree(fn func(ref ObjectRef, res *Result)) {
	for _, c := range res.Children {
		fn(refTo(c.Result.Kind, c.Object.Metadata.Name), c.Result)
		c.Result.WalkTree(fn)
	}
}

// holds reports whether the object with the UID uid, unless that is empty, is a
// child of res, or one of theirs in turn.
func (res *Result) holds(uid string) bool {
	return uid != "" && slices.ContainsFunc(res.Children, func(c *Child) bool { return c.Object.Metadata.UID == uid || c.Result.holds(uid) })
}

// ChildOrder returns the children of the Composition res in an order in which
// each comes after those whose outputs its template reads, and after those that
// it or a child of its own refers to, themselves or by a child of theirs.
func (res *Result) ChildOrder() []*Child { return res.childOrder }

// orderChildren sets what ChildOrder returns. For children that depend on each
// other in a cycle it is the order of their templates alone, with a *CycleError
// that names them.
func (res *Result) orderChildren() error {
	comp := res.Kind.Composition()
	children := make([]*Child, len(comp.Order))
	refs := make([]ObjectRef, len(comp.Order))
	within := map[ObjectRef]ObjectRef{}
	for i, at := range comp.Order {
		c := res.Children[at]
		children[i], refs[i] = c, refTo(c.Result.Kind, c.Object.Metadata.Name)
		within[refs[i]] = refs[i]
		c.Result.WalkTree(func(ref ObjectRef, _ *Result) { within[ref] = refs[i] })
	}
	deps := make([][]ObjectRef, len(children))
	for i, at := range comp.Order {
		for _, id := range comp.Children[at].After {
			o := res.ChildByID(id)
			deps[i] = append(deps[i], refTo(o.Result.Kind, o.Object.Metadata.Name))
		}
		upstream := func(_ ObjectRef, of *Result) {
			for _, ref := range of.References {
				if d, ok := within[ref.Object]; ok && d != refs[i] {
					deps[i] = append(deps[i], d)
				}
			}
		}
		upstream(refs[i], children[i].Result)
		children[i].Result.WalkTree(upstream)
	}
	order, err := Order(refs, deps)
	if err != nil {
		res.childOrder = children
		return err
	}
	res.childOrder = make([]*Child, len(order))
	for i, at := range order {
		res.childOrder[i] = children[at]
	}
	return nil
}

// composeStatus returns the status of the Composition: ready as
// composeStatus.ready says, or when every child is ready, and the outputs
// that composeStatus.outputs gives. One that nothing converges is not ready while
// one of children reads a value not known yet, as that one is not written.
func (p *Prepared) composeStatus(comp *catalog.Composition, objs []childObject, children []*Child, self map[string]any) *Status {
	out := &Status{Ready: object.Condition{Type: ConditionReady, Status: object.ConditionTrue}}
	notReady := func(msg string) {
		out.Ready = object.Condition{Type: ConditionReady, Status: object.ConditionFalse, Reason: ReasonChildrenNotReady, Message: msg}
	}
	vars, unknown := childVars(comp, objs, -1, self, true)
	if comp.Ready == nil {
		var waiting []string
		spec, _ := self["spec"].(map[string]any)
		stopped := spec["suspend"] == true
		for i, t := range comp.Children {
			ready := condition(objs[i].target.Object, ConditionReady)
			switch {
			case ready["status"] == string(object.ConditionTrue):
				continue
			case ready == nil && t.Kind.Lifecycle().Converge == "" && (objs[i].exists || p.Kind().Lifecycle().Converge == ""):
				// A kind that nothing converges may never report. The children of a
				// Composition that nothing converges are written with it.
				continue
			}
			waiting = append(waiting, t.ID)
			stopped = stopped && ready["reason"] == ReasonSuspended
		}
		switch {
		case len(waiting) == 0:
		case stopped:
			notReady("stopped by suspend: " + strings.Join(waiting, ", "))
			out.Ready.Reason = ReasonSuspended
		default:
			notReady("children not ready: " + strings.Join(waiting, ", "))
		}
	} else {
		v, err := comp.Ready.Eval(vars, unknown...)
		switch ready, isBool := v.(bool); {
		case err != nil:
			notReady(fmt.Sprintf("composeStatus.ready: %v", err))
		case !isBool:
			notReady("composeStatus.ready waits for children that have not reported yet")
		case !ready:
			notReady("composeStatus.ready is false")
		}
	}
	if unwritten := p.unwritten(children); len(unwritten) > 0 {
		notReady("children that read a value not known yet, and are not written until it is: " + strings.Join(unwritten, ", "))
	}
	out.Outputs = map[string]any{}
	if comp.Outputs != nil {
		v, err := comp.Outputs.Eval(p.kind.StatusOutputs, vars, unknown...)
		m, _ := v.(map[string]any)
		switch {
		case err != nil:
			out.Outputs = nil
			msg := fmt.Sprintf("composeStatus.outputs: %v", err)
			if out.Ready.Status == object.ConditionTrue {
				notReady(msg)
			} else {
				out.Ready.Message += "; " + msg
			}
		case expr.ContainsUnknown(m):
			out.Outputs = nil
		default:
			out.Outputs = m
		}
	}
	return out
}

// unwritten returns the ids of children, those of the Composition p, that are not
// written as they render, because they read a value not known yet and no Run gives
// it to them.
func (p *Prepared) unwritten(children []*Child) []string {
	if p.Kind().Lifecycle().Converge != "" {
		return nil
	}
	var out []string
	for _, c := range children {
		if expr.ContainsUnknown(c.Result.Spec) {
			out = append(out, c.ID)
		}
	}
	return out
}

// ParentLabel returns the value of LabelParent of the children of the object
// rendered as res, whose name is name.
func (res *Result) ParentLabel(name string) string {
	return res.Kind.Singular() + "/" + name
}

// ConditionTrue reports whether obj has the condition of type typ with the
// status True.
func ConditionTrue(obj object.Object, typ string) bool {
	return condition(obj, typ)["status"] == string(object.ConditionTrue)
}

// condition returns the condition typ of obj, or nil.
func condition(obj object.Object, typ string) map[string]any {
	list, _ := obj.Status["conditions"].([]any)
	for _, item := range list {
		if c, ok := item.(map[string]any); ok && c["type"] == typ {
			return c
		}
	}
	return nil
}

// childParent is a parent of children, as the stable digest reads it.
type childParent struct {
	name string
	self map[string]any
}

// stableDigest returns the digest of the effective spec of the Composition
// comp, an object whose effective spec is spec, and of those of its
// children, to any depth, with each value that a child reads from another
// child not known yet. Outputs that children write later do not change it.
func stableDigest(comp *catalog.Composition, parent childParent, spec map[string]any) (string, error) {
	children := map[string]any{}
	for _, t := range comp.Children {
		cspec, err := knownSpec(t, parent.self)
		if err != nil {
			return "", fmt.Errorf("child %s: %w", t.ID, err)
		}
		d, err := jcs.Digest(cspec)
		if err != nil {
			return "", fmt.Errorf("child %s: digest the effective spec: %w", t.ID, err)
		}
		if c := t.Kind.Composition(); c != nil {
			name := childName(parent.name, t)
			meta := map[string]any{"name": name, "uid": unknownUID()}
			cself := selfValue(meta, t.Kind.APIVersion(), t.Kind.Names.Kind, cspec)
			if d, err = stableDigest(c, childParent{name: name, self: cself}, cspec); err != nil {
				return "", fmt.Errorf("child %s: %w", t.ID, err)
			}
		}
		children[t.ID] = d
	}
	d, err := jcs.Digest(map[string]any{"spec": spec, "children": children})
	if err != nil {
		return "", fmt.Errorf("digest the effective spec: %w", err)
	}
	return d, nil
}

// knownSpec returns the effective spec of the child t as far as self,
// the parent, tells: each value that it reads from another child is not known
// yet.
func knownSpec(t *catalog.ChildTemplate, self map[string]any) (map[string]any, error) {
	unknown := make([]expr.Attribute, 0, len(t.After))
	for _, other := range t.After {
		unknown = append(unknown, expr.Attribute{other})
	}
	v, err := t.Spec.Eval(t.Kind.Schema, map[string]any{"self": self}, unknown...)
	if err != nil {
		return nil, err
	}
	spec, _ := t.Kind.Schema.Normalize(v, isUnknown).(map[string]any)
	return spec, nil
}

// unknownUID returns the value that stands for the UID of a child in the
// stable digest, which does not depend on it.
func unknownUID() map[string]any {
	return map[string]any{expr.UnknownKey: []any{"metadata.uid"}}
}

// compositeDigest returns the digest of the effective spec of a Composition
// whose effective spec is spec, with its children.
func compositeDigest(spec map[string]any, children []*Child) (string, error) {
	digests := map[string]any{}
	for _, c := range children {
		digests[c.ID] = c.Result.Digest
	}
	d, err := jcs.Digest(map[string]any{"spec": spec, "children": digests})
	if err != nil {
		return "", fmt.Errorf("digest the effective spec: %w", err)
	}
	return d, nil
}

// composedTraits returns the traits of the action a of the Composition,
// derived from its calls: the heaviest of the traits of the actions that
// they call. A call of a slot has the traits of the action of the object in
// the slot, and the heaviest traits of all when the slot is empty or that
// object has not been rendered. A step on another object has those of its action
// too, and until that is rendered the heaviest that the Definition of its kind
// allows. Traits that the Definition writes for the action only make them heavier, but for
// what those leave open, which is as claim says, its Action.Claim.
func (p *Prepared) composedTraits(ctx context.Context, res *Result, comp *catalog.Composition, a *kinds.Action, claim kinds.Traits) kinds.Traits {
	var ts []kinds.Traits
	if ca := comp.Actions[a.Name]; ca != nil {
		for _, c := range ca.Calls {
			ts = append(ts, p.callee(ctx, res, c).Traits.Filled(claim))
		}
	}
	out := kinds.Worst(ts...)
	if a.Traits != nil {
		out = out.Heavier(*a.Traits)
	}
	return out
}

// worstTraits are the heaviest traits of all.
var worstTraits = kinds.Worst()

// lightestTraits are those of what does not run, as a call of an absent child.
var lightestTraits = kinds.Traits{
	Effect: kinds.EffectNone, Reversibility: kinds.Reversible, Idempotent: new(true), DryRun: new(true), Privilege: kinds.PrivilegeUser, RunsPrograms: new(false),
}

// callee returns what the action that the call c calls is for its target.
func (p *Prepared) callee(ctx context.Context, res *Result, c *catalog.ComposedCall) Action {
	worst := Action{Traits: worstTraits}
	if c.Target != nil {
		// The Definition of the target tells what its action may be at most, but not
		// what the root files say of an object that is not known.
		worst.Traits = c.Target.HeaviestTraits(c.Action).Written()
	}
	if c.Child != nil {
		i := slices.IndexFunc(res.Children, func(ch *Child) bool { return ch.ID == c.Child.ID })
		if i < 0 {
			return worst
		}
		if res.Children[i].Absent {
			return Action{Traits: lightestTraits}
		}
		if t, ok := res.Children[i].Judged[c.Action]; ok {
			a := res.Children[i].Result.Actions[c.Action]
			a.Traits = t
			return a
		}
		return worst
	}
	ref, ok := res.Target(c)
	if !ok {
		return worst
	}
	k, err := p.r.Catalog.ForObject(ref.APIVersion, ref.Kind)
	if err != nil {
		return worst
	}
	action := c.Action
	if c.Interface != nil {
		im := k.Implementation(c.Interface)
		if im == nil {
			return worst
		}
		action = im.Actions[c.Action]
	}
	t, ok, err := p.r.Objects.Get(ctx, k, ref.Name)
	if err != nil || !ok {
		return worst
	}
	if a, ok := t.Actions[action]; ok {
		return a
	}
	return worst
}

// lifecycleTraits returns the traits of the converge and the delete of the
// Composition, derived from those of its children: the heaviest of the
// traits of the actions that converge and delete each child that has them.
// The Composition has no converge or delete when none of its children has.
func lifecycleTraits(res *Result) map[string]kinds.Traits {
	byStep := map[string][]kinds.Traits{}
	for _, c := range res.Children {
		if c.Absent && c.Result.Kind.Lifecycle().Delete != "" {
			// Nothing runs for it.
			byStep[LifecycleDelete] = append(byStep[LifecycleDelete], lightestTraits)
		}
		if c.Absent {
			continue
		}
		for _, step := range []string{LifecycleConverge, LifecycleDelete} {
			if t, ok := childLifecycle(c, step); ok {
				byStep[step] = append(byStep[step], t)
			}
		}
	}
	if len(byStep) == 0 {
		return nil
	}
	out := map[string]kinds.Traits{}
	for step, ts := range byStep {
		out[step] = kinds.Worst(ts...)
	}
	return out
}

// The steps of the lifecycle of a Composition that its children derive.
const (
	LifecycleConverge = catalog.LifecycleConverge
	LifecycleDelete   = catalog.LifecycleDelete
)

// childLifecycle returns the traits of the step of the lifecycle of the
// child c, and false when it has no such step.
func childLifecycle(c *Child, step string) (kinds.Traits, bool) {
	res := c.Result
	lc := res.Kind.Spec.Lifecycle
	if res.Kind.Composition() != nil && lc == (kinds.Lifecycle{}) {
		t, ok := res.Lifecycle[step]
		return t, ok
	}
	action := lc.Converge
	if step == LifecycleDelete {
		action = lc.Delete
	}
	if action == "" {
		return kinds.Traits{}, false
	}
	if t, ok := c.Judged[action]; ok {
		return t, true
	}
	return worstTraits, true
}
