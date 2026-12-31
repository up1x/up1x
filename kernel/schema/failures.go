package schema

import (
	"slices"
	"strconv"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"

	"github.com/up1x/up1x/kernel/similar"
)

// check says which kind of check found a failure.
type check int

const (
	// checkValue is a check of a value against a keyword.
	checkValue check = iota
	// checkUnknown is the injected unevaluatedProperties: false rejecting a
	// member that no schema evaluated successfully.
	checkUnknown
	// checkName is propertyNames rejecting the name of a member.
	checkName
)

// failure is one leaf of a validation error of the validator.
type failure struct {
	Problem
	check check
	// has reports, for checkUnknown, a member that the schema has all the same.
	has bool
}

// failuresOf returns the problems of the validation error e, one per
// failure at a leaf. A member whose name is rejected gets only that
// problem. A member that a schema evaluates and rejects is not also
// reported as unknown: the validator drops what a failing schema evaluated,
// so unevaluatedProperties: false sees such a member as unknown, and with a $ref that
// fails, for want of a field or for an unknown one deeper down, every other member of the
// object too. fields, when it is
// set, gives the names of the fields that the object at an instance location may
// have, of which a problem of an unknown one suggests the one that is close.
func failuresOf(e *jsonschema.ValidationError, instance any, fields func(loc []string) []string) problems {
	if fields == nil {
		fields = func([]string) []string { return nil }
	}
	var fs []failure
	collect(&fs, e, instance, fields)
	badNames := map[string]bool{}
	// wrong are the values with a problem of their own in them, which a field that the
	// schema has is none of.
	rejected, wrong := map[string]bool{}, map[string]bool{}
	for _, f := range fs {
		switch f.check {
		case checkName:
			badNames[f.Pointer] = true
		case checkValue:
			for p := range selfAndAncestors(f.Pointer) {
				rejected[p], wrong[p] = true, true
			}
		case checkUnknown:
			for p := range selfAndAncestors(f.Pointer) {
				wrong[p] = wrong[p] || !f.has
			}
		}
	}
	var ps problems
	for _, f := range fs {
		if f.check != checkName && hasAncestorIn(f.Pointer, badNames) {
			continue
		}
		if f.check == checkUnknown && (rejected[f.Pointer] || f.has && wrong[f.Pointer[:strings.LastIndexByte(f.Pointer, '/')]]) {
			continue
		}
		ps = append(ps, f.Problem)
	}
	return ps
}

// collect appends the failures at the leaves of e to fs. Missing and
// unknown members each become a failure of their own.
func collect(fs *[]failure, e *jsonschema.ValidationError, instance any, fields func(loc []string) []string) {
	add := func(ptr, msg string, c check) {
		*fs = append(*fs, failure{Pointer: ptr, Message: msg, check: c})
	}
	if k, ok := e.ErrorKind.(*kind.PropertyNames); ok {
		ptr := nameLocation(instance, e.InstanceLocation, k.Property) + "/" + escape(k.Property)
		for _, msg := range nameMessages(k.Property, e) {
			add(ptr, msg, checkName)
		}
		return
	}
	if len(e.Causes) > 0 {
		for _, c := range e.Causes {
			collect(fs, c, instance, fields)
		}
		return
	}
	ptr := pointer(e.InstanceLocation)
	switch k := e.ErrorKind.(type) {
	case *kind.Required:
		for _, name := range k.Missing {
			add(ptr, "missing required field "+quote(name), checkValue)
		}
	case *kind.AdditionalProperties:
		for _, name := range k.Properties {
			add(ptr+"/"+escape(name), "unknown field "+quote(name)+similar.Suggest(name, fields(e.InstanceLocation)), checkValue)
		}
	case *kind.FalseSchema:
		if loc := e.InstanceLocation; len(loc) > 0 && strings.HasSuffix(e.SchemaURL, "/unevaluatedProperties") {
			name := loc[len(loc)-1]
			known := fields(loc[:len(loc)-1])
			*fs = append(*fs, failure{Problem{ptr, "unknown field " + quote(name) + similar.Suggest(name, known)}, checkUnknown, slices.Contains(known, name)})
			return
		}
		add(ptr, "no value is allowed here", checkValue)
	case *kind.Enum:
		got, _ := k.Got.(string)
		add(ptr, message(e)+similar.Suggest(got, stringsOf(k.Want)), checkValue)
	default:
		add(ptr, message(e), checkValue)
	}
}

// fieldsAt returns what gives the names of the fields that the schema has for the
// object at a location in instance, those of its branches too.
func (s *Schema) fieldsAt(instance any) func(loc []string) []string {
	return func(loc []string) []string {
		n := s.Root().WithBranches()
		for i, tok := range loc {
			if _, ok := lookup(instance, loc[:i]).([]any); ok {
				at, err := strconv.Atoi(tok)
				if err != nil {
					return nil
				}
				n = n.Item(at).WithBranches()
				continue
			}
			n = n.Property(tok).WithBranches()
		}
		return n.Properties()
	}
}

func stringsOf(vs []any) []string {
	var out []string
	for _, v := range vs {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// nameLocation returns the pointer of the object, at the instance location
// loc, whose member name rejected a propertyNames schema.
//
// The validator keeps loc of such a failure without copying it, so the
// validation of a later sibling can overwrite its tokens; only its length
// stays right. When the object at loc has no member name, the pointer is
// found again in instance: the one object at the same depth with a member
// name or, when several have one, the deepest value that holds them all.
func nameLocation(instance any, loc []string, name string) string {
	if obj, ok := lookup(instance, loc).(map[string]any); ok {
		if _, ok := obj[name]; ok {
			return pointer(loc)
		}
	}
	var found [][]string
	var walk func(v any, at []string)
	walk = func(v any, at []string) {
		if len(at) == len(loc) {
			if obj, ok := v.(map[string]any); ok {
				if _, ok := obj[name]; ok {
					found = append(found, slices.Clone(at))
				}
			}
			return
		}
		switch val := v.(type) {
		case map[string]any:
			for k, item := range val {
				walk(item, append(at, k))
			}
		case []any:
			for i, item := range val {
				walk(item, append(at, strconv.Itoa(i)))
			}
		}
	}
	walk(instance, make([]string, 0, len(loc)))
	if len(found) == 0 {
		return ""
	}
	common := found[0]
	for _, f := range found[1:] {
		n := 0
		for n < len(common) && common[n] == f[n] {
			n++
		}
		common = common[:n]
	}
	return pointer(common)
}

// lookup returns the value at the instance location loc, or nil.
func lookup(v any, loc []string) any {
	for _, tok := range loc {
		switch val := v.(type) {
		case map[string]any:
			v = val[tok]
		case []any:
			i, err := strconv.Atoi(tok)
			if err != nil || i < 0 || i >= len(val) {
				return nil
			}
			v = val[i]
		default:
			return nil
		}
	}
	return v
}

// nameMessages returns the messages of the failures of the member name
// name. The validator reports them as failures of the object, with the name
// as the value.
func nameMessages(name string, e *jsonschema.ValidationError) []string {
	if len(e.Causes) > 0 {
		var msgs []string
		for _, c := range e.Causes {
			msgs = append(msgs, nameMessages(name, c)...)
		}
		return msgs
	}
	switch e.ErrorKind.(type) {
	case *kind.PropertyNames:
		return []string{"field name " + quote(name) + " is not valid"}
	case *kind.Not:
		return []string{"field name " + quote(name) + " is not allowed here"}
	default:
		return []string{"field name " + quote(name) + " is not valid: " + message(e)}
	}
}

// message returns the text the validator gives for the failure e.
func message(e *jsonschema.ValidationError) string {
	if out := e.BasicOutput(); out != nil && out.Error != nil {
		return out.Error.String()
	}
	return e.Error()
}

// selfAndAncestors yields the JSON Pointer ptr and the pointer of every
// value that holds it, up to the root.
func selfAndAncestors(ptr string) func(yield func(string) bool) {
	return func(yield func(string) bool) {
		for {
			if !yield(ptr) {
				return
			}
			i := strings.LastIndexByte(ptr, '/')
			if i < 0 {
				return
			}
			ptr = ptr[:i]
		}
	}
}

// hasAncestorIn reports whether set holds ptr or the pointer of a value
// that holds it.
func hasAncestorIn(ptr string, set map[string]bool) bool {
	for p := range selfAndAncestors(ptr) {
		if set[p] {
			return true
		}
	}
	return false
}

// pointer returns the JSON Pointer of the tokens of an instance location.
func pointer(toks []string) string {
	var b strings.Builder
	for _, t := range toks {
		b.WriteByte('/')
		b.WriteString(escape(t))
	}
	return b.String()
}
