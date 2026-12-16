package render

import (
	"maps"
	"slices"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/expr"
	"github.com/up1x/up1x/kernel/schema"
)

// FieldManagerKernel is the field manager of the objects that the kernel
// writes on its own: the Secrets that keep sensitive values.
const FieldManagerKernel = "kernel"

// IsSecretRef reports whether v refers to the key of a Secret: an object
// {secret, key} of two strings that are not empty.
func IsSecretRef(v any) bool { return isSecretRef(v) }

// ReplaceSensitive returns v, which the schema node n describes, with each
// value inside it that the schema marks x-up1x-sensitive replaced by what
// fn returns for it and its JSON Pointer from v. The maps and arrays on
// the way to a replaced value are copies; v itself is not changed. A value
// not known yet is never walked into.
func ReplaceSensitive(n schema.Node, v any, fn func(ptr string, v any) (any, error)) (any, error) {
	out, _, err := replaceWhere(n, v, "", isSensitive, fn)
	return out, err
}

func isSensitive(n schema.Node, _ any) bool { return n.Flag(catalog.KeywordSensitive) }

// replaceFn replaces a value at a JSON Pointer.
type replaceFn = func(ptr string, v any) (any, error)

// replaceWhere is ReplaceSensitive at ptr for the values that match
// reports; it also reports whether anything was replaced.
func replaceWhere(n schema.Node, v any, ptr string, match func(schema.Node, any) bool, fn replaceFn) (any, bool, error) {
	if match(n, v) {
		out, err := fn(ptr, v)
		return out, err == nil, err
	}
	if _, ok := expr.Unknown(v); ok {
		return v, false, nil
	}
	switch val := v.(type) {
	case map[string]any:
		return replaceMembers(n, val, ptr, match, fn)
	case []any:
		return replaceItems(n, val, ptr, match, fn)
	default:
		return v, false, nil
	}
}

// replaceMembers is replaceWhere for an object.
func replaceMembers(n schema.Node, val map[string]any, ptr string, match func(schema.Node, any) bool, fn replaceFn) (any, bool, error) {
	var out map[string]any
	for k, item := range val {
		got, changed, err := replaceWhere(n.Property(k), item, appendToken(ptr, k), match, fn)
		if err != nil {
			return nil, false, err
		}
		if !changed {
			continue
		}
		if out == nil {
			out = maps.Clone(val)
		}
		out[k] = got
	}
	if out == nil {
		return val, false, nil
	}
	return out, true, nil
}

// replaceItems is replaceWhere for an array.
func replaceItems(n schema.Node, val []any, ptr string, match func(schema.Node, any) bool, fn replaceFn) (any, bool, error) {
	var out []any
	for i, item := range val {
		got, changed, err := replaceWhere(n.Item(i), item, appendIndex(ptr, i), match, fn)
		if err != nil {
			return nil, false, err
		}
		if !changed {
			continue
		}
		if out == nil {
			out = slices.Clone(val)
		}
		out[i] = got
	}
	if out == nil {
		return val, false, nil
	}
	return out, true, nil
}
