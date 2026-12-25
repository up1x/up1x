package run

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/store"
)

// RootAction is an action of an object that runs with privilege root, and
// the program it runs as root.
type RootAction struct {
	// Target is the object, as <kind>/<name>, Action the name of the action,
	// and Place where it raises its privileges. An object that has not been
	// rendered yet, whose actions are not known, has neither Action nor Place.
	Target string
	Action string
	Place  string
	// Argv is what every Run of the action gives to sudo, in the folder Dir,
	// which is relative to the workspace unless it is absolute. Without one, Why
	// says why, partly in the words of the plugin.
	Argv []string
	Dir  string
	Why  string
}

// notRendered is the Why of an object that has not been rendered yet.
const notRendered = "it has not been rendered yet, so which of its actions run as root is not known"

// RootActions returns every action that runs with privilege root, of every
// object of an installed kind, sorted by kind and name. It asks their
// plugins, outside any Run, for the programs of those that raise their
// privileges at one of the places here. A plugin has ArgvTimeout for each
// answer, and all of them, with their starts, have ArgvTotal together, so
// that plugins that do not answer hold the caller up for no longer.
func (x *Executor) RootActions(ctx context.Context, here []string) ([]RootAction, error) {
	iv := x.opts.Invoker
	cat := iv.catalog.Load()
	if cat == nil {
		return nil, ErrWorkspaceNotLoaded
	}
	// ctx alone bounds reading the store, so that every action is listed.
	ask, cancel := context.WithTimeout(ctx, x.opts.ArgvTotal)
	defer cancel()
	spent := fmt.Sprintf("plugins get %s in all to say which programs they run as root, and that time ran out before its plugin answered", x.opts.ArgvTotal)
	var out []RootAction
	for _, k := range cat.Kinds() {
		if k.Spec == nil || k.Abstract() || k.Composition() != nil || k.Spec.Owner.Plugin == "" {
			continue
		}
		found, err := iv.rootActionsOf(ctx, cat, k)
		if err != nil {
			return nil, err
		}
		for _, f := range found {
			switch {
			case f.Why != "":
			case !slices.Contains(here, f.Place):
				f.Why = "it raises its privileges at " + f.Place + ", not on this machine"
			case ask.Err() != nil:
				f.Why = spent
			default:
				f.Argv, f.Dir, f.Why = iv.privilegedArgv(ask, x.opts.ArgvTimeout, k.Spec.Owner.Plugin, f.Action, f.object)
				if f.Argv == nil && ask.Err() != nil {
					f.Why = spent
				}
			}
			out = append(out, f.RootAction)
		}
	}
	return out, nil
}

// rootAction is a RootAction with its object, whose spec is the effective
// one.
type rootAction struct {
	RootAction
	object object.Object
}

func (iv *Invoker) rootActionsOf(ctx context.Context, cat *catalog.Catalog, k *catalog.Kind) ([]rootAction, error) {
	var out []rootAction
	opts := store.ListOptions{APIVersion: k.APIVersion(), Kind: k.Names.Kind}
	err := iv.opts.Store.Tx(ctx, func(tx *store.Tx) error {
		for {
			page, err := tx.List(ctx, opts)
			if err != nil {
				return fmt.Errorf("list objects of kind %s: %w", k.Name(), err)
			}
			for _, rec := range page.Items {
				found, err := rootActionsOfObject(ctx, tx, cat, k, rec)
				if err != nil {
					return err
				}
				out = append(out, found...)
			}
			if page.Continue == "" {
				return nil
			}
			opts.Continue = page.Continue
		}
	})
	return out, err
}

// rootActionsOfObject returns the actions with privilege root of rec, an
// object of kind k, or, when it has not been rendered yet and k has actions,
// one entry that says so.
func rootActionsOfObject(ctx context.Context, tx *store.Tx, cat *catalog.Catalog, k *catalog.Kind, rec store.Record) ([]rootAction, error) {
	target := render.SingularOf(k) + "/" + rec.Object.Metadata.Name
	rendered, ok, err := render.ReadRendered(rec)
	switch {
	case err != nil:
		return nil, err
	case !ok && slices.ContainsFunc(k.Spec.Actions, func(a kinds.Action) bool { return !a.Orchestrates }):
		return []rootAction{{Target: target, Why: notRendered}}, nil
	}
	var out []rootAction
	for _, name := range slices.Sorted(maps.Keys(rendered.Actions)) {
		if a := k.Action(name); a == nil || a.Orchestrates || rendered.Actions[name].Traits.Privilege != kinds.PrivilegeRoot {
			continue
		}
		p, err := placeOf(ctx, tx, cat, rec, k)
		if err != nil {
			return nil, err
		}
		out = append(out, rootAction{Target: target, Action: name, Place: p.key, object: effective(rec)})
	}
	return out, nil
}

// effective returns the object of rec as plugins get it, with its effective
// spec.
func effective(rec store.Record) object.Object {
	return object.Object{
		APIVersion: rec.Object.APIVersion, Kind: rec.Object.Kind,
		Metadata: rec.Object.Metadata, Spec: rec.Effective, Status: rec.Object.Status,
	}
}

// privilegedArgv asks the plugin named name what action gives to sudo when it
// runs on o, and in which folder, and returns that or why there is no answer. The answer takes at
// most timeout; starting the plugin is bounded by ctx alone. The instance
// asked is never the one that keeps root.
func (iv *Invoker) privilegedArgv(ctx context.Context, timeout time.Duration, name, action string, o object.Object) (argv []string, dir, why string) {
	inst, err := iv.opts.Plugins.Get(ctx, name)
	if err != nil {
		return nil, "", "the plugin could not be started: " + err.Error()
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var res plugin.PrivilegedArgvResult
	err = inst.Call(ctx, plugin.MethodPrivilegedArgv, plugin.PrivilegedArgvParams{Action: action, Object: o}, &res)
	if e, ok := errors.AsType[*jsonrpc.Error](err); ok && e.Code == jsonrpc.CodeMethodNotFound {
		return nil, "", "its plugin does not say which program it runs as root"
	}
	switch {
	case err != nil && ctx.Err() != nil:
		return nil, "", fmt.Sprintf("its plugin did not say within %s which program it runs as root", timeout)
	case err != nil:
		return nil, "", "its plugin could not say which program it runs as root: " + err.Error()
	case res.Message != "":
		return nil, "", res.Message
	case len(res.Argv) == 0:
		return nil, "", "its plugin names no program"
	}
	return res.Argv, res.Dir, ""
}
