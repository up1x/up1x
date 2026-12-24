package apply

import (
	"context"
	"fmt"
	"slices"

	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
)

// onlyForgotten reports whether a delete of rec forgets it, as its kind has none,
// it is observed, or it is data.
func (a *Applier) onlyForgotten(rec store.Record) bool {
	k, lc := lifecycleOf(a.Catalog, rec)
	return lc == nil || lc.Delete == "" || rec.Object.Metadata.Ownership == object.Observed || (k != nil && k.Spec != nil && k.Spec.Owner.Data)
}

// goesFirst adds d, which is deleted with rec, to deps when it refers to rec, and
// otherwise to calls, as it calls rec, unless rec needs it itself.
func goesFirst(ctx context.Context, tx *store.Tx, rec, d store.Record, deps, calls *[]render.ObjectRef) error {
	if slices.Contains(d.DependsOn, rec.Object.Key()) {
		*deps = append(*deps, refOf(d.Object))
		return nil
	}
	both, err := run.Needs(ctx, tx, rec, d.Object.Key())
	if err == nil && !both {
		*calls = append(*calls, refOf(d.Object))
	}
	return err
}

// markForgotten records in rec, which is only forgotten, the Run named name that
// deletes what refers to it, after which it is, or with an empty name that it
// stays.
func markForgotten(ctx context.Context, tx *store.Tx, rec store.Record, name string) error {
	status := cloneStatus(rec.Object.Status)
	if status[run.StatusDeletionRequested] = name; name == "" {
		delete(status, run.StatusDeletionRequested)
	}
	if len(status) == 0 {
		status = nil
	}
	rec.Object.Status = status
	if _, err := tx.Update(ctx, rec, nil); err != nil {
		return fmt.Errorf("mark %s for deletion: %w", describe(rec.Object), err)
	}
	return nil
}

// forgetAfter decides, once c, a Run of a delete, has ended and its outcome is in
// its target, about the objects marked to be forgotten after it: those that
// nothing refers to any more are forgotten, those that still wait are marked with
// a Run that is under way, and those that something refers to that stays, stay too.
// So does one whose kind has a delete by now: only a Run may delete it, which
// another delete of it asks for.
func (a *Applier) forgetAfter(ctx context.Context, tx *store.Tx, c run.Created) error {
	if c.Lifecycle() != run.LifecycleDelete {
		return nil
	}
	ended := c.Record.Object.Metadata.Name
	marked, err := tx.MarkedForDeletion(ctx, ended)
	if err != nil {
		return err
	}
	for stuck := false; len(marked) > 0; {
		var undecided []store.Record
		for _, rec := range marked {
			state, by, err := run.CheckReferrers(ctx, tx, rec, ended)
			switch {
			case err != nil:
				return err
			case !a.onlyForgotten(rec):
				err = markForgotten(ctx, tx, rec, "")
			case state == run.RefsDone:
				err = forgetObject(ctx, tx, rec)
			case state == run.RefsBroken, stuck:
				err = markForgotten(ctx, tx, rec, "")
			case by != ended:
				err = markForgotten(ctx, tx, rec, by)
			default:
				// It follows another one of marked.
				undecided = append(undecided, rec)
			}
			if err != nil {
				return err
			}
		}
		// Those that refer to each other alone, which nothing makes, would never be
		// decided: they stay.
		marked, stuck = undecided, len(undecided) == len(marked)
	}
	return nil
}
