package schema

import (
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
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
}

// failuresOf returns the problems of the validation error e, one per
// failure at a leaf. A member whose name is rejected gets only that
// problem. A member that a schema evaluates and rejects is not also
// reported as unknown: the validator drops what a failing schema evaluated,
// so unevaluatedProperties: false sees such a member as unknown.
func failuresOf(e *jsonschema.ValidationError) problems {
	var fs []failure
	collect(&fs, e)
	badNames := map[string]bool{}
	rejected := map[string]bool{}
	for _, f := range fs {
		switch f.check {
		case checkName:
			badNames[f.Pointer] = true
		case checkValue:
			for p := range selfAndAncestors(f.Pointer) {
				rejected[p] = true
			}
		case checkUnknown:
		}
	}
	var ps problems
	for _, f := range fs {
		if f.check != checkName && hasAncestorIn(f.Pointer, badNames) {
			continue
		}
		if f.check == checkUnknown && rejected[f.Pointer] {
			continue
		}
		ps = append(ps, f.Problem)
	}
	return ps
}

// collect appends the failures at the leaves of e to fs. Missing and
// unknown members each become a failure of their own.
func collect(fs *[]failure, e *jsonschema.ValidationError) {
	add := func(ptr, msg string, c check) {
		*fs = append(*fs, failure{Problem{Pointer: ptr, Message: msg}, c})
	}
	if k, ok := e.ErrorKind.(*kind.PropertyNames); ok {
		ptr := pointer(e.InstanceLocation) + "/" + escape(k.Property)
		for _, msg := range nameMessages(k.Property, e) {
			add(ptr, msg, checkName)
		}
		return
	}
	if len(e.Causes) > 0 {
		for _, c := range e.Causes {
			collect(fs, c)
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
			add(ptr+"/"+escape(name), "unknown field "+quote(name), checkValue)
		}
	case *kind.FalseSchema:
		if loc := e.InstanceLocation; len(loc) > 0 && strings.HasSuffix(e.SchemaURL, "/unevaluatedProperties") {
			add(ptr, "unknown field "+quote(loc[len(loc)-1]), checkUnknown)
			return
		}
		add(ptr, "no value is allowed here", checkValue)
	default:
		add(ptr, message(e), checkValue)
	}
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
