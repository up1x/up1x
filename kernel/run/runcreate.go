package run

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/store"
)

// Reasons with which run/create refuses a Run.
const (
	// ReasonMissingPermission: the plugin does not hold runs:create for
	// the kind of the target.
	ReasonMissingPermission = "MissingPermission"
	// ReasonConvergePending: a controller asks for a Run on an object whose
	// converge of its generation has not ended yet.
	ReasonConvergePending = "ConvergePending"
	// ReasonNoApplier: the store records no one who set the spec of the
	// object of onBehalfOf.
	ReasonNoApplier = "NoApplier"
	// ReasonEventNotSupported: run/create got an event, which it does not
	// take yet.
	ReasonEventNotSupported = "EventNotSupported"
)

// LabelController holds, for a Run that a plugin created outside a Run and
// without an event, the hash of its target, action and onBehalfOf: while
// one such Run has not ended, run/create returns it again.
const LabelController = "up1x.dev/controller"

// permissionRunsCreate starts the permission to create Runs on a kind.
const permissionRunsCreate = "runs:create:"

// createRun answers run/create: it makes the Run the plugin asks for, as a
// child of the Run of its runToken or, without one, on behalf of an object
// of a kind the plugin owns, and hands it to the Executor.
func (iv *Invoker) createRun(ctx context.Context, inst *plugin.Instance, p plugin.RunCreateParams) (any, error) {
	var parent *binding
	if p.RunToken != "" {
		b, err := iv.binding(inst, p.RunToken)
		if err != nil {
			return nil, err
		}
		parent = b
	} else if p.OnBehalfOf == "" {
		return nil, jsonrpc.NewError(jsonrpc.CodeInvalidParams, "InvalidParams", "run/create outside a Run needs onBehalfOf")
	}
	if p.Event != "" {
		// The kernel cannot check yet that the event happened and that the
		// principal sees it, so a plugin would choose the surface itself.
		return nil, jsonrpc.NewError(jsonrpc.CodeInvalidParams, ReasonEventNotSupported, "run/create does not take an event yet")
	}
	cat := iv.catalog.Load()
	if cat == nil {
		return nil, jsonrpc.NewError(jsonrpc.CodeWaiting, ConditionWorkspaceNotLoaded, ErrWorkspaceNotLoaded.Error())
	}
	if iv.opts.Env == nil {
		return nil, jsonrpc.NewError(jsonrpc.CodeInternalError, "NotSupported", "this kernel creates no Runs for plugins")
	}
	k, err := cat.ForObject(p.Target.APIVersion, p.Target.Kind)
	if err != nil {
		return nil, jsonrpc.NewError(jsonrpc.CodeNotFound, "NotFound", err.Error())
	}
	perms := inst.Spec().Permissions
	if !slices.Contains(perms, permissionRunsCreate+"*") && !slices.Contains(perms, permissionRunsCreate+k.Group+"/"+k.Names.Kind) {
		return nil, jsonrpc.NewError(jsonrpc.CodeDenied, ReasonMissingPermission,
			fmt.Sprintf("plugin %s does not hold %s%s/%s", inst.Plugin(), permissionRunsCreate, k.Group, k.Names.Kind))
	}
	var behalf object.Key
	if p.OnBehalfOf != "" {
		if behalf, err = ownedObject(cat, inst.Plugin(), p.OnBehalfOf); err != nil {
			return nil, err
		}
	}
	var created Created
	err = iv.opts.Store.Tx(ctx, func(tx *store.Tx) error {
		var err error
		created, err = iv.createIn(ctx, tx, inst, parent, k, behalf, p)
		return err
	})
	if err != nil {
		return nil, createError(err)
	}
	if !created.Existing && iv.opts.Submit != nil {
		iv.opts.Submit(created.Record.Object.Metadata.Name)
	}
	return plugin.RunCreateResult{Run: created.Record.Object, Existing: created.Existing}, nil
}

// ownedObject returns the key of the object that ref, <kind>/<name>, names,
// whose kind the plugin owner must own.
func ownedObject(cat *catalog.Catalog, owner, ref string) (object.Key, error) {
	kindName, name, ok := strings.Cut(ref, "/")
	if !ok || name == "" {
		return object.Key{}, jsonrpc.NewError(jsonrpc.CodeInvalidParams, "InvalidParams", "onBehalfOf is <kind>/<name>, not "+ref)
	}
	k, err := render.KindNamed(cat, kindName)
	if err != nil {
		return object.Key{}, jsonrpc.NewError(jsonrpc.CodeNotFound, "NotFound", err.Error())
	}
	if k.Spec == nil || k.Spec.Owner.Plugin != owner {
		return object.Key{}, jsonrpc.NewError(jsonrpc.CodeDenied, ReasonNotOwner,
			fmt.Sprintf("plugin %s does not own kind %s of onBehalfOf %s", owner, k.Names.Kind, ref))
	}
	return object.Key{APIVersion: k.APIVersion(), Kind: k.Names.Kind, Namespace: object.DefaultNamespace, Name: name}, nil
}

// createError returns the error run/create answers with for err.
func createError(err error) error {
	if e, ok := errors.AsType[*Error](err); ok {
		je := jsonrpc.NewError(jsonrpc.Code(e.Code), e.Reason, e.Message)
		je.Data.Retryable = e.Retryable
		return je
	}
	if errors.Is(err, ErrNeedsSealer) {
		// shortcut: sensitive inputs need the key of the store, which run/create does not read yet; add it when a plugin needs them.
		return jsonrpc.NewError(jsonrpc.CodeInvalidInput, ReasonInvalidInputs, "run/create takes no sensitive inputs yet")
	}
	if errors.Is(err, store.ErrNotFound) {
		return jsonrpc.NewError(jsonrpc.CodeNotFound, "NotFound", err.Error())
	}
	return err
}

// createIn makes, within tx, the Run that p asks for on an object of kind
// k: a child of parent, or one on behalf of the object of behalf.
func (iv *Invoker) createIn(ctx context.Context, tx *store.Tx, inst *plugin.Instance, parent *binding, k *catalog.Kind, behalf object.Key, p plugin.RunCreateParams) (Created, error) {
	env, err := iv.opts.Env(ctx, tx)
	if err != nil {
		return Created{}, err
	}
	ns := p.Target.Namespace
	if ns == "" {
		ns = object.DefaultNamespace
	}
	target, err := tx.Get(ctx, object.Key{APIVersion: k.APIVersion(), Kind: k.Names.Kind, Namespace: ns, Name: p.Target.Name})
	if err != nil {
		return Created{}, err
	}
	if behalf.Name != "" {
		if _, err := tx.Get(ctx, behalf); err != nil {
			return Created{}, err
		}
	}
	res, renderErr := env.Render(ctx, target)
	req := Request{
		Target: target, Render: res, RenderErr: renderErr, Action: p.Action, Inputs: p.Inputs, DryRun: p.DryRun,
		CreatedBy: principal.CreatedByPlugin(inst.Plugin()), OnBehalfOf: p.OnBehalfOf,
		PolicyDigest: env.Policies.Digest(), Now: iv.opts.Now(),
	}
	if parent != nil {
		err = childOf(ctx, tx, parent, &req, p.IdempotencyKey)
	} else {
		err = onBehalf(ctx, tx, &req, behalf, p)
	}
	if err != nil {
		return Created{}, err
	}
	if req.Labels[LabelController] != "" {
		found, ok, err := controllerRun(ctx, tx, req.Labels[LabelController], target)
		if err != nil || ok {
			return found, err
		}
	}
	return Create(ctx, tx, req)
}

// childOf fills in req for a child of the Run of b: the origin principal of
// its parent, one deeper, on the surface of its parent or, for an
// orchestrator, the surface orchestrator. A key that starts with the name
// of the parent replays the child of the same parent.
func childOf(ctx context.Context, tx *store.Tx, b *binding, req *Request, key string) error {
	c, err := Get(ctx, tx, b.run)
	if err != nil {
		return err
	}
	p, err := principal.Parse(c.Spec.Principal)
	if err != nil {
		return err
	}
	causes := []principal.Principal{p}
	orchestrates := false
	if a := b.target.kind.Action(c.Spec.Action); a != nil {
		orchestrates = a.Orchestrates
	}
	req.Surface = principal.Surface(c.Spec.Surface)
	if orchestrates {
		// The steps are the intent of who wrote the spec of the target.
		req.Surface = principal.Orchestrator
		by, _, ok, err := LastApplier(ctx, tx, b.target.rec.Object.Key())
		if err != nil {
			return err
		}
		if ok {
			causes = append(causes, by)
		}
	}
	if req.Principal, err = principal.Derive(b.target.action.Agentic, causes...); err != nil {
		return err
	}
	req.ParentRun, req.Depth = c.Record.Object.Metadata.Name, c.Spec.Depth+1
	if req.OnBehalfOf == "" {
		req.OnBehalfOf = c.Spec.OnBehalfOf
	}
	if strings.HasPrefix(key, req.ParentRun+"/") {
		req.Internal = key
	} else {
		req.Key = key
	}
	return nil
}

// onBehalf fills in req for a Run of a controller, outside a Run, on behalf
// of the object of key: the origin principal is the last one to set its
// spec, and the Run is returned again while it has not ended.
func onBehalf(ctx context.Context, tx *store.Tx, req *Request, key object.Key, p plugin.RunCreateParams) error {
	by, rev, ok, err := LastApplier(ctx, tx, key)
	if err != nil {
		return err
	}
	if !ok {
		return errorf(CodeInvalidInput, ReasonNoApplier, "%s %s has no recorded spec to act on behalf of", key.Kind, key.Name)
	}
	req.Principal, req.Key = by, p.IdempotencyKey
	req.Surface = principal.Controller
	req.CausedBy = &kinds.CausedBy{Apply: &kinds.ApplyCause{Principal: by.String(), Revision: rev}}
	if err := convergePending(ctx, tx, req.Target); err != nil {
		return err
	}
	if p.DryRun {
		return nil
	}
	h := sha256.Sum256([]byte(strings.Join([]string{req.Target.Object.Metadata.UID, req.Action, req.OnBehalfOf}, "\x00")))
	req.Labels = map[string]string{LabelController: hex.EncodeToString(h[:])[:40]}
	return nil
}

// LastApplier returns who set the spec of the object of key last, and the
// number of that revision, or false when the store records none. The
// built-in objects of a Package are set by the owner.
func LastApplier(ctx context.Context, tx *store.Tx, key object.Key) (principal.Principal, int64, bool, error) {
	revs, err := tx.Revisions(ctx, key)
	if err != nil || len(revs) == 0 {
		return principal.Principal{}, 0, false, err
	}
	last := revs[len(revs)-1]
	p, err := principal.Parse(last.Author.Principal)
	return p, last.Number, err == nil, err
}

// convergePending refuses a Run of a controller on target while the
// converge of its generation has not ended: the converge brings in the
// change of spec, the controller only the drift.
func convergePending(ctx context.Context, tx *store.Tx, target store.Record) error {
	runs, err := ForTarget(ctx, tx, target.Object.Metadata.UID, LifecycleConverge)
	if err != nil {
		return err
	}
	for _, c := range runs {
		if !c.Status.Phase.Final() && !c.Spec.DryRun && c.Status.Generation == target.Object.Metadata.Generation {
			e := errorf(CodeLocked, ReasonConvergePending, "the converge Run %s of %s %s at generation %d has not ended",
				c.Record.Object.Metadata.Name, target.Object.Kind, target.Object.Metadata.Name, c.Status.Generation)
			e.Retryable = true
			return e
		}
	}
	return nil
}

// controllerRun returns the Run of a controller with the label hash on
// target that has not ended, if any.
func controllerRun(ctx context.Context, tx *store.Tx, hash string, target store.Record) (Created, bool, error) {
	runs, err := withLabels(ctx, tx, map[string]string{LabelTarget: target.Object.Metadata.UID, LabelController: hash})
	if err != nil {
		return Created{}, false, err
	}
	for _, c := range runs {
		if !c.Status.Phase.Final() {
			c.Existing = true
			return c, true, nil
		}
	}
	return Created{}, false, nil
}
