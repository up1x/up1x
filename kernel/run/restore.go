package run

import (
	"context"
	"fmt"
	"time"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/store"
)

// Restore readies, within tx, the Runs of a store just restored from a
// backup, before any of them is taken up, so that no effect is sent again
// that the store backed up may have sent since: a Run that may change
// something and has not been invoked, Pending or awaiting an Input other
// than about an unknown outcome, becomes Stale with the reason Restored;
// a Run that was being invoked becomes Unknown, which the kernel then
// resolves as it does after a crash. It returns how many Runs became
// Stale and Unknown.
func Restore(ctx context.Context, tx *store.Tx, now time.Time) (stale, unknown int, err error) {
	opts := store.ListOptions{APIVersion: kinds.APIVersion, Kind: kinds.Run}
	for {
		page, err := tx.List(ctx, opts)
		if err != nil {
			return 0, 0, fmt.Errorf("list runs: %w", err)
		}
		for _, rec := range page.Items {
			phase, err := restoreRun(ctx, tx, rec, now)
			if err != nil {
				return 0, 0, err
			}
			switch phase {
			case kinds.PhaseStale:
				stale++
			case kinds.PhaseUnknown:
				unknown++
			default:
			}
		}
		if page.Continue == "" {
			return stale, unknown, nil
		}
		opts.Continue = page.Continue
	}
}

// restoreRun readies the Run of rec as Restore says, and returns the phase
// it entered, or "" when it stays as it is.
func restoreRun(ctx context.Context, tx *store.Tx, rec store.Record, now time.Time) (kinds.Phase, error) {
	c, err := Decode(rec)
	if err != nil {
		return "", err
	}
	s := StateOf(c.Status)
	switch {
	case s.Phase == kinds.PhaseRunning && s.Condition != WaitingForChildren:
		if err := c.Advance(Restored, "", "", now); err != nil {
			return "", err
		}
	case (s.Phase == kinds.PhasePending || (s.Phase == kinds.PhaseAwaitingInput && s.Awaiting != AwaitingUnknown)) &&
		!readOnly(c.Status.Traits.Complete()):
		if err := c.Advance(Restored, "", "the store was restored from a backup; ask for the Run again", now); err != nil {
			return "", err
		}
		if err := staleInputs(ctx, tx, rec.Object.Metadata.Name); err != nil {
			return "", err
		}
	default:
		return "", nil
	}
	return c.Status.Phase, c.Save(ctx, tx)
}
