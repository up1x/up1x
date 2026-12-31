package apply

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/overlay"
	"github.com/up1x/up1x/kernel/policy"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/rbac"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/value"
)

// Conditions that the kernel writes on an object about its lifecycle.
const (
	// ReasonConvergeFailed is the reason of Ready=False on an object whose
	// last converge failed.
	ReasonConvergeFailed = "ConvergeFailed"
	// ConditionDeletionBlocked is set on an object whose delete failed: it
	// stays, and the Run can be retried.
	ConditionDeletionBlocked = "DeletionBlocked"
	// ConditionPruneDenied is set on an object whose prune a Policy denied.
	ConditionPruneDenied = "PruneDenied"
	// ConditionPruneRejected is set on an object whose prune a person
	// rejected; it is not proposed again on its own.
	ConditionPruneRejected = "PruneRejected"
)

// The warnings on an object that a delete only forgets, and on one that does
// not render after an apply.
const (
	warnNoEffect = "up1x only forgets it and runs nothing"
	// warnLater is besides it on one that something refers to until then.
	warnLater = "forgotten once what refers to it is deleted"
	// warnNeverRun is that on one that does not render, but was never run.
	warnNeverRun = "never run: " + warnNoEffect
	warnFailed   = "it still does not render, so it stays as it was and gets no Run"
)

// RunRef is a Run that an apply or a delete made, or would make for a dry
// run, in which case it has no name.
type RunRef struct {
	Name   string       `json:"name,omitzero"`
	Action string       `json:"action"`
	Traits kinds.Traits `json:"traits"`
	// WaitingForRefs reports a Run that waits for the objects around its
	// target.
	WaitingForRefs bool `json:"waitingForRefs,omitzero"`

	// existing reports a Run that was there already, and ended one that has ended.
	existing, ended bool
}

// open reports whether ref names a Run that has not ended, whether it was just made or was
// there already: whoever asked for the change waits for it.
func (ref *RunRef) open() bool {
	return ref != nil && ref.Name != "" && !ref.ended
}

// cause is why the kernel makes a Run of the lifecycle of an object.
type cause struct {
	principal principal.Principal
	surface   principal.Surface
	causedBy  *kinds.CausedBy
	saveOnly  bool
	dryRun    bool
	// noSudoCache keeps the passwords of the Runs out of the cache.
	noSudoCache bool
	// judge, when set, judges what the principal may be told.
	judge *rbac.Judge
	// overlays, when set, are those of before the apply that deletes: with these, not with
	// what it leaves of them, has an object to render to be deleted.
	overlays *overlay.Set
	// unpatched is Renderer.unpatched of what renders again after a delete.
	unpatched func(object.Object) bool
}

// lifecycleOf returns the lifecycle of the kind of rec, or nil.
func lifecycleOf(cat *catalog.Catalog, rec store.Record) (*catalog.Kind, *kinds.Lifecycle) {
	k, err := cat.ForObject(rec.Object.APIVersion, rec.Object.Kind)
	if err != nil || k.Spec == nil {
		return k, nil
	}
	lc := k.Lifecycle()
	return k, &lc
}

// converge makes the Run of the converge of rec when its generation is
// past the one converged, after making Stale every converge of an older
// generation that has not been invoked. It returns the Run, nil when none
// is due, as for one that is being deleted.
func (a *Applier) converge(ctx context.Context, tx *store.Tx, r *Renderer, rec store.Record, c cause, now time.Time) (*RunRef, error) {
	if !run.MustConverge(rec, a.Catalog) || deleting(rec) || r.pruned[rec.Object.Key()] {
		return nil, nil
	}
	gen := rec.Object.Metadata.Generation
	if gen <= run.ConvergedGeneration(rec) {
		return nil, nil
	}
	runs, err := run.ForTarget(ctx, tx, rec.Object.Metadata.UID, run.LifecycleConverge)
	if err != nil {
		return nil, err
	}
	for _, old := range runs {
		if old.Status.Phase.Final() || old.Spec.DryRun || old.Status.Generation == gen {
			continue
		}
		if err := old.Advance(run.Superseded, run.LifecycleConverge, fmt.Sprintf("generation %d supersedes it", gen), now); err != nil {
			if _, ok := errors.AsType[*run.TransitionError](err); ok {
				// It runs already: the new Run waits for its lease.
				continue
			}
			return nil, err
		}
		if err := old.SaveAside(ctx, tx); err != nil {
			return nil, err
		}
	}
	if c.saveOnly {
		return nil, nil
	}
	if c.surface == "" {
		return nil, fmt.Errorf("converge %s: no surface", describe(rec.Object))
	}
	res, err := r.Render(ctx, rec)
	if render.Reason(err) != "" {
		// Its converge comes once it renders.
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	state, _, err := run.CheckRefs(ctx, tx, a.env(r), rec, res, run.LifecycleConverge)
	if err != nil {
		return nil, err
	}
	var labels map[string]string
	if by := c.causedBy; by != nil && by.Run != "" {
		labels = map[string]string{run.LabelCausedBy: by.Run}
	}
	created, err := run.Create(ctx, tx, run.Request{
		Target: rec, Render: res, Action: res.Kind.Lifecycle().Converge, Labels: labels,
		Internal:  fmt.Sprintf("converge/%s/%d", rec.Object.Metadata.UID, gen),
		Principal: c.principal, CreatedBy: principal.Kernel, Surface: c.surface, CausedBy: c.causedBy,
		PolicyDigest: a.policyDigest(), WaitForRefs: state != run.RefsDone, NoSudoCache: c.noSudoCache, Now: now,
	})
	if err != nil {
		return nil, err
	}
	return a.runRef(created, c.dryRun), nil
}

func (a *Applier) runRef(c run.Created, dryRun bool) *RunRef {
	ref := &RunRef{Action: c.Spec.Action, Traits: c.Status.Traits, WaitingForRefs: run.StateOf(c.Status).Condition == run.WaitingForRefs, existing: c.Existing, ended: c.Status.Phase.Final()}
	if !dryRun {
		ref.Name = c.Record.Object.Metadata.Name
	}
	return ref
}

// env returns the run.Env in which the Runs that a makes see what r renders.
func (a *Applier) env(r *Renderer) run.Env {
	return r.Env(run.Env{Policies: a.Policies, Catalog: a.Catalog, Owner: a.Owner})
}

func (a *Applier) policyDigest() string {
	if a.Policies == nil {
		return ""
	}
	return a.Policies.Digest()
}

// DeleteRequest deletes objects.
type DeleteRequest struct {
	Targets   []render.ObjectRef
	Principal principal.Principal
	Surface   principal.Surface
	DryRun    bool
	// Expect, when set, is the Digest of the Result of a dry run: a delete that
	// would no longer do the same is refused.
	Expect string
	// NoSudoCache keeps the passwords of the privileges of the Runs out
	// of the cache of the kernel.
	NoSudoCache bool
}

// Delete deletes the objects of req: through a Run of the delete of their
// kind, referrers first, or by forgetting them when their kind has none,
// they are observed, they are data, or they do not render and no Run was
// ever invoked on them. One without a delete that others of req refer to or
// call is forgotten once the Runs that delete them succeeded. An object that an
// object left out of req refers to is not deleted: that is a conflict. What an
// Overlay patched is rendered again without it, and converges.
func (a *Applier) Delete(ctx context.Context, req DeleteRequest) (*Result, error) {
	for _, t := range req.Targets {
		if t.Kind == kinds.Run {
			continue // One that has ended may go: see forgetObject.
		}
		if err := mayWrite(t.APIVersion, t.Kind, false); err != nil {
			return nil, err
		}
	}
	var res *Result
	err := a.Store.Tx(ctx, func(tx *store.Tx) error {
		j, err := a.judge(ctx, tx, req.Principal, req.Surface)
		if err != nil {
			return err
		}
		recs := make([]store.Record, 0, len(req.Targets))
		for _, t := range req.Targets {
			rec, err := tx.Get(ctx, t.Key())
			if err := mayTarget(j, kinds.VerbDelete, t.Key(), rec, err); err != nil {
				return err
			}
			if errors.Is(err, store.ErrNotFound) {
				return errorf(jsonrpc.CodeNotFound, ReasonNotFound, "%s %s does not exist", t.Kind, t.Name)
			}
			if err != nil {
				return err
			}
			recs = append(recs, rec)
		}
		c := cause{principal: req.Principal, surface: req.Surface, dryRun: req.DryRun, noSudoCache: req.NoSudoCache, judge: j}
		res, err = a.unpatching(ctx, tx, req, recs, c, func() (*Result, error) { return a.delete(ctx, tx, recs, c, a.now()) })
		if err == nil && (req.DryRun || req.Expect != "") {
			err = res.digestDelete(ctx, tx, recs)
		}
		if err == nil && req.Expect != "" && req.Expect != res.Digest {
			err = errorf(jsonrpc.CodeConflict, ReasonDiffChanged, "the objects changed since the dry run, or others are named; make the dry run again and look at what it says now")
		}
		if err == nil && req.DryRun {
			return errDryRun
		}
		return err
	})
	if err != nil && !errors.Is(err, errDryRun) {
		return nil, a.recordRefusal(ctx, err)
	}
	return res, nil
}

// digestDelete sets the Digest of res, what a delete of recs did within tx: which objects
// go, by UID, and how each does, by which action with which traits or only forgotten, and
// which others change that an Overlay patched, by UID too, how, and by which converge. Of
// a Composition its children count too, which go with it.
func (res *Result) digestDelete(ctx context.Context, tx *store.Tx, recs []store.Record) error {
	of := map[render.ObjectRef]store.Record{}
	for _, rec := range recs {
		of[refOf(rec.Object)] = rec
	}
	states := make([]any, len(res.Changes))
	for i, ch := range res.Changes {
		rec, goes := of[ch.Target]
		if !goes {
			var err error
			if rec, err = tx.Get(ctx, ch.Target.Key()); err != nil {
				return err
			}
		}
		var by []any
		for _, r := range []*RunRef{ch.Prune, ch.Converge} {
			if r != nil {
				by = append(by, r.Action, r.Traits.Complete())
			}
		}
		states[i] = []any{ch.Target, rec.Object.Metadata.UID, by, ch.Diff, ch.Warnings, rec.Rendered["composed"]}
	}
	d, err := jcs.Digest(states)
	if err != nil {
		return fmt.Errorf("digest of the delete: %w", err)
	}
	res.Digest = d
	return nil
}

func (a *Applier) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

// delete deletes recs, referrers first, within tx.
func (a *Applier) delete(ctx context.Context, tx *store.Tx, recs []store.Record, c cause, now time.Time) (*Result, error) {
	set := map[object.Key]bool{}
	for _, rec := range recs {
		set[rec.Object.Key()] = true
	}
	var inUse []ReferrerConflict
	hidden := false
	refs := make([]render.ObjectRef, len(recs))
	deps := make([][]render.ObjectRef, len(recs))
	calls := make([][]render.ObjectRef, len(recs))
	for i, rec := range recs {
		refs[i] = refOf(rec.Object)
		ds, err := tx.Dependents(ctx, rec.Object.Key())
		if err != nil {
			return nil, err
		}
		outside := []render.ObjectRef{}
		used := false
		for _, d := range ds {
			if set[d.Object.Key()] {
				// The referrer goes first: the order puts what one depends
				// on before it, so the referred object depends on it here.
				if err := goesFirst(ctx, tx, rec, d, &deps[i], &calls[i]); err != nil {
					return nil, err
				}
				continue
			}
			used = true
			if mayTarget(c.judge, kinds.VerbGet, d.Object.Key(), d, nil) != nil {
				hidden = true
				continue
			}
			outside = append(outside, refOf(d.Object))
		}
		if used {
			inUse = append(inUse, ReferrerConflict{Target: refs[i], Referrers: outside})
		}
	}
	if len(inUse) > 0 {
		e := errorf(jsonrpc.CodeConflict, ReasonObjectInUse, "%d objects are still referred to by objects that are not deleted", len(inUse))
		if hidden {
			e.Message += ", some of which you may not read"
		}
		e.Details = InUseByDetails{Objects: inUse}
		return nil, e
	}
	order, err := orderCalls(refs, deps, calls)
	if err != nil {
		return nil, invalid("%v", err)
	}
	r, err := NewRenderer(ctx, tx, a.Catalog, a.Project)
	if err != nil {
		return nil, err
	}
	r = r.AsApplied()
	if c.overlays != nil {
		r.overlays = c.overlays
	}
	res := &Result{}
	for _, i := range order {
		ch, name, err := a.deleteOne(ctx, tx, r, recs[i], c, now)
		if err != nil {
			return nil, err
		}
		res.Changes = append(res.Changes, ch)
		if name != "" {
			res.Runs = append(res.Runs, name)
		}
	}
	return res, nil
}

// deleteOne deletes rec through a Run, or forgets it, and returns the
// change and the name of the Run, which an earlier delete may have made.
func (a *Applier) deleteOne(ctx context.Context, tx *store.Tx, r *Renderer, rec store.Record, c cause, now time.Time) (Change, string, error) {
	ch := Change{Target: refOf(rec.Object), Op: OpDelete}
	cur, err := tx.Get(ctx, rec.Object.Key())
	if err != nil {
		return Change{}, "", err
	}
	rec = cur
	_, lc := lifecycleOf(a.Catalog, rec)
	if a.onlyForgotten(rec) {
		if !isOverlay(rec) { // What it patched tells of its effect.
			ch.Warnings = append(ch.Warnings, warnNoEffect)
		}
		state, by, err := run.CheckReferrers(ctx, tx, rec, "")
		if err != nil {
			return Change{}, "", err
		}
		if state == run.RefsWait {
			ch.Warnings = append(ch.Warnings, warnLater)
			return ch, "", markForgotten(ctx, tx, rec, by)
		}
		return ch, "", forgetObject(ctx, tx, rec)
	}
	if name, _ := rec.Object.Status[run.StatusDeletionRequested].(string); name != "" {
		open, err := run.Get(ctx, tx, name)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return Change{}, "", err
		}
		// One of another object is what rec was to be forgotten after, before its
		// kind had a delete.
		if err == nil && !open.Status.Phase.Final() && open.Spec.Target.UID == rec.Object.Metadata.UID {
			// Someone else may have made it.
			ch.Prune = a.runRef(open, c.dryRun || mayTarget(c.judge, kinds.VerbGet, rec.Object.Key(), rec, nil) != nil)
			return ch, ch.Prune.Name, nil
		}
	}
	res, err := r.withCycles().Render(ctx, rec)
	if err == nil {
		// One that does not render is not deleted, though what is stored of it and of its
		// children, which its delete takes, may render.
		res, err = r.ForDelete().Render(ctx, rec)
	}
	if reason := render.Reason(err); reason != "" {
		invoked, ierr := run.Invoked(ctx, tx, rec)
		if ierr != nil {
			return Change{}, "", ierr
		}
		before := ", which was run before"
		if !invoked {
			// Its children may have been run by themselves.
			if !render.IsObservedChild(err) {
				ch.Warnings = append(ch.Warnings, warnNeverRun)
				return ch, "", forgetObject(ctx, tx, rec)
			}
			before = ""
		}
		e := errorf(jsonrpc.CodeInvalidInput, reason, "cannot delete %s%s: %v", describe(rec.Object), before, err)
		e.target, err = rec.Object.Key(), e
	}
	if err != nil {
		return Change{}, "", unrendered(c.judge, rec, err)
	}
	state, _, err := run.CheckRefs(ctx, tx, a.env(r), rec, res, run.LifecycleDelete)
	if err != nil {
		return Change{}, "", err
	}
	created, err := run.Create(ctx, tx, run.Request{
		Target: rec, Render: res, Action: lc.Delete,
		Principal: c.principal, CreatedBy: principal.Kernel, Surface: c.surface, CausedBy: c.causedBy,
		PolicyDigest: a.policyDigest(), WaitForRefs: state != run.RefsDone, NoSudoCache: c.noSudoCache, Now: now,
	})
	if err != nil {
		return Change{}, "", err
	}
	name := created.Record.Object.Metadata.Name
	status := rec.Object.Status
	for _, typ := range []string{ConditionDeletionBlocked, ConditionPruneDenied, ConditionPruneRejected} {
		status = dropConditionType(status, typ)
	}
	status = cloneStatus(status)
	status[run.StatusDeletionRequested] = name
	rec.Object.Status = status
	if _, err := tx.Update(ctx, rec, nil); err != nil {
		return Change{}, "", fmt.Errorf("mark %s for deletion: %w", describe(rec.Object), err)
	}
	ch.Prune = a.runRef(created, c.dryRun)
	return ch, ch.Prune.Name, nil
}

// unrendered returns err, for which rec does not render and so cannot be
// deleted, without its details unless j, nil on a local kernel, may get rec.
func unrendered(j *rbac.Judge, rec store.Record, err error) error {
	if ae, ok := errors.AsType[*Error](err); ok && mayTarget(j, kinds.VerbGet, rec.Object.Key(), rec, nil) != nil {
		return errorf(ae.Code, ae.Reason, "cannot delete %s, which does not render: ask someone who may read it what is wrong", describe(rec.Object))
	}
	return fmt.Errorf("delete %s: %w", describe(rec.Object), err)
}

// forgetObject removes rec, and the records of its children, without a Run. It
// refuses a Run that the kernel still reads: its target would stay locked, and its
// approval without an answer.
func forgetObject(ctx context.Context, tx *store.Tx, rec store.Record) error {
	if rec.Object.APIVersion == kinds.APIVersion && rec.Object.Kind == kinds.Run {
		c, err := run.Decode(rec)
		if err != nil {
			return err
		}
		if ended, err := run.Ended(ctx, tx, c); err != nil {
			return err
		} else if !ended {
			return errorf(jsonrpc.CodeConflict, ReasonRunNotEnded, "Run %s, or one above it, has not ended; up1x cancel ends it", rec.Object.Metadata.Name)
		}
		if err := run.KeepInvoked(ctx, tx, c); err != nil {
			return err
		}
	}
	if err := tx.Delete(ctx, rec.Object.Key(), rec.Object.Metadata.ResourceVersion); err != nil {
		return fmt.Errorf("forget %s: %w", describe(rec.Object), err)
	}
	return forgetChildren(ctx, tx, rec)
}

// forgetChildren forgets the records of the children of rec, a Composition
// that is gone, that are left: those whose kind has no delete, or that were
// never deleted.
func forgetChildren(ctx context.Context, tx *store.Tx, rec store.Record) error {
	rendered, ok, err := render.ReadRendered(rec)
	if err != nil || !ok {
		return err
	}
	for _, c := range rendered.Composed {
		child, err := tx.Get(ctx, c.Object.Key())
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		if !render.IsChild(child) {
			continue
		}
		if _, uid := render.ParentKey(child); uid != rec.Object.Metadata.UID {
			continue
		}
		if err := tx.Delete(ctx, child.Object.Key(), child.Object.Metadata.ResourceVersion); err != nil {
			return fmt.Errorf("forget %s: %w", describe(child.Object), err)
		}
		if err := forgetChildren(ctx, tx, child); err != nil {
			return err
		}
	}
	return nil
}

func cloneStatus(st map[string]any) map[string]any {
	if st == nil {
		return map[string]any{}
	}
	return value.Clone(st).(map[string]any)
}

// Settler writes the outcome of the Runs of the lifecycle of objects into
// them, for run.ExecutorOptions.Settle.
type Settler struct {
	Catalog  *catalog.Catalog
	Project  render.Project
	Policies *policy.Set
	Now      func() time.Time
	// Serve and Owner are those of Applier.
	Serve bool
	Owner string
}

// Settle writes the outcome of the Run c into its target within tx. A
// converge that succeeded records the generation it converged; one that
// failed sets Ready=False. A delete that succeeded removes the object;
// otherwise the object keeps its name, with a condition that says why. The
// objects to forget after it are then forgotten, or stay with it. An
// adopt that succeeded sets status.ownership to adopted. After a converge,
// an adopt, any Run on a Composition and one that changed the outputs of its
// target, however it ended, the objects that
// refer to the target or to a child in its tree render again with their final
// outputs, and get their converge when due: Settle returns those Runs.
func (s *Settler) Settle(ctx context.Context, tx *store.Tx, c run.Created) ([]string, error) {
	a := &Applier{Catalog: s.Catalog, Project: s.Project, Policies: s.Policies, Now: s.Now, Serve: s.Serve, Owner: s.Owner}
	now := a.now()
	p, err := principal.Parse(c.Spec.Principal)
	if err != nil {
		return nil, err
	}
	why := cause{principal: p, surface: principal.Controller, causedBy: &kinds.CausedBy{Run: c.Record.Object.Metadata.Name}}
	t := c.Spec.Target
	key := object.Key{APIVersion: t.APIVersion, Kind: t.Kind, Namespace: object.DefaultNamespace, Name: t.Name}
	rec, err := tx.Get(ctx, key)
	if errors.Is(err, store.ErrNotFound) || (err == nil && rec.Object.Metadata.UID != t.UID) {
		return nil, a.forgetAfter(ctx, tx, c)
	}
	if err != nil {
		return nil, err
	}
	switch c.Lifecycle() {
	case run.LifecycleConverge:
		settleConverge(&rec, c, now)
		if rec, err = tx.Update(ctx, rec, nil); err != nil {
			return nil, fmt.Errorf("settle %s: %w", describe(rec.Object), err)
		}
	case run.LifecycleDelete:
		return nil, a.settleDeletion(ctx, tx, rec, c, why, now)
	case run.LifecycleAdopt:
		if c.Status.Phase != kinds.PhaseSucceeded {
			return nil, nil
		}
		status := cloneStatus(rec.Object.Status)
		status[StatusOwnership] = string(object.Adopted)
		rec.Object.Status = status
		if _, err = tx.Update(ctx, rec, nil); err != nil {
			return nil, fmt.Errorf("settle %s: %w", describe(rec.Object), err)
		}
	default:
		// The action changed the outputs of its target or, on a Composition, may
		// have called one that changed those of a child.
	}
	parent, ofParent, err := madeByParent(ctx, tx, c, rec)
	if err != nil {
		return nil, err
	}
	if ofParent {
		// The parent converges its children in its own Run: it renders
		// again with what the child wrote, and the objects that refer to it or
		// to the child do once that Run ends. Any other Run on a child, such as a repair
		// or a call of a slot that it fills, converges the parent as a drift
		// does.
		above, err := a.renderParents(ctx, tx, rec, why, &c, now)
		if err != nil || !parent.Status.Phase.Final() {
			return nil, err
		}
		// That Run ended first, as one that is cancelled does, so what comes
		// once it ends is due now. It makes no converge of the Composition, as
		// a drift would: an apply proposes a cancelled one again.
		if n := len(above); n > 0 {
			if rec, err = tx.Get(ctx, above[n-1]); err != nil {
				return nil, err
			}
		}
	}
	return a.convergeDependents(ctx, tx, rec, why, now)
}

// settleDeletion writes the outcome of the delete c into rec, or removes it
// when c succeeded, and forgets the objects that waited for that.
func (a *Applier) settleDeletion(ctx context.Context, tx *store.Tx, rec store.Record, c run.Created, why cause, now time.Time) error {
	if c.Status.Phase == kinds.PhaseSucceeded {
		if err := tx.Delete(ctx, rec.Object.Key(), rec.Object.Metadata.ResourceVersion); err != nil {
			return fmt.Errorf("delete %s: %w", describe(rec.Object), err)
		}
		if err := forgetChildren(ctx, tx, rec); err != nil {
			return err
		}
		if err := a.forgetAfter(ctx, tx, c); err != nil {
			return err
		}
		if render.IsChild(rec) {
			_, err := a.renderParents(ctx, tx, rec, why, &c, now)
			return err
		}
		return nil
	}
	settleDelete(&rec, c, now)
	if _, err := tx.Update(ctx, rec, nil); err != nil {
		return fmt.Errorf("settle %s: %w", describe(rec.Object), err)
	}
	return a.forgetAfter(ctx, tx, c)
}

// OutputsChanged renders again, within tx, the objects that depend on the
// object of key, whose status a plugin wrote outside a Run, and makes the
// Runs of their converge that are due, which it returns. A Composition
// depends on its children, so a child that drifts converges its parent.
// The origin principal of those Runs is the last one to set the spec of the
// object of key.
func (s *Settler) OutputsChanged(ctx context.Context, tx *store.Tx, key object.Key) ([]string, error) {
	a := &Applier{Catalog: s.Catalog, Project: s.Project, Policies: s.Policies, Now: s.Now, Serve: s.Serve, Owner: s.Owner}
	rec, err := tx.Get(ctx, key)
	if err != nil {
		return nil, err
	}
	p, _, ok, err := run.LastApplier(ctx, tx, key)
	if err != nil || !ok {
		return nil, err
	}
	why := cause{principal: p, surface: principal.Controller, causedBy: &kinds.CausedBy{Object: &kinds.ObjectVersion{
		Kind: rec.Object.Kind, Name: rec.Object.Metadata.Name, Generation: rec.Object.Metadata.Generation,
	}}}
	return a.convergeDependents(ctx, tx, rec, why, a.now())
}

// madeByParent reports whether rec, the target of c, is a child of a
// Composition and c is a child Run of a Run on that Composition, which it
// returns.
func madeByParent(ctx context.Context, tx *store.Tx, c run.Created, rec store.Record) (run.Created, bool, error) {
	name := c.Record.Object.Metadata.Labels[run.LabelParentRun]
	if name == "" || !render.IsChild(rec) {
		return run.Created{}, false, nil
	}
	parent, err := run.Get(ctx, tx, name)
	if errors.Is(err, store.ErrNotFound) {
		return run.Created{}, false, nil
	}
	_, uid := render.ParentKey(rec)
	return parent, parent.Spec.Target.UID == uid, err
}

// renderParents renders again the parent of rec, the record of a child of a
// Composition, and its parents in turn, and writes what they derive, or that
// they do not render. c is what changed rec, and by the child Run of a Run on
// its parent that did, which is told of the generations this raises. Without by
// it stops before the one that is no child itself. It returns the keys of those
// it rendered.
func (a *Applier) renderParents(ctx context.Context, tx *store.Tx, rec store.Record, c cause, by *run.Created, now time.Time) ([]object.Key, error) {
	r, err := NewRenderer(ctx, tx, a.Catalog, a.Project)
	if err != nil {
		return nil, err
	}
	r = r.AsApplied()
	rs, err := a.laterRights(ctx, tx, c)
	if err != nil {
		return nil, err
	}
	var out []object.Key
	inner, tell := by == nil, by != nil
	var child run.Created
	if tell {
		child = *by
	}
	for render.IsChild(rec) {
		key, uid := render.ParentKey(rec)
		parent, err := tx.Get(ctx, key)
		if errors.Is(err, store.ErrNotFound) || (err == nil && (parent.Object.Metadata.UID != uid || inner && !render.IsChild(parent))) {
			break
		}
		if err != nil {
			return nil, err
		}
		before := parent.Object.Metadata.Generation
		if err := r.rewrite(ctx, &parent, rs, now); err != nil {
			return nil, err
		}
		if parent, err = tx.Update(ctx, parent, nil); err != nil {
			return nil, fmt.Errorf("render %s again: %w", describe(parent.Object), err)
		}
		if tell {
			if child, tell, err = run.Raised(ctx, tx, child, parent, before); err != nil {
				return nil, err
			}
		}
		out = append(out, key)
		rec = parent
	}
	return out, nil
}

// settleConverge writes the outcome of the converge c into rec.
func settleConverge(rec *store.Record, c run.Created, now time.Time) {
	status := cloneStatus(rec.Object.Status)
	switch c.Status.Phase {
	case kinds.PhaseSucceeded:
		if c.Status.Generation > run.ConvergedGeneration(*rec) {
			status["convergedGeneration"] = c.Status.Generation
		}
		status = dropCondition(status, render.ConditionReady, ReasonConvergeFailed)
	case kinds.PhaseFailed:
		msg := ""
		if c.Status.Error != nil {
			msg = c.Status.Error.Message
		}
		status = notReady(status, ReasonConvergeFailed, fmt.Sprintf("Run %s failed: %s", c.Record.Object.Metadata.Name, msg), now)
	default:
		// Denied, Expired, Cancelled and Stale change nothing: an apply
		// proposes the converge again.
		return
	}
	if why := failure(*rec); why != "" {
		// That stays until it renders, whatever the plugin wrote during the
		// Run: it tells why no Run can converge the object.
		status = notReady(status, render.ReasonRenderFailed, why, now)
	}
	rec.Object.Status = status
}

// settleDelete writes into rec the outcome of the delete c, which did not
// succeed: the object stays and keeps its name.
func settleDelete(rec *store.Record, c run.Created, now time.Time) {
	status := cloneStatus(rec.Object.Status)
	if name, _ := status[run.StatusDeletionRequested].(string); name == c.Record.Object.Metadata.Name {
		delete(status, run.StatusDeletionRequested)
	}
	rec.Object.Metadata.DeletionTimestamp = nil
	msg := ""
	if c.Status.Error != nil {
		msg = c.Status.Error.Message
	}
	prune := c.Spec.CausedBy != nil && c.Spec.CausedBy.Apply != nil
	reason := ""
	if c.Status.Error != nil {
		reason = c.Status.Error.Reason
	}
	var cond string
	switch {
	case c.Status.Phase == kinds.PhaseFailed:
		cond = ConditionDeletionBlocked
	case prune && c.Status.Phase == kinds.PhaseDenied && reason == run.ReasonRejected:
		cond = ConditionPruneRejected
	case prune && c.Status.Phase == kinds.PhaseDenied:
		cond = ConditionPruneDenied
	default:
	}
	if cond != "" {
		status = object.SetCondition(status, object.Condition{
			Type: cond, Status: object.ConditionTrue, Reason: reason,
			Message: fmt.Sprintf("Run %s: %s", c.Record.Object.Metadata.Name, msg),
		}, now)
	}
	if len(status) == 0 {
		status = nil
	}
	rec.Object.Status = status
}

// convergeDependents renders again the objects that depend on the object
// of rec, or on a child in its tree, and makes the Runs of their converge that are due. The Compositions
// inside another that the object is in render first: the others read what they
// derive from it.
func (a *Applier) convergeDependents(ctx context.Context, tx *store.Tx, rec store.Record, c cause, now time.Time) ([]string, error) {
	inner, err := a.renderParents(ctx, tx, rec, c, nil, now)
	if err != nil {
		return nil, err
	}
	changed := map[object.Key]bool{rec.Object.Key(): true}
	for _, k := range inner {
		changed[k] = true
	}
	// Those that refer to a child alone do not depend on its parent.
	if err := treeKeys(ctx, tx, rec, changed); err != nil {
		return nil, err
	}
	changes, err := a.convergeAgain(ctx, tx, changed, false, c, now)
	return openRuns(changes), err
}

// convergeAgain renders again the objects that depend on those whose keys changed
// holds, and with all every object from a Package, and makes the Runs of their converge
// that are due. There is no apply to refuse, so one that does not render only says so.
func (a *Applier) convergeAgain(ctx context.Context, tx *store.Tx, changed map[object.Key]bool, all bool, c cause, now time.Time) ([]Change, error) {
	r, err := NewRenderer(ctx, tx, a.Catalog, a.Project)
	if err != nil {
		return nil, err
	}
	r = r.AsApplied()
	r.unpatched = c.unpatched
	rs, err := a.laterRights(ctx, tx, c)
	if err != nil {
		return nil, err
	}
	changes, err := a.rerender(ctx, tx, r, rs, changed, changed, all, true, nil, now)
	if err != nil {
		return nil, err
	}
	keys := slices.Collect(maps.Keys(changed))
	for _, ch := range changes {
		keys = append(keys, ch.Target.Key())
	}
	slices.SortFunc(keys, compareKeys)
	// What a child that no Run writes reads may have changed.
	again, err := a.keepChildren(ctx, tx, r, rs, keys, true, nil, now)
	if err != nil {
		return nil, err
	}
	changes = append(changes, again...)
	for i, ch := range changes {
		rec, err := tx.Get(ctx, ch.Target.Key())
		if err != nil {
			return nil, err
		}
		if changes[i].Converge, err = a.converge(ctx, tx, r, rec, c, now); err != nil {
			return nil, err
		}
	}
	return changes, nil
}

// openRuns returns the names of the Runs of a converge that changes name and that have not
// ended.
func openRuns(changes []Change) []string {
	var names []string
	for _, ch := range changes {
		if ch.Converge.open() {
			names = append(names, ch.Converge.Name)
		}
	}
	return names
}

// treeKeys adds to keys those of the children of rec that are stored, and of
// theirs in turn, when it is a Composition.
func treeKeys(ctx context.Context, tx *store.Tx, rec store.Record, keys map[object.Key]bool) error {
	rendered, _, err := render.ReadRendered(rec)
	if err != nil {
		return err
	}
	for _, c := range rendered.Composed {
		child, err := tx.Get(ctx, c.Object.Key())
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		if _, uid := render.ParentKey(child); !render.IsChild(child) || uid != rec.Object.Metadata.UID {
			continue
		}
		keys[child.Object.Key()] = true
		if err := treeKeys(ctx, tx, child, keys); err != nil {
			return err
		}
	}
	return nil
}

// dropCondition removes the condition of type typ with reason from status.
func dropCondition(status map[string]any, typ, reason string) map[string]any {
	conds, _ := status["conditions"].([]any)
	kept := slices.DeleteFunc(slices.Clone(conds), func(c any) bool {
		m, _ := c.(map[string]any)
		return m["type"] == typ && m["reason"] == reason
	})
	if len(kept) == len(conds) {
		return status
	}
	status = maps.Clone(status)
	if len(kept) == 0 {
		delete(status, "conditions")
	} else {
		status["conditions"] = kept
	}
	return status
}
