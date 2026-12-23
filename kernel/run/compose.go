package run

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/expr"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/policy"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/rbac"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/value"
)

// call is one child Run that a Run on a Composition makes: on a child of
// the Composition, or on the object in a slot of its spec.
type call struct {
	// id is the id of the call, or of the child for a converge or a
	// delete.
	id string
	// child is the child, as the Composition renders it now, or nil for a
	// call of a slot, whose target is the object of rec, rendered as res.
	child *render.Child
	rec   store.Record
	res   *render.Result
	// action is the action of the target, and implements the action of an
	// Interface that it implements, for a call of a slot.
	action     string
	implements *kinds.RunImplements
	// inputs are the inputs of a call; values not known yet are marked as
	// expr.Unknown marks them.
	inputs map[string]any
	// missing reports a call that the Composition cannot make: an empty
	// slot, with why.
	missing string
}

// result returns the rendering of the target of c.
func (c call) result() *render.Result {
	if c.child != nil {
		return c.child.Result
	}
	return c.res
}

// errCallInputs starts the error of a call whose inputs cannot be told.
var errCallInputs = errors.New("inputs")

// calls returns the calls of a Run of action, with inputs, on the
// Composition rendered as res: the converge of each child that has one,
// in the order of its graph; the delete of each child that has one, in
// the reverse order; or the calls of an action, in the order they are
// written, whose inputs take the outputs that the calls before them gave,
// by id, and values not known yet for the calls that have none.
func calls(ctx context.Context, tx *store.Tx, env Env, res *render.Result, action string, inputs map[string]any, outputs map[string]map[string]any) ([]call, error) {
	k := res.Kind
	comp := k.Composition()
	lc := k.Lifecycle()
	switch {
	case composedStep(k, action) && action == lc.Converge:
		var out []call
		for _, i := range comp.Order {
			t := comp.Children[i]
			if step := t.Kind.Lifecycle().Converge; step != "" {
				out = append(out, call{id: t.ID, child: res.ChildByID(t.ID), action: step})
			}
		}
		return out, nil
	case composedStep(k, action) && action == lc.Delete:
		var out []call
		for _, i := range slices.Backward(comp.Order) {
			t := comp.Children[i]
			if step := t.Kind.Lifecycle().Delete; step != "" {
				out = append(out, call{id: t.ID, child: res.ChildByID(t.ID), action: step})
			}
		}
		return out, nil
	}
	ca := comp.Actions[action]
	if ca == nil {
		return nil, fmt.Errorf("%s has no calls for action %s", k.Name(), action)
	}
	out := make([]call, 0, len(ca.Calls))
	for _, cc := range ca.Calls {
		c := call{id: cc.ID, action: cc.Action}
		if cc.Child != nil {
			c.child = res.ChildByID(cc.Child.ID)
		} else if err := slotCall(ctx, tx, env, res, cc, &c); err != nil {
			return nil, err
		}
		var target *catalog.Kind
		if r := c.result(); r != nil {
			target = r.Kind
		}
		in, err := callInputs(cc, ca.Calls, target, c.action, inputs, outputs)
		if err != nil {
			return nil, fmt.Errorf("%w of call %s: %w", errCallInputs, cc.ID, err)
		}
		c.inputs = in
		out = append(out, c)
	}
	return out, nil
}

// slotCall finds the target of the call cc of a slot of res, and the
// action of its kind that implements the action of the Interface.
func slotCall(ctx context.Context, tx *store.Tx, env Env, res *render.Result, cc *catalog.ComposedCall, c *call) error {
	ref, ok := res.Slot(cc.Slot)
	if !ok {
		c.missing = fmt.Sprintf("slot %s is empty", cc.Slot)
		return nil
	}
	rec, err := tx.Get(ctx, ref.Key())
	if errors.Is(err, store.ErrNotFound) {
		c.missing = fmt.Sprintf("slot %s names %s %s, which does not exist", cc.Slot, ref.Kind, ref.Name)
		return nil
	}
	if err != nil {
		return err
	}
	r, err := env.Render(ctx, rec)
	if err != nil {
		c.missing = fmt.Sprintf("slot %s names %s %s, which does not render: %v", cc.Slot, ref.Kind, ref.Name, err)
		return nil
	}
	im := r.Kind.Implementation(cc.Interface)
	if im == nil {
		c.missing = fmt.Sprintf("slot %s names %s %s, whose kind does not implement %s", cc.Slot, ref.Kind, ref.Name, cc.Interface.Name())
		return nil
	}
	c.rec, c.res = rec, r
	c.action = im.Actions[cc.Action]
	c.implements = &kinds.RunImplements{Interface: interfaceName(cc.Interface), Action: cc.Action}
	return nil
}

// callInputs returns the inputs of the call cc of the action of a target
// of kind k: the inputs of the parent that the action takes by the same
// name, and those that with sets.
func callInputs(cc *catalog.ComposedCall, all []*catalog.ComposedCall, k *catalog.Kind, action string, inputs map[string]any, outputs map[string]map[string]any) (map[string]any, error) {
	out := map[string]any{}
	if k != nil {
		if s := k.Inputs(action); s != nil {
			for _, name := range s.Root().Properties() {
				if v, ok := inputs[name]; ok {
					out[name] = value.Clone(v)
				}
			}
		}
	}
	if cc.With != nil {
		vars := map[string]any{"inputs": orEmpty(inputs)}
		done := map[string]any{}
		var unknown []expr.Attribute
		for id, o := range outputs {
			done[id] = map[string]any{"outputs": orEmpty(o)}
		}
		vars["calls"] = done
		for _, other := range all {
			if _, ok := outputs[other.ID]; !ok {
				unknown = append(unknown, expr.Attribute{"calls", other.ID})
			}
		}
		v, err := cc.With.Eval(vars, unknown...)
		if err != nil {
			return nil, err
		}
		with, _ := v.(map[string]any)
		maps.Copy(out, with)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

func orEmpty(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}

// treeNodes returns the nodes of the tree of a Run of action, with inputs,
// on the Composition of t, whose own subject is parent: one for each call,
// and for each call of a Composition among them in turn, named by its path
// from the top.
func treeNodes(ctx context.Context, tx *store.Tx, env Env, parent policy.Subject, res *render.Result, action string, inputs map[string]any, prefix string) ([]policy.Node, error) {
	cs, err := calls(ctx, tx, env, res, action, inputs, nil)
	if err != nil {
		return nil, err
	}
	var out []policy.Node
	for _, c := range cs {
		name := prefix + c.id
		if c.missing != "" {
			return nil, errorf(CodeInvalidInput, ReasonCallFailed, "call %s: %s", name, c.missing)
		}
		if c.child == nil && c.res == nil {
			return nil, errorf(CodeInvalidInput, ReasonCallFailed, "call %s: the Composition does not render child %s", name, c.id)
		}
		var s policy.Subject
		if c.child != nil {
			s, err = policy.ChildSubject(parent, c.child, c.action)
		} else {
			s, err = policy.SubjectOf(policy.Target{Object: c.rec.Object, Result: c.res, DeclaredBy: c.rec.Owners.Object}, c.action, c.implements)
		}
		if err != nil {
			return nil, err
		}
		_, isCall := res.Kind.Composition().Actions[action]
		n := policy.Node{Name: name, Subject: s, Context: c.result(), Inputs: c.inputs, HasInputs: isCall && !composedStep(res.Kind, action), Slot: c.child == nil}
		if c.child != nil {
			n.Pending = fromSiblings(res.Kind.Composition(), c.child.ID)
		}
		out = append(out, n)
		if c.result().Kind.Composition() != nil {
			more, err := treeNodes(ctx, tx, env, s, c.result(), c.action, c.inputs, name+"/")
			if err != nil {
				return nil, err
			}
			out = append(out, more...)
		}
	}
	return out, nil
}

// fromSiblings returns the JSON Pointers of the values of the spec of the
// child id of comp that its template reads from the other children: a Run
// on the Composition gives them again before it reaches the child.
func fromSiblings(comp *catalog.Composition, id string) []string {
	siblings := map[string]bool{}
	var t *catalog.ChildTemplate
	for _, ch := range comp.Children {
		if ch.ID == id {
			t = ch
		} else {
			siblings[ch.ID] = true
		}
	}
	if t == nil || t.Spec == nil {
		return nil
	}
	var out []string
	for _, ptr := range t.Spec.Templates() {
		if slices.ContainsFunc(t.Spec.UsesAt(ptr), func(v string) bool { return siblings[v] }) {
			out = append(out, ptr)
		}
	}
	return out
}

// evaluateTree judges the Run c on a Composition, whose target v holds, by
// Policy, for all of its tree.
func (x *Executor) evaluateTree(ctx context.Context, tx *store.Tx, c Created, v view) (policy.TreeDecision, []policy.Node, error) {
	req, err := requestOf(c, v.env)
	if err != nil {
		return policy.TreeDecision{}, nil, err
	}
	top, err := policy.SubjectOf(policy.Target{Object: v.rec.Object, Result: v.res, DeclaredBy: v.rec.Owners.Object}, c.Spec.Action, c.Spec.Implements)
	if err != nil {
		return policy.TreeDecision{}, nil, err
	}
	nodes, err := treeNodes(ctx, tx, v.env, top, v.res, c.Spec.Action, c.Spec.Inputs, "")
	if err != nil {
		return policy.TreeDecision{}, nil, err
	}
	if d, denied, err := slotsDenied(v.env, nodes, req); err != nil || denied {
		return d, nodes, err
	}
	all := append([]policy.Node{{Name: ".", Subject: top}}, nodes...)
	d, err := v.env.Policies.EvaluateTree(all, req)
	return d, nodes, err
}

// slotsDenied denies, on a server, a Run whose tree calls an object that
// fills a slot when the origin principal may not run that action of it: the
// object is not part of the Composition, whose own children come with the
// right on it.
func slotsDenied(env Env, nodes []policy.Node, req policy.Request) (policy.TreeDecision, bool, error) {
	if env.Rights == nil {
		return policy.TreeDecision{}, false, nil
	}
	j := env.Rights.For(req.Principal, req.Surface)
	for _, n := range nodes {
		if !n.Slot {
			continue
		}
		obj := n.Subject.Object
		err := j.May(rbac.Request{Verb: kinds.VerbRun, Target: obj.Key(), Action: n.Subject.Action, Object: &obj})
		if e, ok := errors.AsType[*rbac.Error](err); ok {
			return policy.TreeDecision{Denied: true, Node: n.Name, Message: e.Message}, true, nil
		}
		if err != nil {
			return policy.TreeDecision{}, false, err
		}
	}
	return policy.TreeDecision{}, false, nil
}

// Unjudged is a node of the tree of a Composition that a Policy cannot judge
// before the Run on the Composition starts.
type Unjudged struct {
	// Action is the action of the Run, or its step of the lifecycle.
	Action string
	// Node is the path of the node in the tree.
	Node string
	// Policy is the name of the Policy.
	Policy string
}

// NeedRuntimeValue returns the nodes of the trees of the Runs on the
// Composition rec, rendered as res, that a Policy would fail with
// PolicyNeedsRuntimeValue: for its converge, its delete and each of its
// actions, as each of reqs asks. It judges nothing else and stores nothing.
//
// shortcut: an action whose calls cannot be told without its own inputs is
// left out; take the inputs as values not known yet when one is missed.
func NeedRuntimeValue(ctx context.Context, tx *store.Tx, env Env, rec store.Record, res *render.Result, reqs ...policy.Request) ([]Unjudged, error) {
	k := res.Kind
	comp := k.Composition()
	if comp == nil {
		return nil, nil
	}
	steps := slices.Sorted(maps.Keys(comp.Actions))
	for _, step := range []string{k.Lifecycle().Converge, k.Lifecycle().Delete} {
		if step != "" && !slices.Contains(steps, step) {
			steps = append(steps, step)
		}
	}
	var out []Unjudged
	for _, action := range steps {
		top, err := policy.SubjectOf(policy.Target{Object: rec.Object, Result: res, DeclaredBy: rec.Owners.Object}, action, nil)
		if err != nil {
			continue
		}
		nodes, err := treeNodes(ctx, tx, env, top, res, action, nil, "")
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if _, ok := errors.AsType[*Error](err); err != nil && !ok && !errors.Is(err, errCallInputs) {
			return nil, err
		}
		for i := range nodes {
			for _, req := range reqs {
				for _, name := range env.Policies.NeedRuntimeValue(&nodes[i], req) {
					if u := (Unjudged{Action: action, Node: nodes[i].Name, Policy: name}); !slices.Contains(out, u) {
						out = append(out, u)
					}
				}
			}
		}
	}
	return out, nil
}

// requestOf returns what Policy knows of the Run c besides its subject.
func requestOf(c Created, env Env) (policy.Request, error) {
	p, err := principal.Parse(c.Spec.Principal)
	if err != nil {
		return policy.Request{}, fmt.Errorf("judge run %s: %w", c.Record.Object.Metadata.Name, err)
	}
	surface, err := principal.ParseSurface(c.Spec.Surface)
	if err != nil {
		return policy.Request{}, fmt.Errorf("judge run %s: %w", c.Record.Object.Metadata.Name, err)
	}
	return policy.Request{
		Principal: p, Surface: surface, Owner: env.owner(p), DryRun: c.Spec.DryRun,
		Inputs: c.Spec.Inputs, Depth: c.Spec.Depth, CreatedBy: c.Spec.CreatedBy, OnBehalfOf: c.Spec.OnBehalfOf,
	}, nil
}

// judgeTree judges the Pending Run c on a Composition by Policy, once for
// all of its tree, and freezes the context of each node of it. An approval
// is about a summary of intent that lists each node and the Policies that
// ask for it. A decision that depends on a value not known yet fails the
// Run before anything runs.
func (x *Executor) judgeTree(ctx context.Context, tx *store.Tx, c *Created, v view, now time.Time) error {
	td, nodes, err := x.evaluateTree(ctx, tx, *c, v)
	if pe, ok := errors.AsType[*policy.Error](err); ok && pe.Reason == policy.ReasonPolicyNeedsRuntimeValue {
		msg := fmt.Sprintf("Policy %s depends on a value that the tree of the Composition gives only once it runs; "+
			"a Workflow judges each step as it comes: %v", pe.Policy, pe.Err)
		if err := c.Advance(NeedsRuntimeValue, "", msg, now); err != nil {
			return err
		}
		return c.Save(ctx, tx)
	}
	if e, ok := errors.AsType[*Error](err); ok {
		if err := c.Advance(PlanFailed, "", e.Message, now); err != nil {
			return err
		}
		c.Status.Error.Code, c.Status.Error.Reason = e.Code, e.Reason
		return c.Save(ctx, tx)
	}
	if err != nil {
		if _, ok := errors.AsType[*policy.Error](err); !ok {
			return err
		}
	}
	pd := td.Decision
	if pd.Denied && pd.Node != "" && pd.Node != "." {
		pd.Message = fmt.Sprintf("%s: %s", pd.Node, pd.Message)
	}
	c.Status.Contexts = td.Contexts
	var plan map[string]any
	if !pd.Denied && len(pd.Obligations) > 0 {
		if plan, err = treeSummary(*c, v, nodes, td.Requires); err != nil {
			return err
		}
	}
	_, err = Judge(ctx, tx, c, pd, plan, now)
	return err
}

// treeSummary returns the summary of intent of the Run c on a Composition:
// that of a single Run, with each node of its tree, its target, action and
// traits, and the Policies that ask for an approval of it.
func treeSummary(c Created, v view, nodes []policy.Node, requires map[string][]string) (map[string]any, error) {
	plan, err := Summary(c, c.Status.Traits, v.subject.Refs)
	if err != nil {
		return nil, err
	}
	type node struct {
		Name     string       `json:"name"`
		Target   string       `json:"target"`
		Action   string       `json:"action"`
		Traits   kinds.Traits `json:"traits"`
		Policies []string     `json:"policies,omitzero"`
	}
	list := make([]node, 0, len(nodes))
	for _, n := range nodes {
		o := n.Subject.Object
		list = append(list, node{Name: n.Name, Target: o.Kind + "/" + o.Metadata.Name, Action: n.Subject.Action, Traits: n.Subject.Traits.Complete(), Policies: requires[n.Name]})
	}
	m, err := toMap(struct {
		Nodes []node `json:"nodes"`
	}{list})
	if err != nil {
		return nil, err
	}
	plan["nodes"] = m["nodes"]
	return plan, nil
}

// inherit moves on the Pending child Run c of a Run on a Composition, whose
// target v holds: it is not judged again, as it inherits the decision of
// its parent, but the context of that decision must still hold.
func (x *Executor) inherit(ctx context.Context, tx *store.Tx, c *Created, v view, now time.Time) error {
	if why, err := contextChanged(ctx, tx, *c, v); err != nil || why != "" {
		if err != nil {
			return err
		}
		return staleContext(ctx, tx, c, why, now)
	}
	_, err := Judge(ctx, tx, c, policy.Decision{}, nil, now)
	return err
}

// inheritedChanged makes c Stale, and reports so, when it is a child Run of
// a Run on a Composition and the context of the decision it inherits
// changed.
func inheritedChanged(ctx context.Context, tx *store.Tx, c *Created, v view, now time.Time) (bool, error) {
	if !isComposedChild(*c) {
		return false, nil
	}
	why, err := contextChanged(ctx, tx, *c, v)
	if err != nil || why == "" {
		return false, err
	}
	return true, staleContext(ctx, tx, c, why, now)
}

// staleContext makes c Stale because the context of the decision it
// inherits changed.
func staleContext(ctx context.Context, tx *store.Tx, c *Created, why string, now time.Time) error {
	if err := c.Advance(DigestChanged, "", why, now); err != nil {
		return err
	}
	if err := staleInputs(ctx, tx, c.Record.Object.Metadata.Name); err != nil {
		return err
	}
	return c.Save(ctx, tx)
}

// contextChanged returns why the context of the decision that the child
// Run c inherits, frozen in the Run at the top of its tree, no longer
// holds for its target, which v holds, or empty when it does.
func contextChanged(ctx context.Context, tx *store.Tx, c Created, v view) (string, error) {
	path, top, err := nodePath(ctx, tx, c)
	if err != nil {
		return "", err
	}
	rc, ok := top.Status.Contexts[path]
	if !ok {
		return fmt.Sprintf("Run %s judged no node %s", top.Record.Object.Metadata.Name, path), nil
	}
	if v.res == nil {
		return v.changed, nil
	}
	d, err := policy.ContextDigest(v.res, rc.Unknown)
	if err != nil {
		return "", err
	}
	if d != rc.Digest {
		return fmt.Sprintf("what the decision of Run %s about %s depended on changed", top.Record.Object.Metadata.Name, path), nil
	}
	return "", nil
}

// nodePath returns the path of the child Run c in the tree of the Run at
// its top, which it also returns.
func nodePath(ctx context.Context, tx *store.Tx, c Created) (string, Created, error) {
	var ids []string
	for {
		parent := c.Record.Object.Metadata.Labels[LabelParentRun]
		if parent == "" {
			slices.Reverse(ids)
			return strings.Join(ids, "/"), c, nil
		}
		ids = append(ids, strings.TrimPrefix(c.Spec.IdempotencyKey, parent+"/"))
		p, err := Get(ctx, tx, parent)
		if err != nil {
			return "", Created{}, fmt.Errorf("read parent of run %s: %w", c.Record.Object.Metadata.Name, err)
		}
		c = p
	}
}

// isComposedChild reports whether c is a child Run of a Run on a
// Composition.
func isComposedChild(c Created) bool {
	return c.Record.Object.Metadata.Labels[LabelParentRun] != ""
}

// childRuns returns the child Runs of the Run named parent, by key.
func childRuns(ctx context.Context, tx *store.Tx, parent string) (map[string]Created, error) {
	opts := store.ListOptions{APIVersion: kinds.APIVersion, Kind: kinds.Run, Labels: map[string]string{LabelParentRun: parent}}
	out := map[string]Created{}
	for {
		page, err := tx.List(ctx, opts)
		if err != nil {
			return nil, fmt.Errorf("list child runs of %s: %w", parent, err)
		}
		for _, rec := range page.Items {
			c, err := Decode(rec)
			if err != nil {
				return nil, err
			}
			key := c.Spec.IdempotencyKey
			if old, ok := out[key]; !ok || c.Record.Object.Metadata.Name > old.Record.Object.Metadata.Name {
				out[key] = c
			}
		}
		if page.Continue == "" {
			return out, nil
		}
		opts.Continue = page.Continue
	}
}

// compose moves on the Running Run named name on a Composition: it makes
// the child Run of its next call, waits for it to end and its outcome to be
// written, and ends once all of them succeeded, or one did not. A kernel
// that starts again goes on from the first call: the child Runs already
// there are found again by their keys and are not made twice.
func (x *Executor) compose(ctx context.Context, name string) error {
	var made string
	err := x.opts.Store.Tx(ctx, func(tx *store.Tx) error {
		var err error
		made, err = x.composeIn(ctx, tx, name)
		return err
	})
	if err == nil && made != "" {
		x.Submit(made)
	}
	return err
}

// composeIn moves on the Run named name, as compose does, within tx, and
// returns the child Run it made.
func (x *Executor) composeIn(ctx context.Context, tx *store.Tx, name string) (string, error) {
	now := x.opts.Now()
	c, err := Get(ctx, tx, name)
	if err != nil || c.Status.Phase != kinds.PhaseRunning || !c.Status.Composition {
		return "", err
	}
	v, err := x.look(ctx, tx, c)
	if err != nil {
		return "", err
	}
	children, err := childRuns(ctx, tx, name)
	if err != nil {
		return "", err
	}
	if v.res == nil {
		// The outputs of a child may be why, which it writes while it runs: its
		// outcome comes first, as that of any call does.
		open := false
		for key, child := range children {
			noteCall(&c, strings.TrimPrefix(key, name+"/"), child)
			open = open || !child.Status.Phase.Final() || child.Unsettled()
		}
		if open {
			return "", c.Save(ctx, tx)
		}
		return "", failCompose(ctx, tx, &c, "", v.changed, now)
	}
	outputs := map[string]map[string]any{}
	for i := 0; ; i++ {
		cs, err := calls(ctx, tx, v.env, v.res, c.Spec.Action, c.Spec.Inputs, outputs)
		if err != nil {
			return "", failCompose(ctx, tx, &c, "", err.Error(), now)
		}
		if i >= len(cs) {
			return "", x.finishCompose(ctx, tx, &c, v, outputs, now)
		}
		cl := cs[i]
		key := name + "/" + cl.id
		if child, ok := children[key]; ok {
			next, err := followChild(ctx, tx, &c, cl.id, child, outputs, now)
			if err != nil || !next {
				return "", err
			}
			continue
		}
		child, skip, err := x.makeChild(ctx, tx, c, v, cl, key, now)
		if e, ok := errors.AsType[*Error](err); ok {
			return "", failCompose(ctx, tx, &c, cl.id, fmt.Sprintf("call %s: %s", cl.id, e.Message), now)
		}
		if err != nil {
			return "", err
		}
		if skip {
			continue
		}
		noteCall(&c, cl.id, child)
		return child.Record.Object.Metadata.Name, c.Save(ctx, tx)
	}
}

// followChild records the child Run child of the call id in c, and reports
// whether c goes on to its next call: it does once child succeeded, and
// its outputs are then in outputs. It waits while child runs, and fails c
// once child ended otherwise.
func followChild(ctx context.Context, tx *store.Tx, c *Created, id string, child Created, outputs map[string]map[string]any, now time.Time) (bool, error) {
	noteCall(c, id, child)
	switch {
	case !child.Status.Phase.Final() || child.Unsettled():
		return false, c.Save(ctx, tx)
	case child.Status.Phase == kinds.PhaseSucceeded:
		outputs[id] = child.Status.Outputs
		return true, nil
	default:
		return false, failCompose(ctx, tx, c, id, fmt.Sprintf("call %s: Run %s is %s", id, child.Record.Object.Metadata.Name, child.Status.Phase), now)
	}
}

// makeChild makes the child Run of the call cl of the Run c on a
// Composition, whose target v holds, with the key key. The record of a
// child is written first, as the Composition renders it now. A delete of a
// child that was never written is skipped.
func (x *Executor) makeChild(ctx context.Context, tx *store.Tx, c Created, v view, cl call, key string, now time.Time) (Created, bool, error) {
	if cl.missing != "" {
		return Created{}, false, errorf(CodeInvalidInput, ReasonCallFailed, "%s", cl.missing)
	}
	if expr.ContainsUnknown(cl.inputs) {
		return Created{}, false, errorf(CodeInvalidInput, ReasonCallFailed, "its inputs read a value that no call gave")
	}
	rec, res := cl.rec, cl.res
	if cl.child != nil {
		if cl.child.Result == nil {
			return Created{}, false, errorf(CodeInvalidInput, ReasonCallFailed, "the Composition does not render child %s", cl.id)
		}
		res = cl.child.Result
		var ok bool
		var err error
		if c.Lifecycle() == LifecycleDelete {
			rec, ok, err = childRecord(ctx, tx, cl.child, v.rec)
			if err != nil || !ok {
				return Created{}, !ok, err
			}
		} else {
			if expr.ContainsUnknown(res.Spec) {
				return Created{}, false, errorf(CodeInvalidInput, ReasonCallFailed, "child %s reads a value that another child has not given", cl.id)
			}
			if rec, err = writeChild(ctx, tx, cl.child, v.rec, c.Spec.Principal, now); err != nil {
				return Created{}, false, err
			}
		}
	}
	p, err := principal.Parse(c.Spec.Principal)
	if err != nil {
		return Created{}, false, err
	}
	child, err := Create(ctx, tx, Request{
		Target: rec, Render: res, Action: cl.action, Inputs: cl.inputs,
		Internal: key, ParentRun: c.Record.Object.Metadata.Name, Composed: true,
		Principal: p, CreatedBy: principal.Kernel, Surface: principal.Surface(c.Spec.Surface), OnBehalfOf: c.Spec.OnBehalfOf,
		Depth: ChildDepth(c.Spec.Depth, true), PolicyDigest: v.env.Policies.Digest(), Now: now,
	})
	return child, false, err
}

// noteCall records the child Run child of the call id in c.
func noteCall(c *Created, id string, child Created) {
	entry := kinds.RunCall{ID: id, Run: child.Record.Object.Metadata.Name, Phase: child.Status.Phase}
	i := slices.IndexFunc(c.Status.Calls, func(rc kinds.RunCall) bool { return rc.ID == id })
	if i < 0 {
		c.Status.Calls = append(c.Status.Calls, entry)
		return
	}
	c.Status.Calls[i] = entry
}

// finishCompose ends the Run c on a Composition, whose target v holds and
// all of whose calls gave outputs: an action maps them onto its own
// outputs. A converge records the generation of its target as rendered
// last, which the outputs of its children raise.
func (x *Executor) finishCompose(ctx context.Context, tx *store.Tx, c *Created, v view, outputs map[string]map[string]any, now time.Time) error {
	if ca := v.res.Kind.Composition().Actions[c.Spec.Action]; ca != nil && ca.Outputs != nil {
		done := map[string]any{}
		for id, o := range outputs {
			done[id] = map[string]any{"outputs": orEmpty(o)}
		}
		out, err := ca.Outputs.Eval(map[string]any{"inputs": orEmpty(c.Spec.Inputs), "calls": done})
		if err != nil {
			return failCompose(ctx, tx, c, "", "outputs: "+err.Error(), now)
		}
		m, _ := out.(map[string]any)
		if err := checkOutputs(m, v.res.Kind.Outputs(c.Spec.Action), nil); err != nil {
			return failCompose(ctx, tx, c, "", "outputs: "+err.Error(), now)
		}
		c.Status.Outputs = m
	}
	if c.Lifecycle() == LifecycleConverge {
		c.Status.Generation = v.rec.Object.Metadata.Generation
	}
	if err := c.Advance(Succeeded, "", "", now); err != nil {
		return err
	}
	return c.Save(ctx, tx)
}

// failCompose fails the Run c on a Composition at the call failed, or
// before any call when failed is empty, with the calls that succeeded and
// those that did not run in its details.
func failCompose(ctx context.Context, tx *store.Tx, c *Created, failed, msg string, now time.Time) error {
	if err := c.Advance(Failed, "", msg, now); err != nil {
		return err
	}
	var succeeded []string
	for _, rc := range c.Status.Calls {
		if rc.Phase == kinds.PhaseSucceeded {
			succeeded = append(succeeded, rc.ID)
		}
	}
	details := map[string]any{"succeeded": toAny(succeeded)}
	if failed != "" {
		details["failed"] = failed
	}
	c.Status.Error.Reason = ReasonCallFailed
	c.Status.Error.Details = details
	return c.Save(ctx, tx)
}

func toAny(ss []string) []any {
	out := make([]any, len(ss))
	for i, s := range ss {
		out[i] = s
	}
	return out
}

// childRecord returns the record of the child c of the Composition parent,
// and false when it was never written.
func childRecord(ctx context.Context, tx *store.Tx, c *render.Child, parent store.Record) (store.Record, bool, error) {
	rec, err := tx.Get(ctx, c.Object.Key())
	if errors.Is(err, store.ErrNotFound) {
		return store.Record{}, false, nil
	}
	if err != nil {
		return store.Record{}, false, err
	}
	if !render.IsChild(rec) {
		return store.Record{}, false, errorf(CodeConflict, ReasonCallFailed, "%s %s is not a child of %s %s", rec.Object.Kind, rec.Object.Metadata.Name, parent.Object.Kind, parent.Object.Metadata.Name)
	}
	if _, uid := render.ParentKey(rec); uid != parent.Object.Metadata.UID {
		return store.Record{}, false, errorf(CodeConflict, ReasonCallFailed, "%s %s is a child of another object", rec.Object.Kind, rec.Object.Metadata.Name)
	}
	return rec, true, nil
}

// writeChild writes the record of the child c of the Composition parent as
// the Composition renders it now, on behalf of principal, and returns it.
// The field manager composition owns all of it.
func writeChild(ctx context.Context, tx *store.Tx, c *render.Child, parent store.Record, principal string, now time.Time) (store.Record, error) {
	by := &store.Author{Principal: principal, FieldManager: render.FieldManagerComposition}
	cur, ok, err := childRecord(ctx, tx, c, parent)
	if err != nil {
		return store.Record{}, err
	}
	obj := c.Object
	rec := cur
	if !ok {
		rec = store.Record{Object: object.Object{APIVersion: obj.APIVersion, Kind: obj.Kind}}
	}
	rec.Object.Metadata.Name = obj.Metadata.Name
	rec.Object.Metadata.Labels = maps.Clone(obj.Metadata.Labels)
	rec.Object.Metadata.OwnerReferences = slices.Clone(obj.Metadata.OwnerReferences)
	rec.Object.Spec = value.Clone(c.Result.Spec).(map[string]any)
	rec.Owners = childOwners(rec.Object)
	if err := c.Result.Write(&rec, now); err != nil {
		return store.Record{}, err
	}
	if !ok {
		if rec, err = tx.Create(ctx, rec, by); err != nil {
			return store.Record{}, fmt.Errorf("write child %s: %w", c.ID, err)
		}
		return rec, nil
	}
	if rec, err = tx.Update(ctx, rec, by); err != nil {
		return store.Record{}, fmt.Errorf("write child %s: %w", c.ID, err)
	}
	return rec, nil
}

// childOwners returns the owners of the record of a child: the field
// manager composition, for each part.
func childOwners(obj object.Object) store.Owners {
	o := store.Owners{Object: render.FieldManagerComposition, Spec: map[string]string{}, Labels: map[string]string{}}
	for k := range obj.Spec {
		o.Spec[k] = render.FieldManagerComposition
	}
	for k := range obj.Metadata.Labels {
		o.Labels[k] = render.FieldManagerComposition
	}
	return o
}
