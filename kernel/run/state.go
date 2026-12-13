package run

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/value"
)

// ConditionAwaitingInput is the condition of an AwaitingInput Run, whose
// reason says what it waits for: AwaitingObligations, AwaitingRequest or
// AwaitingUnknown.
const ConditionAwaitingInput = "AwaitingInput"

// stateConditions are the conditions that State keeps in the status.
var stateConditions = []string{WaitingForLock, WaitingForRefs, ConditionAwaitingInput}

// StateOf returns where the Run whose status is st stands.
func StateOf(st kinds.RunStatus) State {
	s := State{Phase: st.Phase}
	for _, c := range st.Conditions {
		m, _ := c.(map[string]any)
		typ, _ := m["type"].(string)
		switch typ {
		case WaitingForLock, WaitingForRefs:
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
// explains a final phase other than Succeeded. lifecycle is as for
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
		cond.LastTransitionTime = now.UTC()
		m, err := toMap(cond)
		if err != nil {
			return err
		}
		st.Conditions = append(st.Conditions, m)
	}
	if o.NextAttempt {
		st.Attempt++
	}
	if o.Phase.Final() {
		st.FinishedAt = now.UTC().Format(time.RFC3339Nano)
		if o.Phase != kinds.PhaseSucceeded {
			st.Error = &kinds.RunError{Code: o.Code, Reason: o.Reason, Message: message, Retryable: o.Retryable}
			if st.Error.Reason == "" {
				st.Error.Reason = string(o.Phase)
			}
		}
	}
	return nil
}

// Save writes the status of c within tx. It fails with a conflict when the
// Run changed since c was read.
func (c *Created) Save(ctx context.Context, tx *store.Tx) error {
	// A final Run lets go of its lease; the record of it stays. A lease
	// that expired and went to another holder is not this Run's anymore.
	if l := c.Status.Lease; l != nil && c.Status.Phase.Final() {
		if err := tx.Release(ctx, store.ObjectKey(c.Spec.Target.UID), l.Holder); err != nil && !errors.Is(err, store.ErrInvalid) {
			return fmt.Errorf("write run %s: %w", c.Record.Object.Metadata.Name, err)
		}
	}
	st, err := toMap(c.Status)
	if err != nil {
		return err
	}
	rec := c.Record
	rec.Object.Status = st
	out, err := tx.Update(ctx, rec, nil)
	if err != nil {
		return fmt.Errorf("write run %s: %w", rec.Object.Metadata.Name, err)
	}
	c.Record = out
	return nil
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
