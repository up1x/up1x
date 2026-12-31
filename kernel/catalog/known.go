package catalog

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/up1x/up1x/kernel/expr"
	"github.com/up1x/up1x/kernel/schema"
)

// unread returns the value of vs, which s describes, with each value that a template reads
// not known yet. A template that fails then fails whatever it reads.
func unread(s *schema.Schema, vs *expr.Values) (any, error) {
	var unknown []expr.Attribute
	for _, name := range vs.Uses() {
		unknown = append(unknown, expr.Attribute{name})
	}
	return vs.Eval(s, nil, unknown...)
}

// isUnknown reports whether v stands for a value that is not known yet.
func isUnknown(v any) bool {
	_, ok := expr.Unknown(v)
	return ok
}

// checkKnown checks v, what the templates vs at ptr give as far as it is known, against
// the schema s of what, such as a child. What depends on a value that is not known yet is
// left to the rendering, but for a template whose type s takes in no case.
func checkKnown(s *schema.Schema, v any, vs *expr.Values, ptr, what string, fail func(string, string, ...any)) {
	// A sensitive value may be a reference to a Secret in place of what the schema says.
	unknown := func(n schema.Node, v any) bool { return isUnknown(v) || n.Flag(KeywordSensitive) }
	if err := s.ValidateKnown(v, unknown); err != nil {
		ve, ok := errors.AsType[*schema.ValidationError](err)
		if !ok {
			fail(ptr, "%s: %v", what, err)
			return
		}
		for _, p := range ve.Problems {
			fail(ptr+p.Pointer, "%s: %s", what, p.Message)
		}
	}
	walk(s.Root(), v, "", func(n schema.Node, v any, at string) bool {
		if n.Flag(KeywordSensitive) || !isUnknown(v) {
			return !n.Flag(KeywordSensitive)
		}
		// A null may count as missing.
		if t, ok := vs.JSONType(at); ok && t != "null" && !takes(n, t) {
			ts, _ := n.Types()
			hint := ""
			if t == "number" && n.OnlyStrings() {
				hint = "; write string(...) around it"
			}
			fail(ptr+at, "%s: the expression gives %s, want %s%s", what, t, strings.Join(ts, " or "), hint)
		}
		return false
	})
}

// checkTypes checks typed, the types of a value of what at ptr, against n, which takes it,
// those of the elements of a list and of the fields of an object too.
func checkTypes(n, typed schema.Node, ptr, what string, fail func(string, string, ...any)) {
	ts, ok := typed.Types()
	if ok && !slices.ContainsFunc(ts, func(t string) bool { return mayTake(n, t) }) {
		want, _ := n.Types()
		fail(ptr, "%s: the expression gives %s, want %s", what, strings.Join(ts, " or "), strings.Join(want, " or "))
		return
	}
	for _, elements := range []func(schema.Node) (schema.Node, bool){schema.Node.Items, schema.Node.AdditionalProperties} {
		if of, ok := elements(typed); ok {
			if want, ok := elements(n); ok {
				checkTypes(want, of, ptr, "each element of "+what, fail)
			}
		}
	}
	for _, name := range typed.Properties() {
		if n.Closed() && !n.WithBranches().Property(name).Known() {
			fail(ptr, "%s: the expression gives an object with a field %s, which the schema does not allow", what, name)
			continue
		}
		checkTypes(n.Property(name), typed.Property(name), ptr+"/"+escapeToken(name), what, fail)
	}
}

// mayTake reports whether n allows some value of the JSON type t. A number may be an
// integer.
func mayTake(n schema.Node, t string) bool {
	return allowsType(n, t) || t == "number" && allowsType(n, "integer")
}

// takes reports whether n allows some value that a template of the JSON type t gives: a whole
// number and a bool become text where n takes only text.
func takes(n schema.Node, t string) bool {
	return mayTake(n, t) || (t == "integer" || t == "boolean") && n.OnlyStrings()
}

// checkInputs checks the inputs that the step gives, with at ptr.
func (cc *ComposedCall) checkInputs(ptr string, fail func(string, string, ...any)) {
	callee, what := cc.Callee(), "kind"
	if cc.Interface != nil {
		what = "Interface"
	}
	what = fmt.Sprintf("action %s of %s %s", cc.Action, what, callee.Name())
	vs := cc.With
	s := callee.Inputs(cc.Action)
	v, err := unread(s, vs)
	if err != nil {
		valueProblems(err, ptr, fail)
		return
	}
	inputs, _ := v.(map[string]any)
	if s == nil {
		if called := callee.Action(cc.Action); len(inputs) > 0 && called.Inputs == nil && called.InputsFrom == nil {
			fail(ptr, "%s takes no inputs", what)
		}
		return
	}
	checkKnown(s, inputs, vs, ptr, what, fail)
}
