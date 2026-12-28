package catalog

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/up1x/up1x/kernel/expr"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/schema"
	"github.com/up1x/up1x/kernel/yamlval"
)

// maxComposeDepth is the most Compositions that may nest: a Composition
// whose child is a Composition, and so on.
const maxComposeDepth = 10

// maxComposeSize is the most objects that one Composition renders with its
// children, its own object included, to any depth.
const maxComposeSize = 1000

// Composition is what install compiled for a kind whose owner is compose:
// the templates of its children, its status and the calls of its actions.
type Composition struct {
	// Children are the children, in the order of compose.
	Children []*ChildTemplate
	// Ready is the expression of composeStatus.ready, or nil when every
	// child being ready makes the Composition ready.
	Ready *expr.Program
	// Outputs holds the templates of composeStatus.outputs, by output.
	Outputs *expr.Values
	// Actions holds the calls of each action, by action.
	Actions map[string]*ComposedAction
	// Order lists the indexes of Children in an order in which each child
	// comes after the children whose outputs its template reads.
	Order []int
}

// ChildTemplate is a child of a Composition.
type ChildTemplate struct {
	ID string
	// Kind is the kind of the child.
	Kind *Kind
	// Name is the name that the template writes, or empty when the child is
	// named <parent>-<id>.
	Name string
	// Labels are the labels that the template writes.
	Labels map[string]string
	// Spec is the spec of the template, with its templates compiled over
	// self and the ids of the other children.
	Spec *expr.Values
	// After lists the ids of the children whose outputs the template reads,
	// sorted.
	After []string
}

// ComposedAction is an action of a Composition: its calls and its outputs.
type ComposedAction struct {
	Calls []*ComposedCall
	// Outputs holds the templates of the outputs of the action, over the
	// outputs of its calls.
	Outputs *expr.Values
}

// ComposedCall is a call of an action of a Composition.
type ComposedCall struct {
	ID string
	// Child is the child that the call calls, or nil for a call of a slot.
	Child *ChildTemplate
	// Slot is the field of the spec, and Interface the Interface of the
	// slot, of a call of a slot.
	Slot      string
	Interface *Kind
	// Action is the action of the child, or of the Interface of the slot.
	Action string
	// With holds the inputs that the call sets, with their templates
	// compiled over the inputs of the parent's Run and the outputs of the
	// calls before it.
	With *expr.Values
}

// Composition returns what install compiled for the kind, or nil when its
// owner is not compose.
func (k *Kind) Composition() *Composition {
	return k.composition
}

// compositions checks the kinds whose owner is compose, once every kind is
// known: their children, status and calls, how deep they nest, and the
// traits of their actions.
func (in *installer) compositions() {
	var composed []*Kind
	for _, k := range in.c.kinds {
		if k.Spec != nil && k.Spec.Owner.Compose && !k.Abstract() {
			composed = append(composed, k)
		}
	}
	for _, k := range composed {
		in.composition(k)
	}
	shapes := map[*Kind]composeShape{}
	for _, k := range composed {
		if k.composition != nil {
			in.composeDepth(k, shapes)
		}
	}
}

// composition checks the Composition k and compiles it.
func (in *installer) composition(k *Kind) {
	at := func(ptr string) yamlval.Position { return k.Definition.Position(ptr) }
	c := &Composition{Actions: map[string]*ComposedAction{}}
	ok := true
	fail := func(ptr, format string, args ...any) {
		in.errs.Add(at(ptr), fmt.Sprintf(format, args...))
		ok = false
	}
	ids := map[string]int{}
	for i, child := range k.Spec.Compose {
		ptr := fmt.Sprintf("/spec/compose/%d", i)
		if err := object.CheckName(child.ID); err != nil {
			fail(ptr+"/id", "id of a child: %v", err)
			continue
		}
		if j, dup := ids[child.ID]; dup {
			fail(ptr+"/id", "child %s is declared twice; it is first child %d", child.ID, j)
			continue
		}
		ids[child.ID] = i
		t := in.childTemplate(child, ptr, fail)
		if t != nil {
			c.Children = append(c.Children, t)
		}
	}
	// A child of a kind that is elsewhere leaves the rest unchecked.
	if !ok || len(c.Children) < len(k.Spec.Compose) {
		return
	}
	named := map[string]string{}
	for i, t := range c.Children {
		if t.Name == "" {
			continue
		}
		key := t.Kind.Name() + "/" + t.Name
		if first, dup := named[key]; dup {
			fail(fmt.Sprintf("/spec/compose/%d/template/metadata/name", i), "children %s and %s are both the %s named %s", first, t.ID, t.Kind.Name(), t.Name)
			continue
		}
		named[key] = t.ID
	}
	for i, t := range c.Children {
		in.childSpec(k, c, t, fmt.Sprintf("/spec/compose/%d/template/spec", i), fail)
	}
	if !ok {
		return
	}
	c.Order = childOrder(c, fail)
	in.composeStatus(k, c, fail)
	for i := range k.Spec.Actions {
		in.composedAction(k, c, i, fail)
	}
	if ok {
		k.composition = c
	}
}

// childTemplate checks the template of the child and returns it, or nil when
// it has a problem or its kind is elsewhere.
func (in *installer) childTemplate(child kinds.Child, ptr string, fail func(string, string, ...any)) *ChildTemplate {
	tpl := child.Template
	for field, v := range map[string]string{"apiVersion": tpl.APIVersion, "kind": tpl.Kind} {
		if expr.IsTemplate(v) {
			fail(ptr+"/template/"+field, "the %s of a template is written literally, without ${...}, so that its traits and references are known when it is installed", field)
			return nil
		}
	}
	ck, err := in.c.ForObject(tpl.APIVersion, tpl.Kind)
	if in.elsewhere(err) {
		return nil
	}
	if err != nil {
		fail(ptr+"/template/kind", "%v", err)
		return nil
	}
	switch {
	case ck.Abstract():
		fail(ptr+"/template/kind", "%s is an Interface, which has no objects of its own", ck.Name())
		return nil
	case ck.Origin == kinds.OriginKernel:
		fail(ptr+"/template/kind", "a Composition renders objects of kinds from Packages, not %s objects", ck.Names.Kind)
		return nil
	}
	t := &ChildTemplate{ID: child.ID, Kind: ck}
	if meta := tpl.Metadata; meta != nil {
		t.Name = meta.Name
		t.Labels = meta.Labels
		if t.Name != "" {
			if err := object.CheckName(t.Name); err != nil {
				fail(ptr+"/template/metadata/name", "%v", err)
			}
		}
		for _, key := range sortedKeys(meta.Labels) {
			if strings.HasPrefix(key, kinds.Group+"/") {
				fail(ptr+"/template/metadata/labels/"+escapeToken(key), "label %s has the prefix %s/, which the kernel keeps for its own labels", key, kinds.Group)
			}
		}
	}
	return t
}

// childSpec compiles the spec of the template of t over self and the ids
// of the other children, whose outputs it may read but not their
// conditions.
func (in *installer) childSpec(k *Kind, c *Composition, t *ChildTemplate, ptr string, fail func(string, string, ...any)) {
	vars := []expr.Var{expr.Self(k.Schema)}
	for _, other := range c.Children {
		if other != t {
			vars = append(vars, expr.Child(other.ID, other.Kind.StatusOutputs, false))
		}
	}
	spec := k.Spec.Compose[slices.Index(c.Children, t)].Template.Spec
	if spec == nil {
		spec = map[string]any{}
	}
	var plain []string
	if t.Kind.Schema != nil {
		plain = PlainFields(t.Kind.Schema.Root(), spec)
	}
	vs, err := expr.CompileValues(expr.New(expr.Options{}, false, vars...), spec, plain...)
	if err != nil {
		valueProblems(err, ptr, fail)
		return
	}
	t.Spec = vs
	if s := t.Kind.Schema; s != nil {
		if v, err := unread(vs); err != nil {
			valueProblems(err, ptr, fail)
		} else {
			checkKnown(s, s.Normalize(v, isUnknown), vs, ptr, "child "+t.ID+" of kind "+t.Kind.Name(), fail)
		}
	}
	for _, name := range vs.Uses() {
		if name != "self" {
			t.After = append(t.After, name)
		}
	}
}

// valueProblems adds the problems of err, an error of expr.CompileValues,
// at ptr.
func valueProblems(err error, ptr string, fail func(string, string, ...any)) {
	if ve, ok := errors.AsType[*expr.ValueError](err); ok {
		for _, p := range ve.Problems {
			fail(ptr+p.Pointer, "%s", p.Message)
		}
		return
	}
	fail(ptr, "%v", err)
}

// childOrder returns the order of the children of c in which each comes
// after the children whose outputs its template reads. Children that read
// each other's outputs in a cycle are a problem.
func childOrder(c *Composition, fail func(string, string, ...any)) []int {
	index := map[string]int{}
	for i, t := range c.Children {
		index[t.ID] = i
	}
	const (
		unseen = iota
		visiting
		done
	)
	state := make([]int, len(c.Children))
	var order, stack []int
	var visit func(i int) bool
	visit = func(i int) bool {
		switch state[i] {
		case done:
			return true
		case visiting:
			start := slices.Index(stack, i)
			var names []string
			for _, j := range stack[start:] {
				names = append(names, c.Children[j].ID)
			}
			names = append(names, c.Children[i].ID)
			fail("/spec/compose", "children read each other's outputs in a cycle: %s", strings.Join(names, " reads "))
			return false
		}
		state[i] = visiting
		stack = append(stack, i)
		for _, id := range c.Children[i].After {
			if !visit(index[id]) {
				return false
			}
		}
		stack = stack[:len(stack)-1]
		state[i] = done
		order = append(order, i)
		return true
	}
	for i := range c.Children {
		if !visit(i) {
			return nil
		}
	}
	return order
}

// composeStatus compiles composeStatus: ready over self and the children
// with their conditions, and the outputs over the same.
func (in *installer) composeStatus(k *Kind, c *Composition, fail func(string, string, ...any)) {
	vars := []expr.Var{expr.Self(k.Schema)}
	for _, t := range c.Children {
		vars = append(vars, expr.Child(t.ID, t.Kind.StatusOutputs, true))
	}
	env := expr.New(expr.Options{}, false, vars...)
	cs := k.Spec.ComposeStatus
	if cs == nil {
		return
	}
	if cs.Ready != "" {
		p, err := env.Compile(cs.Ready)
		switch {
		case err != nil:
			fail("/spec/composeStatus/ready", "composeStatus.ready: %v", err)
		case !p.ReturnsBool():
			fail("/spec/composeStatus/ready", "composeStatus.ready gives %s, not a bool", p.OutputType())
		default:
			c.Ready = p
		}
	}
	if cs.Outputs != nil {
		vs, err := expr.CompileValues(env, cs.Outputs)
		if err != nil {
			valueProblems(err, "/spec/composeStatus/outputs", fail)
			return
		}
		c.Outputs = vs
		composedOutputs(vs, "/spec/composeStatus/outputs", root(k.StatusOutputs), fail)
	}
}

// composedOutputs checks that the outputs that the templates vs set are
// outputs of the status schema of k, of a type the schema takes.
func composedOutputs(vs *expr.Values, ptr string, outputs schema.Node, fail func(string, string, ...any)) {
	m, _ := vs.Value().(map[string]any)
	for _, name := range sortedKeys(m) {
		at := ptr + "/" + escapeToken(name)
		if outputs.Known() && !outputs.Property(name).Known() {
			fail(at, "%s is not an output that the schema allows", name)
			continue
		}
		if t, ok := vs.JSONType("/" + escapeToken(name)); ok && outputs.Known() && !allowsType(outputs.Property(name), t) {
			fail(at, "%s gives %s, which the schema of the output does not take", name, t)
		}
	}
}

// composedAction checks the calls of the action i of the Composition k.
func (in *installer) composedAction(k *Kind, c *Composition, i int, fail func(string, string, ...any)) {
	a := &k.Spec.Actions[i]
	ptr := fmt.Sprintf("/spec/actions/%d", i)
	ca := &ComposedAction{}
	callOutputs := map[string]*schema.Schema{}
	ids := map[string]bool{}
	for j, call := range a.Calls {
		cptr := fmt.Sprintf("%s/calls/%d", ptr, j)
		missing := len(in.missing)
		cc := in.composedCall(k, c, a, call, cptr, fail)
		if len(in.missing) > missing {
			// What reads the outputs of the call cannot be checked.
			return
		}
		if err := object.CheckName(call.ID); err != nil {
			fail(cptr+"/id", "id of a call: %v", err)
		} else if ids[call.ID] {
			fail(cptr+"/id", "call %s is declared twice in action %s", call.ID, a.Name)
		}
		ids[call.ID] = true
		if cc == nil {
			continue
		}
		env := expr.New(expr.Options{}, false, expr.Inputs(k.Inputs(a.Name)), expr.Calls(maps.Clone(callOutputs)))
		var err error
		if call.With != nil {
			if cc.With, err = expr.CompileValues(env, call.With); err != nil {
				valueProblems(err, cptr+"/with", fail)
			}
		}
		if err == nil {
			cc.checkInputs(k, a, cptr+"/with", fail)
		}
		callOutputs[call.ID] = cc.outputsSchema()
		ca.Calls = append(ca.Calls, cc)
	}
	if a.Outputs != nil {
		env := expr.New(expr.Options{}, false, expr.Inputs(k.Inputs(a.Name)), expr.Calls(callOutputs))
		vs, err := expr.CompileValues(env, a.Outputs)
		if err != nil {
			valueProblems(err, ptr+"/outputs", fail)
		} else {
			ca.Outputs = vs
		}
	}
	c.Actions[a.Name] = ca
}

// outputsSchema returns the schema of the outputs of the Run of the call.
func (cc *ComposedCall) outputsSchema() *schema.Schema {
	if cc.Child != nil {
		return cc.Child.Kind.Outputs(cc.Action)
	}
	return cc.Interface.Outputs(cc.Action)
}

// composedCall checks the call of the action a of the Composition k and
// returns it, or nil.
func (in *installer) composedCall(k *Kind, c *Composition, a *kinds.Action, call kinds.Call, ptr string, fail func(string, string, ...any)) *ComposedCall {
	if (call.Child == "") == (call.Slot == "") {
		fail(ptr, "a call names exactly one of child and slot")
		return nil
	}
	cc := &ComposedCall{ID: call.ID, Action: call.Action}
	if call.Child != "" {
		i := slices.IndexFunc(c.Children, func(t *ChildTemplate) bool { return t.ID == call.Child })
		if i < 0 {
			fail(ptr+"/child", "child names no child of the Composition: %q", call.Child)
			return nil
		}
		cc.Child = c.Children[i]
		if cc.Action == "" {
			cc.Action = a.Name
		}
		if cc.Child.Kind.Action(cc.Action) == nil {
			fail(ptr+"/action", "kind %s of child %s has no action %q", cc.Child.Kind.Name(), call.Child, cc.Action)
			return nil
		}
		return cc
	}
	slot := root(k.Schema).Property(call.Slot)
	d, ok := slotOf(slot)
	switch {
	case !slot.Known():
		fail(ptr+"/slot", "slot names no field of the spec schema: %q", call.Slot)
		return nil
	case !ok:
		fail(ptr+"/slot", "field %s is not a slot; a slot has x-up1x-ref: {interface: <group>/v<N>}", call.Slot)
		return nil
	case d.many:
		fail(ptr+"/slot", "slot %s holds many objects, and a call calls one; calls to each object of a slot are not supported yet", call.Slot)
		return nil
	}
	iface, err := in.c.Interface(d.iface)
	if in.elsewhere(err) {
		return nil
	}
	if err != nil {
		fail(ptr+"/slot", "%v", err)
		return nil
	}
	cc.Slot, cc.Interface = call.Slot, iface
	if cc.Action == "" {
		cc.Action = a.Name
	}
	if iface.Action(cc.Action) == nil {
		fail(ptr+"/action", "Interface %s of slot %s has no action %q", d.iface, call.Slot, cc.Action)
		return nil
	}
	return cc
}

// slotDecl is the x-up1x-ref of a slot.
type slotDecl struct {
	iface string
	many  bool
}

// slotOf returns the Interface of the slot n, and false when n is not a
// slot.
func slotOf(n schema.Node) (slotDecl, bool) {
	for _, v := range n.Keyword(KeywordRef) {
		m, _ := v.(map[string]any)
		if iface, ok := m["interface"].(string); ok {
			many, _ := m["many"].(bool)
			return slotDecl{iface: iface, many: many}, true
		}
	}
	return slotDecl{}, false
}

// leastTraits returns the lightest traits that the action a of the
// Composition may have once rendered: the heaviest of the least traits of
// the actions that its calls call, made heavier by the traits that a
// writes. A call of a child has at least the traits that the Definition of
// the child writes for the action, or that a Composition derives for it in
// turn; a call of a slot has at least the traits of the action of its
// Interface, which implementations never make lighter. seen holds the
// Compositions on the way, so that a cycle, which install rejects, counts
// as the heaviest traits.
func (c *Composition) leastTraits(a *kinds.Action, seen map[*Kind]bool) kinds.Traits {
	var ts []kinds.Traits
	if ca := c.Actions[a.Name]; ca != nil {
		for _, call := range ca.Calls {
			ts = append(ts, call.leastTraits(seen))
		}
	}
	out := kinds.Worst(ts...)
	if a.Traits != nil {
		out = out.Heavier(*a.Traits)
	}
	return out
}

// traitsKnown reports whether the traits of the action of the kind k follow
// from what the Package that is checked alone holds. They do not when the
// action, or one that it calls, calls an action of another Package, which
// leaves the Composition or the action uncompiled, as a problem does that is
// reported already. seen holds the Compositions on the way.
func (k *Kind) traitsKnown(action string, seen map[*Kind]bool) bool {
	if !k.Spec.Owner.Compose || seen[k] {
		return true
	}
	if k.composition == nil {
		return false
	}
	ca := k.composition.Actions[action]
	if ca == nil {
		return false
	}
	seen[k] = true
	defer delete(seen, k)
	return !slices.ContainsFunc(ca.Calls, func(c *ComposedCall) bool {
		return c.Child != nil && !c.Child.Kind.traitsKnown(c.Action, seen)
	})
}

func (cc *ComposedCall) leastTraits(seen map[*Kind]bool) kinds.Traits {
	worst := kinds.Worst()
	if cc.Child == nil {
		if cc.Interface == nil {
			return worst
		}
		if ia := cc.Interface.Action(cc.Action); ia != nil {
			return ia.Traits.Complete()
		}
		return worst
	}
	k := cc.Child.Kind
	a := k.Action(cc.Action)
	if a == nil {
		return worst
	}
	comp := k.Composition()
	if comp == nil {
		return a.Traits.Complete()
	}
	if seen[k] {
		return worst
	}
	seen[k] = true
	defer delete(seen, k)
	return comp.leastTraits(a, seen)
}

// composeShape is how deep a Composition nests and how many objects it
// renders, its own object included.
type composeShape struct {
	depth, size int
}

// composeDepth checks that the Composition k nests at most maxComposeDepth
// Compositions deep, in no cycle, and renders at most maxComposeSize
// objects. shapes holds the shape of each Composition found so far, so
// that a Composition that several others contain is walked once.
func (in *installer) composeDepth(k *Kind, shapes map[*Kind]composeShape) {
	var path []*Kind
	var shape func(c *Kind) (composeShape, bool)
	shape = func(c *Kind) (composeShape, bool) {
		if sh, ok := shapes[c]; ok {
			return sh, true
		}
		if slices.Contains(path, c) {
			names := make([]string, 0, len(path)+1)
			for _, p := range path[slices.Index(path, c):] {
				names = append(names, p.Name())
			}
			names = append(names, c.Name())
			in.errs.Add(k.Definition.Position("/spec/compose"), fmt.Sprintf("Compositions contain each other in a cycle: %s", strings.Join(names, " contains ")))
			return composeShape{}, false
		}
		path = append(path, c)
		defer func() { path = path[:len(path)-1] }()
		sh := composeShape{depth: 1, size: 1}
		if comp := c.composition; comp != nil {
			for _, t := range comp.Children {
				if t.Kind.Spec == nil || !t.Kind.Spec.Owner.Compose {
					sh.size++
					continue
				}
				child, ok := shape(t.Kind)
				if !ok {
					// A cycle is not remembered, so that each Composition in it
					// finds it.
					return composeShape{}, false
				}
				sh.depth = max(sh.depth, child.depth+1)
				// Past the limit the exact size does not matter, and it stays
				// far from overflowing.
				sh.size = min(sh.size+child.size, maxComposeSize+1)
			}
		}
		shapes[c] = sh
		return sh, true
	}
	sh, ok := shape(k)
	if !ok {
		return
	}
	if sh.depth > maxComposeDepth {
		in.errs.Add(k.Definition.Position("/spec/compose"), fmt.Sprintf("Compositions nest more than %d deep: %s", maxComposeDepth, k.Name()))
	}
	if sh.size > maxComposeSize {
		in.errs.Add(k.Definition.Position("/spec/compose"), fmt.Sprintf("an object of %s renders more than %d objects with its children; split it, or let a plugin create them", k.Name(), maxComposeSize))
	}
}

// Lifecycle returns the actions that converge, delete and adopt the objects
// of the kind. A Composition has none of its own: it converges when one of
// its children has a converge, through the action LifecycleConverge, and
// deletes when one of them has a delete, through LifecycleDelete.
func (k *Kind) Lifecycle() kinds.Lifecycle {
	if k.Spec == nil {
		return kinds.Lifecycle{}
	}
	c := k.composition
	if c == nil {
		return k.Spec.Lifecycle
	}
	var lc kinds.Lifecycle
	for _, t := range c.Children {
		child := t.Kind.Lifecycle()
		if child.Converge != "" {
			lc.Converge = LifecycleConverge
		}
		if child.Delete != "" {
			lc.Delete = LifecycleDelete
		}
	}
	return lc
}

// The actions that converge and delete a Composition, derived from those of
// its children.
const (
	LifecycleConverge = "converge"
	LifecycleDelete   = "delete"
)
