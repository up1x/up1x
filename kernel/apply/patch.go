package apply

import (
	"maps"
	"slices"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/schema"
	"github.com/up1x/up1x/kernel/secret"
)

// PatchOp is one operation of a JSON Patch (RFC 6902).
type PatchOp struct {
	Op    string `json:"op"`
	Path  string `json:"path"`
	Value any    `json:"value,omitzero"`
	// Was is the value that the op replaces or removes. Of a field that is sensitive now it is
	// not there, and inside a larger value it is secret.Marker: what the field held may be from
	// before its schema said so, and then it is the sensitive value itself.
	Was any `json:"was,omitzero"`
}

// place is what is known of the values at a place of a spec: the schema that describes them,
// and whether what they were is never told.
type place struct {
	schema.Node
	hidden bool
	// below are the places of members that the schema does not describe.
	below map[string]place
}

// placeOf returns the place of the spec of objects as obj, which cat describes now. An Overlay
// and the short form of a Project hold what the specs of other objects do.
func placeOf(cat *catalog.Catalog, obj object.Object) place {
	k, err := cat.ForObject(obj.APIVersion, obj.Kind)
	if err != nil {
		return place{hidden: true}
	}
	if k.Schema != nil {
		return place{}.at(k.Schema.Root())
	}
	out := place{below: map[string]place{}}
	switch k.Names.Kind {
	case kinds.Overlay:
		of := place{hidden: true}
		target, _ := obj.Spec["target"].(map[string]any)
		name, _ := target["kind"].(string)
		if k, err := cat.Kind(name); err == nil && k.Schema != nil {
			of = place{}.at(k.Schema.Root())
		}
		out.below["patch"] = place{below: map[string]place{"spec": of}}
	case kinds.Project:
		for key := range obj.Spec {
			if !kinds.IsReservedKey(key) {
				// The change of the object that it makes tells what it was.
				out.below[key] = place{hidden: true}
			}
		}
	}
	return out
}

func (p place) member(name string) place {
	if at, ok := p.below[name]; ok {
		return at
	}
	return p.at(p.Property(name))
}

func (p place) at(n schema.Node) place {
	return place{Node: n, hidden: p.hidden || n.Flag(catalog.KeywordSensitive)}
}

// was returns v, a value at p, as it may be told: nil for none of it.
func (p place) was(v any) any {
	if p.hidden {
		return nil
	}
	return p.masked(v)
}

func (p place) masked(v any) any {
	if p.hidden {
		return secret.Marker
	}
	switch v := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, item := range v {
			out[k] = p.member(k).masked(item)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = p.at(p.Item(i)).masked(item)
		}
		return out
	}
	return v
}

// diff returns the JSON Patch that turns the spec a into the spec b, both
// values of the value model at the place p: members that b adds, removes or replaces, and
// objects that both have compared member by member. An array is replaced
// whole.
func diff(p place, a, b map[string]any) ([]PatchOp, error) {
	var ops []PatchOp
	return ops, diffObject(&ops, "", p, a, b)
}

func diffObject(ops *[]PatchOp, ptr string, at place, a, b map[string]any) error {
	keys := slices.Sorted(maps.Keys(a))
	for _, k := range slices.Sorted(maps.Keys(b)) {
		if _, ok := a[k]; !ok {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	for _, k := range keys {
		p := ptr + "/" + escape(k)
		av, inA := a[k]
		bv, inB := b[k]
		switch {
		case !inB:
			*ops = append(*ops, PatchOp{Op: "remove", Path: p, Was: at.member(k).was(av)})
		case !inA:
			*ops = append(*ops, PatchOp{Op: "add", Path: p, Value: bv})
		default:
			am, aObj := av.(map[string]any)
			bm, bObj := bv.(map[string]any)
			if aObj && bObj {
				if err := diffObject(ops, p, at.member(k), am, bm); err != nil {
					return err
				}
				continue
			}
			same, err := sameValue(av, bv)
			if err != nil {
				return err
			}
			if !same {
				*ops = append(*ops, PatchOp{Op: "replace", Path: p, Value: bv, Was: at.member(k).was(av)})
			}
		}
	}
	return nil
}
