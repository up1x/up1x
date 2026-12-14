package run

import (
	"context"
	"errors"
	"fmt"

	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/store"
)

// ReasonObjectNotReferenced refuses object/get of an object that is neither
// the target of the Run nor one the target refers to directly.
const ReasonObjectNotReferenced = "ObjectNotReferenced"

// getObject answers object/get within a Run: the target, or an object the
// target refers to directly through a field with x-up1x-ref, a slot
// included, as its last rendering found it, with its effective spec. What
// that object refers to in turn is not given.
func (iv *Invoker) getObject(ctx context.Context, inst *plugin.Instance, p plugin.ObjectGetParams) (any, error) {
	b, err := iv.binding(inst, p.RunToken)
	if err != nil {
		return nil, err
	}
	want := p.Object
	if want.Namespace == "" {
		want.Namespace = object.DefaultNamespace
	}
	var out object.Object
	var found bool
	err = iv.opts.Store.Tx(ctx, func(tx *store.Tx) error {
		tg := b.target.rec
		key := tg.Object.Key()
		cur, err := tx.Get(ctx, key)
		if err != nil {
			return err
		}
		if cur.Object.Metadata.UID != tg.Object.Metadata.UID {
			return fmt.Errorf("the target of run %s is another object now", b.run)
		}
		if same(key, want) {
			out, found = effective(cur), true
			return nil
		}
		rendered, _, err := render.ReadRendered(cur)
		if err != nil {
			return err
		}
		for _, ref := range rendered.References {
			if (ref.Via != render.ViaRef && ref.Via != render.ViaSlot) || ref.Missing || !same(ref.Object.Key(), want) {
				continue
			}
			rec, err := tx.Get(ctx, ref.Object.Key())
			if errors.Is(err, store.ErrNotFound) {
				return nil
			}
			if err != nil {
				return err
			}
			if ref.UID == "" || rec.Object.Metadata.UID == ref.UID {
				out, found = effective(rec), true
			}
			return nil
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("object/get of run %s: %w", b.run, err)
	}
	if !found {
		return nil, jsonrpc.NewError(jsonrpc.CodeDenied, ReasonObjectNotReferenced,
			fmt.Sprintf("%s %s is neither the target of run %s nor an object it refers to directly", want.Kind, want.Name, b.run))
	}
	return plugin.ObjectGetResult{Object: out}, nil
}

// same reports whether key names the object that ref names.
func same(key object.Key, ref plugin.ObjectRef) bool {
	return key.APIVersion == ref.APIVersion && key.Kind == ref.Kind && key.Namespace == ref.Namespace && key.Name == ref.Name
}
