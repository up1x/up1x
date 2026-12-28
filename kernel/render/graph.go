package render

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/store"
)

// CycleError reports objects that depend on each other in a cycle.
type CycleError struct {
	// Cycle lists the objects of the cycle, each depending on the next, and
	// the first one again at the end.
	Cycle []ObjectRef
}

// Error implements the error interface.
func (e *CycleError) Error() string {
	names := make([]string, len(e.Cycle))
	for i, r := range e.Cycle {
		names[i] = r.String()
	}
	return "objects depend on each other in a cycle: " + strings.Join(names, " depends on ")
}

// Order returns the indexes of objs in an order in which each object comes
// after the objects among objs that it depends on; deps[i] are the objects
// that objs[i] depends on. Objects that are not among objs are left out of
// the order. When objects depend on each other in a cycle, Order gives a
// *CycleError that names them.
func Order(objs []ObjectRef, deps [][]ObjectRef) ([]int, error) {
	index := make(map[ObjectRef]int, len(objs))
	for i, o := range objs {
		index[o] = i
	}
	const (
		unseen = iota
		visiting
		done
	)
	state := make([]int, len(objs))
	order := make([]int, 0, len(objs))
	var stack []int
	var visit func(i int) error
	visit = func(i int) error {
		switch state[i] {
		case done:
			return nil
		case visiting:
			start := slices.Index(stack, i)
			cycle := make([]ObjectRef, 0, len(stack)-start+1)
			for _, j := range stack[start:] {
				cycle = append(cycle, objs[j])
			}
			return &CycleError{Cycle: append(cycle, objs[i])}
		}
		state[i] = visiting
		stack = append(stack, i)
		for _, d := range deps[i] {
			if j, ok := index[d]; ok {
				if err := visit(j); err != nil {
					return err
				}
			}
		}
		stack = stack[:len(stack)-1]
		state[i] = done
		order = append(order, i)
		return nil
	}
	for i := range objs {
		if err := visit(i); err != nil {
			return nil, err
		}
	}
	return order, nil
}

// StoreObjects returns the Objects of the store as the transaction tx sees
// them, for the kinds of the catalog cat.
func StoreObjects(tx *store.Tx, cat *catalog.Catalog) Objects {
	return storeObjects{tx: tx, cat: cat}
}

type storeObjects struct {
	tx  *store.Tx
	cat *catalog.Catalog
}

// Get implements Objects.
func (s storeObjects) Get(ctx context.Context, k *catalog.Kind, name string) (Target, bool, error) {
	rec, err := s.tx.Get(ctx, refTo(k, name).Key())
	if errors.Is(err, store.ErrNotFound) {
		return Target{}, false, nil
	}
	if err != nil {
		return Target{}, false, err
	}
	return targetOf(rec)
}

// RecordObjects returns the objects of recs, which a store held, for a
// Renderer that sees them as they were then.
func RecordObjects(recs map[object.Key]store.Record, cat *catalog.Catalog) Objects {
	return recordObjects{recs: recs, cat: cat}
}

type recordObjects struct {
	recs map[object.Key]store.Record
	cat  *catalog.Catalog
}

// Get implements Objects.
func (o recordObjects) Get(_ context.Context, k *catalog.Kind, name string) (Target, bool, error) {
	rec, ok := o.recs[refTo(k, name).Key()]
	if !ok {
		return Target{}, false, nil
	}
	return targetOf(rec)
}

// Kinds implements Objects.
func (o recordObjects) Kinds(_ context.Context, name string) ([]*catalog.Kind, error) {
	var out []*catalog.Kind
	for _, k := range o.cat.Kinds() {
		if _, ok := o.recs[refTo(k, name).Key()]; ok && k.Origin == kinds.OriginPackage && !k.Abstract() {
			out = append(out, k)
		}
	}
	return out, nil
}

// targetOf returns rec as render reads an object that another refers to.
func targetOf(rec store.Record) (Target, bool, error) {
	t := Target{Object: rec.Object, Effective: rec.Effective, Files: rec.Files}
	r, ok, err := ReadRendered(rec)
	if err != nil {
		return Target{}, false, err
	}
	if ok {
		t.Digest = r.Digest
		t.Contribution = r.APIContribution
		t.Labels = r.Labels
		t.Actions = r.Actions
		t.Calls, t.CallsFor, t.Composed = staticCalls(r.Calls), r.CallsFor, r.Composed
	}
	return t, true, nil
}

// Kinds implements Objects.
func (s storeObjects) Kinds(ctx context.Context, name string) ([]*catalog.Kind, error) {
	var out []*catalog.Kind
	for _, k := range s.cat.Kinds() {
		if k.Origin != kinds.OriginPackage || k.Abstract() {
			continue
		}
		_, err := s.tx.Get(ctx, refTo(k, name).Key())
		switch {
		case errors.Is(err, store.ErrNotFound):
		case err != nil:
			return nil, fmt.Errorf("find objects named %s: %w", name, err)
		default:
			out = append(out, k)
		}
	}
	return out, nil
}
