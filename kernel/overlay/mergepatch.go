package overlay

// MergePatch returns target with patch applied as a JSON Merge Patch, as
// RFC 7396 defines it: a patch that is an object changes the members it
// names, removing those it sets to null and patching the others in turn;
// any other patch, an array included, replaces the target whole. Both are
// values of the value model. Neither is changed, and the result shares no
// map or slice with them.
func MergePatch(target, patch any) any {
	p, ok := patch.(map[string]any)
	if !ok {
		return clone(patch)
	}
	t, ok := target.(map[string]any)
	if !ok {
		t = map[string]any{}
	}
	out := make(map[string]any, len(t)+len(p))
	for k, v := range t {
		out[k] = clone(v)
	}
	for k, v := range p {
		if v == nil {
			delete(out, k)
			continue
		}
		out[k] = MergePatch(out[k], v)
	}
	return out
}

// clone returns a deep copy of v, a value of the value model.
func clone(v any) any {
	switch v := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, e := range v {
			out[k] = clone(e)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, e := range v {
			out[i] = clone(e)
		}
		return out
	}
	return v
}
