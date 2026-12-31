package apply

import (
	"context"
	"errors"
	"maps"
	"time"

	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/rbac"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
)

// keepRounds is how often keepChildren goes on with what it rendered again.
//
// shortcut: Compositions that read each other's children in a longer chain are
// written by the next apply; count them when one is seen.
const keepRounds = 100

// keepChildren writes, on behalf of whoever set the spec of each last, the children of the Compositions among keys
// that no Run converges, and forgets those that they no longer have. What depends on
// such a child renders again as rerender does, whose changes it returns, and the
// Compositions among that have their turn in the next round.
func (a *Applier) keepChildren(ctx context.Context, tx *store.Tx, r *Renderer, rs *rights, keys []object.Key, keep bool, bad *invalidObjects, now time.Time) ([]Change, error) {
	var out []Change
	for range keepRounds {
		wrote := map[object.Key]bool{}
		for _, key := range keys {
			if err := a.keepOne(ctx, tx, r, rs, key, keep, bad, wrote, now); err != nil {
				return nil, err
			}
		}
		if len(wrote) == 0 {
			break
		}
		changes, err := a.rerender(ctx, tx, r, rs, nil, wrote, false, keep, bad, now)
		if err != nil {
			return nil, err
		}
		keys = nil
		for _, ch := range changes {
			keys = append(keys, ch.Target.Key())
		}
		out = append(out, changes...)
	}
	return out, nil
}

// keepOne is keepChildren for the object of key, and adds the keys of the children that
// it wrote or forgot to wrote. A Composition that no longer renders with them is an
// error, as for rerender, unless keep is set or bad takes it.
func (a *Applier) keepOne(ctx context.Context, tx *store.Tx, r *Renderer, rs *rights, key object.Key, keep bool, bad *invalidObjects, wrote map[object.Key]bool, now time.Time) error {
	rec, err := tx.Get(ctx, key)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if !run.KeepsChildren(rec, a.Catalog) || deleting(rec) {
		return nil
	}
	// Not whoever caused this: a Trigger among the children runs what the Composition says,
	// with the rights of its own author.
	by, _, ok, err := run.LastApplier(ctx, tx, key)
	if err != nil || !ok {
		return err
	}
	var j *rbac.Judge
	if rs != nil {
		if j, err = a.judge(ctx, tx, by, rs.judge.Surface); err != nil {
			return err
		}
	}
	failed := failure(rec) != ""
	kept, err := run.KeepChildren(ctx, tx, a.env(r), rec, by, j, now)
	if err != nil {
		return err
	}
	for _, k := range kept.Wrote {
		wrote[k] = true
	}
	if rec, err = tx.Get(ctx, key); err != nil {
		return err
	}
	if why := failure(rec); why != "" && !failed && !keep {
		if err := renderError(rec.Object, problem("%s", why)); !bad.add(&rec, err) {
			return err
		}
	}
	if kept.Result == nil {
		return nil
	}
	return a.forgetGone(ctx, tx, rec, kept.Result, wrote)
}

// forgetGone forgets the children of the Composition parent, rendered as res, that it
// no longer has, and those of the Compositions in it, and adds their keys to gone. One
// that a Run was invoked on, and whose kind has a delete, stays, as what it made may
// exist. So does one that is observed, or has a child that is: forgotten, it would come
// back as one that up1x deletes.
func (a *Applier) forgetGone(ctx context.Context, tx *store.Tx, parent store.Record, res *render.Result, gone map[object.Key]bool) error {
	recs, err := childrenOf(ctx, tx, parent, res)
	if err != nil {
		return err
	}
	for _, rec := range recs {
		if c := res.Child(rec.Object.APIVersion, rec.Object.Kind, rec.Object.Metadata.Name); c != nil {
			if c.Result.Kind.Composition() != nil {
				if err := a.forgetGone(ctx, tx, rec, c.Result, gone); err != nil {
					return err
				}
			}
			continue
		}
		tree := map[object.Key]bool{rec.Object.Key(): true}
		if err := treeKeys(ctx, tx, rec, tree); err != nil {
			return err
		}
		if kept, err := anyObserved(ctx, tx, tree); err != nil {
			return err
		} else if kept {
			continue
		}
		if !a.onlyForgotten(rec) {
			invoked, err := run.Invoked(ctx, tx, rec)
			if err != nil {
				return err
			}
			if invoked {
				continue
			}
		}
		maps.Copy(gone, tree)
		if err := forgetObject(ctx, tx, rec); err != nil {
			return err
		}
	}
	return nil
}

// anyObserved reports whether an object of keys says that it is observed.
func anyObserved(ctx context.Context, tx *store.Tx, keys map[object.Key]bool) (bool, error) {
	for key := range keys {
		if rec, err := tx.Get(ctx, key); err != nil || rec.Object.Metadata.Observed() {
			return err == nil, err
		}
	}
	return false, nil
}

// childrenOf returns the records of the children of the Composition parent, rendered as
// res, also of those that it no longer has.
func childrenOf(ctx context.Context, tx *store.Tx, parent store.Record, res *render.Result) ([]store.Record, error) {
	opts := store.ListOptions{Labels: map[string]string{render.LabelParent: res.ParentLabel(parent.Object.Metadata.Name)}}
	var out []store.Record
	for {
		page, err := tx.List(ctx, opts)
		if err != nil {
			return nil, err
		}
		for _, rec := range page.Items {
			if !render.IsChild(rec) {
				continue
			}
			if _, uid := render.ParentKey(rec); uid == parent.Object.Metadata.UID {
				out = append(out, rec)
			}
		}
		if page.Continue == "" {
			return out, nil
		}
		opts.Continue = page.Continue
	}
}
