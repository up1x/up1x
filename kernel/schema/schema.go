package schema

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"

	"github.com/up1x/up1x/kernel/jcs"
)

// Schema is a compiled schema. It is safe for concurrent use.
type Schema struct {
	compiled *jsonschema.Schema
}

// Problem is one thing wrong with a schema or with a value.
type Problem struct {
	// Pointer is the JSON Pointer (RFC 6901) of the value the problem is
	// about: within the schema for an Error, within the value for a
	// ValidationError. It is empty for the root.
	Pointer string
	Message string
}

// String returns the pointer and the message.
func (p Problem) String() string {
	if p.Pointer == "" {
		return p.Message
	}
	return p.Pointer + ": " + p.Message
}

// Error lists what is wrong with a schema, sorted by pointer.
type Error struct {
	Problems []Problem
}

// Error implements the error interface.
func (e *Error) Error() string {
	return "invalid schema: " + joinProblems(e.Problems)
}

// ValidationError lists why a value does not match a schema, sorted by
// pointer.
type ValidationError struct {
	Problems []Problem
}

// Error implements the error interface.
func (e *ValidationError) Error() string {
	return joinProblems(e.Problems)
}

func joinProblems(ps []Problem) string {
	s := make([]string, len(ps))
	for i, p := range ps {
		s[i] = p.String()
	}
	return strings.Join(s, "; ")
}

// Compile compiles doc, a schema in the value model. A schema that breaks
// the rules of this package or does not match the JSON Schema 2020-12
// metaschema gives an *Error.
func Compile(doc any) (*Schema, error) {
	d := analyze(doc)
	if len(d.errs) > 0 {
		return nil, &Error{Problems: d.errs.sorted()}
	}
	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft2020)
	c.AssertFormat()
	c.UseLoader(noLoader{})
	for _, name := range []string{formatFile, formatDir} {
		c.RegisterFormat(&jsonschema.Format{Name: name, Validate: checkPath})
	}
	if err := c.AddResource(baseURI, d.inject(doc)); err != nil {
		return nil, fmt.Errorf("compile schema: %w", err)
	}
	compiled, err := c.Compile(baseURI)
	if err != nil {
		var invalid *jsonschema.SchemaValidationError
		var ve *jsonschema.ValidationError
		if errors.As(err, &invalid) && errors.As(invalid.Err, &ve) {
			var ps problems
			ps.addValidation(ve)
			return nil, &Error{Problems: ps.sorted()}
		}
		return nil, fmt.Errorf("compile schema: %w", err)
	}
	return &Schema{compiled: compiled}, nil
}

// Digest returns the digest of the schema doc as written, before Compile
// adds anything to it: "sha256:" and the hex SHA-256 of its canonical JSON.
func Digest(doc any) (string, error) {
	d, err := jcs.Digest(doc)
	if err != nil {
		return "", fmt.Errorf("digest schema: %w", err)
	}
	return d, nil
}

// Validate checks instance, a value in the value model, against the
// schema. A value that does not match gives a *ValidationError. A number
// whose value a 64-bit float does not hold exactly never matches, and the
// schema is then not evaluated at all.
func (s *Schema) Validate(instance any) error {
	var ps problems
	checkNumbers(instance, "", ps.add)
	if len(ps) == 0 {
		if err := s.compiled.Validate(instance); err != nil {
			var ve *jsonschema.ValidationError
			if !errors.As(err, &ve) {
				return fmt.Errorf("validate: %w", err)
			}
			ps.addValidation(ve)
		}
	}
	if len(ps) == 0 {
		return nil
	}
	return &ValidationError{Problems: ps.sorted()}
}

// noLoader refuses to load a schema: a schema is one self-contained
// document.
type noLoader struct{}

// Load implements jsonschema.URLLoader.
func (noLoader) Load(string) (any, error) {
	return nil, errors.New("schemas are never loaded from elsewhere")
}

// problems collects problems.
type problems []Problem

func (ps *problems) add(ptr, msg string) {
	*ps = append(*ps, Problem{Pointer: ptr, Message: msg})
}

// addValidation adds the failures at the leaves of the validation error e.
// Missing and unknown members each become a problem of their own.
func (ps *problems) addValidation(e *jsonschema.ValidationError) {
	if len(e.Causes) > 0 {
		for _, c := range e.Causes {
			ps.addValidation(c)
		}
		return
	}
	ptr := pointer(e.InstanceLocation)
	switch k := e.ErrorKind.(type) {
	case *kind.Required:
		for _, name := range k.Missing {
			ps.add(ptr, "missing required field "+quote(name))
		}
	case *kind.AdditionalProperties:
		for _, name := range k.Properties {
			ps.add(ptr+"/"+escape(name), "unknown field "+quote(name))
		}
	case *kind.FalseSchema:
		if loc := e.InstanceLocation; len(loc) > 0 && strings.HasSuffix(e.SchemaURL, "/unevaluatedProperties") {
			ps.add(ptr, "unknown field "+quote(loc[len(loc)-1]))
			return
		}
		ps.add(ptr, "no value is allowed here")
	default:
		ps.add(ptr, message(e))
	}
}

// message returns the text the validator gives for the failure e.
func message(e *jsonschema.ValidationError) string {
	if out := e.BasicOutput(); out != nil && out.Error != nil {
		return out.Error.String()
	}
	return e.Error()
}

// sorted returns the problems sorted by pointer and message, without
// duplicates.
func (ps problems) sorted() []Problem {
	s := slices.Clone(ps)
	slices.SortFunc(s, func(a, b Problem) int {
		return cmp.Or(comparePointers(a.Pointer, b.Pointer), cmp.Compare(a.Message, b.Message))
	})
	return slices.Compact(s)
}

// comparePointers orders JSON Pointers token by token, with array indexes
// in numeric order.
func comparePointers(a, b string) int {
	ta, tb := strings.Split(a, "/"), strings.Split(b, "/")
	for i := range min(len(ta), len(tb)) {
		if c := compareTokens(ta[i], tb[i]); c != 0 {
			return c
		}
	}
	return cmp.Compare(len(ta), len(tb))
}

// compareTokens orders array indexes before member names, indexes by value
// and names by text.
func compareTokens(a, b string) int {
	na, errA := strconv.ParseUint(a, 10, 64)
	nb, errB := strconv.ParseUint(b, 10, 64)
	switch {
	case errA == nil && errB == nil:
		return cmp.Or(cmp.Compare(na, nb), cmp.Compare(a, b))
	case errA == nil:
		return -1
	case errB == nil:
		return 1
	}
	return cmp.Compare(a, b)
}

// pointer returns the JSON Pointer of the reference tokens toks.
func pointer(toks []string) string {
	var b strings.Builder
	for _, t := range toks {
		b.WriteByte('/')
		b.WriteString(escape(t))
	}
	return b.String()
}
