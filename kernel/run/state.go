package run

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/up1x/up1x/kernel/events"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/value"
)

// ConditionAwaitingInput is the condition of an AwaitingInput Run, whose
// reason says what it waits for: AwaitingObligations, AwaitingRequest or
// AwaitingUnknown.
const ConditionAwaitingInput = "AwaitingInput"

// stateConditions are the conditions that State keeps in the status, and
// the ones that a transition removes.
var stateConditions = []string{WaitingForLock, WaitingForRefs, WaitingForChildren, ConditionAwaitingInput, ConditionWorkspaceNotLoaded}

// StateOf returns where the Run whose status is st stands.
func StateOf(st kinds.RunStatus) State {
	s := State{Phase: st.Phase, Timer: st.Waiting != nil && st.Waiting.WakeAt != ""}
	for _, c := range st.Conditions {
		m, _ := c.(map[string]any)
		typ, _ := m["type"].(string)
		switch typ {
		case WaitingForLock, WaitingForRefs, WaitingForChildren:
			s.Condition = typ
		case ConditionAwaitingInput:
			s.Awaiting, _ = m["reason"].(string)
		default:
		}
	}
	return s
}

// Advance moves the Run c on e, in memory: it changes the phase, the
// conditions and, for a final phase, finishedAt and the error. message
// explains a final phase other than Succeeded, or what the Run waits for. lifecycle is as for
// Transition.
func (c *Created) Advance(e Event, lifecycle, message string, now time.Time) error {
	o, err := Transition(StateOf(c.Status), e, lifecycle)
	if err != nil {
		return err
	}
	st := &c.Status
	st.Phase = o.Phase
	st.Conditions = slices.DeleteFunc(slices.Clone(st.Conditions), func(c any) bool {
		m, _ := c.(map[string]any)
		typ, _ := m["type"].(string)
		return slices.Contains(stateConditions, typ)
	})
	var cond *object.Condition
	switch {
	case o.Condition != "":
		cond = &object.Condition{Type: o.Condition, Status: object.ConditionTrue}
	case o.Awaiting != "":
		cond = &object.Condition{Type: ConditionAwaitingInput, Status: object.ConditionTrue, Reason: o.Awaiting}
	}
	if cond != nil {
		cond.LastTransitionTime, cond.Message = now.UTC(), cutText(message)
		m, err := toMap(cond)
		if err != nil {
			return err
		}
		st.Conditions = append(st.Conditions, m)
	}
	if o.NextAttempt {
		st.Attempt++
	}
	if e == InputRequested || e == Waits || o.Phase == kinds.PhaseUnknown {
		st.Invoked = true
	}
	if o.Condition != WaitingForChildren {
		st.Waiting = nil
	}
	if o.Phase.Final() {
		st.Cancelling, st.EndsAs, st.Judged = false, nil, nil
		st.FinishedAt = now.UTC().Format(time.RFC3339Nano)
		if o.Phase != kinds.PhaseSucceeded {
			st.Error = &kinds.RunError{Code: o.Code, Reason: o.Reason, Message: cutText(message), Retryable: o.Retryable}
			if st.Error.Reason == "" {
				st.Error.Reason = string(o.Phase)
			}
		}
	}
	return nil
}

// ConditionMessage returns the message of the condition typ of st, or "".
func ConditionMessage(st kinds.RunStatus, typ string) string {
	for _, c := range st.Conditions {
		if m, _ := c.(map[string]any); m["type"] == typ {
			text, _ := m["message"].(string)
			return text
		}
	}
	return ""
}

// WaitsFor returns what a Run with the status st waits for before it starts, to follow its
// name in a sentence, such as "waits for run/<name>, which runs on the same object". It is
// "" for a Run that waits for no other.
func WaitsFor(st kinds.RunStatus) string { return ConditionMessage(st, WaitingForLock) }

// WaitsForRun returns the name of the Run in WaitsFor, or "".
func WaitsForRun(st kinds.RunStatus) string {
	rest, _ := strings.CutPrefix(WaitsFor(st), "waits for "+HolderPrefix)
	name, _, _ := strings.Cut(rest, ",")
	return name
}

// maxErrorText is the most that the message, the reason and the details of the
// error of a Run each take, so that a page of Runs fits a message whatever their
// plugins answered.
const maxErrorText = 64 << 10

// cutText returns text, or its first maxErrorText bytes and how many more there
// were.
func cutText(text string) string {
	n := characterAt(text, maxErrorText)
	if n == len(text) {
		return text
	}
	return fmt.Sprintf("%s ... (%d more bytes left out)", text[:n], len(text)-n)
}

// Save writes the status of c within tx, and an entry of the audit log
// when its phase changed, Policy judged it, or one of its Inputs was
// answered. It fails with a conflict when
// the Run changed since c was read. The writes of tx are made for the Run.
func (c *Created) Save(ctx context.Context, tx *store.Tx) error {
	tx.MadeBy(c.Record.Object.Metadata.Name)
	return c.SaveAside(ctx, tx)
}

// SaveAside is Save within a tx whose writes are not made for the Run, such
// as an apply that supersedes it: their changes do not name it.
func (c *Created) SaveAside(ctx context.Context, tx *store.Tx) error {
	// A final Run lets go of its lease; the record of it stays. A lease
	// that expired and went to another holder is not this Run's anymore.
	if l := c.Status.Lease; l != nil && c.Status.Phase.Final() {
		for _, key := range leaseKeys(c.Spec.Target) {
			if err := tx.Release(ctx, key, l.Holder); err != nil && !errors.Is(err, store.ErrInvalid) {
				return fmt.Errorf("write run %s: %w", c.Record.Object.Metadata.Name, err)
			}
		}
	}
	before, _ := c.Record.Object.Status["phase"].(string)
	st, err := toMap(c.Status)
	if err != nil {
		return err
	}
	rec := c.Record
	rec.Object.Status = st
	ends := c.Status.Phase.Final() && !kinds.Phase(before).Final() && !c.Spec.DryRun
	settles := c.Lifecycle() != "" || c.Status.Composition
	if ends && !settles && c.changedOutputs() {
		later, err := settlesLater(ctx, tx, *c)
		if err != nil {
			return fmt.Errorf("write run %s: %w", rec.Object.Metadata.Name, err)
		}
		settles = !later
	}
	if ends && settles {
		// The outcome goes into the target once, through the Executor. Any
		// Run on a Composition may have changed the outputs of its children.
		rec.Object.Metadata.Labels = maps.Clone(rec.Object.Metadata.Labels)
		rec.Object.Metadata.Labels[LabelSettle] = SettlePending
	}
	out, err := tx.Update(ctx, rec, nil)
	if err != nil {
		return fmt.Errorf("write run %s: %w", rec.Object.Metadata.Name, err)
	}
	c.Record = out
	if c.Status.Phase.Final() && !kinds.Phase(before).Final() {
		// The temporary Secrets and the sensitive blobs of a Run go once
		// it has ended, however it ended.
		if err := dropTemporarySecrets(ctx, tx, rec.Object.Metadata.Name); err != nil {
			return fmt.Errorf("write run %s: %w", rec.Object.Metadata.Name, err)
		}
		if err := tx.DropSensitiveBlobs(ctx, rec.Object.Metadata.UID); err != nil {
			return fmt.Errorf("write run %s: %w", rec.Object.Metadata.Name, err)
		}
	}
	if before != string(c.Status.Phase) || c.judged != nil || c.answer != nil {
		e := c.auditEntry()
		e.Policies, e.Answer = c.judged, c.answer
		c.judged, c.answer = nil, nil
		stored, err := tx.AppendAudit(ctx, e)
		if err != nil {
			return fmt.Errorf("write run %s: %w", rec.Object.Metadata.Name, err)
		}
		if before != string(c.Status.Phase) {
			return c.phaseEvent(ctx, tx, stored)
		}
	}
	return nil
}

// phaseEvent adds to the event log, within tx, the event of c entering the
// phase that the audit entry e records. Its id holds the number of e, so a
// phase entered again is another event.
func (c *Created) phaseEvent(ctx context.Context, tx *store.Tx, e store.AuditEntry) error {
	name := c.Record.Object.Metadata.Name
	id := fmt.Sprintf("%s/%s/%d", c.Record.Object.Metadata.UID, e.Phase, e.Seq)
	data := map[string]any{
		"run": name, "phase": e.Phase, "reason": e.Reason, "action": c.Spec.Action, "target": c.Spec.Target,
	}
	if c.Spec.ParentRun != "" {
		data["parentRun"] = c.Spec.ParentRun
	}
	ev := events.System(events.TypeRunPhase, id, kinds.Run, name, name, data, e.At)
	if err := events.Append(ctx, tx, ev, c.Spec.Depth); err != nil {
		return fmt.Errorf("write run %s: %w", name, err)
	}
	return nil
}

// auditEntry returns the entry of the audit log about the Run c as it
// stands.
func (c *Created) auditEntry() store.AuditEntry {
	e := store.AuditEntry{
		Run:       c.Record.Object.Metadata.Name,
		Principal: c.Spec.Principal, CreatedBy: c.Spec.CreatedBy, Surface: c.Spec.Surface,
		Traceparent: c.Spec.Traceparent, Client: c.Spec.Client,
		Target: store.AuditTarget{APIVersion: c.Spec.Target.APIVersion, Kind: c.Spec.Target.Kind, Name: c.Spec.Target.Name},
		Action: c.Spec.Action, CallerDir: c.Spec.CallerDir, Traits: c.Status.Traits,
		Phase: string(c.Status.Phase),
	}
	switch s := StateOf(c.Status); {
	case c.Status.Error != nil:
		e.Reason = c.Status.Error.Reason
	case s.Condition != "":
		e.Reason = s.Condition
	case s.Awaiting != "":
		e.Reason = s.Awaiting
	}
	return e
}

// leaseKeys returns the keys of the leases that a Run on target may hold:
// the one on the object, and the one on its kind.
func leaseKeys(target kinds.ObjectRef) []store.LeaseKey {
	group, _, _ := strings.Cut(target.APIVersion, "/")
	return []store.LeaseKey{store.ObjectKey(target.UID), store.KindKey(group, target.Kind)}
}

// Get reads the Run named name within tx.
func Get(ctx context.Context, tx *store.Tx, name string) (Created, error) {
	rec, err := tx.Get(ctx, object.Key{APIVersion: kinds.APIVersion, Kind: kinds.Run, Namespace: object.DefaultNamespace, Name: name})
	if err != nil {
		return Created{}, fmt.Errorf("read run %s: %w", name, err)
	}
	return Decode(rec)
}

// decodeInto reads the value v of the value model into dst.
func decodeInto(v map[string]any, dst any) error {
	return value.UnmarshalValue(value.Clone(v), dst)
}

// Lifecycle returns the step of the lifecycle of its target that c carries
// out, LifecycleConverge, LifecycleDelete or LifecycleAdopt, or empty for
// another Run.
func (c Created) Lifecycle() string {
	return c.Record.Object.Metadata.Labels[LabelLifecycle]
}

// changedOutputs reports whether c changed the outputs of its target, and what
// reads them has not rendered again for it.
func (c Created) changedOutputs() bool {
	return c.Record.Object.Metadata.Labels[LabelSettle] == SettleOutputs
}

// settlesLater reports whether what reads the outputs that c changed waits for a Run above c
// that has not ended, of an orchestrator or of an action with steps: rendered again, it would
// stop that one before its next step, or make the step Stale. A Run on a Composition that
// converges or deletes its children renders them with those outputs anyway, as it goes on to
// the next one.
func settlesLater(ctx context.Context, tx *store.Tx, c Created) (bool, error) {
	for at := c; at.Spec.ParentRun != ""; {
		parent, err := Get(ctx, tx, at.Spec.ParentRun)
		if errors.Is(err, store.ErrNotFound) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		labels := at.Record.Object.Metadata.Labels
		ofSteps := parent.Status.Orchestrator || labels[LabelParentRun] != "" && labels[LabelStep] != ""
		if ofSteps && !parent.Status.Phase.Final() {
			return true, nil
		}
		at = parent
	}
	return false, nil
}

// Unsettled reports whether c has ended and its outcome has not been
// written into its target yet.
func (c Created) Unsettled() bool {
	return c.Record.Object.Metadata.Labels[LabelSettle] == SettlePending
}

// hasCondition reports whether st has a condition of type typ.
func hasCondition(st kinds.RunStatus, typ string) bool {
	return slices.ContainsFunc(st.Conditions, func(c any) bool {
		m, _ := c.(map[string]any)
		return m["type"] == typ
	})
}
