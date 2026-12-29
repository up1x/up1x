package run

import (
	"context"
	"fmt"
	"time"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/store"
)

// RetryBackoff is the wait before the automatic retry of an attempt: 10s
// before attempt 2, 20s before attempt 3.
func RetryBackoff(attempt int) time.Duration {
	if attempt < 2 {
		return 0
	}
	return 10 * time.Second << (attempt - 2)
}

// mayRetry reports whether an action with traits may run again by itself
// after an unknown outcome: one that changes nothing, or that writes and
// is idempotent.
func mayRetry(t kinds.Traits) bool {
	switch t.Effect {
	case kinds.EffectNone, kinds.EffectRead:
		return true
	case kinds.EffectWrite:
		return t.Idempotent != nil && *t.Idempotent
	}
	return false
}

// leavesRoot reports whether the Run c writes with privilege root itself. Its
// program may still run once its plugin is gone, as a kernel that is not root
// cannot stop it, so c never runs again by itself beside it.
func leavesRoot(c *Created) bool {
	t := c.Status.Traits.Complete()
	return t.Effect == kinds.EffectWrite && t.Privilege == kinds.PrivilegeRoot &&
		!c.Status.Composition && !c.Status.Orchestrator && !c.Spec.DryRun
}

// ResolveUnknown decides what the Unknown Run c leads to, within tx: another
// attempt (Running, with the next attempt number) of an action that may run
// again while it has attempts left, unless it leaves a program of root (leavesRoot); Failed UnknownRetriesExhausted for an
// action with the effect none or read whose attempts ran out; or else an
// Input of type choice that asks what happened. A Run on a Composition runs
// again by itself, as an orchestrator does: its child Runs are found again
// by their keys, and each follows its own outcome. The kernel calls it when it
// starts too, for the Runs it finds Unknown, once the processes left over
// are killed.
func ResolveUnknown(ctx context.Context, tx *store.Tx, c *Created, now time.Time) error {
	return resolveUnknown(ctx, tx, c, now, true, "", "")
}

// resolveUnknown is ResolveUnknown, whose Input says note after why the
// outcome is unknown. why, when it is known better than that the plugin stopped or timed
// out, such as "it ran longer than its timeout of 5m", is also the message of the condition
// that says what the Run awaits. Unless again is set, as for a Run that was cancelled, c
// does not run again by itself, as though it had no attempts left.
func resolveUnknown(ctx context.Context, tx *store.Tx, c *Created, now time.Time, again bool, why, note string) error {
	if c.Status.Phase != kinds.PhaseUnknown {
		return fmt.Errorf("resolve run %s: it is %s, not Unknown", c.Record.Object.Metadata.Name, c.Status.Phase)
	}
	t := c.Status.Traits
	if note == "" && leavesRoot(c) {
		note = " A program that it ran as root may still run."
	}
	switch {
	case again && !leavesRoot(c) && (mayRetry(t) || c.Status.Composition || c.Status.Orchestrator) && c.Status.Attempt < MaxAutomaticAttempts:
		if err := c.Advance(RetryAutomatically, "", "", now); err != nil {
			return err
		}
		return c.Save(ctx, tx)
	case mayRetry(t) && t.Effect != kinds.EffectWrite && !c.Status.Composition:
		msg := fmt.Sprintf("the outcome of %d attempts is unknown", c.Status.Attempt)
		if why != "" {
			msg += ": " + why
		}
		if err := c.Advance(RetriesExhausted, "", msg, now); err != nil {
			return err
		}
		return c.Save(ctx, tx)
	}
	if err := c.Advance(AskUnknown, "", why, now); err != nil {
		return err
	}
	if why == "" {
		why = "the plugin stopped or timed out during the action"
	}
	name := c.Record.Object.Metadata.Name
	in := kinds.InputSpec{
		RunRef: name, Type: kinds.InputChoice, Policies: []string{},
		Prompt: fmt.Sprintf("The outcome of %s %s on %s/%s is unknown: %s. It may have taken effect all the same.%s "+
			"Check the tool, then answer %s to run it again, %s if it took effect, which ends the Run as Succeeded, or %s if it did not, which ends it as Failed.",
			name, c.Spec.Action, c.Spec.Target.Kind, c.Spec.Target.Name, why, note,
			kinds.AnswerRetry, kinds.AnswerAssumeSucceeded, kinds.AnswerAssumeFailed),
		Schema: map[string]any{"type": "string", "enum": []any{
			kinds.AnswerRetry, kinds.AnswerAssumeSucceeded, kinds.AnswerAssumeFailed,
		}},
		Quorum:    1,
		Digest:    c.Status.Digest,
		ExpiresAt: now.Add(UnknownExpiry).UTC().Format(time.RFC3339Nano),
	}
	rec, err := encodeInput(fmt.Sprintf("%s-unknown-%d", name, c.Status.Attempt), in, kinds.InputStatus{Phase: kinds.InputPending})
	if err != nil {
		return err
	}
	rec, err = tx.Create(ctx, rec, nil)
	if err != nil {
		return fmt.Errorf("write input: %w", err)
	}
	c.Status.Obligations = []kinds.Obligation{{Input: rec.Object.Metadata.Name}}
	return c.Save(ctx, tx)
}
