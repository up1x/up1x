package run

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/store"
)

// callee is an object whose action a Run runs: its target, or what that calls,
// to any depth.
type callee struct {
	ref    render.ObjectRef
	env    Env
	res    *render.Result
	action string
	// rec is its record or, for a child of a Composition that is not stored
	// yet, that of the Composition, which then keeps its calls.
	rec    store.Record
	stored bool
}

// calledAction is an action of an object: one object may be called with several, of
// which only some orchestrate.
type calledAction struct {
	ref    render.ObjectRef
	action string
}

func (a callee) key() calledAction { return calledAction{a.ref, a.action} }

// targetOf returns the target of c, which v holds, as a callee.
func targetOf(c Created, v view) callee {
	return callee{ref: refOf(v.rec.Object), env: v.env, res: v.res, action: c.Spec.Action, rec: v.rec, stored: true}
}

// unnamed reports whether the plugin of a, an orchestrator, has not named its
// calls for its effective spec.
func (a callee) unnamed() bool {
	return a.res.Actions[a.action].CallsUnknown && a.res.Kind.Composition() == nil && a.res.CallsFor == ""
}

// calls returns what the action of a calls, when the calls of an orchestrator
// among it are not known. What does not exist or render is left out: its own Run
// says so.
func (a callee) calls(ctx context.Context, tx *store.Tx) ([]callee, error) {
	if !a.res.Actions[a.action].CallsUnknown {
		return nil, nil
	}
	if comp := a.res.Kind.Composition(); comp != nil && !a.res.Kind.Orchestrates(a.action) {
		return a.composed(ctx, tx, comp.Actions[a.action].Calls)
	}
	var out []callee
	for _, c := range a.res.CallsOf(a.action) {
		if c.Name == "" {
			continue
		}
		ref := render.ObjectRef{APIVersion: c.APIVersion, Kind: c.Kind, Name: c.Name}
		rec, err := tx.Get(ctx, ref.Key())
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		env := a.env.on(rec.Object.Metadata.UID)
		if res, err := env.Render(ctx, rec); err == nil {
			out = append(out, callee{ref: ref, env: env, res: res, action: c.Action, rec: rec, stored: true})
		}
	}
	return out, nil
}

// composed is calls of the calls of an action of the Composition a.
func (a callee) composed(ctx context.Context, tx *store.Tx, calls []*catalog.ComposedCall) ([]callee, error) {
	var out []callee
	for _, cc := range calls {
		if cc.Child == nil {
			var c call
			if err := otherCall(ctx, tx, a.env, a.res, cc, &c); err != nil {
				return nil, err
			}
			if c.missing == "" {
				out = append(out, callee{ref: refOf(c.rec.Object), env: a.env.on(c.rec.Object.Metadata.UID), res: c.res, action: c.action, rec: c.rec, stored: true})
			}
			continue
		}
		child := a.res.ChildByID(cc.Child.ID)
		if child == nil {
			continue
		}
		rec, ok, err := childRecord(ctx, tx, child, a.rec)
		if err != nil {
			return nil, err
		}
		if !ok {
			if child.Result.Kind.Composition() != nil {
				// shortcut: nothing keeps the calls of its children, which are
				// asked for as their own Runs are judged; keep them in the entry
				// of a child too once that makes the Run above it Stale.
				continue
			}
			rec = a.rec
		}
		out = append(out, callee{ref: refOf(child.Object), env: a.env, res: child.Result, action: cc.Action, rec: rec, stored: ok})
	}
	return out, nil
}

// find returns the first of a and what it calls, to any depth, for which match
// holds, or nil. seen holds those it looked at.
func (a callee) find(ctx context.Context, tx *store.Tx, seen map[calledAction]bool, match func(callee) bool) (*callee, error) {
	if seen[a.key()] {
		return nil, nil
	}
	seen[a.key()] = true
	if match(a) {
		return &a, nil
	}
	next, err := a.calls(ctx, tx)
	if err != nil {
		return nil, err
	}
	for _, c := range next {
		if found, err := c.find(ctx, tx, seen, match); err != nil || found != nil {
			return found, err
		}
	}
	return nil, nil
}

// store writes what the actions of a, and before it of what it calls, are now
// that more calls are known. seen holds those it wrote.
func (a callee) store(ctx context.Context, tx *store.Tx, seen map[calledAction]bool, now time.Time) error {
	if seen[a.key()] {
		return nil
	}
	seen[a.key()] = true
	next, err := a.calls(ctx, tx)
	if err != nil {
		return err
	}
	for _, c := range next {
		if err := c.store(ctx, tx, seen, now); err != nil {
			return err
		}
	}
	if !a.stored {
		return nil
	}
	// Another action of the same object may have written it since.
	rec, err := tx.Get(ctx, a.ref.Key())
	if err != nil {
		return err
	}
	rendered, _, err := render.ReadRendered(rec)
	if err != nil {
		return err
	}
	res, err := a.env.Render(ctx, rec)
	if err != nil {
		return nil //nolint:nilerr // its own Run says that it does not render
	}
	was, is := rendered.Actions[a.action], res.Actions[a.action]
	if was.CallsUnknown == is.CallsUnknown && reflect.DeepEqual(was.Traits, is.Traits) {
		return nil
	}
	return write(ctx, tx, a.env, rec, res, now)
}

// write stores res as the rendering of rec, unless rec is a child that its
// Composition gives another spec since: its converge, or a Run on it, writes that.
func write(ctx context.Context, tx *store.Tx, env Env, rec store.Record, res *render.Result, now time.Time) error {
	if render.IsChild(rec) {
		was, err := jcs.Digest(rec.Effective)
		if err != nil {
			return err
		}
		if is, err := jcs.Digest(res.Spec); err != nil || was != is {
			return err
		}
	} else if env.Overlays != nil {
		var err error
		if rec.OverlayWriters, err = env.Overlays(ctx, rec); err != nil {
			return err
		}
	}
	if err := res.Write(&rec, now); err != nil {
		return err
	}
	if _, err := tx.Update(ctx, rec, nil); err != nil {
		return fmt.Errorf("keep the calls of %s %s: %w", rec.Object.Kind, rec.Object.Metadata.Name, err)
	}
	return nil
}

// learnCalls asks the plugins of the orchestrators that the Pending Run named
// name, not judged yet, runs, itself or through what it calls, for their calls when the
// kernel does not know them for their effective specs, such as for an object
// that waited for the outputs of others or that the apply that installed
// its Package stored. It keeps them with those objects, and the digest and the
// traits of the Run then cover them: asked for only as a child Run is judged,
// they would change those of the Runs above it. A plugin that refuses one of the
// objects fails the Run.
func (x *Executor) learnCalls(ctx context.Context, name string) error {
	asked := map[calledAction]bool{}
	for {
		var ask *callee
		err := x.opts.Store.Tx(ctx, func(tx *store.Tx) error {
			c, v, ok, err := x.unjudged(ctx, tx, name)
			if err != nil || !ok || !v.res.Actions[c.Spec.Action].CallsUnknown {
				return err
			}
			ask, err = targetOf(c, v).find(ctx, tx, map[calledAction]bool{}, func(a callee) bool { return a.unnamed() && !asked[a.key()] })
			if err != nil || ask != nil {
				return err
			}
			return x.storeCalls(ctx, tx, &c, v)
		})
		if err != nil || ask == nil {
			return err
		}
		asked[ask.key()] = true
		owner, params := ask.res.Kind.Spec.Owner.Plugin, validateParams(*ask)
		res, err := x.opts.Invoker.Validate(ctx, owner, params)
		if err != nil {
			return fmt.Errorf("ask plugin %s for the calls of %s %s: %w", owner, params.Object.Kind, params.Object.Metadata.Name, err)
		}
		if err := x.opts.Store.Tx(ctx, func(tx *store.Tx) error { return x.keepCalls(ctx, tx, name, *ask, res) }); err != nil {
			return err
		}
	}
}

// unjudged returns the Run named name and its view, and whether it is one of an
// orchestrator or on a Composition that waits to be judged and is what it was
// made as.
func (x *Executor) unjudged(ctx context.Context, tx *store.Tx, name string) (Created, view, bool, error) {
	c, err := Get(ctx, tx, name)
	if err != nil {
		return c, view{}, false, err
	}
	if s := StateOf(c.Status); s.Phase != kinds.PhasePending || s.Condition != "" || (!c.Status.Orchestrator && !c.Status.Composition) {
		return c, view{}, false, nil
	}
	v, err := x.look(ctx, tx, c)
	return c, v, err == nil && v.res != nil && v.changed == "", err
}

// validateParams returns what object/validate asks about a.
func validateParams(a callee) plugin.ValidateParams {
	obj := a.rec.Object
	if !a.stored {
		obj = object.Object{Metadata: object.Meta{Name: a.ref.Name, Namespace: obj.Metadata.Namespace}}
	}
	p := plugin.ValidateParams{Object: object.Object{APIVersion: a.ref.APIVersion, Kind: a.ref.Kind, Metadata: obj.Metadata, Spec: a.res.Spec}}
	for _, ref := range a.res.References {
		if ref.Via == render.ViaRefs || ref.Missing {
			continue
		}
		r := plugin.ValidateRef{Path: ref.Path, Object: plugin.ObjectRef{APIVersion: ref.Object.APIVersion, Kind: ref.Object.Kind, Name: ref.Object.Name}}
		if k, err := a.env.Catalog.ForObject(ref.Object.APIVersion, ref.Object.Kind); err == nil && k.Spec != nil {
			r.Events = k.Spec.Events
		}
		p.Refs = append(p.Refs, r)
	}
	return p
}

// keepCalls writes the calls that res names for asked, which the Run named name
// runs, into its record, and the digest that covers them into the Run,
// unless either changed meanwhile.
func (x *Executor) keepCalls(ctx context.Context, tx *store.Tx, name string, asked callee, res plugin.ValidateResult) error {
	now := x.opts.Now()
	c, v, ok, err := x.unjudged(ctx, tx, name)
	if err != nil || !ok {
		return err
	}
	at, err := targetOf(c, v).find(ctx, tx, map[calledAction]bool{}, func(a callee) bool { return a.ref == asked.ref && a.unnamed() })
	if err != nil || at == nil {
		return err
	}
	digest, err := jcs.Digest(at.res.Spec)
	if err != nil {
		return err
	}
	if want, _ := jcs.Digest(asked.res.Spec); want != digest {
		// The spec changed while the plugin answered, so the calls of the new one stay
		// unknown: its own Run asks for them.
		return nil
	}
	what := "the target"
	if at.ref != refOf(v.rec.Object) {
		what = fmt.Sprintf("%s %s", at.ref.Kind, at.ref.Name)
	}
	if len(res.Problems) > 0 {
		msgs := make([]string, len(res.Problems))
		for i, p := range res.Problems {
			msgs[i] = strings.TrimPrefix(p.Field+": "+p.Message, ": ")
		}
		if err := c.Advance(SpecInvalid, "", "the plugin refuses "+what+": "+strings.Join(msgs, "; "), now); err != nil {
			return err
		}
		return c.Save(ctx, tx)
	}
	calls := make([]render.Call, len(res.Calls))
	for i, sc := range res.Calls {
		named, err := render.Named(at.env.Catalog, render.StaticCall{APIVersion: sc.APIVersion, Kind: sc.Kind, Name: sc.Name, Action: sc.Action, Retry: sc.Retry, TimeoutMs: sc.TimeoutMs, Field: sc.Field}, sc.Target)
		if err != nil {
			return failInvalid(ctx, tx, &c, what, fmt.Errorf("call %d: %w", i, err), now)
		}
		calls[i] = render.Call{StaticCall: named}
	}
	if err := at.keep(ctx, tx, calls, digest, now); err != nil {
		if render.Reason(err) == "" {
			return err
		}
		return failInvalid(ctx, tx, &c, what, err, now)
	}
	if v, err = x.look(ctx, tx, c); err != nil {
		return err
	}
	if v.res == nil {
		return failInvalid(ctx, tx, &c, what, errors.New(v.changed), now)
	}
	return x.storeCalls(ctx, tx, &c, v)
}

// keep writes calls, which its plugin named for its effective spec with digest,
// into the record of a, or of the Composition that renders a, which is not stored
// yet. An error about the object has a render.Reason.
func (a callee) keep(ctx context.Context, tx *store.Tx, calls []render.Call, digest string, now time.Time) error {
	rendered, _, err := render.ReadRendered(a.rec)
	if err != nil {
		return err
	}
	if a.stored {
		rendered.Calls, rendered.CallsFor = calls, digest
	} else if i := slices.IndexFunc(rendered.Composed, func(e render.ChildEntry) bool { return e.Object == a.ref }); i >= 0 {
		named := make([]render.StaticCall, len(calls))
		for j, c := range calls {
			named[j] = c.StaticCall
		}
		rendered.Composed[i].Calls, rendered.Composed[i].CallsFor = named, digest
	}
	rec := a.rec
	if rec.Rendered, err = toMap(rendered); err != nil {
		return err
	}
	if !a.stored || render.IsChild(rec) {
		// A child is rendered by its parent, with what the store holds of it.
		if rec, err = tx.Update(ctx, rec, nil); err != nil {
			return fmt.Errorf("keep the calls of %s %s: %w", a.ref.Kind, a.ref.Name, err)
		}
	}
	// Rendered again, it resolves the calls it now has.
	res, err := a.env.Render(ctx, rec)
	if err != nil {
		return err
	}
	return write(ctx, tx, a.env, rec, res, now)
}

// storeCalls writes what the actions of the target of c, which v holds, and of
// what it calls are now, and the digest and the traits that c then has.
func (x *Executor) storeCalls(ctx context.Context, tx *store.Tx, c *Created, v view) error {
	now := x.opts.Now()
	if err := targetOf(*c, v).store(ctx, tx, map[calledAction]bool{}, now); err != nil {
		return err
	}
	v, err := x.look(ctx, tx, *c)
	if err != nil {
		return err
	}
	if v.digest == "" {
		return stale(ctx, tx, c, v, now)
	}
	if v.digest == c.Status.Digest {
		return nil
	}
	c.Status.Digest, c.Status.Traits = v.digest, v.subject.Traits
	return c.Save(ctx, tx)
}

// failInvalid fails the Pending Run c, as what it runs does not render with err.
func failInvalid(ctx context.Context, tx *store.Tx, c *Created, what string, err error, now time.Time) error {
	if aerr := c.Advance(SpecInvalid, "", what+" does not render with its calls: "+err.Error(), now); aerr != nil {
		return aerr
	}
	return c.Save(ctx, tx)
}
