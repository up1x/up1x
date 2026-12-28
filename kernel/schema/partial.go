package schema

import (
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
)

// ValidateKnown is Validate for an instance with values that are not known yet, which
// unknown tells from the value and the Node that describes it. It gives only the problems
// that the instance has whatever those values are: one that may go away once they are
// known, such as one of a branch that they choose, is left out.
func (s *Schema) ValidateKnown(instance any, unknown func(n Node, v any) bool) error {
	return s.validate(instance, func(e *jsonschema.ValidationError) bool { return s.certain(e, instance, unknown) })
}

// prune returns e with only those of its failures that keep returns true for, or nil when
// there are none.
func prune(e *jsonschema.ValidationError, keep func(*jsonschema.ValidationError) bool) *jsonschema.ValidationError {
	if _, names := e.ErrorKind.(*kind.PropertyNames); names || len(e.Causes) == 0 {
		if keep(e) {
			return e
		}
		return nil
	}
	out := *e
	out.Causes = nil
	for _, c := range e.Causes {
		if c = prune(c, keep); c != nil {
			out.Causes = append(out.Causes, c)
		}
	}
	if out.Causes == nil {
		return nil
	}
	return &out
}

// certain reports whether instance has the failure e whatever its unknown values are.
//
// It has when the failure is in a value that holds no unknown one, by a schema that always
// applies to that value or is written in one that does. In a value that holds one, only a
// schema that always applies counts, and of its failures those of the type or the fields.
func (s *Schema) certain(e *jsonschema.ValidationError, instance any, unknown func(n Node, v any) bool) bool {
	fragment, ok := strings.CutPrefix(e.SchemaURL, baseURI+"#")
	if !ok {
		return false
	}
	at, err := url.PathUnescape(fragment)
	if err != nil {
		return false
	}
	loc, extra := e.InstanceLocation, ""
	if _, ok := e.ErrorKind.(*kind.FalseSchema); ok && len(loc) > 0 && strings.HasSuffix(at, "/unevaluatedProperties") {
		// The failure is of the object, which has a field extra that no schema evaluated.
		at = strings.TrimSuffix(at, "/unevaluatedProperties")
		loc, extra = loc[:len(loc)-1], loc[len(loc)-1]
	}
	n, v := s.Root(), instance
	for i := 0; ; i++ {
		if unknown(n, v) {
			return false
		}
		if !holds(n, v, unknown) && slices.ContainsFunc(n.ptrs, func(p string) bool { return at == p || strings.HasPrefix(at, p+"/") }) {
			return true
		}
		if i == len(loc) {
			break
		}
		n, v = n.member(v, loc[i])
	}
	if !slices.Contains(n.ptrs, at) {
		return false
	}
	switch e.ErrorKind.(type) {
	case *kind.Type, *kind.Required, *kind.AdditionalProperties:
		return true
	case *kind.FalseSchema:
		// A branch that has the field may apply once the values are known.
		return extra != "" && !n.WithBranches().Property(extra).Known()
	default:
		return false
	}
}

// holds reports whether v, which n describes, holds a value that is not known.
func holds(n Node, v any, unknown func(n Node, v any) bool) bool {
	if unknown(n, v) {
		return true
	}
	switch x := v.(type) {
	case map[string]any:
		for tok := range x {
			if m, item := n.member(v, tok); holds(m, item, unknown) {
				return true
			}
		}
	case []any:
		for i := range x {
			if m, item := n.member(v, strconv.Itoa(i)); holds(m, item, unknown) {
				return true
			}
		}
	}
	return false
}

// member returns the value at tok, a field or an index, in v, which n describes, and the
// Node that describes it.
func (n Node) member(v any, tok string) (Node, any) {
	if list, ok := v.([]any); ok {
		i, err := strconv.Atoi(tok)
		if err != nil || i < 0 || i >= len(list) {
			return Node{}, nil
		}
		return n.Item(i), list[i]
	}
	m, _ := v.(map[string]any)
	return n.Property(tok), m[tok]
}
