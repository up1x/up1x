package run

import (
	"context"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/value"
)

// Reasons about Runs of orchestrators.
const (
	// ReasonNothingToWaitFor fails a Run of an orchestrator whose invoke
	// ended with Waiting for no Run and no time.
	ReasonNothingToWaitFor = "NothingToWaitFor"
	// ReasonInvalidWaiting fails a Run of an orchestrator whose invoke
	// ended with Waiting whose details are not {runs, wakeAt}, or name a
	// Run that is not one of its children.
	ReasonInvalidWaiting = "InvalidWaiting"
	// ReasonInvalidCheckpoint refuses a checkpoint the kernel cannot keep
	// as it is.
	ReasonInvalidCheckpoint = "InvalidCheckpoint"
)

// MaxCheckpoint is the most a checkpoint may take, encoded as JSON.
const MaxCheckpoint = 64 << 10

// keepCheckpoint answers run/checkpoint: it keeps the checkpoint of the
// Running Run of the runToken, masked, for every later invoke of the Run.
func (iv *Invoker) keepCheckpoint(ctx context.Context, inst *plugin.Instance, p plugin.CheckpointParams) (any, error) {
	b, err := iv.binding(inst, p.RunToken)
	if err != nil {
		return nil, err
	}
	if err := checkNumbers(p.Checkpoint, ""); err != nil {
		return nil, jsonrpc.NewError(jsonrpc.CodeInvalidParams, ReasonInvalidCheckpoint, "the checkpoint: "+err.Error())
	}
	if data, err := jsonv2.Marshal(p.Checkpoint); err != nil || len(data) > MaxCheckpoint {
		return nil, jsonrpc.NewError(jsonrpc.CodeInvalidParams, ReasonInvalidCheckpoint, fmt.Sprintf("a checkpoint takes at most %d bytes as JSON", MaxCheckpoint))
	}
	err = iv.opts.Store.Tx(ctx, func(tx *store.Tx) error {
		c, err := Get(ctx, tx, b.run)
		if err != nil {
			return err
		}
		if c.Status.Phase != kinds.PhaseRunning {
			return jsonrpc.NewError(jsonrpc.CodeConflict, ReasonNotAnswerable, fmt.Sprintf("run %s is %s, not Running", b.run, c.Status.Phase))
		}
		c.Status.Checkpoint = b.masker.Map(p.Checkpoint)
		return c.Save(ctx, tx)
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{}, nil
}

// wait makes the Running Run c of an orchestrator, whose invoke ended with
// e, -32020 Waiting, wait with no invoke open for the child Runs or the
// time that the details of e name.
func wait(ctx context.Context, tx *store.Tx, c *Created, e *jsonrpc.Error, now time.Time) error {
	var d plugin.WaitingDetails
	if e.Data != nil && e.Data.Details != nil {
		if err := value.UnmarshalValue(value.Clone(e.Data.Details), &d); err != nil {
			return failWaiting(ctx, tx, c, ReasonInvalidWaiting, "the details of Waiting are not {runs, wakeAt}: "+err.Error(), now)
		}
	}
	if d.WakeAt != "" {
		if _, err := time.Parse(time.RFC3339Nano, d.WakeAt); err != nil {
			return failWaiting(ctx, tx, c, ReasonInvalidWaiting, "wakeAt of Waiting is not a time in RFC 3339: "+d.WakeAt, now)
		}
	}
	if len(d.Runs) == 0 && d.WakeAt == "" {
		return failWaiting(ctx, tx, c, ReasonNothingToWaitFor, "the orchestrator ended with Waiting for no Run and no time", now)
	}
	for _, name := range d.Runs {
		child, err := Get(ctx, tx, name)
		own := false
		if err == nil {
			own, err = ownChild(ctx, tx, *c, child)
		}
		if errors.Is(err, store.ErrNotFound) || (err == nil && !own) {
			return failWaiting(ctx, tx, c, ReasonInvalidWaiting, fmt.Sprintf("Waiting names Run %s, which is no child of this Run", name), now)
		}
		if err != nil {
			return err
		}
	}
	if err := c.Advance(Waits, "", "", now); err != nil {
		return err
	}
	c.Status.Waiting = &kinds.RunWaiting{Runs: d.Runs, WakeAt: d.WakeAt}
	return c.Save(ctx, tx)
}

func failWaiting(ctx context.Context, tx *store.Tx, c *Created, reason, msg string, now time.Time) error {
	if err := c.Advance(Failed, "", msg, now); err != nil {
		return err
	}
	c.Status.Error.Code, c.Status.Error.Reason = int(jsonrpc.CodeInvalidParams), reason
	return c.Save(ctx, tx)
}

// resume moves on the Run named name, of an orchestrator that waits: it
// goes Stale when what it was judged by changed, fails once the bound of
// the whole Run passed, cancelling the Runs it waits for, and is invoked
// again, with the same attempt, once one of them ended or its time to wake
// came.
func (x *Executor) resume(ctx context.Context, name string) error {
	now := x.opts.Now()
	var again bool
	var cancel []string
	err := x.opts.Store.Tx(ctx, func(tx *store.Tx) error {
		c, err := Get(ctx, tx, name)
		if err != nil {
			return err
		}
		if s := StateOf(c.Status); s.Phase != kinds.PhaseRunning || s.Condition != WaitingForChildren {
			return nil
		}
		v, err := x.look(ctx, tx, c)
		if err != nil {
			return err
		}
		if v.changed != "" {
			// The Runs it waits for go with it.
			cancel = waitedFor(c)
			return stale(ctx, tx, &c, v, now)
		}
		if remaining(c, v.res.Actions[c.Spec.Action].TotalTimeoutMs, now) <= 0 {
			cancel = waitedFor(c)
			if err := c.Advance(TimedOut, "", "the Run ran past the bound of its whole run", now); err != nil {
				return err
			}
			return c.Save(ctx, tx)
		}
		ready, err := woken(ctx, tx, c.Status.Waiting, now)
		if err != nil || !ready {
			return err
		}
		if err := c.Advance(Wake, "", "", now); err != nil {
			return err
		}
		again = true
		x.see(c, now)
		return c.Save(ctx, tx)
	})
	if err != nil {
		return err
	}
	x.cancelAll(ctx, cancel)
	if again {
		x.invoke(ctx, name)
	}
	return nil
}

// bound fails the Run of an orchestrator named name that awaits the Inputs
// its plugin asked for once it ran past the bound of its whole run: the
// Inputs can no longer be answered, and its children are cancelled once
// it ended.
func (x *Executor) bound(ctx context.Context, name string) error {
	now := x.opts.Now()
	var ended *Created
	err := x.opts.Store.Tx(ctx, func(tx *store.Tx) error {
		c, err := Get(ctx, tx, name)
		if err != nil {
			return err
		}
		if s := StateOf(c.Status); s.Phase != kinds.PhaseAwaitingInput || s.Awaiting != AwaitingRequest {
			return nil
		}
		v, err := x.look(ctx, tx, c)
		if err != nil || v.res == nil || remaining(c, v.res.Actions[c.Spec.Action].TotalTimeoutMs, now) > 0 {
			return err
		}
		if err := c.Advance(TimedOut, "", "the Run ran past the bound of its whole run", now); err != nil {
			return err
		}
		if err := staleInputs(ctx, tx, name); err != nil {
			return err
		}
		ended = &c
		return c.Save(ctx, tx)
	})
	if err == nil && ended != nil {
		x.see(*ended, now)
	}
	return err
}

// unbounded is what remaining returns for a Run without a bound.
const unbounded = time.Duration(1<<63 - 1)

// remaining returns how long the Run c, bounded as a whole by totalMs from
// when it started, may still run at now: unbounded without a bound.
func remaining(c Created, totalMs int64, now time.Time) time.Duration {
	if totalMs <= 0 || c.Status.StartedAt == "" {
		return unbounded
	}
	start, err := time.Parse(time.RFC3339Nano, c.Status.StartedAt)
	if err != nil {
		return unbounded
	}
	return start.Add(time.Duration(totalMs) * time.Millisecond).Sub(now)
}

// orphaned reports whether the Run named name is a child of an orchestrator,
// or of one of its children, whose parent ended, or is gone, while it did
// not: it is to be cancelled, whether it ran already or not. One whose
// outcome is unknown is left to be resolved first.
func (x *Executor) orphaned(ctx context.Context, name string) (bool, error) {
	var orphan bool
	err := x.opts.Store.Tx(ctx, func(tx *store.Tx) error {
		c, err := Get(ctx, tx, name)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		s := StateOf(c.Status)
		if c.Spec.ParentRun == "" || c.Spec.Surface != string(principal.Orchestrator) || s.Phase.Final() ||
			s.Phase == kinds.PhaseUnknown || s.Awaiting == AwaitingUnknown {
			return nil
		}
		parent, err := Get(ctx, tx, c.Spec.ParentRun)
		switch {
		case errors.Is(err, store.ErrNotFound):
			orphan = true
		case err != nil:
			return err
		default:
			orphan = parent.Status.Phase.Final()
		}
		return nil
	})
	return orphan, err
}

// waitedFor returns the Runs that the orchestrator c waits for.
func waitedFor(c Created) []string {
	if c.Status.Waiting == nil {
		return nil
	}
	return c.Status.Waiting.Runs
}

// cancelAll cancels the Runs named names that have not ended, the children
// that an orchestrator waited for when it ended.
func (x *Executor) cancelAll(ctx context.Context, names []string) {
	for _, child := range names {
		if _, err := x.Cancel(ctx, child); err != nil && !isFinished(err) {
			x.opts.Logger.ErrorContext(ctx, "cancel child run", "run", child, "err", err)
		}
	}
}

// woken reports whether what w waits for came at now: one of its Runs
// ended or is gone, or its time to wake passed.
func woken(ctx context.Context, tx *store.Tx, w *kinds.RunWaiting, now time.Time) (bool, error) {
	if w == nil {
		return true, nil
	}
	if w.WakeAt != "" {
		if t, err := time.Parse(time.RFC3339Nano, w.WakeAt); err != nil || !now.Before(t) {
			return true, nil
		}
	}
	for _, name := range w.Runs {
		c, err := Get(ctx, tx, name)
		if errors.Is(err, store.ErrNotFound) {
			return true, nil
		}
		if err != nil {
			return false, err
		}
		if c.Status.Phase.Final() {
			return true, nil
		}
	}
	return false, nil
}

func isFinished(err error) bool {
	e, ok := errors.AsType[*Error](err)
	return ok && e.Reason == ReasonFinished
}

// planCalls finishes the dry run of the orchestrator c, whose target rec
// holds its calls: its plan lists each call with the effective traits of
// its action, with a warning for each that cannot be undone, and no plugin is
// asked.
func planCalls(ctx context.Context, tx *store.Tx, c *Created, rec store.Record, cat *catalog.Catalog, now time.Time) error {
	r, _, err := render.ReadRendered(rec)
	if err != nil {
		return err
	}
	changes := make([]any, 0, len(r.Calls))
	var warnings []any
	for _, call := range r.Calls {
		kind := strings.ToLower(call.Kind)
		if k, err := cat.ForObject(call.APIVersion, call.Kind); err == nil {
			kind = k.Names.Singular
		}
		name := call.Name
		if name == "" {
			name = "*"
		}
		summary := "run " + call.Action
		if call.Retry {
			summary += ", retried when it fails"
		}
		if call.Traits.Reversibility == kinds.Irreversible {
			warnings = append(warnings, fmt.Sprintf("%s of %s/%s cannot be undone", call.Action, kind, name))
		}
		traits, err := toMap(call.Traits)
		if err != nil {
			return err
		}
		changes = append(changes, map[string]any{"target": kind + "/" + name, "op": "call", "summary": summary, "traits": traits})
	}
	plan := map[string]any{"changes": changes}
	if r.CallsFor == "" {
		warnings = []any{"the plugin has not named the calls of this spec yet; apply it again"}
	}
	if len(warnings) > 0 {
		plan["warnings"] = warnings
	}
	if err := CheckPlan(plan); err != nil {
		return err
	}
	c.Status.Plan = plan
	if err := c.Advance(Succeeded, "", "", now); err != nil {
		return err
	}
	return c.Save(ctx, tx)
}

// learnCalls asks the plugin of the target of the Pending Run named name,
// of an orchestrator not judged yet, for the calls of the target when the
// kernel does not know them for its effective spec, such as for an object
// that waited for the outputs of others or that the apply that installed
// its Package stored. It keeps them with the target, and the digest of the
// Run then covers them. A plugin that refuses the object fails the Run.
func (x *Executor) learnCalls(ctx context.Context, name string) error {
	var params plugin.ValidateParams
	var owner string
	err := x.opts.Store.Tx(ctx, func(tx *store.Tx) error {
		c, err := Get(ctx, tx, name)
		if err != nil {
			return err
		}
		if s := StateOf(c.Status); !c.Status.Orchestrator || s.Phase != kinds.PhasePending || s.Condition != "" {
			return nil
		}
		v, err := x.look(ctx, tx, c)
		if err != nil || v.res == nil || v.res.CallsFor != "" || v.res.Kind.Spec == nil {
			return err
		}
		owner, params = v.res.Kind.Spec.Owner.Plugin, validateParams(v)
		return nil
	})
	if err != nil || owner == "" {
		return err
	}
	res, err := x.opts.Invoker.Validate(ctx, owner, params)
	if err != nil {
		return fmt.Errorf("ask plugin %s for the calls of %s %s: %w", owner, params.Object.Kind, params.Object.Metadata.Name, err)
	}
	return x.opts.Store.Tx(ctx, func(tx *store.Tx) error {
		return x.keepCalls(ctx, tx, name, params, res)
	})
}

// validateParams returns what object/validate asks about the target of v.
func validateParams(v view) plugin.ValidateParams {
	obj := v.rec.Object
	p := plugin.ValidateParams{Object: object.Object{APIVersion: obj.APIVersion, Kind: obj.Kind, Metadata: obj.Metadata, Spec: v.res.Spec}}
	for _, ref := range v.res.References {
		if ref.Via == render.ViaRefs || ref.Missing {
			continue
		}
		r := plugin.ValidateRef{Path: ref.Path, Object: plugin.ObjectRef{APIVersion: ref.Object.APIVersion, Kind: ref.Object.Kind, Name: ref.Object.Name}}
		if k, err := v.env.Catalog.ForObject(ref.Object.APIVersion, ref.Object.Kind); err == nil && k.Spec != nil {
			r.Events = k.Spec.Events
		}
		p.Refs = append(p.Refs, r)
	}
	return p
}

// keepCalls writes the calls that res names for the target of the Run
// named name, rendered as params says, into the target, and the digest
// that covers them into the Run, unless either changed meanwhile.
func (x *Executor) keepCalls(ctx context.Context, tx *store.Tx, name string, params plugin.ValidateParams, res plugin.ValidateResult) error {
	now := x.opts.Now()
	c, err := Get(ctx, tx, name)
	if err != nil {
		return err
	}
	if s := StateOf(c.Status); s.Phase != kinds.PhasePending || s.Condition != "" {
		return nil
	}
	if len(res.Problems) > 0 {
		msgs := make([]string, len(res.Problems))
		for i, p := range res.Problems {
			msgs[i] = strings.TrimPrefix(p.Field+": "+p.Message, ": ")
		}
		if err := c.Advance(SpecInvalid, "", "the plugin refuses the target: "+strings.Join(msgs, "; "), now); err != nil {
			return err
		}
		return c.Save(ctx, tx)
	}
	v, err := x.look(ctx, tx, c)
	if err != nil || v.res == nil || v.res.CallsFor != "" {
		return err
	}
	digest, err := jcs.Digest(v.res.Spec)
	if err != nil {
		return err
	}
	if want, _ := jcs.Digest(params.Object.Spec); want != digest {
		// The spec changed while the plugin answered: ask again.
		return nil
	}
	rec := v.rec
	calls := make([]render.Call, len(res.Calls))
	for i, sc := range res.Calls {
		named, err := render.Named(v.env.Catalog, render.StaticCall{APIVersion: sc.APIVersion, Kind: sc.Kind, Name: sc.Name, Action: sc.Action, Retry: sc.Retry}, sc.Target)
		if err != nil {
			return failInvalid(ctx, tx, &c, fmt.Errorf("call %d: %w", i, err), now)
		}
		calls[i] = render.Call{StaticCall: named}
	}
	rendered, _, err := render.ReadRendered(rec)
	if err != nil {
		return err
	}
	rendered.Calls, rendered.CallsFor = calls, digest
	if rec.Rendered, err = toMap(rendered); err != nil {
		return err
	}
	if render.IsChild(rec) {
		// Its parent renders it, with what the store holds of it.
		if rec, err = tx.Update(ctx, rec, nil); err != nil {
			return fmt.Errorf("keep the calls of %s %s: %w", rec.Object.Kind, rec.Object.Metadata.Name, err)
		}
	}
	// Rendered again, the target resolves the calls it now has.
	out, err := v.env.Render(ctx, rec)
	if err != nil {
		return failInvalid(ctx, tx, &c, err, now)
	}
	if err := out.Write(&rec, now); err != nil {
		return err
	}
	if _, err := tx.Update(ctx, rec, nil); err != nil {
		return fmt.Errorf("keep the calls of %s %s: %w", rec.Object.Kind, rec.Object.Metadata.Name, err)
	}
	if v, err = x.look(ctx, tx, c); err != nil {
		return err
	}
	if v.digest == "" {
		return stale(ctx, tx, &c, v, now)
	}
	c.Status.Digest, c.Status.Traits = v.digest, v.subject.Traits
	return c.Save(ctx, tx)
}

// failInvalid fails the Pending Run c whose target does not render with
// err.
func failInvalid(ctx context.Context, tx *store.Tx, c *Created, err error, now time.Time) error {
	if aerr := c.Advance(SpecInvalid, "", "the target does not render with its calls: "+err.Error(), now); aerr != nil {
		return aerr
	}
	return c.Save(ctx, tx)
}
