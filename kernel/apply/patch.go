package apply

import (
	"maps"
	"slices"
)

// PatchOp is one operation of a JSON Patch (RFC 6902).
type PatchOp struct {
	Op    string `json:"op"`
	Path  string `json:"path"`
	Value any    `json:"value,omitzero"`
}

// diff returns the JSON Patch that turns the spec a into the spec b, both
// values of the value model: members that b adds, removes or replaces, and
// objects that both have compared member by member. An array is replaced
// whole.
func diff(a, b map[string]any) ([]PatchOp, error) {
	var ops []PatchOp
	return ops, diffObject(&ops, "", a, b)
}

func diffObject(ops *[]PatchOp, ptr string, a, b map[string]any) error {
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
			*ops = append(*ops, PatchOp{Op: "remove", Path: p})
		case !inA:
			*ops = append(*ops, PatchOp{Op: "add", Path: p, Value: bv})
		default:
			am, aObj := av.(map[string]any)
			bm, bObj := bv.(map[string]any)
			if aObj && bObj {
				if err := diffObject(ops, p, am, bm); err != nil {
					return err
				}
				continue
			}
			same, err := sameValue(av, bv)
			if err != nil {
				return err
			}
			if !same {
				*ops = append(*ops, PatchOp{Op: "replace", Path: p, Value: bv})
			}
		}
	}
	return nil
}
