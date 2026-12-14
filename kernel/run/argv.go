package run

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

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
	// and Place where it raises its privileges.
	Target string
	Action string
	Place  string
	// Argv is what every Run of the action gives to sudo. Without one, Why
	// says why, partly in the words of the plugin.
	Argv []string
	Why  string
}

// RootActions returns every action that runs with privilege root, of every
// object that has been rendered, sorted by kind and name. It asks their
// plugins, outside any Run, for the programs of those that raise their
// privileges at one of the places here.
func (x *Executor) RootActions(ctx context.Context, here []string) ([]RootAction, error) {
	iv := x.opts.Invoker
	cat := iv.catalog.Load()
	if cat == nil {
		return nil, ErrWorkspaceNotLoaded
	}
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
			if slices.Contains(here, f.Place) {
				f.Argv, f.Why = iv.privilegedArgv(ctx, k.Spec.Owner.Plugin, f.Action, f.object)
			} else {
				f.Why = "it raises its privileges at " + f.Place + ", not on this machine"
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
				rendered, _, err := render.ReadRendered(rec)
				if err != nil {
					return err
				}
				for _, name := range slices.Sorted(maps.Keys(rendered.Actions)) {
					if a := k.Action(name); a == nil || a.Orchestrates || rendered.Actions[name].Traits.Privilege != kinds.PrivilegeRoot {
						continue
					}
					p, err := placeOf(ctx, tx, cat, rec, k)
					if err != nil {
						return err
					}
					out = append(out, rootAction{
						Target: render.SingularOf(k) + "/" + rec.Object.Metadata.Name, Action: name, Place: p.key,
						object: effective(rec),
					})
				}
			}
			if page.Continue == "" {
				return nil
			}
			opts.Continue = page.Continue
		}
	})
	return out, err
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
// runs on o, and returns that or why there is no answer. The instance asked is
// never the one that keeps root.
func (iv *Invoker) privilegedArgv(ctx context.Context, name, action string, o object.Object) (argv []string, why string) {
	inst, err := iv.opts.Plugins.Get(ctx, name)
	if err != nil {
		return nil, "the plugin could not be started: " + err.Error()
	}
	var res plugin.PrivilegedArgvResult
	err = inst.Call(ctx, plugin.MethodPrivilegedArgv, plugin.PrivilegedArgvParams{Action: action, Object: o}, &res)
	if e, ok := errors.AsType[*jsonrpc.Error](err); ok && e.Code == jsonrpc.CodeMethodNotFound {
		return nil, "its plugin does not say which program it runs as root"
	}
	switch {
	case err != nil:
		return nil, "its plugin could not say which program it runs as root: " + err.Error()
	case res.Message != "":
		return nil, res.Message
	case len(res.Argv) == 0:
		return nil, "its plugin names no program"
	}
	return res.Argv, ""
}
