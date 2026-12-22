package apply

import (
	"context"

	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/store"
)

// RevertRequest asks for the declared spec that an object had.
type RevertRequest struct {
	Target object.Key
	// Revision is the number of the revision of Target to go back to.
	Revision  int64
	Principal principal.Principal
	// Surface is that of Request, and the field manager that writes.
	Surface  principal.Surface
	SaveOnly bool
}

// Revert applies the declared spec of an earlier revision of an object, as a
// write through the API. A field whose value differs moves to the surface of
// the request; one that the kernel writes, as from the root files, is
// a conflict, and so is one of another field manager for an agent.
func (a *Applier) Revert(ctx context.Context, req RevertRequest) (*Result, error) {
	rev, err := FindRevision(ctx, a.Store, req.Target, req.Revision)
	if err != nil {
		return nil, err
	}
	return a.Apply(ctx, Request{
		Objects: []object.Object{{
			APIVersion: req.Target.APIVersion, Kind: req.Target.Kind,
			Metadata: object.Meta{Name: req.Target.Name, Namespace: req.Target.Namespace},
			Spec:     rev.Spec,
		}},
		FieldManager: string(req.Surface), Principal: req.Principal, Surface: req.Surface, SaveOnly: req.SaveOnly,
		revert: true,
	})
}

// FindRevision returns the revision number of the object with key.
func FindRevision(ctx context.Context, s *store.Store, key object.Key, number int64) (store.Revision, error) {
	revs, err := s.Revisions(ctx, key)
	if err != nil {
		return store.Revision{}, err
	}
	for _, r := range revs {
		if r.Number == number {
			return r, nil
		}
	}
	return store.Revision{}, errorf(jsonrpc.CodeNotFound, ReasonNotFound, "%s/%s has no revision %d, or it is no longer kept", key.Kind, key.Name, number)
}
