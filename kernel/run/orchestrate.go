package run

import (
	"context"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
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
		if x.Draining() {
			// Drain may have come after the Executor looked whether it did.
			if left, err := nothingWaits(ctx, tx, c); err != nil || left {
				return err
			}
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
		if err != nil || v.res == nil || remaining(c, boundOf(c, v.res), now) > 0 {
			return err
		}
		if err := stopOr(ctx, tx, &c, TimedOut, pastBound, now); err != nil {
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

// pastBound says why a Run of an orchestrator times out.
const pastBound = "the Run ran past the bound of its whole run"

// boundOf returns the bound of the whole Run c of an orchestrator, whose target renders as res,
// in milliseconds, or 0. The timeout that a step gives it bounds one invoke of a plugin, and
// the kernel, which invokes none, all of its steps.
func boundOf(c Created, res *render.Result) int64 {
	if c.Status.Composition && c.Spec.TimeoutMs > 0 {
		return c.Spec.TimeoutMs
	}
	return res.Actions[c.Spec.Action].TotalTimeoutMs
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
// or of one of its children, or a step, whose parent ended, or is gone, while it did
// not: it is to be cancelled, whether it ran already or not. One that was cancelled
// goes on, as its finally steps still run. One whose outcome is unknown is left to be
// resolved first.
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
		below := c.Spec.Surface == string(principal.Orchestrator) || c.Record.Object.Metadata.Labels[LabelStep] != ""
		if c.Spec.ParentRun == "" || !below || s.Phase.Final() ||
			s.Phase == kinds.PhaseUnknown || s.Awaiting == AwaitingUnknown || c.Status.Cancelling {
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
	x.cancelEach(ctx, names, cancelFollows)
}

// cancelEach is cancelAll by who.
func (x *Executor) cancelEach(ctx context.Context, names []string, who cancelBy) {
	for _, child := range names {
		if _, err := x.cancel(ctx, child, who); err != nil && !isFinished(err) {
			x.opts.Logger.ErrorContext(ctx, "cancel child run", "run", child, "err", err)
		}
	}
}

// waitForNext makes the Running Run c of an orchestrator, which was not invoked now, wait
// for nothing but the next kernel, which goes on with the same attempt.
func waitForNext(ctx context.Context, tx *store.Tx, c *Created, now time.Time) error {
	invoked := c.Status.Invoked
	if err := c.Advance(Waits, "", "", now); err != nil {
		return err
	}
	c.Status.Invoked = invoked
	return c.Save(ctx, tx)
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

// planCalls finishes the dry run of the orchestrator c, whose calls are calls, if they are
// known: its plan lists each call with the effective traits of
// its action, with a warning for each that is said to be irreversible, and no
// plugin is asked.
func planCalls(ctx context.Context, tx *store.Tx, c *Created, calls []render.Call, known bool, cat *catalog.Catalog, now time.Time) error {
	changes := make([]any, 0, len(calls))
	var warnings []any
	for _, call := range calls {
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
		if call.Traits.Reversibility == kinds.Irreversible && !call.Assumed {
			warnings = append(warnings, fmt.Sprintf("%s of %s/%s cannot be undone", call.Action, kind, name))
		}
		traits, err := toMap(call.Traits)
		if err != nil {
			return err
		}
		changes = append(changes, map[string]any{"target": kind + "/" + name, "op": "call", "summary": summary, "traits": traits})
	}
	plan := map[string]any{"changes": changes}
	if !known {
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
