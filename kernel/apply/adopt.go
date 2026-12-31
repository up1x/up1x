package apply

import (
	"context"
	"errors"
	"fmt"

	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/rbac"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
)

// StatusOwnership is the member of the status of an object that an adopt that
// succeeded sets to adopted, and that is observed while the object says so.
const StatusOwnership = "ownership"

// ReasonNoAdopt refuses to adopt an object whose kind has no adopt in its
// lifecycle, or that is observed.
const ReasonNoAdopt = "NoAdopt"

// AdoptRequest takes over the real resources of objects that another Store
// marked as its own.
type AdoptRequest struct {
	// Targets are the objects to adopt. Without them, FromScope must be
	// set, and every object whose kind has an adopt is adopted.
	Targets []render.ObjectRef
	// FromScope, when set, takes over only what the Store of that
	// fencingScope marked.
	FromScope string
	Principal principal.Principal
	Surface   principal.Surface
	// NoSudoCache keeps the passwords of the privileges of the Runs out
	// of the cache of the kernel.
	NoSudoCache bool
}

// AdoptResult is what an adopt made: one Run per object, and the objects
// it left out, each with why.
type AdoptResult struct {
	Runs    []string    `json:"runs,omitzero"`
	Skipped []AdoptSkip `json:"skipped,omitzero"`
}

// AdoptSkip is an object that an adopt of a whole scope left out.
type AdoptSkip struct {
	Target  render.ObjectRef `json:"target"`
	Message string           `json:"message"`
}

// Adopt makes one Run of the adopt of the lifecycle of each object of req.
// A target that cannot be adopted (its kind has no adopt, it is observed,
// a child of a Composition, being deleted, or does not render) is refused;
// with FromScope alone, such objects of the kinds of plugins are skipped,
// each with a message, and the objects of the kernel are left out.
func (a *Applier) Adopt(ctx context.Context, req AdoptRequest) (*AdoptResult, error) {
	if len(req.Targets) == 0 && req.FromScope == "" {
		return nil, invalid("name the objects to adopt, or the fencingScope to adopt from")
	}
	res := &AdoptResult{}
	err := a.Store.Tx(ctx, func(tx *store.Tx) error {
		j, err := a.judge(ctx, tx, req.Principal, req.Surface)
		if err != nil {
			return err
		}
		recs, err := a.adoptTargets(ctx, tx, j, req, res)
		if err != nil {
			return err
		}
		r, err := NewRenderer(ctx, tx, a.Catalog, a.Project)
		if err != nil {
			return err
		}
		for _, rec := range recs {
			_, lc := lifecycleOf(a.Catalog, rec)
			rendered, renderErr := r.AsStored(rec.Object.Metadata.UID).Render(ctx, rec)
			if renderErr != nil && len(req.Targets) == 0 {
				res.Skipped = append(res.Skipped, AdoptSkip{Target: refOf(rec.Object), Message: fmt.Sprintf("%s does not render: %v", describe(rec.Object), renderErr)})
				continue
			}
			created, err := run.Create(ctx, tx, run.Request{
				Target: rec, Render: rendered, RenderErr: renderErr, Action: lc.Adopt, Lifecycle: run.LifecycleAdopt, FromScope: req.FromScope,
				Principal: req.Principal, CreatedBy: req.Principal.String(), Surface: req.Surface,
				PolicyDigest: a.policyDigest(), NoSudoCache: req.NoSudoCache, Now: a.now(),
			})
			if err != nil {
				return err
			}
			res.Runs = append(res.Runs, created.Record.Object.Metadata.Name)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return res, nil
}

// adoptTargets returns the records that req adopts, each once, and notes in
// res the objects it skips, by name: on a server only an owner may ask for all
// of them, and anyone else needs the right on each target. j is nil on a
// local kernel.
func (a *Applier) adoptTargets(ctx context.Context, tx *store.Tx, j *rbac.Judge, req AdoptRequest, res *AdoptResult) ([]store.Record, error) {
	if len(req.Targets) > 0 {
		recs := make([]store.Record, 0, len(req.Targets))
		seen := map[object.Key]bool{}
		for _, t := range req.Targets {
			if seen[t.Key()] {
				continue
			}
			seen[t.Key()] = true
			rec, err := tx.Get(ctx, t.Key())
			if err := mayTarget(j, kinds.VerbAdopt, t.Key(), rec, err); err != nil {
				return nil, err
			}
			if errors.Is(err, store.ErrNotFound) {
				return nil, errorf(jsonrpc.CodeNotFound, ReasonNotFound, "%s %s does not exist", t.Kind, t.Name)
			}
			if err != nil {
				return nil, err
			}
			if why := a.noAdopt(rec); why != "" {
				return nil, errorf(jsonrpc.CodeInvalidInput, ReasonNoAdopt, "%s", why)
			}
			recs = append(recs, rec)
		}
		return recs, nil
	}
	if j != nil {
		if err := j.Owner("adopt every object of a scope"); err != nil {
			return nil, err
		}
	}
	page, err := tx.List(ctx, store.ListOptions{})
	if err != nil {
		return nil, err
	}
	var recs []store.Record
	for _, rec := range page.Items {
		if k, err := a.Catalog.ForObject(rec.Object.APIVersion, rec.Object.Kind); err != nil || k.Spec == nil {
			continue
		}
		if why := a.noAdopt(rec); why != "" {
			res.Skipped = append(res.Skipped, AdoptSkip{Target: refOf(rec.Object), Message: why})
			continue
		}
		recs = append(recs, rec)
	}
	return recs, nil
}

// noAdopt returns why rec cannot be adopted, or empty.
func (a *Applier) noAdopt(rec store.Record) string {
	_, lc := lifecycleOf(a.Catalog, rec)
	switch {
	case lc == nil || lc.Adopt == "":
		return fmt.Sprintf("%s has no adopt in its lifecycle", describe(rec.Object))
	case rec.Object.Metadata.Observed():
		return fmt.Sprintf("%s is observed: up1x only reads it", describe(rec.Object))
	case render.IsChild(rec):
		parent, _ := render.ParentKey(rec)
		return fmt.Sprintf("%s is a child of %s %s, whose Runs act on it", describe(rec.Object), parent.Kind, parent.Name)
	case deleting(rec):
		return fmt.Sprintf("%s is being deleted, or waits for the Run that deletes it", describe(rec.Object))
	default:
		return ""
	}
}
