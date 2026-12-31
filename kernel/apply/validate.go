package apply

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/packages"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/schema"
	"github.com/up1x/up1x/kernel/store"
)

const (
	// ReasonValidationFailed refuses an apply whose objects a plugin was
	// to validate and did not: it could not start, it answered with an
	// error, or it did not answer in time.
	ReasonValidationFailed = "ValidationFailed"
	// ReasonValidationStale refuses an apply whose objects changed while
	// their plugins validated them.
	ReasonValidationStale = "ValidationStale"
)

// ValidateFunc asks the plugin named name, outside any Run, whether an
// object of a kind it owns is valid.
type ValidateFunc func(ctx context.Context, name string, p plugin.ValidateParams) (plugin.ValidateResult, error)

// ValidationDetails are the details of an object that its plugin refused:
// the plugin, and what is wrong with the object, by field.
type ValidationDetails struct {
	Target   render.ObjectRef `json:"target"`
	Plugin   string           `json:"plugin"`
	Problems []plugin.Problem `json:"problems"`
}

// validation is an object that an apply writes and that its plugin
// validates.
type validation struct {
	target render.ObjectRef
	plugin string
	params plugin.ValidateParams
	// orchestrates reports an object of a kind with an orchestrating
	// action, and calls are the static calls its plugin named for it.
	orchestrates bool
	calls        []render.StaticCall
}

// same reports whether v and w ask the same plugin the same about the same
// object. Of the metadata only labels and annotations count: its resource
// version and uid change from one transaction to the next.
func (v validation) same(w validation) bool {
	vm, wm := v.params.Object.Metadata, w.params.Object.Metadata
	return v.target == w.target && v.plugin == w.plugin &&
		maps.Equal(vm.Labels, wm.Labels) && maps.Equal(vm.Annotations, wm.Annotations) &&
		reflect.DeepEqual(v.params.Object.Spec, w.params.Object.Spec) && reflect.DeepEqual(v.params.Refs, w.params.Refs)
}

// checker has the plugins validate the objects that an apply writes.
type checker struct {
	cat      *catalog.Catalog
	validate ValidateFunc
	// fresh, when set, reports whether the apply installs the Package p
	// or changes it.
	fresh func(p *packages.Package) bool
}

// first runs dry, the apply as a dry run, in a transaction that it rolls
// back, then asks the plugins about the objects it wrote, outside the
// transaction: starting a plugin writes to the store. It returns what it
// asked, for check, and ctx for the transaction that stores the objects: with the calls
// that the plugins named, and the UIDs of the objects that dry made, which a child
// of a Composition may read.
func (c checker) first(ctx context.Context, st *store.Store, dry func(tx *store.Tx) error) (context.Context, []validation, error) {
	var vs []validation
	uids := map[object.Key]string{}
	err := st.Tx(ctx, func(tx *store.Tx) error {
		if err := dry(tx); err != nil {
			return err
		}
		for _, key := range tx.Written() {
			rec, err := tx.Get(ctx, key)
			if errors.Is(err, store.ErrNotFound) {
				continue
			}
			if err != nil {
				return err
			}
			// st does not show the writes of tx. The UID of an object that it holds is never
			// given again: that object may be gone by the time of the other transaction.
			cur, err := st.Get(ctx, key)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				return err
			}
			if uid := rec.Object.Metadata.UID; err != nil || cur.Object.Metadata.UID != uid {
				uids[key] = uid
			}
		}
		var err error
		if vs, err = c.collect(ctx, tx); err != nil {
			return err
		}
		return errDryRun
	})
	if !errors.Is(err, errDryRun) {
		return nil, nil, err
	}
	if err := c.ask(ctx, vs); err != nil {
		return nil, nil, err
	}
	ctx, err = withNamed(store.WithUIDs(ctx, uids), vs)
	return ctx, vs, err
}

// check refuses, within the transaction tx of st that the apply stores with, an
// object to validate other than those that the plugins validated, unless they
// would be asked about it what they were about the one that st holds: the calls
// that the plugins named since may change its traits alone.
func (c checker) check(ctx context.Context, st *store.Store, tx *store.Tx, validated []validation) error {
	vs, err := c.collect(ctx, tx)
	if err != nil {
		return err
	}
	for _, v := range vs {
		if slices.ContainsFunc(validated, v.same) {
			continue
		}
		// st does not show the writes of tx.
		cur, err := st.Get(ctx, v.target.Key())
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if err == nil {
			was, ok, err := c.validationOf(cur)
			if err != nil {
				return err
			}
			if ok && v.same(was) {
				continue
			}
		}
		return errorf(jsonrpc.CodeConflict, ReasonValidationStale, "objects changed while their plugins validated them; apply again")
	}
	return nil
}

// collect returns what the plugins are asked about the objects that tx
// wrote, in the order of their first change.
func (c checker) collect(ctx context.Context, tx *store.Tx) ([]validation, error) {
	var vs []validation
	for _, key := range tx.Written() {
		rec, err := tx.Get(ctx, key)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if deleting(rec) {
			// Its plugin judges no spec that is going away.
			continue
		}
		v, ok, err := c.validationOf(rec)
		if err != nil {
			return nil, err
		}
		if ok {
			vs = append(vs, v)
		}
	}
	return vs, nil
}

// validationOf returns what the plugin of the kind of rec is asked about
// it, or false when no plugin validates it. An object that waits for the
// outputs of others, or does not render, is not validated: its effective spec
// is not known yet.
func (c checker) validationOf(rec store.Record) (validation, bool, error) {
	k, err := c.cat.ForObject(rec.Object.APIVersion, rec.Object.Kind)
	if err != nil {
		return validation{}, false, err
	}
	name := validates(k)
	if name == "" || render.Waits(rec) {
		return validation{}, false, nil
	}
	if c.fresh != nil && c.fresh(k.Package) {
		// shortcut: the instance that runs knows the Package as it was
		// installed, or not at all, so it does not judge an object of the
		// Package as this apply installs it; the object goes unchecked
		// until an apply after the install changes it.
		return validation{}, false, nil
	}
	rendered, _, err := render.ReadRendered(rec)
	if err != nil {
		return validation{}, false, err
	}
	v := validation{target: refOf(rec.Object), plugin: name, orchestrates: k.Orchestrates(""), params: plugin.ValidateParams{Object: object.Object{
		APIVersion: rec.Object.APIVersion, Kind: rec.Object.Kind, Metadata: rec.Object.Metadata, Spec: rec.Effective,
	}}}
	for _, ref := range rendered.References {
		if ref.Via == render.ViaRefs || ref.Missing {
			continue
		}
		r := plugin.ValidateRef{Path: ref.Path, Object: plugin.ObjectRef{APIVersion: ref.Object.APIVersion, Kind: ref.Object.Kind, Name: ref.Object.Name}}
		if rk, err := c.cat.ForObject(ref.Object.APIVersion, ref.Object.Kind); err == nil && rk.Spec != nil {
			r.Events = rk.Spec.Events
		}
		v.params.Refs = append(v.params.Refs, r)
	}
	return v, true, nil
}

// validates returns the plugin that validates the objects of k: the plugin
// that owns k, when the manifest of its Package lists k among the kinds of
// the plugin, as Kind or as group/Kind. It returns "" for every other kind.
func validates(k *catalog.Kind) string {
	if k.Origin == kinds.OriginKernel || k.Spec == nil || k.Package == nil || k.Package.Spec.Plugin == nil {
		return ""
	}
	owned := k.Package.Spec.Plugin.Roles.Kinds
	if !slices.Contains(owned, k.Names.Kind) && !slices.Contains(owned, k.Name()) {
		return ""
	}
	if k.Spec.Owner.Plugin != k.Package.Name() {
		// The manifest names the kinds of its own plugin only.
		return ""
	}
	return k.Spec.Owner.Plugin
}

// deleting reports whether rec is being deleted, or waits for the Run
// that deletes it.
func deleting(rec store.Record) bool {
	name, _ := rec.Object.Status[run.StatusDeletionRequested].(string)
	return name != "" || rec.Object.Metadata.DeletionTimestamp != nil
}

// ask asks the plugins about the objects of vs, in their order, and
// refuses the apply at the first object that is not valid. A plugin that
// fails to answer refuses it too: an object is never stored unchecked.
func (c checker) ask(ctx context.Context, vs []validation) error {
	for i := range vs {
		v := &vs[i]
		what := v.target.Kind + "/" + v.target.Name
		// Each refusal says which object it is about, as other errors do.
		about := func(e *Error) *Error {
			e.target = v.target.Key()
			return e
		}
		res, err := c.validate(ctx, v.plugin, v.params)
		switch {
		case err != nil:
			return about(errorf(jsonrpc.CodeUnknown, ReasonValidationFailed, "%s: plugin %s did not validate it, so it is not stored: %v", what, v.plugin, err))
		case len(res.Problems) > 0:
			msgs := make([]string, len(res.Problems))
			for i, p := range res.Problems {
				msgs[i] = p.Message
				if p.Field != "" {
					msgs[i] = p.Field + ": " + p.Message
				}
			}
			e := invalid("%s: plugin %s refuses it: %s", what, v.plugin, strings.Join(msgs, "; "))
			for _, p := range res.Problems {
				e.problems = append(e.problems, schema.Problem{Pointer: p.Field, Message: p.Message})
			}
			e.effective = v.params.Object.Spec
			e.Details = ValidationDetails{Target: v.target, Plugin: v.plugin, Problems: res.Problems}
			return about(e)
		case len(res.Calls) > 0 && !v.orchestrates:
			return about(invalid("%s: plugin %s names actions that it may call, but no action of %s orchestrates", what, v.plugin, v.target.Kind))
		case v.orchestrates:
			v.calls = make([]render.StaticCall, len(res.Calls))
			for j, sc := range res.Calls {
				named, err := render.Named(c.cat, render.StaticCall{APIVersion: sc.APIVersion, Kind: sc.Kind, Name: sc.Name, Action: sc.Action, Retry: sc.Retry, TimeoutMs: sc.TimeoutMs, Field: sc.Field}, sc.Target)
				if err != nil {
					return about(invalid("%s: plugin %s names call %d: %v", what, v.plugin, j, err))
				}
				v.calls[j] = named
			}
		}
	}
	return nil
}

// namedCalls are the static calls that the plugins named for the objects
// of an apply, by object, and the digest of the effective spec they were
// named for.
type namedCalls map[object.Key]callsFor

type callsFor struct {
	calls  []render.StaticCall
	digest string
}

type callsKey struct{}

// withNamed returns ctx with the calls that the plugins named in vs, for
// the apply that stores what they validated.
func withNamed(ctx context.Context, vs []validation) (context.Context, error) {
	m := namedCalls{}
	for _, v := range vs {
		if v.calls == nil {
			continue
		}
		d, err := jcs.Digest(v.params.Object.Spec)
		if err != nil {
			return nil, fmt.Errorf("digest the effective spec: %w", err)
		}
		m[v.target.Key()] = callsFor{calls: v.calls, digest: d}
	}
	return context.WithValue(ctx, callsKey{}, m), nil
}

// withCalls gives in the static calls of rec: those that the plugin named
// in this apply, or those it named before, kept in the rendering of rec. Those
// of the children of a Composition that are not stored yet are kept there too.
func withCalls(ctx context.Context, rec store.Record, in *render.Input) error {
	r, ok, err := render.ReadRendered(rec)
	if err != nil {
		return err
	}
	in.Composed = r.Composed
	if m, _ := ctx.Value(callsKey{}).(namedCalls); m != nil {
		if c, ok := m[rec.Object.Key()]; ok {
			in.Calls, in.CallsFor = c.calls, c.digest
			return nil
		}
	}
	if !ok || r.CallsFor == "" {
		return nil
	}
	in.CallsFor = r.CallsFor
	for _, c := range r.Calls {
		in.Calls = append(in.Calls, c.StaticCall)
	}
	return nil
}
