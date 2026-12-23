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
}

// ChildEntry is a child of a Composition, as /rendered shows it.
type ChildEntry struct {
	ID     string    `json:"id"`
	Object ObjectRef `json:"object"`
	Digest string    `json:"digest"`
}

// childOf is what the rendering of a child knows of its parent.
type childOf struct {
	parent ObjectRef
	// contribution is how writes through the API shaped the parent.
	contribution []Contribution
	// labels are the labels of the child with their origins.
	labels map[string]Entry
}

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

// Slot returns the object in the slot field of the spec of res, and false
// when the slot is empty or names no object.
func (res *Result) Slot(field string) (ObjectRef, bool) {
	at := appendToken("", field)
	i := slices.IndexFunc(res.References, func(r Reference) bool { return r.Via == ViaSlot && r.Path == at })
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
	parentRef := refTo(p.kind, parent.Metadata.Name)
	var ps problems
	for i, t := range comp.Children {
		vars, unknown := childVars(comp, objs, i, self, false)
		spec, err := t.Spec.Eval(vars, unknown...)
		if err != nil {
			childProblems(&ps, t.ID, specError(err))
			continue
		}
		labels := p.childLabels(res, t)
		obj := object.Object{
			APIVersion: t.Kind.APIVersion(),
			Kind:       t.Kind.Names.Kind,
			Metadata: object.Meta{
				Name:            objs[i].ref.Name,
				UID:             objs[i].target.Object.Metadata.UID,
				Labels:          PlainValues(labels),
				OwnerReferences: []object.OwnerReference{{APIVersion: parent.APIVersion, Kind: parent.Kind, Name: parent.Metadata.Name, UID: parent.Metadata.UID}},
			},
		}
		obj.Spec, _ = spec.(map[string]any)
		cp, err := p.r.prepare(ctx, Input{Object: obj, Files: p.in.Files}, &childOf{parent: parentRef, contribution: res.APIContribution, labels: labels})
		if err != nil {
			childProblems(&ps, t.ID, err)
			continue
		}
		cres, err := cp.Render(ctx)
		if err != nil {
			childProblems(&ps, t.ID, err)
			continue
		}
		obj.Spec = cres.Spec
		res.Children = append(res.Children, &Child{ID: t.ID, Object: obj, Result: cres})
	}
	if err := ps.err(); err != nil {
		return err
	}
	p.adoptChildren(res, objs)
	res.Status = p.composeStatus(comp, objs, self)
	stable, err := stableDigest(comp, childParent{name: parent.Metadata.Name, self: self}, res.Spec)
	if err != nil {
		return err
	}
	res.StableDigest = stable
	return nil
}

// childObjects returns the objects that the children of comp are now. A
// child is named as its template names it, or <parent>-<id>. Two children
// with the same name, and a child whose name an object other than a child
// of this parent has, are problems.
func (p *Prepared) childObjects(ctx context.Context, comp *catalog.Composition) ([]childObject, error) {
	parent := p.in.Object
	objs := make([]childObject, len(comp.Children))
	seen := map[ObjectRef]string{}
	var ps problems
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
		objs[i] = childObject{ref: ref, target: tgt, exists: ok}
	}
	if err := ps.err(); err != nil {
		return nil, err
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
// with self the parent: self, and each other child as objs has it, with its
// conditions when conditions is set. A child that does not exist yet is not
// known yet, and neither are the outputs of one that has written none. With
// i negative, the variables have every child.
func childVars(comp *catalog.Composition, objs []childObject, i int, self map[string]any, conditions bool) (map[string]any, []expr.Attribute) {
	vars := map[string]any{"self": self}
	var unknown []expr.Attribute
	for j, t := range comp.Children {
		if j == i {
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
	out[LabelParent] = Entry{Value: singularOf(p.kind) + "/" + p.in.Object.Metadata.Name, Origin: Origin{Kernel: true}}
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

// adoptChildren makes what the rendering of the children depends on count
// for the parent res, which renders them: the objects they refer to, and
// the children themselves, whose outputs and status the parent reads. How
// writes through the API shaped what a child refers to shapes the parent
// too.
func (p *Prepared) adoptChildren(res *Result, objs []childObject) {
	deps := map[ObjectRef]bool{}
	for _, d := range res.DependsOn {
		deps[d] = true
	}
	for i, c := range res.Children {
		deps[objs[i].ref] = true
		for _, d := range c.Result.DependsOn {
			// The children of a child are the concern of that child alone,
			// which converges them.
			if !slices.ContainsFunc(c.Result.Composed, func(own ChildEntry) bool { return own.Object == d }) {
				deps[d] = true
			}
		}
		c.Result.DependsOn = nil
		for _, entry := range c.Result.APIContribution {
			if entry.Ref != nil && *entry.Ref == refTo(p.kind, p.in.Object.Metadata.Name) {
				continue
			}
			res.APIContribution = append(res.APIContribution, Contribution{Ref: new(objs[i].ref), Via: new(entry)})
			break
		}
		res.Composed = append(res.Composed, ChildEntry{ID: c.ID, Object: objs[i].ref, Digest: c.Result.Digest})
	}
	res.DependsOn = slices.SortedFunc(maps.Keys(deps), compareRefs)
}

// composeStatus returns the status of the Composition: ready as
// composeStatus.ready says, or when every child is ready, and the outputs
// that composeStatus.outputs gives.
func (p *Prepared) composeStatus(comp *catalog.Composition, objs []childObject, self map[string]any) *Status {
	out := &Status{Ready: object.Condition{Type: ConditionReady, Status: object.ConditionTrue}}
	notReady := func(msg string) {
		out.Ready = object.Condition{Type: ConditionReady, Status: object.ConditionFalse, Reason: ReasonChildrenNotReady, Message: msg}
	}
	vars, unknown := childVars(comp, objs, -1, self, true)
	if comp.Ready == nil {
		var waiting []string
		for i, t := range comp.Children {
			if !objs[i].exists || !ConditionTrue(objs[i].target.Object, ConditionReady) {
				waiting = append(waiting, t.ID)
			}
		}
		if len(waiting) > 0 {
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
	out.Outputs = map[string]any{}
	if comp.Outputs != nil {
		v, err := comp.Outputs.Eval(vars, unknown...)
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

// ConditionTrue reports whether obj has the condition of type typ with the
// status True.
func ConditionTrue(obj object.Object, typ string) bool {
	list, _ := obj.Status["conditions"].([]any)
	for _, item := range list {
		if c, ok := item.(map[string]any); ok && c["type"] == typ {
			return c["status"] == string(object.ConditionTrue)
		}
	}
	return false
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
	unknown := make([]expr.Attribute, 0, len(comp.Children))
	for _, t := range comp.Children {
		unknown = append(unknown, expr.Attribute{t.ID})
	}
	children := map[string]any{}
	for _, t := range comp.Children {
		v, err := t.Spec.Eval(map[string]any{"self": parent.self}, unknown...)
		if err != nil {
			return "", fmt.Errorf("child %s: %w", t.ID, err)
		}
		cspec, _ := t.Kind.Schema.Normalize(v, isUnknown).(map[string]any)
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
// object has not been rendered. Traits that the Definition writes for the
// action only make them heavier.
func (p *Prepared) composedTraits(ctx context.Context, res *Result, comp *catalog.Composition, a *kinds.Action) kinds.Traits {
	var ts []kinds.Traits
	if ca := comp.Actions[a.Name]; ca != nil {
		for _, c := range ca.Calls {
			ts = append(ts, p.callTraits(ctx, res, c))
		}
	}
	out := kinds.Worst(ts...)
	if a.Traits != nil {
		out = out.Heavier(*a.Traits)
	}
	return out
}

// worstTraits are the heaviest traits of all.
var worstTraits = (*kinds.Traits)(nil).Complete()

// callTraits returns the traits of the action that the call c calls.
func (p *Prepared) callTraits(ctx context.Context, res *Result, c *catalog.ComposedCall) kinds.Traits {
	if c.Child != nil {
		i := slices.IndexFunc(res.Children, func(ch *Child) bool { return ch.ID == c.Child.ID })
		if i < 0 {
			return worstTraits
		}
		if a, ok := res.Children[i].Result.Actions[c.Action]; ok {
			return a.Traits
		}
		return worstTraits
	}
	ref, ok := res.Slot(c.Slot)
	if !ok {
		return worstTraits
	}
	k, err := p.r.Catalog.ForObject(ref.APIVersion, ref.Kind)
	if err != nil {
		return worstTraits
	}
	im := k.Implementation(c.Interface)
	if im == nil {
		return worstTraits
	}
	t, ok, err := p.r.Objects.Get(ctx, k, ref.Name)
	if err != nil || !ok {
		return worstTraits
	}
	if a, ok := t.Actions[im.Actions[c.Action]]; ok {
		return a.Traits
	}
	return worstTraits
}

// lifecycleTraits returns the traits of the converge and the delete of the
// Composition, derived from those of its children: the heaviest of the
// traits of the actions that converge and delete each child that has them.
// The Composition has no converge or delete when none of its children has.
func lifecycleTraits(res *Result) map[string]kinds.Traits {
	byStep := map[string][]kinds.Traits{}
	for _, c := range res.Children {
		for _, step := range []string{LifecycleConverge, LifecycleDelete} {
			if t, ok := childLifecycle(c.Result, step); ok {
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
// rendered child res, and false when it has no such step.
func childLifecycle(res *Result, step string) (kinds.Traits, bool) {
	if res.Kind.Composition() != nil {
		t, ok := res.Lifecycle[step]
		return t, ok
	}
	lc := res.Kind.Spec.Lifecycle
	action := lc.Converge
	if step == LifecycleDelete {
		action = lc.Delete
	}
	if action == "" {
		return kinds.Traits{}, false
	}
	if a, ok := res.Actions[action]; ok {
		return a.Traits, true
	}
	return worstTraits, true
}
