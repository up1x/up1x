package plugin

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/value"
)

// Key returns the key of the Plugin of the Package named name.
func Key(name string) object.Key {
	return object.Key{APIVersion: kinds.APIVersion, Kind: kinds.Plugin, Namespace: object.DefaultNamespace, Name: name}
}

// Put writes the Plugin of the Package pkg, as stored, with spec: it
// creates the Plugin, owned by pkg and Installed, or updates its spec and
// keeps its status. by is the author of the write of the Package.
func Put(ctx context.Context, tx *store.Tx, pkg object.Object, spec kinds.PluginSpec, by *store.Author, now time.Time) (store.Record, error) {
	s, err := toMap(spec)
	if err != nil {
		return store.Record{}, err
	}
	rec, err := tx.Get(ctx, Key(pkg.Metadata.Name))
	if errors.Is(err, store.ErrNotFound) {
		status := object.SetCondition(nil, object.Condition{Type: kinds.ConditionInstalled, Status: object.ConditionTrue, Reason: "PackageInstalled"}, now)
		obj := object.Object{
			APIVersion: kinds.APIVersion, Kind: kinds.Plugin,
			Metadata: object.Meta{
				Name: pkg.Metadata.Name,
				OwnerReferences: []object.OwnerReference{{
					APIVersion: pkg.APIVersion, Kind: pkg.Kind, Name: pkg.Metadata.Name, UID: pkg.Metadata.UID,
				}},
			},
			Spec: s, Status: status,
		}
		return tx.Create(ctx, store.Record{Object: obj, Effective: s}, by)
	}
	if err != nil {
		return store.Record{}, fmt.Errorf("put plugin %s: %w", pkg.Metadata.Name, err)
	}
	rec.Object.Spec, rec.Effective = s, value.Clone(s).(map[string]any)
	return tx.Update(ctx, rec, by)
}

// updateStatus applies change to the status of the Plugin named name, if
// the Plugin exists, retrying when another write comes between.
func updateStatus(ctx context.Context, s *store.Store, name string, change func(*kinds.PluginStatus)) error {
	for {
		err := s.Tx(ctx, func(tx *store.Tx) error {
			rec, err := tx.Get(ctx, Key(name))
			if err != nil {
				return err
			}
			var st kinds.PluginStatus
			if err := value.UnmarshalValue(value.Clone(rec.Object.Status), &st); err != nil {
				return fmt.Errorf("read status of plugin %s: %w", name, err)
			}
			change(&st)
			m, err := toMap(st)
			if err != nil {
				return err
			}
			rec.Object.Status = m
			_, err = tx.Update(ctx, rec, nil)
			return err
		})
		switch {
		case errors.Is(err, store.ErrConflict):
			continue
		case errors.Is(err, store.ErrNotFound):
			return nil
		case err != nil:
			return fmt.Errorf("update status of plugin %s: %w", name, err)
		}
		return nil
	}
}

// setCondition sets the condition c in conds at now, keeping its last
// transition time when its status does not change.
func setCondition(conds []object.Condition, c object.Condition, now time.Time) []object.Condition {
	c.LastTransitionTime = now.UTC()
	for i, old := range conds {
		if old.Type == c.Type {
			if old.Status == c.Status {
				c.LastTransitionTime = old.LastTransitionTime
			}
			conds[i] = c
			return conds
		}
	}
	return append(conds, c)
}

func toMap(v any) (map[string]any, error) {
	var m map[string]any
	if err := value.UnmarshalValue(v, &m); err != nil {
		return nil, fmt.Errorf("encode plugin: %w", err)
	}
	return m, nil
}
