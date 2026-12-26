package apply

import (
	"context"
	"errors"
	"slices"

	"github.com/up1x/up1x/kernel/check"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/similar"
	"github.com/up1x/up1x/kernel/store"
)

// missingRef is an object that another one refers to, or calls, and that does not
// exist.
type missingRef struct {
	key object.Key
	// like is the name of the one of its kind that is likely meant, or empty.
	like string
}

// warning is what an apply warns of.
func (m missingRef) warning() string {
	s := "refers to " + m.key.Kind + "/" + m.key.Name + ", which does not exist"
	if m.like != "" {
		s += "; did you mean " + m.key.Kind + "/" + m.like + "?"
	}
	return s
}

// refersTo returns the objects that rec refers to or calls, as it was rendered
// last. For a Composition those of its children are among them.
func refersTo(rec store.Record) []object.Key { return slices.Concat(rec.DependsOn, rec.Calls) }

// presence tells which objects exist, or will once the Compositions that hold them
// converged.
type presence map[object.Key]bool

func presenceOf(recs map[object.Key]store.Record) (presence, error) {
	p := presence{}
	for key, rec := range recs {
		p[key] = true
		r, _, err := render.ReadRendered(rec)
		if err != nil {
			return nil, err
		}
		for _, c := range r.Composed {
			p[c.Object.Key()] = true
		}
	}
	return p, nil
}

// missing returns what rec refers to that does not exist.
func (p presence) missing(rec store.Record) []missingRef {
	var out []missingRef
	for _, key := range refersTo(rec) {
		if p[key] {
			continue
		}
		var names []string
		for k := range p {
			if k.APIVersion == key.APIVersion && k.Kind == key.Kind {
				names = append(names, k.Name)
			}
		}
		out = append(out, missingRef{key: key, like: similar.Name(key.Name, names)})
	}
	return out
}

// warnMissing adds to changes, what an apply left in tx, a warning for each object
// that one of theirs refers to and that does not exist. That is no error: it may be
// written through the API later. It names other objects, so it is for who may read
// them all.
func warnMissing(ctx context.Context, tx *store.Tx, changes []Change) error {
	var p presence
	for i := range changes {
		rec, err := tx.Get(ctx, changes[i].Target.Key())
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		gone := false
		for _, key := range refersTo(rec) {
			_, err := tx.Get(ctx, key)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				return err
			}
			gone = gone || err != nil
		}
		if !gone {
			continue
		}
		if p == nil {
			recs, err := listAll(ctx, tx)
			if err != nil {
				return err
			}
			if p, err = presenceOf(recs); err != nil {
				return err
			}
		}
		for _, m := range p.missing(rec) {
			changes[i].Warnings = append(changes[i].Warnings, m.warning())
		}
	}
	return nil
}

// missing gathers what rec, which o is, refers to and does not exist, each at the
// place in the files where the reference is written, or else at the object, as for a
// child of a Composition.
func (c *checking) missing(ctx context.Context, p presence, r *Renderer, rec store.Record, o check.Object) error {
	gone := p.missing(rec)
	if len(gone) == 0 {
		return nil
	}
	rendered, _, err := render.ReadRendered(rec)
	if err != nil {
		return err
	}
	key := rec.Object.Key()
	// One that cannot be prepared refuses the apply, and is told of there.
	prepared, _ := r.Prepare(ctx, rec)
	for _, m := range gone {
		ref := render.ObjectRef{APIVersion: m.key.APIVersion, Kind: m.key.Kind, Name: m.key.Name}
		var paths []string
		if prepared != nil {
			paths = prepared.Where(ref)
		}
		for _, is := range rendered.References {
			// A template may give the reference as a whole.
			if !rendered.Waiting && is.Object == ref && is.Via != render.ViaRefs {
				paths = append(paths, "/spec"+is.Path)
			}
		}
		pos := c.of(key, "")
		for _, path := range paths {
			if at := c.of(key, path); at.File != "" {
				pos = at
				break
			}
		}
		c.gone = append(c.gone, check.Missing{Object: o, Position: pos, Kind: m.key.Kind, Name: m.key.Name, Like: m.like})
	}
	return nil
}
