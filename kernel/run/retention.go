package run

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/store"
)

// How long the kernel keeps finished Runs.
const (
	// ShortRetention is how long a Run that succeeded is kept when its
	// action has the effect none or read, and ShortKeep how many of the
	// last such Runs of each target and action are kept however old.
	ShortRetention = 7 * 24 * time.Hour
	ShortKeep      = 100
	// LongRetention is how long every other finished Run is kept.
	LongRetention = 90 * 24 * time.Hour
)

// PruneRuns deletes, within tx, the finished Runs that are past their
// retention at now, and records on the target of one that was invoked that it
// was. A Run that has not finished is always kept, and so are those below it.
func PruneRuns(ctx context.Context, tx *store.Tx, now time.Time) (deleted int, err error) {
	short, long, err := finishedRuns(ctx, tx, now)
	if err != nil {
		return 0, err
	}
	var drop []Created
	for _, es := range short {
		slices.SortFunc(es, func(a, b entry) int { return b.finished.Compare(a.finished) })
		for i, e := range es {
			if i >= ShortKeep && now.Sub(e.finished) > ShortRetention {
				drop = append(drop, e.run)
			}
		}
	}
	for _, e := range long {
		if now.Sub(e.finished) > LongRetention {
			drop = append(drop, e.run)
		}
	}
	slices.SortFunc(drop, func(a, b Created) int {
		return cmp.Compare(a.Record.Object.Metadata.Name, b.Record.Object.Metadata.Name)
	})
	for _, c := range drop {
		// One above it that goes on, as after a kernel that stopped long ago, tells by it
		// which steps ran.
		if ended, err := Ended(ctx, tx, c); err != nil {
			return deleted, fmt.Errorf("prune runs: %w", err)
		} else if !ended {
			continue
		}
		if err := KeepInvoked(ctx, tx, c); err != nil {
			return deleted, fmt.Errorf("prune runs: %w", err)
		}
		rec := c.Record
		if err := tx.Delete(ctx, rec.Object.Key(), rec.Object.Metadata.ResourceVersion); err != nil {
			return deleted, fmt.Errorf("prune runs: %w", err)
		}
		deleted++
	}
	return deleted, nil
}

// Ended reports whether c has ended, and so has each Run above it, and what came of
// them is written: until then the kernel goes by them.
func Ended(ctx context.Context, tx *store.Tx, c Created) (bool, error) {
	for c.Status.Phase.Final() && !c.Unsettled() && !c.changedOutputs() {
		if c.Spec.ParentRun == "" {
			return true, nil
		}
		parent, err := Get(ctx, tx, c.Spec.ParentRun)
		if errors.Is(err, store.ErrNotFound) {
			return true, nil
		}
		if err != nil {
			return false, err
		}
		c = parent
	}
	return false, nil
}

// KeepInvoked records on the target of c, which is about to be deleted, that
// c was invoked, if it was, for Invoked to tell once c is gone.
func KeepInvoked(ctx context.Context, tx *store.Tx, c Created) error {
	if !wasInvoked(c) {
		return nil
	}
	return tx.MarkInvoked(ctx, c.Spec.Target.UID)
}

// entry is a finished Run and when it finished.
type entry struct {
	run      Created
	finished time.Time
}

// finishedRuns returns the finished Runs, those that are kept for a short
// time grouped by target and action, and the others.
func finishedRuns(ctx context.Context, tx *store.Tx, now time.Time) (short map[[2]string][]entry, long []entry, err error) {
	short = map[[2]string][]entry{}
	opts := store.ListOptions{APIVersion: kinds.APIVersion, Kind: kinds.Run}
	for {
		page, err := tx.List(ctx, opts)
		if err != nil {
			return nil, nil, fmt.Errorf("prune runs: %w", err)
		}
		for _, rec := range page.Items {
			c, err := Decode(rec)
			if err != nil {
				return nil, nil, err
			}
			if !c.Status.Phase.Final() || c.Unsettled() || c.changedOutputs() {
				// Its outcome is still to be written, as when the kernel stopped
				// before that and starts again long after.
				continue
			}
			e := entry{run: c, finished: finishedAt(c, now)}
			if readOnly(c.Status.Traits) && c.Status.Phase == kinds.PhaseSucceeded {
				k := [2]string{c.Spec.Target.UID, c.Spec.Action}
				short[k] = append(short[k], e)
			} else {
				long = append(long, e)
			}
		}
		if page.Continue == "" {
			return short, long, nil
		}
		opts.Continue = page.Continue
	}
}

// finishedAt returns when the Run c finished. A Run that does not say is
// treated as just finished, so that it is kept.
func finishedAt(c Created, now time.Time) time.Time {
	if t, err := time.Parse(time.RFC3339Nano, c.Status.FinishedAt); err == nil {
		return t
	}
	return now
}
