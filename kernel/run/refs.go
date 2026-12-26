package run

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/store"
)

// Refs is how the objects that a Run of the lifecycle of its target waits
// for stand.
type Refs int

// How the objects that a Run waits for stand.
const (
	// RefsDone: the Run waits for nothing.
	RefsDone Refs = iota
	// RefsWait: the Run waits.
	RefsWait
	// RefsBroken: what the Run waited for will not come; it fails.
	RefsBroken
)

// CheckRefs returns how the objects that a Run of the step lifecycle on
// target waits for stand, with why when it fails, cat giving their kinds.
//
// A converge waits for the objects that its target refers to: each until
// its own converge path ends, with its generation converged, and one whose
// kind has no converge, or which is observed, until it has outputs. A path
// that ended without converging breaks the wait. One that only stops its target,
// as suspend in the spec says, needs none of them; a Composition does, for its
// children.
//
// A delete waits as CheckReferrers says.
func CheckRefs(ctx context.Context, tx *store.Tx, target store.Record, lifecycle string, cat *catalog.Catalog) (Refs, string, error) {
	switch lifecycle {
	case LifecycleConverge:
		if target.Effective["suspend"] == true && !composed(target, cat) {
			return RefsDone, "", nil
		}
		return checkUpstream(ctx, tx, target, cat)
	case LifecycleDelete:
		return CheckReferrers(ctx, tx, target, "")
	default:
		return RefsDone, "", nil
	}
}

// composed reports whether target is a Composition.
func composed(target store.Record, cat *catalog.Catalog) bool {
	k, err := cat.ForObject(target.Object.APIVersion, target.Object.Kind)
	return err == nil && k.Composition() != nil
}

func checkUpstream(ctx context.Context, tx *store.Tx, target store.Record, cat *catalog.Catalog) (Refs, string, error) {
	out := RefsDone
	own, err := childKeys(target)
	if err != nil {
		return 0, "", err
	}
	for _, key := range target.DependsOn {
		if own[key] {
			// A Composition converges its own children in its Run.
			continue
		}
		if key.APIVersion == kinds.APIVersion && key.Kind == kinds.Secret {
			// A Secret has no outputs: the Run reads its value when it
			// resolves it.
			continue
		}
		rec, err := tx.Get(ctx, key)
		if errors.Is(err, store.ErrNotFound) {
			return RefsBroken, fmt.Sprintf("%s %s, which it refers to, does not exist", key.Kind, key.Name), nil
		}
		if err != nil {
			return 0, "", err
		}
		runs, err := ForTarget(ctx, tx, rec.Object.Metadata.UID, LifecycleConverge)
		if err != nil {
			return 0, "", err
		}
		if anyOpen(runs) {
			out = RefsWait
			continue
		}
		if !MustConverge(rec, cat) {
			if rec.Object.Status["outputs"] == nil {
				out = RefsWait
			}
			continue
		}
		if ConvergedGeneration(rec) >= rec.Object.Metadata.Generation {
			continue
		}
		why := fmt.Sprintf("%s %s that it refers to is not converged", key.Kind, key.Name)
		if len(runs) > 0 {
			last := runs[len(runs)-1]
			why = fmt.Sprintf("the converge of %s %s, which it refers to, ended %s (Run %s)", key.Kind, key.Name, last.Status.Phase, last.Record.Object.Metadata.Name)
		}
		return RefsBroken, why, nil
	}
	return out, "", nil
}

// CheckReferrers returns how the objects that refer to target, which is to be
// deleted, stand: it waits for those that are deleted too, until they are gone,
// and for those that call it, unless it needs them itself. One that is still
// there, with no delete under way, breaks the wait.
//
// It also returns why, when that is so, and while target waits the name of a Run
// that it waits for. ended, when it is not empty, is a Run whose outcome is being
// written: it deletes nothing any more, and is named only when target waits for
// nothing but objects that themselves are to be forgotten after it.
func CheckReferrers(ctx context.Context, tx *store.Tx, target store.Record, ended string) (Refs, string, error) {
	deps, err := tx.Dependents(ctx, target.Object.Key())
	if err != nil {
		return 0, "", err
	}
	out, by := RefsDone, ""
	for _, d := range deps {
		if !slices.Contains(d.DependsOn, target.Object.Key()) {
			// It only calls the target, which waits for it too when it is one of
			// those that the target needs itself.
			both, err := Needs(ctx, tx, target, d.Object.Key())
			if err != nil {
				return 0, "", err
			}
			if both {
				continue
			}
		}
		name, err := deletionOf(ctx, tx, d, ended)
		if err != nil {
			return 0, "", err
		}
		if name == "" {
			return RefsBroken, fmt.Sprintf("%s %s still refers to it", d.Object.Kind, d.Object.Metadata.Name), nil
		}
		if out = RefsWait; by == "" || by == ended {
			by = name
		}
	}
	return out, by, nil
}

// deletionOf returns the name of the Run under way that deletes rec, or after
// which rec is forgotten, or "" when there is none. ended is as CheckReferrers
// has it.
func deletionOf(ctx context.Context, tx *store.Tx, rec store.Record, ended string) (string, error) {
	runs, err := ForTarget(ctx, tx, rec.Object.Metadata.UID, LifecycleDelete)
	if err != nil {
		return "", err
	}
	for _, c := range runs {
		if name := c.Record.Object.Metadata.Name; name != ended && anyOpen([]Created{c}) {
			return name, nil
		}
	}
	marked, _ := rec.Object.Status[StatusDeletionRequested].(string)
	if marked == "" || marked == ended {
		return marked, nil
	}
	c, err := Get(ctx, tx, marked)
	if errors.Is(err, store.ErrNotFound) || err == nil && !anyOpen([]Created{c}) {
		return "", nil
	}
	return marked, err
}

// Needs reports whether rec depends on or calls the object of key, directly or
// through others.
func Needs(ctx context.Context, tx *store.Tx, rec store.Record, key object.Key) (bool, error) {
	seen := map[object.Key]bool{}
	queue := slices.Concat(rec.DependsOn, rec.Calls)
	for len(queue) > 0 {
		k := queue[0]
		queue = queue[1:]
		if k == key {
			return true, nil
		}
		if seen[k] {
			continue
		}
		seen[k] = true
		next, err := tx.Get(ctx, k)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return false, err
		}
		queue = slices.Concat(queue, next.DependsOn, next.Calls)
	}
	return false, nil
}

func anyOpen(runs []Created) bool {
	for _, c := range runs {
		// A Run whose outcome is not in its target yet is still open.
		if (!c.Status.Phase.Final() || c.Unsettled()) && !c.Spec.DryRun {
			return true
		}
	}
	return false
}

// MustConverge reports whether the object of rec, of a kind that cat
// holds, gets Runs of its converge: its kind has one, it is not observed,
// and it is not a child of a Composition, which converges its children.
func MustConverge(rec store.Record, cat *catalog.Catalog) bool {
	if rec.Object.Metadata.Ownership == object.Observed {
		return false
	}
	k, err := cat.ForObject(rec.Object.APIVersion, rec.Object.Kind)
	if err != nil || k.Spec == nil {
		return false
	}
	return k.Lifecycle().Converge != "" && !render.IsChild(rec)
}

// ConvergedGeneration returns status.convergedGeneration of rec, or zero.
func ConvergedGeneration(rec store.Record) int64 {
	switch n := rec.Object.Status["convergedGeneration"].(type) {
	case int64:
		return n
	case float64:
		return int64(n)
	case interface{ Int64() (int64, error) }:
		v, _ := n.Int64()
		return v
	default:
		return 0
	}
}

// ForTarget returns the Runs, dry runs included, of the step lifecycle on
// the object with the UID uid, oldest first.
func ForTarget(ctx context.Context, tx *store.Tx, uid, lifecycle string) ([]Created, error) {
	return withLabels(ctx, tx, map[string]string{LabelTarget: uid, LabelLifecycle: lifecycle})
}

// Invoked reports whether a Run on the object of rec, other than a dry run,
// was ever invoked, whatever its outcome: what it made may exist.
func Invoked(ctx context.Context, tx *store.Tx, rec store.Record) (bool, error) {
	if rec.Invoked {
		return true, nil
	}
	runs, err := withLabels(ctx, tx, map[string]string{LabelTarget: rec.Object.Metadata.UID})
	return slices.ContainsFunc(runs, wasInvoked), err
}

// wasInvoked reports whether c was invoked, other than as a dry run.
func wasInvoked(c Created) bool { return c.Status.StartedAt != "" && !c.Spec.DryRun }

// withLabels returns the Runs that have each of labels, oldest first.
func withLabels(ctx context.Context, tx *store.Tx, labels map[string]string) ([]Created, error) {
	opts := store.ListOptions{APIVersion: kinds.APIVersion, Kind: kinds.Run, Labels: labels}
	var out []Created
	for {
		page, err := tx.List(ctx, opts)
		if err != nil {
			return nil, fmt.Errorf("list runs: %w", err)
		}
		for _, rec := range page.Items {
			c, err := Decode(rec)
			if err != nil {
				return nil, err
			}
			out = append(out, c)
		}
		if page.Continue == "" {
			return out, nil
		}
		opts.Continue = page.Continue
	}
}

// childKeys returns the keys of the children of target, a Composition.
func childKeys(target store.Record) (map[object.Key]bool, error) {
	rendered, ok, err := render.ReadRendered(target)
	if err != nil || !ok {
		return nil, err
	}
	out := map[object.Key]bool{}
	for _, c := range rendered.Composed {
		out[c.Object.Key()] = true
	}
	return out, nil
}
