package expr

import (
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/up1x/up1x/kernel/schema"
)

// Values is a value in the value model whose strings may be templates (see
// IsTemplate), with its templates compiled. It is safe for concurrent use.
type Values struct {
	value     any
	templates map[string]*Template
}

// ValueError lists what is wrong with the templates of a value, each at the
// JSON Pointer of its string within the value, sorted.
type ValueError struct {
	Problems []schema.Problem
}

// Error implements the error interface.
func (e *ValueError) Error() string {
	return (&schema.ValidationError{Problems: e.Problems}).Error()
}

func valueError(ps []schema.Problem) error {
	ve, ok := errors.AsType[*schema.ValidationError](schema.NewValidationError(ps))
	if !ok {
		return nil
	}
	return &ValueError{Problems: ve.Problems}
}

// PlainValues returns v as Values without templates: each of its strings is
// text, even one that looks like a template.
func PlainValues(v any) *Values {
	return &Values{value: v, templates: map[string]*Template{}}
}

// CompileValues compiles, in env, each string of v that is a template. A
// template that does not compile gives a *ValueError, and so does an
// object of v with a member named UnknownKey, which only the kernel writes.
// The strings at and below the JSON Pointers plain are text, even those
// that look like templates. v is not changed, and Values keeps it: the
// caller does not change it afterwards.
func CompileValues(env *Env, v any, plain ...string) (*Values, error) {
	vs := &Values{value: v, templates: map[string]*Template{}}
	var ps []schema.Problem
	for _, ptr := range ReservedKeys(v, "") {
		ps = append(ps, schema.Problem{Pointer: ptr, Message: errReservedKey.Error()})
	}
	eachString(v, "", func(ptr, s string) {
		if !IsTemplate(s) || slices.ContainsFunc(plain, func(p string) bool { return ptr == p || strings.HasPrefix(ptr, p+"/") }) {
			return
		}
		t, err := CompileTemplate(env, s)
		if err != nil {
			ps = append(ps, schema.Problem{Pointer: ptr, Message: err.Error()})
			return
		}
		vs.templates[ptr] = t
	})
	if err := valueError(ps); err != nil {
		return nil, err
	}
	return vs, nil
}

// eachString calls fn for each string inside v, at the JSON Pointer ptr, in
// a fixed order.
func eachString(v any, ptr string, fn func(ptr, s string)) {
	switch val := v.(type) {
	case string:
		fn(ptr, val)
	case map[string]any:
		for _, k := range sortedKeys(val) {
			eachString(val[k], string(jsontext.Pointer(ptr).AppendToken(k)), fn)
		}
	case []any:
		for i, item := range val {
			eachString(item, string(jsontext.Pointer(ptr).AppendToken(strconv.Itoa(i))), fn)
		}
	}
}

// Value returns the value as it was compiled, with its templates.
func (vs *Values) Value() any {
	return vs.value
}

// Template reports whether the string at the JSON Pointer ptr within the
// value is a template.
func (vs *Values) Template(ptr string) bool {
	_, ok := vs.templates[ptr]
	return ok
}

// Templated reports whether a template gives the value at the JSON Pointer
// ptr: the string there is one, or a string in whose place a template gives
// an object or a list that holds it.
func (vs *Values) Templated(ptr string) bool {
	for {
		if vs.Template(ptr) {
			return true
		}
		i := strings.LastIndexByte(ptr, '/')
		if i < 0 {
			return false
		}
		ptr = ptr[:i]
	}
}

// Templates returns the JSON Pointers of the templates within the value,
// sorted.
func (vs *Values) Templates() []string {
	return sortedKeys(vs.templates)
}

// Uses returns the variables that the templates use, sorted.
func (vs *Values) Uses() []string {
	return vs.collect((*Template).Uses)
}

// UsesAt returns the variables that the template at the JSON Pointer ptr
// uses, sorted, or none when ptr is not a template.
func (vs *Values) UsesAt(ptr string) []string {
	if t, ok := vs.templates[ptr]; ok {
		return t.Uses()
	}
	return nil
}

// RefsAt returns the keys of refs that the template at the JSON Pointer ptr uses,
// sorted, or none when ptr is not a template.
func (vs *Values) RefsAt(ptr string) []string {
	if t, ok := vs.templates[ptr]; ok {
		return t.Refs()
	}
	return nil
}

// Refs returns the keys of refs that the templates use, sorted.
func (vs *Values) Refs() []string {
	return vs.collect((*Template).Refs)
}

// Reads reports whether a template reads the member of a variable that path names, as
// Program.Reads does.
func (vs *Values) Reads(path ...string) bool {
	for _, t := range vs.templates {
		if slices.ContainsFunc(t.parts, func(pt part) bool { return pt.prg != nil && pt.prg.Reads(path...) }) {
			return true
		}
	}
	return false
}

func (vs *Values) collect(f func(*Template) []string) []string {
	var out []string
	for _, t := range vs.templates {
		out = append(out, f(t)...)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// JSONType returns the JSON type of the value that the template at ptr
// gives, as Program.JSONType does: a template that is one expression has
// the type of its expression, and any other template is a string. It is
// false when ptr is not a template or its type is not known.
func (vs *Values) JSONType(ptr string) (string, bool) {
	t, ok := vs.templates[ptr]
	if !ok {
		return "", false
	}
	if len(t.parts) != 1 || t.parts[0].prg == nil {
		return "string", true
	}
	return t.parts[0].prg.JSONType()
}

// Schema returns a JSON Schema of what Eval gives with into, as far as the types of the
// templates tell.
func (vs *Values) Schema(into *schema.Schema) map[string]any {
	var n schema.Node
	if into != nil {
		n = into.Root()
	}
	return vs.schemaAt(n, vs.value, "")
}

func (vs *Values) schemaAt(n schema.Node, v any, ptr string) map[string]any {
	if t, ok := vs.templates[ptr]; ok && len(t.parts) == 1 && t.parts[0].prg != nil {
		s := t.parts[0].prg.schema()
		// As fit does; the type of one that may be null besides comes first.
		if ts, nullable := s["type"].([]any); nullable && becomesText(ts[0]) && n.OnlyStrings() {
			ts[0] = "string"
		} else if becomesText(s["type"]) && n.OnlyStrings() {
			s["type"] = "string"
		}
		return s
	}
	switch x := v.(type) {
	case string:
		return map[string]any{"type": "string"}
	case map[string]any:
		props := map[string]any{}
		for k, item := range x {
			props[k] = vs.schemaAt(n.Property(k), item, string(jsontext.Pointer(ptr).AppendToken(k)))
		}
		return map[string]any{"type": "object", "properties": props}
	}
	return map[string]any{}
}

// becomesText reports whether a value of the JSON type t becomes its text where a schema takes
// only text.
func becomesText(t any) bool { return t == "integer" || t == "boolean" }

// Only returns vs, whose value is an object, with no member but name, for a caller that
// goes on when that one fails to evaluate.
func (vs *Values) Only(name string) *Values {
	m, _ := vs.value.(map[string]any)
	out := &Values{value: map[string]any{name: m[name]}, templates: map[string]*Template{}}
	at := string(jsontext.Pointer("").AppendToken(name))
	for ptr, t := range vs.templates {
		if ptr == at || strings.HasPrefix(ptr, at+"/") {
			out.templates[ptr] = t
		}
	}
	return out
}

// Eval returns a copy of the value with each template replaced by the value
// it gives with vars, as Template.Eval gives it, the values under unknown
// not known yet. Where into, the schema of the value or nil, takes only text,
// a whole number or a bool that a template gives becomes its text. Templates
// that fail to evaluate give a *ValueError.
func (vs *Values) Eval(into *schema.Schema, vars map[string]any, unknown ...Attribute) (any, error) {
	values := make(map[string]any, len(vs.templates))
	var ps []schema.Problem
	for _, ptr := range vs.Templates() {
		v, err := vs.templates[ptr].Eval(vars, unknown...)
		if err == nil {
			v, err = vs.fit(into, ptr, v)
		}
		if err != nil {
			ps = append(ps, schema.Problem{Pointer: ptr, Message: err.Error()})
			continue
		}
		values[ptr] = v
	}
	if err := valueError(ps); err != nil {
		return nil, err
	}
	return replaceAt(vs.value, "", values), nil
}

// fit returns v, the value that the template at the JSON Pointer ptr gives, as
// into takes it there.
func (vs *Values) fit(into *schema.Schema, ptr string, v any) (any, error) {
	num, isNumber := v.(json.Number)
	if _, isBool := v.(bool); into == nil || !isNumber && !isBool {
		return v, nil
	}
	n, at := into.Root(), vs.value
	for tok := range jsontext.Pointer(ptr).Tokens() {
		switch x := at.(type) {
		case map[string]any:
			n, at = n.Property(tok), x[tok]
		case []any:
			i, err := strconv.Atoi(tok)
			if err != nil {
				return nil, err
			}
			n, at = n.Item(i), x[i]
		}
	}
	if !n.OnlyStrings() {
		return v, nil
	}
	// A double has no one text: 1.0 is also 1.
	if t, _ := vs.JSONType(ptr); isNumber && (t == "number" || !isIntegerText(string(num))) {
		return nil, fmt.Errorf("the expression gives the number %s, and only a whole number becomes text by itself; write string(...) around it", num)
	}
	return textOf(v)
}

// replaceAt returns a copy of v with the value at each JSON Pointer of
// values replaced by it.
func replaceAt(v any, ptr string, values map[string]any) any {
	if nv, ok := values[ptr]; ok {
		return nv
	}
	switch val := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, item := range val {
			out[k] = replaceAt(item, string(jsontext.Pointer(ptr).AppendToken(k)), values)
		}
		return out
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = replaceAt(item, string(jsontext.Pointer(ptr).AppendToken(strconv.Itoa(i))), values)
		}
		return out
	}
	return v
}
