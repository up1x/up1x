package run

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/events"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/rbac"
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
	// ReasonObserved: a controller asks for a converge of an object that
	// up1x only reads.
	ReasonObserved = "Observed"
	// ReasonNoApplier: the store records no one who set the spec of the
	// object of onBehalfOf.
	ReasonNoApplier = "NoApplier"
	// ReasonEventNotFound: the event of run/create is not in the event
	// log.
	ReasonEventNotFound = "EventNotFound"
)

// ReasonInstanceReplaced refuses what an instance of a plugin asks for
// outside a Run once another version of its Package is installed.
const ReasonInstanceReplaced = "InstanceReplaced"

// MaxTimeoutMs is the longest bound that run/create takes in timeoutMs:
// 168 hours.
const MaxTimeoutMs = 168 * 60 * 60 * 1000

// ReasonParentEnding refuses a child of a Run that ended or is being
// cancelled or timed out.
const ReasonParentEnding = "ParentEnding"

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
	if p.TimeoutMs < 0 || p.TimeoutMs > MaxTimeoutMs {
		return nil, jsonrpc.NewError(jsonrpc.CodeInvalidParams, "InvalidParams", fmt.Sprintf("timeoutMs is a number of milliseconds from 1 to %d", MaxTimeoutMs))
	}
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
	var cause *eventCause
	if p.Event != "" {
		c, err := iv.findEvent(ctx, p)
		if err != nil {
			return nil, err
		}
		cause = c
	}
	cat := iv.catalog.Load()
	if cat == nil {
		return nil, jsonrpc.NewError(jsonrpc.CodeWaiting, ConditionWorkspaceNotLoaded, ErrWorkspaceNotLoaded.Error())
	}
	if iv.opts.Env == nil {
		return nil, jsonrpc.NewError(jsonrpc.CodeInternalError, "NotSupported", "this kernel creates no Runs for plugins")
	}
	k, err := targetKind(cat, &p.Target)
	if err != nil {
		return nil, err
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
	var warning string
	err = iv.opts.Store.Tx(ctx, func(tx *store.Tx) error {
		var err error
		if created, err = iv.createIn(ctx, tx, inst, parent, k, behalf, cause, p); err != nil {
			return err
		}
		if warning, err = stepWarning(ctx, tx, parent, created); err != nil || warning == "" || parent.logs == kinds.LogsEphemeral {
			return err
		}
		_, err = tx.AppendLog(ctx, parent.runUID, "stderr", []byte(warning))
		return err
	})
	if err != nil {
		return nil, createError(err)
	}
	if warning != "" && parent.logs == kinds.LogsEphemeral {
		iv.opts.Follow(parent.run, "stderr", warning)
	}
	if !created.Existing && iv.opts.Submit != nil {
		iv.opts.Submit(created.Record.Object.Metadata.Name)
	}
	return plugin.RunCreateResult{Run: created.Record.Object, Existing: created.Existing}, nil
}

// stepWarning returns the line for the log of the orchestrator of b that says
// that its new child Run child, which no Policy has judged yet, cannot be undone,
// or "" when nobody wrote that, it was there already, or b is no orchestrator.
func stepWarning(ctx context.Context, tx *store.Tx, b *binding, child Created) (string, error) {
	text := cannotUndo(child)
	if b == nil || text == "" {
		return "", nil
	}
	if c, err := Get(ctx, tx, b.run); err != nil || !c.Status.Orchestrator {
		return "", err
	}
	return b.masker.Text(text), nil
}

// cannotUndo returns the line that says that the child Run child, just made for a step, cannot
// be undone, or "" when nobody wrote that or it was there already.
func cannotUndo(child Created) string {
	if t := child.Status.Traits; child.Existing || child.Spec.DryRun || t.Reversibility != kinds.Irreversible || t.Assumed {
		return ""
	}
	step, _ := stepOf(child.Spec)
	t := child.Spec.Target
	return fmt.Sprintf("up1x: step %s runs %s of %s %s, which cannot be undone\n", step, child.Spec.Action, t.Kind, t.Name)
}

// targetKind returns the kind of the target t of run/create. A target
// written <kind>/<name> is resolved as a reference is, and t gets its name.
func targetKind(cat *catalog.Catalog, t *plugin.RunTarget) (*catalog.Kind, error) {
	if t.Ref == "" {
		k, err := cat.ForObject(t.APIVersion, t.Kind)
		if err != nil {
			return nil, jsonrpc.NewError(jsonrpc.CodeNotFound, "NotFound", err.Error())
		}
		return k, nil
	}
	kindName, name, ok := strings.Cut(t.Ref, "/")
	if !ok || name == "" {
		return nil, jsonrpc.NewError(jsonrpc.CodeInvalidParams, "InvalidParams", "a target is <kind>/<name>, such as command/hello, not "+t.Ref)
	}
	k, err := cat.Referred(kindName)
	if err != nil {
		return nil, jsonrpc.NewError(jsonrpc.CodeNotFound, "NotFound", fmt.Sprintf("target %s: %v", t.Ref, err))
	}
	t.Name = name
	return k, nil
}

// ownedObject returns the key of the object that ref, <kind>/<name>, names,
// whose kind the plugin owner must own.
func ownedObject(cat *catalog.Catalog, owner, ref string) (object.Key, error) {
	kindName, name, ok := strings.Cut(ref, "/")
	if !ok || name == "" {
		return object.Key{}, jsonrpc.NewError(jsonrpc.CodeInvalidParams, "InvalidParams", "onBehalfOf is <kind>/<name>, not "+ref)
	}
	k, err := cat.Referred(kindName)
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
	if e, ok := errors.AsType[*rbac.Error](err); ok {
		return jsonrpc.NewError(jsonrpc.CodeDenied, rbac.ReasonForbidden, e.Message)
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
func (iv *Invoker) createIn(ctx context.Context, tx *store.Tx, inst *plugin.Instance, parent *binding, k *catalog.Kind, behalf object.Key, cause *eventCause, p plugin.RunCreateParams) (Created, error) {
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
	var asks store.Record
	if behalf.Name != "" {
		if asks, err = tx.Get(ctx, behalf); err != nil {
			return Created{}, err
		}
	}
	res, renderErr := env.on(target.Object.Metadata.UID).Render(ctx, target)
	req := Request{
		Target: target, Render: res, RenderErr: renderErr, Action: p.Action, Inputs: p.Inputs, DryRun: p.DryRun,
		CreatedBy: principal.CreatedByPlugin(inst.Plugin()), OnBehalfOf: p.OnBehalfOf,
		PolicyDigest: env.Policies.Digest(), Now: iv.opts.Now(), Direct: true, TimeoutMs: p.TimeoutMs,
	}
	switch {
	case parent != nil:
		err = childOf(ctx, tx, parent, &req, p.IdempotencyKey)
	case cause != nil:
		err = onEvent(ctx, tx, &req, behalf, cause, p.IdempotencyKey)
	default:
		// What the plugin asks for follows from the object it reconciles,
		// whatever the target is.
		if err = iv.checkReconciled(asks); err == nil {
			err = onBehalf(ctx, tx, &req, k, behalf, p)
		}
	}
	if err != nil {
		return Created{}, err
	}
	if err := mayCreate(ctx, tx, env, k, req, behalf, cause); err != nil {
		return Created{}, err
	}
	if req.Labels[LabelController] != "" {
		found, ok, err := controllerRun(ctx, tx, req.Labels[LabelController], target, req.Now)
		if err != nil || ok {
			return found, err
		}
	}
	return Create(ctx, tx, req)
}

// mayCreate refuses, on a server, the Run that req asks for unless its origin
// principal may run the action of the target, of the kind k, and get the
// object of the event that caused it, the target for the event of a Run. A
// plugin adds no right to it. A controller that acts on the very object of
// behalf needs only the right to apply it, or the Composition whose child it is
// at the top, which stands for the actions its kind keeps it in shape with.
func mayCreate(ctx context.Context, tx *store.Tx, env Env, k *catalog.Kind, req Request, behalf object.Key, cause *eventCause) error {
	if env.Rights == nil {
		return nil
	}
	j := env.Rights.For(req.Principal, req.Surface)
	key := req.Target.Object.Key()
	err := j.MayOn(kinds.VerbRun, key, ActionName(k, req.Action), req.Target, nil)
	if err != nil && req.ParentRun == "" && cause == nil && key == behalf {
		top, topErr := TopParent(ctx, tx, req.Target)
		if topErr != nil {
			return topErr
		}
		if j.MayOn(kinds.VerbApply, top.Object.Key(), "", top, nil) == nil {
			err = nil
		}
	}
	if err != nil || cause == nil {
		return err
	}
	on, err := cause.objects(ctx, tx, env.Catalog)
	if err != nil {
		return err
	}
	if len(on) == 0 {
		return j.Owner("have a Run made by the event " + cause.ref + ", whose object is gone")
	}
	for _, o := range on {
		if err := j.MayRead(ctx, tx, kinds.VerbGet, o.key, o.rec, o.err); err != nil {
			return err
		}
	}
	return nil
}

// Getter reads objects: a *store.Tx within its transaction, or a *store.Store,
// which keeps no writer waiting.
type Getter interface {
	Get(ctx context.Context, key object.Key) (store.Record, error)
}

// TopParent returns the object that someone applied for rec to be there: the
// Composition at the top of those whose child rec is, or rec itself when it is
// no child, or its parent is gone.
func TopParent(ctx context.Context, from Getter, rec store.Record) (store.Record, error) {
	for render.IsChild(rec) {
		key, uid := render.ParentKey(rec)
		parent, err := from.Get(ctx, key)
		if errors.Is(err, store.ErrNotFound) || (err == nil && parent.Object.Metadata.UID != uid) {
			return rec, nil
		}
		if err != nil {
			return store.Record{}, err
		}
		rec = parent
	}
	return rec, nil
}

// eventObject is an object that an event is about, as reading it gave it.
type eventObject struct {
	key object.Key
	rec store.Record
	err error
}

// objects returns the objects that the event of c is about: for a system
// event the one it names, and for one of a plugin each object of a kind with
// a plugin that has the name of its source.
func (c *eventCause) objects(ctx context.Context, tx *store.Tx, cat *catalog.Catalog) ([]eventObject, error) {
	var out []eventObject
	add := func(key object.Key, uid string) error {
		rec, err := tx.Get(ctx, key)
		if err == nil && uid != "" && rec.Object.Metadata.UID != uid {
			// Another object has that name now.
			err = store.ErrNotFound
		}
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if err == nil || c.source == events.SourceSystem {
			out = append(out, eventObject{key: key, rec: rec, err: err})
		}
		return nil
	}
	if c.source != events.SourceSystem {
		for _, k := range cat.Kinds() {
			if k.Spec == nil || k.Spec.Owner.Plugin == "" {
				continue
			}
			if err := add(object.Key{APIVersion: k.APIVersion(), Kind: k.Names.Kind, Namespace: object.DefaultNamespace, Name: c.source}, ""); err != nil {
				return nil, err
			}
		}
		return out, nil
	}
	if c.object.Kind != "" {
		err := add(c.object.Key, c.object.UID)
		return out, err
	}
	// The other events of the kernel are about a kernel object, which their
	// subject names.
	kind, name, _ := strings.Cut(c.subject, "/")
	for _, n := range []string{kinds.Run, kinds.Input, kinds.Plugin} {
		if strings.EqualFold(n, kind) {
			err := add(object.Key{APIVersion: kinds.APIVersion, Kind: n, Namespace: object.DefaultNamespace, Name: name}, "")
			return out, err
		}
	}
	return out, nil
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
	if err := b.makesNoChild(c); err != nil {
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
		// The steps are the intent of who wrote the spec of the target, as
		// the parent runs it: a spec written since is someone else's.
		req.Surface = principal.Orchestrator
		cur, err := tx.Get(ctx, b.target.rec.Object.Key())
		if err != nil {
			return err
		}
		if cur.Object.Metadata.Generation != c.Status.Generation {
			return errorf(CodeConflict, ReasonSpecChanged, "the spec of %s %s changed since Run %s started; it makes no more steps", cur.Object.Kind, cur.Object.Metadata.Name, b.run)
		}
		by, _, ok, err := LastApplier(ctx, tx, b.target.rec.Object.Key())
		if err != nil {
			return err
		}
		if ok {
			causes = append(causes, by)
		}
		if err := listed(b.target.rec, req); err != nil {
			return err
		}
		req.Orchestrated = true
		if req.Redrives, err = redrives(ctx, tx, c); err != nil {
			return err
		}
		if !strings.HasPrefix(key, c.Record.Object.Metadata.Name+"/") {
			return errorf(CodeInvalidInput, ReasonInvalidKey, "a child Run of an orchestrator has the key %s/<step>, not %q", c.Record.Object.Metadata.Name, key)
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

// ReasonCallNotListed refuses a child Run of an orchestrator that is none of
// the calls its plugin named for the spec of its target.
const ReasonCallNotListed = "CallNotListed"

// listed checks that the child Run that req asks for is one of the calls of
// the orchestrator rec: to its target, or to an object of its kind for a
// call whose target is not literal, with its action.
func listed(rec store.Record, req *Request) error {
	r, _, err := render.ReadRendered(rec)
	if err != nil {
		return err
	}
	t := req.Target.Object
	for _, c := range r.Calls {
		if c.Action != req.Action {
			continue
		}
		if (c.Name != "" && c.UID == t.Metadata.UID) || (c.Name == "" && c.APIVersion == t.APIVersion && c.Kind == t.Kind) {
			return nil
		}
	}
	return errorf(CodeDenied, ReasonCallNotListed, "%s %s does not call %s of %s %s", rec.Object.Kind, rec.Object.Metadata.Name, req.Action, t.Kind, t.Metadata.Name)
}

// onBehalf fills in req for a Run of a controller, outside a Run, on behalf
// of the object of key: the origin principal is the last one to set its
// spec, and the Run is returned again while it has not ended. An observed
// target, of kind k, gets no converge.
func onBehalf(ctx context.Context, tx *store.Tx, req *Request, k *catalog.Kind, key object.Key, p plugin.RunCreateParams) error {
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
	if req.Target.Object.Metadata.Observed() {
		if action, _, err := resolveAction(k, req.Action); err == nil && action == k.Lifecycle().Converge {
			return errorf(CodeDenied, ReasonObserved, "%s is observed: up1x only reads it", describe(req.Target))
		}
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

// controllerRetry is how long a Run of a controller that ended in one of controllerHolds is
// not made again. A controller sees the same drift at each resync, and a Run that was
// denied, or rejected by a person, would ask again each time. One that went Stale was
// neither refused nor tried: only what it was judged by changed.
const controllerRetry = 10 * time.Minute

var controllerHolds = []kinds.Phase{kinds.PhaseDenied, kinds.PhaseFailed, kinds.PhaseExpired, kinds.PhaseCancelled}

// controllerRun returns the Run of a controller with the label hash on
// target that has not ended, if any, or else the last one when it ended in one of
// controllerHolds for the generation of target, until controllerRetry after that.
func controllerRun(ctx context.Context, tx *store.Tx, hash string, target store.Record, now time.Time) (Created, bool, error) {
	runs, err := withLabels(ctx, tx, map[string]string{LabelTarget: target.Object.Metadata.UID, LabelController: hash})
	if err != nil {
		return Created{}, false, err
	}
	var last Created
	for _, c := range runs {
		if !c.Status.Phase.Final() {
			c.Existing = true
			return c, true, nil
		}
		// The names of Runs sort by when they were made.
		if last.Status.Phase == "" || c.Record.Object.Metadata.Name > last.Record.Object.Metadata.Name {
			last = c
		}
	}
	ended, err := time.Parse(time.RFC3339Nano, last.Status.FinishedAt)
	if err == nil && slices.Contains(controllerHolds, last.Status.Phase) && last.Status.Generation == target.Object.Metadata.Generation && now.Sub(ended) < controllerRetry {
		last.Existing = true
		return last, true, nil
	}
	return Created{}, false, nil
}

// eventCause is the event that run/create names, as found in the log.
type eventCause struct {
	ref string
	// run is the Run the event was born from, if any, and depth its depth
	// when the event was logged.
	run   string
	depth int
	// source and subject are those of the event, and object what a system
	// event about an object names.
	source, subject string
	object          eventTarget
}

// eventTarget is the object that the data of a system event names.
type eventTarget struct {
	object.Key
	UID string `json:"uid"`
}

// findEvent finds the event of p in the event log. A Run caused by an
// event is made only outside a Run, on behalf of an object.
func (iv *Invoker) findEvent(ctx context.Context, p plugin.RunCreateParams) (*eventCause, error) {
	if p.RunToken != "" {
		return nil, jsonrpc.NewError(jsonrpc.CodeInvalidParams, "InvalidParams", "run/create takes an event only outside a Run")
	}
	source, id, ok := events.ParseRef(p.Event)
	if !ok {
		return nil, jsonrpc.NewError(jsonrpc.CodeInvalidParams, "InvalidParams", "event is <source>/<id>, not "+p.Event)
	}
	ev, err := iv.opts.Store.Event(ctx, source, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, jsonrpc.NewError(jsonrpc.CodeNotFound, ReasonEventNotFound, "event "+p.Event+" is not in the event log")
	}
	if err != nil {
		return nil, err
	}
	var attrs struct {
		Run     string         `json:"up1xrun"`
		Subject string         `json:"subject"`
		Data    jsontext.Value `json:"data"`
	}
	if err := jsonv2.Unmarshal(ev.JSON, &attrs); err != nil {
		return nil, fmt.Errorf("read event %s: %w", p.Event, err)
	}
	c := &eventCause{ref: p.Event, run: attrs.Run, depth: ev.Depth, source: source, subject: attrs.Subject}
	if source == events.SourceSystem && len(attrs.Data) > 0 {
		var data struct {
			Object eventTarget `json:"object"`
		}
		if err := jsonv2.Unmarshal(attrs.Data, &data); err != nil {
			return nil, fmt.Errorf("read event %s: %w", p.Event, err)
		}
		c.object = data.Object
	}
	return c, nil
}

// onEvent fills in req for a Run on behalf of the object of key that the
// event of cause made: the origin principal is the last one to set its
// spec, on the surface event, one deeper than the Run the event was born
// from, or at depth 0 for an event born from no Run, as a controller's.
// Its key is <name>/<source>/<id>/..., with the name of that object and
// the event, replayed only for that object.
func onEvent(ctx context.Context, tx *store.Tx, req *Request, key object.Key, cause *eventCause, idemKey string) error {
	by, _, ok, err := LastApplier(ctx, tx, key)
	if err != nil {
		return err
	}
	if !ok {
		return errorf(CodeInvalidInput, ReasonNoApplier, "%s %s has no recorded spec to act on behalf of", key.Kind, key.Name)
	}
	if prefix := key.Name + "/" + cause.ref + "/"; idemKey != "" && !strings.HasPrefix(idemKey, prefix) {
		return errorf(CodeInvalidInput, ReasonInvalidKey, "the key of a Run caused by event %s starts with %s", cause.ref, prefix)
	}
	behalf, err := tx.Get(ctx, key)
	if err != nil {
		return err
	}
	req.Principal, req.Internal, req.KeyScope, req.Surface = by, idemKey, behalf.Object.Metadata.UID, principal.Event
	req.CausedBy = &kinds.CausedBy{Run: cause.run, Event: cause.ref}
	if cause.run != "" {
		req.Depth = cause.depth + 1
	}
	return nil
}
