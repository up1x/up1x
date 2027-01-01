package run

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/expr"
	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/policy"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/rbac"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/value"
)

// call is one child Run that a Run on a Composition makes: on a child of
// the Composition, or on another object that a step names.
type call struct {
	// id is that of the step, or of the child for a converge or a
	// delete.
	id string
	// child is the child, as the Composition renders it now, or nil for a
	// target that is none, the object of rec, rendered as res.
	child *render.Child
	rec   store.Record
	res   *render.Result
	// action is the action of the target, and implements the action of an
	// Interface that it implements, for a call of a slot. A converge has a call
	// without an action for each child that has no converge, which it only
	// writes.
	action     string
	implements *kinds.RunImplements
	// inputs are the inputs of a step; values not known yet are marked as
	// expr.Unknown marks them.
	inputs map[string]any
	// missing reports a call that the Composition cannot make, as of an empty
	// slot, with why.
	missing string
	// retryOf is the Run that the child Run redrives, or empty.
	retryOf string
	// step marks a step, and timeoutMs is the timeout that it sets, or 0. claim is the
	// progress.claim of the action with it, when its when, unless that is known, finally
	// marks one of finally, and chosen one whose target the spec names, not the Definition.
	step            bool
	timeoutMs       int64
	claim           kinds.Traits
	when            string
	finally, chosen bool
	// retries is how often a step runs again at most, and alongside are the ids of the steps
	// that may run while it does.
	retries   int
	alongside []string
	// ask is the question of a step that asks, in place of a target.
	ask *kinds.StepAsk
}

// what names the call c, whose path in the tree that is judged, or id, is name.
func (c call) what(name string) string {
	if c.step {
		return "step " + name
	}
	return "call " + name
}

// result returns the rendering of the target of c.
func (c call) result() *render.Result {
	if c.child != nil {
		return c.child.Result
	}
	return c.res
}

// lifecycleCalls returns the calls of a Run of action, the converge or the delete of the
// Composition rendered as res that its children derive: the converge of each child that has
// one, or its write, in the order of its graph; or the delete of each child that has one, in
// the reverse order.
func lifecycleCalls(res *render.Result, action string) []call {
	var out []call
	switch lc := res.Kind.Lifecycle(); action {
	case lc.Converge:
		for _, c := range res.ChildOrder() {
			out = append(out, call{id: c.ID, child: c, action: c.Result.Kind.Lifecycle().Converge})
		}
	case lc.Delete:
		for _, c := range slices.Backward(res.ChildOrder()) {
			if step := c.Result.Kind.Lifecycle().Delete; step != "" {
				out = append(out, call{id: c.ID, child: c, action: step})
			}
		}
	default:
	}
	return out
}

// otherCall finds the target of the call cc of res that is no child of it: the object that
// a step names, or that a field of the spec refers to, and in a slot the action of its kind
// that implements the action of the Interface.
func otherCall(ctx context.Context, tx *store.Tx, env Env, res *render.Result, cc *catalog.ComposedCall, c *call) error {
	where := "its target is"
	switch {
	case cc.Interface != nil:
		where = "slot " + cc.Slot + " names"
	case cc.Slot != "":
		where = "field " + cc.Slot + " names"
	default:
	}
	ref, ok := res.Target(cc)
	if !ok {
		c.missing = strings.TrimSuffix(where, " names") + " is empty"
		return nil
	}
	where += " " + ref.Kind + " " + ref.Name
	rec, err := tx.Get(ctx, ref.Key())
	if errors.Is(err, store.ErrNotFound) {
		c.missing = where + ", which does not exist"
		return nil
	}
	if err != nil {
		return err
	}
	c.rec = rec
	r, err := env.on(rec.Object.Metadata.UID).Render(ctx, rec)
	if err != nil {
		c.missing = fmt.Sprintf("%s, which does not render: %v", where, err)
		return nil
	}
	if cc.Interface != nil {
		im := r.Kind.Implementation(cc.Interface)
		if im == nil {
			c.missing = fmt.Sprintf("%s, whose kind does not implement %s", where, cc.Interface.Name())
			return nil
		}
		c.action = im.Actions[cc.Action]
		c.implements = &kinds.RunImplements{Interface: interfaceName(cc.Interface), Action: cc.Action}
	}
	c.res = r
	return nil
}

func orEmpty(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}

// policyTarget returns rec, rendered as res, as Policy judges a Run on it of its
// own. A child of a Composition is judged as a Run on the Composition at the top
// would judge it, which declares it.
func policyTarget(ctx context.Context, tx *store.Tx, env Env, rec store.Record, res *render.Result) (policy.Target, error) {
	t := policy.Target{Object: rec.Object, Result: res, Owners: rec.Owners, FromCommandLine: fromCommandLine(rec, res.APIContribution)}
	stored, _, err := render.ReadRendered(rec)
	if err != nil {
		return policy.Target{}, err
	}
	if t.Agents, err = agentsOf(ctx, tx, env, rec); err != nil {
		return policy.Target{}, err
	}
	for digest := stored.Digest; render.IsChild(rec); {
		key, uid := render.ParentKey(rec)
		parent, err := tx.Get(ctx, key)
		if errors.Is(err, store.ErrNotFound) || err == nil && parent.Object.Metadata.UID != uid {
			// Nobody declares it any more.
			return t, nil
		}
		if err != nil {
			return policy.Target{}, err
		}
		is, _, err := render.ReadRendered(parent)
		if err != nil {
			return policy.Target{}, err
		}
		// One that the Composition gives otherwise by now runs with what is
		// stored, and so with what shaped that.
		if ref := refOf(rec.Object); len(stored.APIContribution) > 0 && !slices.ContainsFunc(is.Composed, func(c render.ChildEntry) bool { return c.Object == ref && c.Digest == digest }) {
			t.StoredContribution = true
		}
		rec, digest, t.Owners = parent, is.Digest, parent.Owners
	}
	return t, nil
}

// treeNodes returns the nodes of the tree of a Run of action, with inputs,
// on the Composition of t, whose own subject is parent: one for each call,
// and for each call of a Composition among them in turn, named by its path
// from the top. The children are in tree, and an object that is no child starts a
// tree of its own. above holds the actions on the way from the top, the last one the
// parent of these: one of them again would never end.
func treeNodes(ctx context.Context, tx *store.Tx, env Env, parent policy.Subject, res *render.Result, action string, inputs map[string]any, prefix string, tree policy.Tree, above []calledAction) ([]policy.Node, error) {
	above = append(slices.Clip(above), calledAction{refOf(parent.Object), action})
	if res.Kind.Orchestrates(action) {
		return nil, nil // Each of its steps is judged as it comes.
	}
	steps := res.Steps(action)
	var cs []call
	if steps == nil {
		cs = lifecycleCalls(res, action)
	} else {
		var err error
		if cs, err = newProgress(tx, env, parent.Object, res, action, inputs).judgedSteps(ctx, tx, env, res, prefix); err != nil {
			return nil, err
		}
	}
	var out []policy.Node
	for _, c := range cs {
		if c.child != nil && (c.action == "" || c.child.Absent) {
			// Nothing runs for it.
			continue
		}
		name := prefix + c.id
		if c.missing != "" {
			return nil, errorf(CodeInvalidInput, ReasonCallFailed, "%s: %s", c.what(name), c.missing)
		}
		if c.child == nil && c.res == nil {
			return nil, errorf(CodeInvalidInput, ReasonCallFailed, "%s: the Composition does not render its child", c.what(name))
		}
		n, err := nodeOf(ctx, tx, env, parent, c, name, tree)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
		if c.result().Kind.Composition() == nil {
			continue
		}
		if o := n.Subject.Object; slices.Contains(above, calledAction{refOf(o), c.action}) {
			return nil, errorf(CodeInvalidInput, ReasonCallFailed, "%s: %s of %s %s runs it, so it would never end", c.what(name), c.action, o.Kind, o.Metadata.Name)
		}
		more, err := treeNodes(ctx, tx, env, n.Subject, c.result(), c.action, c.inputs, name+"/", n.Tree, above)
		if err != nil {
			return nil, err
		}
		out = append(out, more...)
		if c.child == nil {
			if err := fillTree(n.Tree, c.rec.Object, c.res, c.action, name+"/", more); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

// nodeOf returns the node name of the call c of a Composition whose own subject is parent,
// and whose children are in tree. A target that is no child starts a tree, still empty.
func nodeOf(ctx context.Context, tx *store.Tx, env Env, parent policy.Subject, c call, name string, tree policy.Tree) (policy.Node, error) {
	n := policy.Node{Name: name, Context: c.result(), Step: c.step, Inputs: c.inputs, When: c.when, Finally: c.finally, Retries: c.retries, Alongside: c.alongside, Slot: c.child == nil, Chosen: c.chosen, Tree: tree}
	var err error
	if c.child != nil {
		n.Pending = c.child.Pending
		n.Subject, err = policy.ChildSubject(parent, c.child, c.action)
		n.Subject.Traits = n.Subject.Traits.Filled(c.claim)
		return n, err
	}
	n.Tree = policy.Tree{}
	target, err := policyTarget(ctx, tx, env, c.rec, c.res)
	if err != nil {
		return n, err
	}
	target.Agents = slices.Concat(parent.Agents, target.Agents)
	n.Subject, err = policy.SubjectOf(target, c.action, c.implements)
	n.Subject.Traits = n.Subject.Traits.Filled(c.claim)
	return n, err
}

// fillTree puts what treeOf returns into tree, for the nodes nodes below the Composition root.
func fillTree(tree policy.Tree, root object.Object, res *render.Result, action, prefix string, nodes []policy.Node) error {
	t, err := treeOf(root, res, action, prefix, func(path string) bool {
		return slices.ContainsFunc(nodes, func(n policy.Node) bool { return n.Name == path })
	})
	maps.Copy(tree, t)
	return err
}

// treeOf returns the children in the tree of the Composition root, rendered as
// res, for a Run of action on it. Those that the Run calls are the nodes it
// was judged by, besides itself. isNode tells of a step, by its path, which begins with
// prefix, whether it was judged: one that is skipped is not.
func treeOf(root object.Object, res *render.Result, action, prefix string, isNode func(path string) bool) (policy.Tree, error) {
	t := &childTree{tree: policy.Tree{}, called: map[render.ObjectRef]bool{}, converges: composedStep(res.Kind, action) && action == res.Kind.Lifecycle().Converge}
	calledChildren(res, action, prefix, isNode, t.called)
	if err := t.add(refOf(root), res, true, nil); err != nil {
		return nil, err
	}
	return t.tree, shapeTree(t.tree, res)
}

// shapeTree adds, to the digest of each child in tree that is no node, how
// writes through the API shaped it from outside the tree, whose root is rendered
// as res: itself, its own children, or those that it refers to and that are no
// node either. No Run of theirs would see that change.
func shapeTree(tree policy.Tree, res *render.Result) error {
	all := map[render.ObjectRef]*render.Result{}
	res.WalkTree(func(ref render.ObjectRef, res *render.Result) { all[ref] = res })
	for ref := range all {
		var shaped []render.Contribution
		seen := map[render.ObjectRef]bool{}
		var visit func(at render.ObjectRef)
		visit = func(at render.ObjectRef) {
			if seen[at] || tree[at].Digest == "" {
				return
			}
			seen[at] = true
			for _, c := range all[at].APIContribution {
				if !tree.ViaChild(at, &c) {
					shaped = append(shaped, c)
				}
			}
			for _, to := range all[at].References {
				visit(to.Object)
			}
			for _, own := range all[at].Children {
				visit(refOf(own.Object))
			}
		}
		if visit(ref); len(shaped) == 0 {
			continue
		}
		child := tree[ref]
		var err error
		if child.Digest, err = jcs.Digest([]any{child.Digest, shaped}); err != nil {
			return err
		}
		tree[ref] = child
	}
	return nil
}

// calledChildren adds to called the children that a Run of action on the
// Composition rendered as res calls, and those that their Runs call in turn, as
// treeOf has them.
func calledChildren(res *render.Result, action, prefix string, isNode func(path string) bool, called map[render.ObjectRef]bool) {
	comp := res.Kind.Composition()
	if comp == nil || res.Kind.Orchestrates(action) {
		return
	}
	call := func(call, id, step string) {
		if c := res.ChildByID(id); c != nil && step != "" {
			called[refOf(c.Object)] = true
			calledChildren(c.Result, step, prefix+call+"/", isNode, called)
		}
	}
	if ca := comp.Actions[action]; ca != nil {
		for _, cc := range ca.Calls {
			if cc.Child != nil && isNode(prefix+cc.ID) {
				call(cc.ID, cc.Child.ID, cc.Action)
			}
		}
		return
	}
	for _, t := range comp.Children {
		step := t.Kind.Lifecycle().Converge
		if action == res.Kind.Lifecycle().Delete {
			step = t.Kind.Lifecycle().Delete
		}
		call(t.ID, t.ID, step)
	}
}

// childTree is what treeOf makes of the children of a Composition, to any depth.
type childTree struct {
	tree policy.Tree
	// called are the nodes.
	called map[render.ObjectRef]bool
	// converges reports a converge, which writes the children that are no node.
	converges bool
}

// add adds the children of the Composition parent, rendered as res, each with
// the digest of its effective spec unless it is a node. The values it reads from
// other children count as not known when the Run itself changes all of those:
// given tells whether that holds for those that the parent reads, and reads are
// the TreeChild.Reads of the parent.
func (t *childTree) add(parent render.ObjectRef, res *render.Result, given bool, reads []render.ObjectRef) error {
	if len(res.Children) == 0 {
		// None, or one that a delete does not find.
		return nil
	}
	comp := res.Kind.Composition()
	for _, i := range comp.Order {
		c := res.Children[i]
		ref := refOf(c.Object)
		child := policy.TreeChild{Parent: parent}
		given := given && (t.converges || readsOnly(res, c.ID, t.called))
		if t.converges {
			child.Reads = slices.Clone(reads)
			for _, id := range comp.Children[i].After {
				if o := refOf(res.ChildByID(id).Object); !t.called[o] {
					child.Reads = append(child.Reads, o)
				}
			}
		}
		t.tree[ref] = child
		if err := t.add(ref, c.Result, given, child.Reads); err != nil {
			return err
		}
		if t.called[ref] {
			continue
		}
		spec := &render.Result{Spec: c.Result.Spec}
		for _, own := range c.Result.Children {
			spec.References = append(spec.References, render.Reference{Object: refOf(own.Object)})
		}
		var unknown []string
		if given {
			unknown = c.Given
		}
		var err error
		if child.Digest, err = policy.ContextDigest(ref, "", spec, unknown, t.tree); err != nil {
			return err
		}
		t.tree[ref] = child
	}
	return nil
}

// readsOnly reports whether called has each of the other children of the
// Composition rendered as res that the child id reads.
func readsOnly(res *render.Result, id string, called map[render.ObjectRef]bool) bool {
	for _, t := range res.Kind.Composition().Children {
		if t.ID == id {
			return !slices.ContainsFunc(t.After, func(other string) bool {
				c := res.ChildByID(other)
				return c == nil || !called[refOf(c.Object)]
			})
		}
	}
	return false
}

func refOf(o object.Object) render.ObjectRef {
	return render.ObjectRef{APIVersion: o.APIVersion, Kind: o.Kind, Name: o.Metadata.Name}
}

// evaluateTree judges the Run c on a Composition, whose target v holds, by
// Policy, for all of its tree.
func (x *Executor) evaluateTree(ctx context.Context, tx *store.Tx, c Created, v view) (policy.TreeDecision, []policy.Node, error) {
	req, err := requestOf(ctx, tx, c, v.env)
	if err != nil {
		return policy.TreeDecision{}, nil, err
	}
	return decideTree(ctx, tx, v.env, v.target, c.Spec.Action, c.Spec.Implements, req)
}

// decideTree judges a Run of action, which implements implements, on the
// Composition target for all of its tree, and returns the nodes below it.
func decideTree(ctx context.Context, tx *store.Tx, env Env, target policy.Target, action string, implements *kinds.RunImplements, req policy.Request) (policy.TreeDecision, []policy.Node, error) {
	top, err := policy.SubjectOf(target, action, implements)
	if err != nil {
		return policy.TreeDecision{}, nil, err
	}
	tree := policy.Tree{}
	nodes, err := treeNodes(ctx, tx, env, top, target.Result, action, req.Inputs, "", tree, nil)
	if err != nil {
		return policy.TreeDecision{}, nil, err
	}
	if err := fillTree(tree, target.Object, target.Result, action, "", nodes); err != nil {
		return policy.TreeDecision{}, nil, err
	}
	if d, denied, err := chosenDenied(env, nodes, req); err != nil || denied {
		return d, nodes, err
	}
	all := append([]policy.Node{{Name: ".", Subject: top}}, nodes...)
	d, err := env.Policies.EvaluateTree(all, req)
	return d, nodes, err
}

// Evaluate judges by the Policies of env what req asks, a Run of action on rec,
// rendered as res, without a Run: of a Composition for all of its tree, unless action judges
// each step as it comes.
func Evaluate(ctx context.Context, tx *store.Tx, env Env, rec store.Record, res *render.Result, action string, req policy.Request) (policy.Decision, error) {
	target, err := policyTarget(ctx, tx, env, rec, res)
	if err != nil {
		return policy.Decision{}, err
	}
	if res.Kind.Composition() != nil && !res.Kind.Orchestrates(action) {
		d, _, err := decideTree(ctx, tx, env, target, action, nil, req)
		return d.Decision, err
	}
	s, err := policy.SubjectOf(target, action, nil)
	if err != nil {
		return policy.Decision{}, err
	}
	return env.Policies.Evaluate(s, req)
}

// chosenDenied denies, on a server, a Run whose tree runs an action of an object that the
// spec of a Composition names, in a slot or another field, when the origin principal may not
// run that action of it: whoever wrote the spec chose it. The children of a Composition, and
// an object that a step names, come with the right on the Composition, as its Definition says
// what runs on them.
func chosenDenied(env Env, nodes []policy.Node, req policy.Request) (policy.TreeDecision, bool, error) {
	if env.Rights == nil {
		return policy.TreeDecision{}, false, nil
	}
	j := env.Rights.For(req.Principal, req.Surface)
	for _, n := range nodes {
		if !n.Chosen {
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
// shortcut: an action whose steps cannot be told without its own inputs is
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
	target, err := policyTarget(ctx, tx, env, rec, res)
	if err != nil {
		return nil, err
	}
	var out []Unjudged
	for _, action := range steps {
		top, err := policy.SubjectOf(target, action, nil)
		if err != nil {
			continue
		}
		nodes, err := treeNodes(ctx, tx, env, top, res, action, nil, "", nil, nil)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if _, ok := errors.AsType[*Error](err); err != nil && !ok {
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
func requestOf(ctx context.Context, tx *store.Tx, c Created, env Env) (policy.Request, error) {
	p, err := principal.Parse(c.Spec.Principal)
	if err != nil {
		return policy.Request{}, fmt.Errorf("judge run %s: %w", c.Record.Object.Metadata.Name, err)
	}
	surface, err := principal.ParseSurface(c.Spec.Surface)
	if err != nil {
		return policy.Request{}, fmt.Errorf("judge run %s: %w", c.Record.Object.Metadata.Name, err)
	}
	hand, err := byHand(ctx, tx, c, env)
	if err != nil {
		return policy.Request{}, err
	}
	wrote, chose, err := agentsAbove(ctx, tx, c, env)
	if err != nil {
		return policy.Request{}, err
	}
	return policy.Request{
		Principal: p, Surface: surface, Owner: env.owner(p), DryRun: c.Spec.DryRun,
		Inputs: c.Spec.Inputs, Depth: c.Spec.Depth, CreatedBy: c.Spec.CreatedBy, OnBehalfOf: c.Spec.OnBehalfOf, ByHand: hand, Agents: wrote, InputAgents: chose,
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
	if !pd.Denied && v.res.Kind.ConvergesChildren() && c.Lifecycle() == LifecycleConverge {
		if err := keptContexts(v.rec.Object, v.res, c.Status.Contexts); err != nil {
			return err
		}
	}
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
// traits, of a step its inputs, its when unless that is known, whether it is one of
// finally, which steps may run beside it and how often it may run again, and of one that an approval is asked for its spec and the Policies that ask for it.
func treeSummary(c Created, v view, nodes []policy.Node, requires map[string][]string) (map[string]any, error) {
	plan, err := Summary(c, v.res.Spec, c.Status.Traits, v.subject.Refs)
	if err != nil {
		return nil, err
	}
	type node struct {
		Name      string         `json:"name"`
		Step      string         `json:"step,omitzero"`
		When      string         `json:"when,omitzero"`
		Finally   bool           `json:"finally,omitzero"`
		Alongside []string       `json:"alongside,omitzero"`
		Retries   int            `json:"retries,omitzero"`
		Target    string         `json:"target"`
		Action    string         `json:"action"`
		Spec      map[string]any `json:"spec,omitzero"`
		Inputs    any            `json:"inputs,omitzero"`
		Traits    kinds.Traits   `json:"traits"`
		Policies  []string       `json:"policies,omitzero"`
	}
	list := make([]node, 0, len(nodes))
	for _, n := range nodes {
		o := n.Subject.Object
		nd := node{Name: n.Name, Target: o.Kind + "/" + o.Metadata.Name, Action: n.Subject.Action, Traits: n.Subject.Traits.Complete(), Policies: requires[n.Name]}
		// The spec of the first one, the target of the Run, is there already.
		if len(nd.Policies) > 0 && n.Name != "." && len(o.Spec) > 0 {
			nd.Spec = o.Spec
		}
		if n.Step {
			nd.Step, nd.When, nd.Finally = n.Name[strings.LastIndexByte(n.Name, '/')+1:], n.When, n.Finally
			nd.Alongside, nd.Retries = n.Alongside, n.Retries
			if len(n.Inputs) > 0 {
				if nd.Inputs, err = shownInputs(n); err != nil {
					return nil, err
				}
			}
		}
		list = append(list, nd)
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

// shownInputs returns the inputs of the call that runs the node n without what is
// secret in them: the child Run keeps such a value in a Secret, but there is none yet.
func shownInputs(n policy.Node) (any, error) {
	s := n.Context.Inputs(n.Subject.Action)
	if s == nil {
		return n.Inputs, nil
	}
	return render.ReplaceSensitive(s.Root(), n.Inputs, func(_ string, v any) (any, error) {
		if _, unknown := expr.Unknown(v); unknown || v == nil || v == "" || render.IsSecretRef(v) {
			return v, nil
		}
		return secret.Marker, nil
	})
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

// staleContext makes c Stale because what it was judged by, or the context of
// the decision it inherits, changed as why says.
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
	path, top, root, err := nodePath(ctx, tx, v.env, c)
	if err != nil {
		return "", err
	}
	rc, ok := top.Status.Contexts[path]
	if !ok {
		return fmt.Sprintf("Run %s judged no node %s", top.Record.Object.Metadata.Name, path), nil
	}
	rootPath, _, _, err := nodePath(ctx, tx, v.env, root)
	if err != nil {
		return "", err
	}
	if v.res == nil {
		return v.changed, nil
	}
	rv, err := lookIn(ctx, tx, v.env, root)
	if err != nil {
		return "", err
	}
	if rv.res == nil {
		return rv.changed, nil
	}
	tree, err := treeOf(rv.rec.Object, rv.res, root.Spec.Action, prefixOf(rootPath), judgedIn(top))
	if err != nil {
		return "", err
	}
	slot := ""
	if root.Record.Object.Metadata.Name == c.Record.Object.Metadata.Name {
		// Only a target that fills a slot is at the top of a tree of its own.
		slot = v.rec.Object.Metadata.UID
	}
	d, err := policy.ContextDigest(refOf(v.rec.Object), slot, v.res, rc.Unknown, tree)
	if err != nil {
		return "", err
	}
	if d != rc.Digest {
		return fmt.Sprintf("what the decision of Run %s about %s depended on changed", top.Record.Object.Metadata.Name, path), nil
	}
	return "", nil
}

// judgedIn returns the isNode of treeOf for what the Run top, at the top, froze.
func judgedIn(top Created) func(path string) bool {
	return func(path string) bool { _, ok := top.Status.Contexts[path]; return ok }
}

// prefixOf returns what the paths of the nodes below the one at path begin with.
func prefixOf(path string) string {
	if path == "" {
		return ""
	}
	return path + "/"
}

// nodePath returns the path of the child Run c in the tree of the Run at
// its top, which it also returns, and the Run on the Composition in whose
// tree the target of c is: the one at the top, or that of a slot on the way
// there, which c itself may be.
func nodePath(ctx context.Context, tx *store.Tx, env Env, c Created) (path string, top, root Created, err error) {
	var ids []string
	root = c
	slot := false
	for {
		parent := c.Record.Object.Metadata.Labels[LabelParentRun]
		if parent == "" {
			slices.Reverse(ids)
			return strings.Join(ids, "/"), c, root, nil
		}
		id, _ := stepOf(c.Spec)
		ids = append(ids, id)
		p, err := Get(ctx, tx, parent)
		if err != nil {
			return "", Created{}, Created{}, fmt.Errorf("read parent of run %s: %w", c.Record.Object.Metadata.Name, err)
		}
		if slot = slot || !callsChild(env, p, id); !slot {
			root = p
		}
		c = p
	}
}

// callsChild reports whether the call id of the Run c on a Composition is on
// one of its children, rather than on the object in a slot.
func callsChild(env Env, c Created, id string) bool {
	k, err := env.Catalog.ForObject(c.Spec.Target.APIVersion, c.Spec.Target.Kind)
	if err != nil || k.Composition() == nil {
		return false
	}
	ca := k.Composition().Actions[c.Spec.Action]
	if ca == nil {
		// Its converge and its delete.
		return true
	}
	i := slices.IndexFunc(ca.Calls, func(cc *catalog.ComposedCall) bool { return cc.ID == id })
	return i >= 0 && ca.Calls[i].Child != nil
}

// isComposedChild reports whether c is a child Run of a Run on a
// Composition.
func isComposedChild(c Created) bool {
	return c.Record.Object.Metadata.Labels[LabelParentRun] != ""
}

// childRuns returns the child Runs of the Run named parent that the kernel made for its steps,
// or for the children it converges or deletes, by key.
func childRuns(ctx context.Context, tx *store.Tx, parent string) (map[string]Created, error) {
	opts := store.ListOptions{APIVersion: kinds.APIVersion, Kind: kinds.Run, Labels: map[string]string{LabelChildOf: parent}}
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
			if !isComposedChild(c) && !isStep(c) {
				continue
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

// moved is how composeIn moved a Run on.
type moved struct {
	// made are the names of the child Runs that it made.
	made []string
	// rests reports that nothing of the Run is under way, as each step that is left waits for
	// the time of its next try.
	rests bool
	// again asks for another look at once, as the Run was told to stop its steps, and cancel
	// are the names of the child Runs that it left behind as it ended.
	again  bool
	cancel []string
}

// compose moves on the Running Run named name on a Composition: it makes
// the child Runs of its next calls, waits for them to end and their outcome to be
// written, and ends once all of them succeeded, or one did not. A kernel
// that starts again goes on from the first call: the child Runs already
// there are found again by their keys and are not made twice. It reports whether the Run
// rests, as moved has it.
func (x *Executor) compose(ctx context.Context, name string) (rests bool, err error) {
	rests, err = x.composeWith(ctx, name, nil)
	if !errors.Is(err, ErrNeedsSealer) {
		return rests, err
	}
	// A step gives a sensitive input what an earlier one gave.
	sealer, err := x.opts.Invoker.sealer(ctx)
	if err != nil {
		return false, err
	}
	return x.composeWith(ctx, name, sealer)
}

// composeWith is compose, with sealer for what the child Runs keep in Secrets.
func (x *Executor) composeWith(ctx context.Context, name string, sealer *secret.Sealer) (bool, error) {
	var m moved
	var unwanted []string
	err := x.opts.Store.Tx(ctx, func(tx *store.Tx) error {
		var err error
		if unwanted, err = x.unwantedSteps(ctx, tx, name); err != nil || len(unwanted) > 0 {
			return err
		}
		m, err = x.composeIn(ctx, tx, name, map[render.ObjectRef]bool{}, sealer)
		return err
	})
	if err != nil {
		return false, err
	}
	for _, made := range m.made {
		x.Submit(made)
	}
	x.cancelAll(ctx, slices.Concat(unwanted, m.cancel))
	if m.again {
		return x.composeWith(ctx, name, sealer)
	}
	return m.rests, nil
}

// composeIn moves on the Run named name, as compose does, within tx. kept is that of its keepers.
func (x *Executor) composeIn(ctx context.Context, tx *store.Tx, name string, kept map[render.ObjectRef]bool, sealer *secret.Sealer) (moved, error) {
	now := x.opts.Now()
	c, err := Get(ctx, tx, name)
	if err != nil || c.Status.Phase != kinds.PhaseRunning || !c.Status.Composition {
		return moved{}, err
	}
	v, err := x.look(ctx, tx, c)
	if err != nil {
		return moved{}, err
	}
	v.sealer = sealer
	children, err := childRuns(ctx, tx, name)
	if err != nil {
		return moved{}, err
	}
	if c.Status.Orchestrator {
		if m, done, err := x.stepsFromSpec(ctx, tx, &c, v, children, now); err != nil || done {
			return m, err
		}
	}
	if gone, err := cannotGoOn(ctx, tx, c, v); err != nil {
		return moved{}, err
	} else if gone {
		return moved{}, failUnrendered(ctx, tx, &c, children, v.changed, now)
	}
	earlier, err := redrivenCalls(ctx, tx, c, v, children)
	if e, ok := errors.AsType[*Error](err); ok {
		return moved{}, failRedrive(ctx, tx, &c, e, now)
	}
	if err != nil {
		return moved{}, err
	}
	if c.keepsSpec() || v.res.Steps(c.Spec.Action) != nil {
		return x.writtenSteps(ctx, tx, &c, v, children, earlier, kept, now)
	}
	by, err := authorOf(ctx, tx, c, v.rec)
	if err != nil {
		return moved{}, err
	}
	k := &keeper{c: c, v: v, by: by, now: now, kept: kept, stale: map[render.ObjectRef]bool{}}
	for _, cl := range lifecycleCalls(v.res, c.Spec.Action) {
		if cl.action == "" {
			if err := k.keepCall(ctx, tx, cl); err != nil {
				return moved{}, failCall(ctx, tx, &c, cl, err, now)
			}
			continue
		}
		if len(k.stale) > 0 {
			return x.composeAgain(ctx, tx, k)
		}
		cl.retryOf = earlier[cl.id]
		if m, next, err := x.runCall(ctx, tx, &c, v, cl, children, now); err != nil || !next {
			return m, err
		}
	}
	if len(k.stale) > 0 {
		return x.composeAgain(ctx, tx, k)
	}
	if n := k.notJudged; n != "" {
		return moved{}, failCompose(ctx, tx, &c, n, fmt.Sprintf("child %s changed after the decision of the Run, so it was not stored", n), now)
	}
	// A converge keeps the generation that Raised gave it.
	if err := c.Advance(Succeeded, "", "", now); err != nil {
		return moved{}, err
	}
	return moved{}, c.Save(ctx, tx)
}

// cannotGoOn reports whether the target of c, which v holds, no longer renders, and c has no
// finally to run as it was judged, or no step that ran before it.
func cannotGoOn(ctx context.Context, tx *store.Tx, c Created, v view) (bool, error) {
	if v.res != nil || !c.keepsSpec() {
		return v.res == nil, nil
	}
	ran, _, err := stepRuns(ctx, tx, c)
	return !ran, err
}

// failRedrive fails the Run c on a Composition, which reuses steps of earlier Runs, as a retry
// refused with e would be: before it made a child or, when one of those Runs is gone, later.
func failRedrive(ctx context.Context, tx *store.Tx, c *Created, e *Error, now time.Time) error {
	if err := c.wake(now); err != nil {
		return err
	}
	if err := c.Advance(Failed, "", e.Message, now); err != nil {
		return err
	}
	c.Status.Error.Code, c.Status.Error.Reason = e.Code, e.Reason
	return c.Save(ctx, tx)
}

// redrivenCalls adds to children, the child Runs of the Run c on a Composition,
// whose target v holds, those that c reuses from the Runs it retries, and returns
// by the id of the call the Runs that it redrives in turn. Before c made a child
// it refuses what a retry refuses, as c may have waited long since for its approval.
func redrivenCalls(ctx context.Context, tx *store.Tx, c Created, v view, children map[string]Created) (map[string]string, error) {
	chain, err := redrives(ctx, tx, c)
	if err != nil || len(chain) == 0 {
		return nil, err
	}
	name := c.Record.Object.Metadata.Name
	if len(children) == 0 {
		old, err := Get(ctx, tx, chain[0])
		if err != nil {
			return nil, err
		}
		runs, err := withLabels(ctx, tx, nil)
		if err != nil {
			return nil, err
		}
		if err := redrivable(ctx, tx, v.env, v.rec, v.res, old, c.Spec.Inputs, runs); err != nil {
			return nil, err
		}
	}
	earlier, err := earlierCalls(ctx, tx, append([]string{name}, chain...))
	if err != nil {
		return nil, err
	}
	again := map[string]string{}
	for id, e := range earlier {
		switch {
		case e.Spec.ParentRun == name:
		case e.Status.Phase == kinds.PhaseSucceeded:
			children[name+"/"+id] = e
		case e.hasSteps():
			again[id] = e.Record.Object.Metadata.Name
		default:
		}
	}
	return again, nil
}

// composeAgain is composeIn once the pass of k wrote a child.
func (x *Executor) composeAgain(ctx context.Context, tx *store.Tx, k *keeper) (moved, error) {
	if err := k.renderAgain(ctx, tx); err != nil {
		return moved{}, err
	}
	return x.composeIn(ctx, tx, k.c.Record.Object.Metadata.Name, k.kept, k.v.sealer)
}

// runCall finds the child Run of the call cl of the Run c among children, by key,
// or makes it and returns its name. It reports whether c goes on to its next
// call at once, as followChild does.
func (x *Executor) runCall(ctx context.Context, tx *store.Tx, c *Created, v view, cl call, children map[string]Created, now time.Time) (moved, bool, error) {
	key := c.Record.Object.Metadata.Name + "/" + cl.id
	if child, ok := children[key]; ok {
		next, err := followChild(ctx, tx, c, cl, child, now)
		return moved{}, next, err
	}
	child, skip, err := x.makeChild(ctx, tx, *c, v, cl, key, now)
	if err != nil {
		return moved{}, false, failCall(ctx, tx, c, cl, err, now)
	}
	if skip {
		return moved{}, true, nil
	}
	noteCall(c, cl.id, child)
	return moved{made: []string{child.Record.Object.Metadata.Name}}, false, c.Save(ctx, tx)
}

// followChild records the child Run child of the call cl in c, and reports
// whether c goes on to its next call: it does once child succeeded. It waits while child
// runs, and fails c once child ended otherwise.
func followChild(ctx context.Context, tx *store.Tx, c *Created, cl call, child Created, now time.Time) (bool, error) {
	noteCall(c, cl.id, child)
	switch {
	case !child.Status.Phase.Final() || child.Unsettled():
		return false, c.Save(ctx, tx)
	case child.Status.Phase == kinds.PhaseSucceeded:
		return true, nil
	default:
		return false, failCompose(ctx, tx, c, cl.id, fmt.Sprintf("%s failed: %s", cl.what(cl.id), whyEnded(child.Status)), now)
	}
}

// whyEnded says why a Run with the status st ended other than Succeeded.
func whyEnded(st kinds.RunStatus) string {
	if e := st.Error; e != nil {
		return cmp.Or(e.Message, e.Reason)
	}
	return string(st.Phase)
}

// makeChild makes the child Run of the call cl of the Run c on a
// Composition, whose target v holds, with the key key. The record of a
// child is written first, as the Composition renders it now, so that the
// plugin gets what was judged. A delete of a
// child that was never written is skipped.
func (x *Executor) makeChild(ctx context.Context, tx *store.Tx, c Created, v view, cl call, key string, now time.Time) (Created, bool, error) {
	if cl.missing != "" {
		return Created{}, false, errorf(CodeInvalidInput, ReasonCallFailed, "%s", cl.missing)
	}
	if expr.ContainsUnknown(cl.inputs) {
		return Created{}, false, errorf(CodeInvalidInput, ReasonCallFailed, "its inputs read a value that no step gave")
	}
	rec, res := cl.rec, cl.res
	if cl.child != nil {
		if cl.child.Result == nil {
			return Created{}, false, errorf(CodeInvalidInput, ReasonCallFailed, "the Composition does not render child %s", cl.id)
		}
		res = cl.child.Result
		if c.Lifecycle() == LifecycleDelete {
			if _, ok, err := childRecord(ctx, tx, cl.child, v.rec); err != nil || !ok {
				return Created{}, !ok, err
			}
		}
		if expr.ContainsUnknown(res.Spec) {
			return Created{}, false, errorf(CodeInvalidInput, ReasonCallFailed, "child %s reads a value that another child has not given", cl.id)
		}
		by, err := authorOf(ctx, tx, c, v.rec)
		if err != nil {
			return Created{}, false, err
		}
		if rec, err = writeChild(ctx, tx, cl.child, v.rec, by, now); err != nil {
			return Created{}, false, err
		}
		if res, err = withUID(ctx, v.env, cl.child, rec); err != nil {
			return Created{}, false, err
		}
	}
	p, err := principal.Parse(c.Spec.Principal)
	if err != nil {
		return Created{}, false, err
	}
	step := ""
	if cl.step {
		step = cl.id
	}
	child, err := Create(ctx, tx, Request{
		Target: rec, Render: res, Step: step, Claim: cl.claim, Action: cl.action, Inputs: cl.inputs,
		Internal: key, ParentRun: c.Record.Object.Metadata.Name, Composed: true, RetryOf: cl.retryOf, TimeoutMs: cl.timeoutMs,
		Principal: p, CreatedBy: principal.Kernel, Surface: principal.Surface(c.Spec.Surface), OnBehalfOf: c.Spec.OnBehalfOf,
		Depth: ChildDepth(c.Spec.Depth, true), PolicyDigest: v.env.Policies.Digest(), Now: now, Sealer: v.sealer,
	})
	return child, false, err
}

// keeper writes the children of a Composition that have no converge, for a Run of
// its converge or, when none of its children has one, for KeepChildren, and with
// them their own children, which then have none either. What reads or
// refers to one that it wrote has to render again first, so it writes, in one
// pass, all but those, and the next pass has a keeper of its own.
type keeper struct {
	// c is the Run, or nothing with direct set, and v holds the Composition.
	c Created
	v view
	// direct writes without a Run, so nothing was judged. A child that reads a value
	// not known yet is then left as it is.
	direct bool
	// by is the principal that writes, and judge, on a server, is by what it is
	// judged with direct set.
	by    string
	judge *rbac.Judge
	now   time.Time
	// wrote are the children that this pass wrote.
	wrote []object.Key
	// kept holds those that a pass before wrote or found as they are: each is
	// written at most once, even when two never agree on what they hold.
	kept map[render.ObjectRef]bool
	// stale holds those that this pass wrote or left to the next.
	stale map[render.ObjectRef]bool
	// inner holds, by how deep they are, the Compositions in this one of whose
	// children it wrote one.
	inner [][]render.ObjectRef
	// The rest is there once open has read it: tree is what is in the
	// Composition.
	tree policy.Tree
	// prefix is the path of the Composition in the tree of the Run at its top,
	// with a slash after it, or empty for the one at the top.
	prefix string
	// contexts are what that Run froze, and sameRoot reports that the
	// Composition it is on is as it was judged.
	contexts map[string]kinds.RunContext
	sameRoot bool
	// notJudged is the id of the first child that it did not write as it is not
	// what was judged, or empty. What refers to that one goes stale at its own
	// call.
	notJudged string
}

// open reads what the Composition is judged by.
func (k *keeper) open(ctx context.Context, tx *store.Tx) error {
	path, top, _, err := nodePath(ctx, tx, k.v.env, k.c)
	if err != nil {
		return err
	}
	v := k.v
	if path != "" {
		k.prefix = prefixOf(path)
		if v, err = lookIn(ctx, tx, v.env, top); err != nil {
			return err
		}
	}
	k.contexts = top.Status.Contexts
	if v.res != nil {
		d, err := contentDigest(refOf(v.rec.Object), v.res, nil)
		if err != nil {
			return err
		}
		k.sameRoot = d == k.contexts[rootContext].Digest
	}
	k.tree, err = treeOf(k.v.rec.Object, k.v.res, k.c.Spec.Action, k.prefix, judgedIn(top))
	return err
}

// errNotJudged reports a child that is not what was judged, which a keeper does
// not write.
var errNotJudged = errors.New("not judged")

// keepCall writes the child of the call cl and its own children, as keep does.
func (k *keeper) keepCall(ctx context.Context, tx *store.Tx, cl call) error {
	if k.tree == nil {
		if err := k.open(ctx, tx); err != nil {
			return err
		}
	}
	err := k.keep(ctx, tx, cl.child, cl.id, k.v.rec, nil)
	if errors.Is(err, errNotJudged) {
		if k.notJudged == "" {
			k.notJudged = cl.id
		}
		return nil
	}
	return err
}

// keep writes c, a child of the Composition of parent whose path within that of
// the keeper is path, and its own children, but for those that wait for the next
// pass. above are the Compositions between the two, the outermost first.
func (k *keeper) keep(ctx context.Context, tx *store.Tx, c *render.Child, path string, parent store.Record, above []render.ObjectRef) error {
	ref := refOf(c.Object)
	isStale := func(o render.ObjectRef) bool { return k.stale[o] }
	if slices.ContainsFunc(k.tree[ref].Reads, isStale) ||
		slices.ContainsFunc(c.Result.References, func(r render.Reference) bool { return k.stale[r.Object] }) {
		k.leave(c)
		return nil
	}
	if !k.direct {
		if err := k.judged(c, path); err != nil {
			return err
		}
	}
	if expr.ContainsUnknown(c.Result.Spec) {
		if len(k.stale) > 0 {
			// Another may give it once it renders again.
			k.leave(c)
			return nil
		}
		if k.direct {
			return nil
		}
		return errorf(CodeInvalidInput, ReasonCallFailed, "it reads a value that another child has not given")
	}
	rec, _, err := childRecord(ctx, tx, c, parent)
	if err != nil {
		return err
	}
	before := rec.Object.Metadata.ResourceVersion
	if !k.kept[ref] {
		k.kept[ref] = true
		if rec, err = writeChild(ctx, tx, c, parent, k.by, k.now); err != nil {
			return err
		}
		if rec.Object.Metadata.ResourceVersion != before {
			k.noteWritten(rec, above)
		}
	}
	if c.Result.Kind.Composition() == nil {
		return nil
	}
	above = append(slices.Clip(above), ref)
	for _, own := range c.Result.ChildOrder() {
		if before == "" {
			// It belongs to a parent that has its UID only now.
			k.leave(own)
			continue
		}
		if err := k.keep(ctx, tx, own, path+"/"+own.ID, rec, above); err != nil {
			return err
		}
	}
	return nil
}

// noteWritten notes that this pass wrote rec, a child within the Compositions above.
func (k *keeper) noteWritten(rec store.Record, above []render.ObjectRef) {
	k.stale[refOf(rec.Object)] = true
	k.wrote = append(k.wrote, rec.Object.Key())
	for i, o := range above {
		if len(k.inner) == i {
			k.inner = append(k.inner, nil)
		}
		if !slices.Contains(k.inner[i], o) {
			k.inner[i] = append(k.inner[i], o)
		}
	}
}

// leave leaves c and its own children to the next pass.
func (k *keeper) leave(c *render.Child) {
	k.stale[refOf(c.Object)] = true
	c.Result.WalkTree(func(ref render.ObjectRef, _ *render.Result) { k.stale[ref] = true })
}

// judged returns errNotJudged unless the child c at path is what the Run at the
// top was judged by.
func (k *keeper) judged(c *render.Child, path string) error {
	frozen, ok := k.contexts[k.prefix+path]
	d, err := contentDigest(refOf(c.Object), c.Result, frozen.Unknown)
	if err != nil {
		return err
	}
	if !ok || d != frozen.Digest || (len(frozen.Unknown) > 0 && !k.sameRoot) {
		// A value that was not known may mix in one of the Composition itself, so
		// then all of that has to be as it was.
		return errNotJudged
	}
	return nil
}

// renderAgain writes the Composition, and those in it of whose children the pass
// wrote one, as they render now, or that they do not render: the deepest first,
// as each derives its status from those in it.
func (k *keeper) renderAgain(ctx context.Context, tx *store.Tx) error {
	for _, refs := range slices.Backward(k.inner) {
		res, err := k.v.env.Render(ctx, k.v.rec)
		if render.Reason(err) != "" {
			break
		}
		if err != nil {
			return err
		}
		all := map[render.ObjectRef]*render.Result{}
		res.WalkTree(func(ref render.ObjectRef, res *render.Result) { all[ref] = res })
		for _, ref := range refs {
			rec, err := tx.Get(ctx, ref.Key())
			if err != nil {
				return err
			}
			if err := all[ref].Write(&rec, k.now); err != nil {
				return err
			}
			if _, err := tx.Update(ctx, rec, nil); err != nil {
				return fmt.Errorf("render %s again: %w", describe(rec), err)
			}
		}
	}
	rec := k.v.rec
	j := k.judge
	if !k.direct && k.v.env.Rights != nil {
		req, err := requestOf(ctx, tx, k.c, k.v.env)
		if err != nil {
			return err
		}
		j = k.v.env.Rights.For(req.Principal, req.Surface)
	}
	before := rec.Object.Metadata.Generation
	if err := k.v.env.Rewrite(ctx, &rec, j, k.now); err != nil {
		return err
	}
	rec, err := tx.Update(ctx, rec, nil)
	if err != nil {
		return fmt.Errorf("render %s again: %w", describe(rec), err)
	}
	return k.c.raised(ctx, tx, rec, before)
}

// Kept is what KeepChildren did.
type Kept struct {
	// Result is the Composition as it renders with its children, or nil when it
	// does not render.
	Result *render.Result
	// Wrote are the children that it wrote.
	Wrote []object.Key
}

// KeepsChildren reports whether rec, of a kind that cat holds, is a Composition
// whose children no Run converges, as none of them has a converge. One that is a
// child itself is left to the Composition that it is in.
func KeepsChildren(rec store.Record, cat *catalog.Catalog) bool {
	k, err := cat.ForObject(rec.Object.APIVersion, rec.Object.Kind)
	return err == nil && k.Composition() != nil && !k.ConvergesChildren() && !render.IsChild(rec)
}

// KeepChildren writes the children of rec, for which KeepsChildren holds, and
// theirs in turn, as rec renders them now, and rec again with what they give it. by
// is the principal that writes, and j, nil on a local kernel, judges the Secrets
// that rec comes to use by it. It leaves a child that reads a value not known yet
// as it is, and all of them when rec does not render.
func KeepChildren(ctx context.Context, tx *store.Tx, env Env, rec store.Record, by principal.Principal, j *rbac.Judge, now time.Time) (Kept, error) {
	var out Kept
	kept := map[render.ObjectRef]bool{}
	for {
		res, err := env.Render(ctx, rec)
		if render.Reason(err) != "" {
			return out, nil
		}
		if err != nil {
			return out, err
		}
		t := &childTree{tree: policy.Tree{}, called: map[render.ObjectRef]bool{}, converges: true}
		if err := t.add(refOf(rec.Object), res, true, nil); err != nil {
			return out, err
		}
		k := &keeper{v: view{env: env, rec: rec, res: res}, direct: true, by: by.String(), judge: j, now: now, kept: kept, stale: map[render.ObjectRef]bool{}, tree: t.tree}
		for _, c := range res.ChildOrder() {
			if err := k.keep(ctx, tx, c, c.ID, rec, nil); err != nil {
				return out, err
			}
		}
		out.Wrote = append(out.Wrote, k.wrote...)
		if len(k.stale) == 0 {
			out.Result = res
			return out, nil
		}
		if err := k.renderAgain(ctx, tx); err != nil {
			return out, err
		}
		if rec, err = tx.Get(ctx, rec.Object.Key()); err != nil {
			return out, err
		}
	}
}

// Raised tells the Run that made the child Run child that rec, the Composition
// it is on, rendered again with what child wrote, which raised its generation
// from before. It returns that Run, or false when none made child on rec.
func Raised(ctx context.Context, tx *store.Tx, child Created, rec store.Record, before int64) (Created, bool, error) {
	name := child.Record.Object.Metadata.Labels[LabelParentRun]
	if name == "" {
		return Created{}, false, nil
	}
	c, err := Get(ctx, tx, name)
	if errors.Is(err, store.ErrNotFound) || (err == nil && c.Spec.Target.UID != rec.Object.Metadata.UID) {
		return Created{}, false, nil
	}
	if err != nil {
		return Created{}, false, err
	}
	return c, true, c.raised(ctx, tx, rec, before)
}

// raised makes the generation of rec, the target of c, the one that c
// converges, when c is a converge under way that converged before, and only it
// raised it since. After any other change of rec it stays: not all children got
// that change, so the next apply converges rec again.
func (c *Created) raised(ctx context.Context, tx *store.Tx, rec store.Record, before int64) error {
	after := rec.Object.Metadata.Generation
	if after == before || c.Status.Generation != before || c.Status.Phase.Final() || c.Lifecycle() != LifecycleConverge {
		return nil
	}
	c.Status.Generation = after
	return c.Save(ctx, tx)
}

// rootContext is the name, in the contexts that a Run on a Composition freezes,
// of the Composition itself.
const rootContext = "."

// keptContexts adds to contexts, for a converge of the Composition root rendered
// as res, what a keeper compares: the content of root, and of each child in its
// tree that has no converge, by its path.
func keptContexts(root object.Object, res *render.Result, contexts map[string]kinds.RunContext) error {
	d, err := contentDigest(refOf(root), res, nil)
	if err != nil {
		return err
	}
	contexts[rootContext] = kinds.RunContext{Digest: d}
	var add func(res *render.Result, prefix string) error
	add = func(res *render.Result, prefix string) error {
		for _, c := range res.Children {
			if c.Result.Kind.Lifecycle().Converge == "" {
				unknown := append(expr.UnknownPaths(c.Result.Spec), c.Pending...)
				slices.Sort(unknown)
				unknown = slices.Compact(unknown)
				d, err := contentDigest(refOf(c.Object), c.Result, unknown)
				if err != nil {
					return err
				}
				contexts[prefix+c.ID] = kinds.RunContext{Digest: d, Unknown: unknown}
			}
			if c.Result.Kind.ConvergesBySteps() {
				// What is below it are its steps, and its own Run writes its children.
				continue
			}
			if err := add(c.Result, prefix+c.ID+"/"); err != nil {
				return err
			}
		}
		return nil
	}
	return add(res, "")
}

// contentDigest returns the digest of what the kernel writes of an object
// rendered as res: its effective spec, without the values at unknown, and its
// labels.
func contentDigest(ref render.ObjectRef, res *render.Result, unknown []string) (string, error) {
	return policy.ContextDigest(ref, "", &render.Result{Spec: res.Spec, Labels: res.Labels}, unknown, nil)
}

// withUID returns the rendering of the child c, just written as rec. That of a
// Composition written for the first time is made again: its own children may
// read the UID that it has only now.
func withUID(ctx context.Context, env Env, c *render.Child, rec store.Record) (*render.Result, error) {
	if c.Object.Metadata.UID != "" || c.Result.Kind.Composition() == nil {
		return c.Result, nil
	}
	res, err := env.Render(ctx, rec)
	if render.Reason(err) != "" {
		return nil, errorf(CodeInvalidInput, ReasonCallFailed, "child %s does not render: %v", c.ID, err)
	}
	return res, err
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

// failCompose fails the Run c on a Composition at the call failed, or
// before any call when failed is empty, with the calls that succeeded and
// those that did not run in its details.
func failCompose(ctx context.Context, tx *store.Tx, c *Created, failed, msg string, now time.Time) error {
	var succeeded []string
	for _, rc := range c.Status.Calls {
		if rc.Phase == kinds.PhaseSucceeded {
			succeeded = append(succeeded, rc.ID)
		}
	}
	return failAfter(ctx, tx, c, failed, msg, succeeded, now)
}

// failAfter is failCompose with the names of the calls that succeeded.
func failAfter(ctx context.Context, tx *store.Tx, c *Created, failed, msg string, succeeded []string, now time.Time) error {
	if err := c.wake(now); err != nil {
		return err
	}
	if err := c.Advance(Failed, "", msg, now); err != nil {
		return err
	}
	details := map[string]any{"succeeded": toAny(succeeded)}
	if failed != "" {
		details["failed"] = failed
	}
	c.Status.Error.Reason = ReasonCallFailed
	c.Status.Error.Details = details
	return c.Save(ctx, tx)
}

// failCall fails c at its call cl for err, when that says what is wrong with the
// call; another err it returns.
func failCall(ctx context.Context, tx *store.Tx, c *Created, cl call, err error, now time.Time) error {
	if e, ok := errors.AsType[*Error](err); ok {
		return failCompose(ctx, tx, c, cl.id, fmt.Sprintf("%s: %s", cl.what(cl.id), e.Message), now)
	}
	return err
}

// failUnrendered fails c, whose target does not render as why says, once each
// of its children has ended. Their outputs may be why, which a child writes while
// it runs: its outcome comes first, as that of any call does.
func failUnrendered(ctx context.Context, tx *store.Tx, c *Created, children map[string]Created, why string, now time.Time) error {
	open := false
	for id, child := range lastTries(children, c.Record.Object.Metadata.Name) {
		noteCall(c, id, child.Created)
		open = open || !child.Status.Phase.Final() || child.Unsettled()
	}
	if open {
		return c.Save(ctx, tx)
	}
	return failCompose(ctx, tx, c, "", why, now)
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

// authorOf returns the principal on whose behalf the Run c writes the children of the
// Composition rec: whoever set the spec of the one at its top last, as for KeepChildren,
// and not whoever caused c, since a Trigger among the children has Runs made with the
// rights of its author. The store may record none, and then it is the principal of c.
func authorOf(ctx context.Context, tx *store.Tx, c Created, rec store.Record) (string, error) {
	top, err := TopParent(ctx, tx, rec)
	if err != nil {
		return "", err
	}
	by, _, ok, err := LastApplier(ctx, tx, top.Object.Key())
	if err != nil || !ok {
		return c.Spec.Principal, err
	}
	return by.String(), nil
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
