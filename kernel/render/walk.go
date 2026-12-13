package render

import (
	"encoding/json/jsontext"
	"maps"
	"slices"
	"strconv"

	"github.com/up1x/up1x/kernel/expr"
	"github.com/up1x/up1x/kernel/schema"
)

// walk calls fn for v, a value that n describes at the JSON Pointer ptr,
// and, while fn returns true, for each value inside it, in a fixed order.
// A value that is not known yet is never walked into.
func walk(n schema.Node, v any, ptr string, fn func(n schema.Node, v any, ptr string) bool) {
	if !fn(n, v, ptr) {
		return
	}
	if _, ok := expr.Unknown(v); ok {
		return
	}
	switch val := v.(type) {
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(val)) {
			walk(n.Property(k), val[k], appendToken(ptr, k), fn)
		}
	case []any:
		for i, item := range val {
			walk(n.Item(i), item, appendIndex(ptr, i), fn)
		}
	}
}

// appendToken returns the JSON Pointer ptr with the member name k added.
func appendToken(ptr, k string) string {
	return string(jsontext.Pointer(ptr).AppendToken(k))
}

// appendIndex returns the JSON Pointer ptr with the array index i added.
func appendIndex(ptr string, i int) string {
	return string(jsontext.Pointer(ptr).AppendToken(strconv.Itoa(i)))
}

// replace returns a copy of v with the value at each JSON Pointer of
// values replaced by it. The pointers are those walk gives for v.
func replace(v any, ptr string, values map[string]any) any {
	if nv, ok := values[ptr]; ok {
		return nv
	}
	switch val := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, item := range val {
			out[k] = replace(item, appendToken(ptr, k), values)
		}
		return out
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = replace(item, appendIndex(ptr, i), values)
		}
		return out
	}
	return v
}
