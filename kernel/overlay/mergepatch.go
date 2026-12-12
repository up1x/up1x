package overlay

import "github.com/up1x/up1x/kernel/value"

// MergePatch returns target with patch applied as a JSON Merge Patch, as
// RFC 7396 defines it: a patch that is an object changes the members it
// names, removing those it sets to null and patching the others in turn;
// any other patch, an array included, replaces the target whole. Both are
// values of the value model. Neither is changed, and the result shares no
// map or slice with them.
func MergePatch(target, patch any) any {
	p, ok := patch.(map[string]any)
	if !ok {
		return value.Clone(patch)
	}
	t, ok := target.(map[string]any)
	if !ok {
		t = map[string]any{}
	}
	out := make(map[string]any, len(t)+len(p))
	for k, v := range t {
		out[k] = value.Clone(v)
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
