package schema

import (
	"maps"
	"slices"

	"github.com/up1x/up1x/kernel/value"
)

// Normalize returns a copy of v, a value in the value model, as the schema
// describes it, before it is validated:
//
//   - A member whose value is null is dropped, unless the schema may accept
//     null there. A null in an array is kept, since dropping it would move
//     the elements after it.
//   - A member that is missing is set to the default of the first schema
//     that declares one for it, and its own members are normalized in turn.
//     A default within itself, which would have no end, is left out.
//
// Only the schemas that always apply to a value count: those at its place,
// and those that $ref, $dynamicRef and allOf add. A default inside anyOf,
// oneOf, not, if, then, else or dependentSchemas applies to only some
// values, so it is never filled in.
//
// A value for which opaque, when not nil, returns true is kept as it is,
// and so is the member that holds it. v itself is not changed.
func (s *Schema) Normalize(v any, opaque func(any) bool) any {
	return s.Root().Normalize(v, opaque)
}

// Normalize normalizes v, a value that the Node describes, as
// Schema.Normalize does.
func (n Node) Normalize(v any, opaque func(any) bool) any {
	return n.normalize(v, opaque, nil)
}

// normalize is Normalize of a value within the defaults of the members that filling
// describe, each by the pointers of its schemas.
func (n Node) normalize(v any, opaque func(any) bool, filling [][]string) any {
	if opaque != nil && opaque(v) {
		return v
	}
	switch val := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(val))
		for _, k := range slices.Sorted(maps.Keys(val)) {
			child := n.Property(k)
			if val[k] == nil && !child.NullAllowed() {
				continue
			}
			out[k] = child.normalize(val[k], opaque, filling)
		}
		// A null that the schema does not accept counts as missing too.
		for _, k := range n.Properties() {
			if _, ok := out[k]; ok {
				continue
			}
			child := n.Property(k)
			if slices.ContainsFunc(filling, func(f []string) bool { return slices.Equal(f, child.ptrs) }) {
				continue
			}
			if d, ok := child.Default(); ok {
				out[k] = child.normalize(value.Clone(d), opaque, append(slices.Clip(filling), child.ptrs))
			}
		}
		return out
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = n.Item(i).normalize(item, opaque, filling)
		}
		return out
	}
	return v
}

// Default returns the default of the first schema of the Node that has
// one.
func (n Node) Default() (any, bool) {
	for _, obj := range n.objects {
		if d, ok := obj["default"]; ok {
			return d, true
		}
	}
	return nil, false
}
