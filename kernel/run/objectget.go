package run

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/rbac"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/store"
)

// ReasonObjectNotReferenced refuses object/get of an object that is neither
// the target of the Run nor one the target refers to directly.
const ReasonObjectNotReferenced = "ObjectNotReferenced"

// getObject answers object/get. Within a Run it gives the target, or an
// object the target refers to directly through a field with x-up1x-ref, a
// slot included, as its last rendering found it, with its effective spec.
// What that object refers to in turn is not given. Within a Run or outside
// one, it gives an object of a kind the plugin owns.
func (iv *Invoker) getObject(ctx context.Context, inst *plugin.Instance, p plugin.ObjectGetParams) (any, error) {
	want := p.Object
	if want.Namespace == "" {
		want.Namespace = object.DefaultNamespace
	}
	if p.RunToken == "" {
		return iv.getOwned(ctx, inst, want)
	}
	b, err := iv.binding(inst, p.RunToken)
	if err != nil {
		return nil, err
	}
	out, found, isRef, err := iv.referenced(ctx, b, want)
	if err != nil {
		return nil, fmt.Errorf("object/get of run %s: %w", b.run, err)
	}
	// A reference that names another object now than the one the target
	// was rendered with stays refused, even of a kind the plugin owns.
	if !found && !isRef && iv.owns(inst, want.APIVersion, want.Kind) {
		return iv.getOwned(ctx, inst, want)
	}
	if !found {
		return nil, jsonrpc.NewError(jsonrpc.CodeDenied, ReasonObjectNotReferenced,
			fmt.Sprintf("%s %s is neither the target of run %s nor an object it refers to directly", want.Kind, want.Name, b.run))
	}
	return plugin.ObjectGetResult{Object: out}, nil
}

// referenced returns want when it is the target of the Run of b or an
// object the target refers to directly, with its effective spec, and
// whether the target refers to want at all, as the object it was rendered
// with or not.
func (iv *Invoker) referenced(ctx context.Context, b *binding, want plugin.ObjectRef) (object.Object, bool, bool, error) {
	var out object.Object
	var found, isRef bool
	err := iv.opts.Store.Tx(ctx, func(tx *store.Tx) error {
		tg := b.target.rec
		key := tg.Object.Key()
		cur, err := tx.Get(ctx, key)
		if err != nil {
			return err
		}
		if cur.Object.Metadata.UID != tg.Object.Metadata.UID {
			return fmt.Errorf("the target of run %s is another object now", b.run)
		}
		if same(key, want) {
			out, found = effective(cur), true
			return nil
		}
		rendered, _, err := render.ReadRendered(cur)
		if err != nil {
			return err
		}
		for _, ref := range rendered.References {
			if (ref.Via != render.ViaRef && ref.Via != render.ViaSlot) || !same(ref.Object.Key(), want) {
				continue
			}
			isRef = true
			if ref.Missing {
				return nil
			}
			rec, err := tx.Get(ctx, ref.Object.Key())
			if errors.Is(err, store.ErrNotFound) {
				return nil
			}
			if err != nil {
				return err
			}
			if ref.UID == "" || rec.Object.Metadata.UID == ref.UID {
				out, found = effective(rec), true
			}
			return nil
		}
		return nil
	})
	return out, found, isRef, err
}

// same reports whether key names the object that ref names.
func same(key object.Key, ref plugin.ObjectRef) bool {
	return key.APIVersion == ref.APIVersion && key.Kind == ref.Kind && key.Namespace == ref.Namespace && key.Name == ref.Name
}

// ownedKind returns the kind apiVersion and kind name, which the plugin of
// inst must own, or the error to refuse with.
func (iv *Invoker) ownedKind(inst *plugin.Instance, apiVersion, kind string) (*catalog.Kind, error) {
	cat := iv.catalog.Load()
	if cat == nil {
		return nil, jsonrpc.NewError(jsonrpc.CodeWaiting, ConditionWorkspaceNotLoaded, ErrWorkspaceNotLoaded.Error())
	}
	k, err := cat.ForObject(apiVersion, kind)
	if err != nil || !rbac.PluginMay(inst.Plugin(), k) {
		return nil, jsonrpc.NewError(jsonrpc.CodeDenied, ReasonNotOwner,
			fmt.Sprintf("plugin %s does not own kind %s", inst.Plugin(), kind))
	}
	return k, nil
}

// owns reports whether the plugin of inst owns the kind apiVersion and kind.
func (iv *Invoker) owns(inst *plugin.Instance, apiVersion, kind string) bool {
	_, err := iv.ownedKind(inst, apiVersion, kind)
	return err == nil
}

// getOwned answers object/get of want, an object of a kind the plugin of
// inst owns, with its effective spec and its status.
func (iv *Invoker) getOwned(ctx context.Context, inst *plugin.Instance, want plugin.ObjectRef) (any, error) {
	if _, err := iv.ownedKind(inst, want.APIVersion, want.Kind); err != nil {
		return nil, err
	}
	rec, err := iv.opts.Store.Get(ctx, object.Key{APIVersion: want.APIVersion, Kind: want.Kind, Namespace: want.Namespace, Name: want.Name})
	if errors.Is(err, store.ErrNotFound) {
		return nil, jsonrpc.NewError(jsonrpc.CodeNotFound, "NotFound", fmt.Sprintf("%s/%s not found", want.Kind, want.Name))
	}
	if err != nil {
		return nil, fmt.Errorf("object/get of %s %s: %w", want.Kind, want.Name, err)
	}
	return plugin.ObjectGetResult{Object: effective(rec)}, nil
}

// The bounds of a page of object/list.
const (
	defaultListLimit = 500
	maxListLimit     = 1000
)

// listObjects answers object/list: a page of the objects of a kind the
// plugin owns, with their effective specs.
func (iv *Invoker) listObjects(ctx context.Context, inst *plugin.Instance, p plugin.ObjectListParams) (any, error) {
	if p.RunToken != "" {
		if _, err := iv.binding(inst, p.RunToken); err != nil {
			return nil, err
		}
	}
	k, err := iv.ownedKind(inst, p.APIVersion, p.Kind)
	if err != nil {
		return nil, err
	}
	return iv.listPage(ctx, k, p.Limit, p.Continue)
}

// listPage returns a page of at most limit objects of k, after the page of
// cont.
func (iv *Invoker) listPage(ctx context.Context, k *catalog.Kind, limit int, cont string) (any, error) {
	if limit <= 0 {
		limit = defaultListLimit
	}
	page, err := iv.opts.Store.List(ctx, store.ListOptions{APIVersion: k.APIVersion(), Kind: k.Names.Kind, Limit: min(limit, maxListLimit), Continue: cont})
	if errors.Is(err, store.ErrInvalid) {
		return nil, jsonrpc.NewError(jsonrpc.CodeInvalidParams, "InvalidParams", err.Error())
	}
	if err != nil {
		return nil, fmt.Errorf("object/list of %s: %w", k.Name(), err)
	}
	out := plugin.ObjectListResult{Items: []object.Object{}, Continue: page.Continue, ResourceVersion: page.ResourceVersion}
	for _, rec := range page.Items {
		out.Items = append(out.Items, effective(rec))
	}
	return out, nil
}

// objectWait is how long object/watch waits for a change; it stays below
// the timeout of a call of a plugin.
const objectWait = 20 * time.Second

// watchObjects answers object/watch: the next change of an object of a
// kind the plugin owns after the resourceVersion of p, or none once
// objectWait passed.
func (iv *Invoker) watchObjects(ctx context.Context, inst *plugin.Instance, p plugin.ObjectWatchParams) (any, error) {
	if p.RunToken != "" {
		if _, err := iv.binding(inst, p.RunToken); err != nil {
			return nil, err
		}
	}
	k, err := iv.ownedKind(inst, p.APIVersion, p.Kind)
	if err != nil {
		return nil, err
	}
	// A plugin that watches is busy, so it is not stopped as idle.
	defer inst.Hold()()
	rv := p.ResourceVersion
	if rv == "" {
		page, err := iv.opts.Store.List(ctx, store.ListOptions{APIVersion: k.APIVersion(), Kind: k.Names.Kind, Limit: 1})
		if err != nil {
			return nil, fmt.Errorf("object/watch of %s: %w", k.Name(), err)
		}
		rv = page.ResourceVersion
	}
	wctx, cancel := context.WithTimeout(ctx, objectWait)
	defer cancel()
	out := plugin.ObjectWatchResult{Events: []plugin.ObjectEvent{}}
	for c, err := range iv.opts.Store.Watch(wctx, rv) {
		switch {
		case errors.Is(err, store.ErrCompacted):
			return nil, jsonrpc.NewError(jsonrpc.CodeExpired, "Compacted", "the changes after resourceVersion "+rv+" are no longer kept; list the objects again")
		case errors.Is(err, store.ErrInvalid):
			return nil, jsonrpc.NewError(jsonrpc.CodeInvalidParams, "InvalidParams", err.Error())
		case err != nil && wctx.Err() != nil && ctx.Err() == nil:
			// The wait ended without a change.
		case err != nil:
			return nil, fmt.Errorf("object/watch of %s: %w", k.Name(), err)
		}
		if err != nil {
			break
		}
		rv = c.ResourceVersion
		if c.Key.APIVersion != k.APIVersion() || c.Key.Kind != k.Names.Kind {
			continue
		}
		ev, err := iv.objectEvent(ctx, c)
		if err != nil {
			return nil, err
		}
		// shortcut: one change per answer; send more at once when a plugin watches many objects.
		out.Events = append(out.Events, ev)
		break
	}
	out.ResourceVersion = rv
	return out, nil
}

// objectEvent returns the change c of an object as object/watch gives it.
func (iv *Invoker) objectEvent(ctx context.Context, c store.Change) (plugin.ObjectEvent, error) {
	gone := plugin.ObjectEvent{Type: string(store.Deleted), Object: object.Object{
		APIVersion: c.Key.APIVersion, Kind: c.Key.Kind,
		Metadata: object.Meta{Name: c.Key.Name, Namespace: c.Key.Namespace, UID: c.UID, ResourceVersion: c.ResourceVersion},
	}}
	if c.Type == store.Deleted {
		return gone, nil
	}
	rec, err := iv.opts.Store.Get(ctx, c.Key)
	if errors.Is(err, store.ErrNotFound) || (err == nil && rec.Object.Metadata.UID != c.UID) {
		return gone, nil
	}
	if err != nil {
		return plugin.ObjectEvent{}, fmt.Errorf("object/watch: read %s %s: %w", c.Key.Kind, c.Key.Name, err)
	}
	return plugin.ObjectEvent{Type: string(c.Type), Object: effective(rec)}, nil
}
