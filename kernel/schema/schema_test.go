package schema_test

import (
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/schema"
	"github.com/up1x/up1x/kernel/value"
)

// decode reads JSON text into the value model.
func decode(t *testing.T, s string) any {
	t.Helper()
	v, err := value.Decode([]byte(s))
	if err != nil {
		t.Fatalf("decode %s: %v", s, err)
	}
	return v
}

// compile compiles the schema written as JSON text.
func compile(t *testing.T, s string) *schema.Schema {
	t.Helper()
	sch, err := schema.Compile(decode(t, s))
	if err != nil {
		t.Fatalf("Compile(%s): %v", s, err)
	}
	return sch
}

// problems returns the problems of validating the JSON text instance, or nil
// when it is valid.
func problems(t *testing.T, sch *schema.Schema, instance string) []schema.Problem {
	t.Helper()
	err := sch.Validate(decode(t, instance))
	if err == nil {
		return nil
	}
	var ve *schema.ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("Validate(%s) error %T is not a ValidationError: %v", instance, err, err)
	}
	return ve.Problems
}

// schemaProblems returns the problems of compiling the JSON text s.
func schemaProblems(t *testing.T, s string) []schema.Problem {
	t.Helper()
	_, err := schema.Compile(decode(t, s))
	if err == nil {
		t.Fatalf("Compile(%s) succeeded, want an error", s)
	}
	var se *schema.Error
	if !errors.As(err, &se) {
		t.Fatalf("Compile(%s) error %T is not a schema.Error: %v", s, err, err)
	}
	return se.Problems
}

// wantProblem checks that ps has a problem at ptr whose message contains
// msg.
func wantProblem(t *testing.T, ps []schema.Problem, ptr, msg string) {
	t.Helper()
	for _, p := range ps {
		if p.Pointer == ptr && strings.Contains(p.Message, msg) {
			return
		}
	}
	t.Errorf("problems %v, want one at %q containing %q", ps, ptr, msg)
}

// cases are the instances a schema must accept and reject.
type cases struct {
	accepts []string
	rejects map[string]string // instance to the pointer of its problem
}

func check(t *testing.T, s string, c cases) {
	t.Helper()
	sch := compile(t, s)
	for _, in := range c.accepts {
		if ps := problems(t, sch, in); ps != nil {
			t.Errorf("schema %s rejects %s: %v", s, in, ps)
		}
	}
	for in, ptr := range c.rejects {
		ps := problems(t, sch, in)
		if ps == nil {
			t.Errorf("schema %s accepts %s", s, in)
			continue
		}
		wantProblem(t, ps, ptr, "unknown field")
	}
}

func TestUnknownFieldsAreRejectedThroughReferences(t *testing.T) {
	t.Parallel()
	check(t, `{
		"$defs": {"conn": {"type": "object", "properties": {"host": {"type": "string"}, "port": {"type": "integer"}}}},
		"properties": {"db": {"$ref": "#/$defs/conn", "properties": {"tls": {"type": "boolean"}}}}
	}`, cases{
		accepts: []string{`{"db": {"host": "x", "tls": true}}`, `{"db": {"port": 5432}}`},
		rejects: map[string]string{`{"db": {"hots": "x"}}`: "/db/hots", `{"dbb": {}}`: "/dbb"},
	})
}

func TestUnknownFieldsAreRejectedThroughAllOf(t *testing.T) {
	t.Parallel()
	check(t, `{
		"$defs": {"base": {"properties": {"host": {"type": "string"}}}},
		"properties": {"db": {"allOf": [{"$ref": "#/$defs/base"}, {"properties": {"tls": {"type": "boolean"}}}]}}
	}`, cases{
		accepts: []string{`{"db": {"host": "x", "tls": true}}`},
		rejects: map[string]string{`{"db": {"hots": "x"}}`: "/db/hots"},
	})
	check(t, `{"properties": {"db": {"allOf": [{"properties": {"host": {}}}, {"properties": {"tls": {}}}]}}}`, cases{
		accepts: []string{`{"db": {"host": "x", "tls": true}}`},
		rejects: map[string]string{`{"db": {"hots": "x"}}`: "/db/hots"},
	})
}

func TestUnknownFieldsAreRejectedInsideDefinitions(t *testing.T) {
	t.Parallel()
	check(t, `{
		"$defs": {"conn": {"properties": {"opts": {"properties": {"a": {"type": "string"}}}}}},
		"properties": {"db": {"$ref": "#/$defs/conn"}}
	}`, cases{
		accepts: []string{`{"db": {"opts": {"a": "x"}}}`},
		rejects: map[string]string{`{"db": {"opts": {"b": "x"}}}`: "/db/opts/b", `{"db": {"optz": {}}}`: "/db/optz"},
	})
}

func TestFreeFormMapsStayFree(t *testing.T) {
	t.Parallel()
	check(t, `{"properties": {"v": {"anyOf": [{"type": "string"}, {"type": "object"}]}}}`, cases{
		accepts: []string{`{"v": "x"}`, `{"v": {"anything": 1}}`},
		rejects: map[string]string{`{"w": 1}`: "/w"},
	})
	check(t, `{"properties": {"v": {"not": {"required": ["a"], "properties": {"a": {"const": 1}}}}}}`, cases{
		accepts: []string{`{"v": {"b": 2}}`, `{"v": {"a": 2, "b": 2}}`},
	})
	check(t, `{"type": "object"}`, cases{accepts: []string{`{"any": {"key": 1}}`}})
	check(t, `{"properties": {"a": {}}, "additionalProperties": true}`, cases{accepts: []string{`{"a": 1, "b": 2}`}})
}

func TestUnknownFieldsAreRejectedInEveryShape(t *testing.T) {
	t.Parallel()
	tests := map[string]cases{
		`{"properties": {"name": {}, "children": {"type": "array", "items": {"$ref": "#"}}}}`: {
			accepts: []string{`{"name": "a", "children": [{"name": "b"}]}`},
			rejects: map[string]string{`{"children": [{"nme": "b"}]}`: "/children/0/nme"},
		},
		`{"properties": {"kind": {}}, "if": {"properties": {"kind": {"const": "a"}}}, "then": {"properties": {"a": {}}}, "else": {"properties": {"b": {}}}}`: {
			accepts: []string{`{"kind": "a", "a": 1}`, `{"kind": "z", "b": 1}`},
			rejects: map[string]string{`{"kind": "a", "b": 1}`: "/b"},
		},
		`{"properties": {"tls": {}}, "dependentSchemas": {"tls": {"properties": {"cert": {}}}}}`: {
			accepts: []string{`{"tls": true, "cert": "x"}`},
			rejects: map[string]string{`{"cert": "x"}`: "/cert"},
		},
		`{"properties": {"pair": {"prefixItems": [{"properties": {"a": {}}}, {"type": "string"}]}}}`: {
			accepts: []string{`{"pair": [{"a": 1}, "x"]}`},
			rejects: map[string]string{`{"pair": [{"b": 1}, "x"]}`: "/pair/0/b"},
		},
		`{"properties": {"env": {"additionalProperties": {"properties": {"value": {}}}}}}`: {
			accepts: []string{`{"env": {"A": {"value": "x"}}}`},
			rejects: map[string]string{`{"env": {"A": {"valu": "x"}}}`: "/env/A/valu"},
		},
		`{"patternProperties": {"^x-": {"properties": {"on": {}}}}}`: {
			accepts: []string{`{"x-a": {"on": true}}`},
			rejects: map[string]string{`{"x-a": {"of": true}}`: "/x-a/of", `{"y": 1}`: "/y"},
		},
	}
	for s, c := range tests {
		check(t, s, c)
	}
}

func TestTwoInPlaceDefinitionsOfOneFieldRejectEachOther(t *testing.T) {
	t.Parallel()
	sch := compile(t, `{"properties": {"db": {"allOf": [
		{"properties": {"opts": {"properties": {"a": {}}}}},
		{"properties": {"opts": {"properties": {"b": {}}}}}
	]}}}`)
	if ps := problems(t, sch, `{"db": {"opts": {"a": 1}}}`); ps == nil {
		t.Error("opts.a accepted although the second definition of opts does not know it")
	}
}

func TestDigestIsOfTheSchemaAsWritten(t *testing.T) {
	t.Parallel()
	digest := func(s string) string {
		t.Helper()
		d, err := schema.Digest(decode(t, s))
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	a := digest(`{"type": "object", "properties": {"a": {}, "b": {}}}`)
	if b := digest(`{"properties": {"b": {}, "a": {}}, "type": "object"}`); a != b {
		t.Errorf("key order changes the digest: %s and %s", a, b)
	}
	if c := digest(`{"type": "object", "properties": {"a": {}, "b": {}}, "unevaluatedProperties": false}`); a == c {
		t.Error("the digest includes the injected unevaluatedProperties")
	}
	if !strings.HasPrefix(a, "sha256:") {
		t.Errorf("digest %q has no sha256: prefix", a)
	}
}

func TestNumbersOutsideBinary64AreRejected(t *testing.T) {
	t.Parallel()
	sch := compile(t, `{"properties": {"n": {"type": "number"}, "list": {"items": {}}}}`)
	wantProblem(t, problems(t, sch, `{"n": 9007199254740993}`), "/n", "write it as a string")
	wantProblem(t, problems(t, sch, `{"list": [1, 0.10000000000000001]}`), "/list/1", "write it as a string")
	wantProblem(t, problems(t, sch, `{"n": 1e400}`), "/n", "write it as a string")
	if ps := problems(t, sch, `{"n": 0.10, "list": [1e3, -0]}`); ps != nil {
		t.Errorf("exact numbers rejected: %v", ps)
	}
	wantProblem(t, schemaProblems(t, `{"maximum": 9007199254740993}`), "/maximum", "write it as a string")
}

func TestReferencesNeverLeaveTheSchema(t *testing.T) {
	t.Parallel()
	for _, ref := range []string{"https://example.com/s.json", "file:///etc/passwd", "other.json", "https://json-schema.org/draft/2020-12/schema", "#/$defs/missing", "#nope", "#/properties"} {
		t.Run(ref, func(t *testing.T) {
			t.Parallel()
			s := `{"$defs": {}, "properties": {"a": {"$ref": "` + ref + `"}}}`
			wantProblem(t, schemaProblems(t, s), "/properties/a/$ref", "$ref")
		})
	}
	sch := compile(t, `{"$defs": {"x": {"$id": "urn:example:x", "type": "string"}, "y": {"$anchor": "num", "type": "number"}},
		"properties": {"a": {"$ref": "urn:example:x"}, "b": {"$ref": "#num"}, "c": {"$ref": "#/$defs/y"}}}`)
	if ps := problems(t, sch, `{"a": "s", "b": 1, "c": 2}`); ps != nil {
		t.Errorf("references within the document: %v", ps)
	}
	wantProblem(t, problems(t, sch, `{"a": 1}`), "/a", "want string")
}

func TestOnlyDraft2020KeywordsAreAllowed(t *testing.T) {
	t.Parallel()
	wantProblem(t, schemaProblems(t, `{"$schema": "http://json-schema.org/draft-07/schema#"}`), "/$schema", "$schema must be")
	wantProblem(t, schemaProblems(t, `{"properties": {"a": {"propertes": {}}}}`), "/properties/a/propertes", "unknown keyword")
	wantProblem(t, schemaProblems(t, `{"definitions": {}}`), "/definitions", "use $defs")
	compile(t, `{"$schema": "https://json-schema.org/draft/2020-12/schema", "x-up1x-ref": {"kind": "Person"}, "properties": {"a": {"x-up1x-sensitive": true}}}`)
	compile(t, `{"default": {"propertes": 1}, "examples": [{"x": 1}]}`)
	wantProblem(t, schemaProblems(t, `{"type": "strin"}`), "/type", "")
	wantProblem(t, schemaProblems(t, `{"pattern": "["}`), "/pattern", "")
}

func TestFormats(t *testing.T) {
	t.Parallel()
	sch := compile(t, `{"properties": {"f": {"format": "up1x-file"}, "d": {"format": "up1x-dir"}, "e": {"format": "email"}}}`)
	for _, p := range []string{"a/b.txt", "./a", "a/../b", "."} {
		if ps := problems(t, sch, `{"f": "`+p+`", "d": "`+p+`"}`); ps != nil {
			t.Errorf("path %q rejected: %v", p, ps)
		}
	}
	for _, p := range []string{"/etc/x", "../x", "a/../../x", "", "a\u0000b"} {
		wantProblem(t, problems(t, sch, `{"f": "`+strings.ReplaceAll(p, "\x00", `\u0000`)+`"}`), "/f", "")
	}
	wantProblem(t, problems(t, sch, `{"e": "no-at-sign"}`), "/e", "email")
	if ps := problems(t, sch, `{"f": 5}`); ps != nil {
		t.Errorf("format applies to a number: %v", ps)
	}
	wantProblem(t, schemaProblems(t, `{"format": "up1x-flie"}`), "/format", "unknown format")
	wantProblem(t, schemaProblems(t, `{"format": "semver"}`), "/format", "unknown format")
	wantProblem(t, schemaProblems(t, `{"format": "idn-email"}`), "/format", "not supported yet")
	compile(t, `{"format": "date-time"}`)
}

func TestProblemsAreSortedByPointer(t *testing.T) {
	t.Parallel()
	sch := compile(t, `{"required": ["z"], "properties": {"a": {"type": "string"}, "list": {"items": {"type": "string"}}}}`)
	ps := problems(t, sch, `{"b": 1, "a": 1, "list": ["x", 2, "y", "z", "w", "v", "u", "t", "s", "r", 3]}`)
	var got []string
	for _, p := range ps {
		got = append(got, p.Pointer)
	}
	want := []string{"", "/a", "/b", "/list/1", "/list/10"}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("(-want +got):\n%s", diff)
	}
	for range 5 {
		again := problems(t, sch, `{"b": 1, "a": 1, "list": ["x", 2, "y", "z", "w", "v", "u", "t", "s", "r", 3]}`)
		if diff := cmp.Diff(ps, again); diff != "" {
			t.Fatalf("problems differ between runs (-first +again):\n%s", diff)
		}
	}
}

func TestMessagesNameTheField(t *testing.T) {
	t.Parallel()
	sch := compile(t, `{"required": ["name"], "properties": {"name": {}, "port": {"type": "integer"}}}`)
	ps := problems(t, sch, `{"port": 1.5, "prot": 1}`)
	want := []schema.Problem{
		{Pointer: "", Message: `missing required field "name"`},
		{Pointer: "/port", Message: "got number, want integer"},
		{Pointer: "/prot", Message: `unknown field "prot"; did you mean "port"?`},
	}
	if diff := cmp.Diff(want, ps); diff != "" {
		t.Errorf("(-want +got):\n%s", diff)
	}
}

func TestFieldNameProblemsPointAtTheMember(t *testing.T) {
	t.Parallel()
	sch := compile(t, `{
		"properties": {"description": {"type": "string"}},
		"propertyNames": {"not": {"enum": ["name"]}},
		"additionalProperties": {"type": "object", "propertyNames": {"pattern": "^[a-z]+$"}}
	}`)
	ps := problems(t, sch, `{"name": {}, "apps": {"ok": {}, "Bad": {}}}`)
	want := []schema.Problem{
		{Pointer: "/apps/Bad", Message: `field name "Bad" is not valid: 'Bad' does not match pattern '^[a-z]+$'`},
		{Pointer: "/name", Message: `field name "name" is not allowed here`},
	}
	if diff := cmp.Diff(want, ps); diff != "" {
		t.Errorf("(-want +got):\n%s", diff)
	}
}

func TestEachFieldIsReportedOnceForWhatIsWrongWithIt(t *testing.T) {
	t.Parallel()
	sch := compile(t, `{
		"properties": {
			"a": {"$ref": "#/$defs/x"},
			"b": {"type": "object", "properties": {"n": {"type": "string"}}}
		},
		"propertyNames": {"not": {"enum": ["name"]}},
		"additionalProperties": {"type": "object"},
		"$defs": {"x": {"type": "object", "properties": {"n": {"enum": [1, 2]}}}}
	}`)
	ps := problems(t, sch, `{"a": {"n": 3, "m": 1}, "b": {"n": 1}, "name": "x"}`)
	want := []schema.Problem{
		{Pointer: "/a/m", Message: `unknown field "m"`},
		{Pointer: "/a/n", Message: "value must be one of 1, 2"},
		{Pointer: "/b/n", Message: "got number, want string"},
		{Pointer: "/name", Message: `field name "name" is not allowed here`},
	}
	if diff := cmp.Diff(want, ps); diff != "" {
		t.Errorf("(-want +got):\n%s", diff)
	}
}

func TestAMissingFieldDoesNotMakeTheOthersUnknown(t *testing.T) {
	t.Parallel()
	sch := compile(t, `{
		"properties": {"a": {"$ref": "#/$defs/x"}},
		"$defs": {"x": {"type": "object", "required": ["name"], "properties": {"name": {"type": "string"}, "size": {"type": "integer"}}}}
	}`)
	want := []schema.Problem{
		{Pointer: "/a", Message: `missing required field "name"`},
		{Pointer: "/a/nam", Message: `unknown field "nam"; did you mean "name"?`},
	}
	if diff := cmp.Diff(want, problems(t, sch, `{"a": {"nam": "x", "size": 1}}`)); diff != "" {
		t.Errorf("(-want +got):\n%s", diff)
	}
}

func TestAnUnknownFieldDoesNotMakeThoseAboveItUnknown(t *testing.T) {
	t.Parallel()
	sch := compile(t, `{
		"properties": {"actions": {"type": "array", "items": {"$ref": "#/$defs/action"}}},
		"$defs": {
			"action": {"type": "object", "properties": {"name": {"type": "string"}, "steps": {"type": "array", "items": {"$ref": "#/$defs/step"}}}},
			"step": {"type": "object", "properties": {"name": {"type": "string"}, "target": {"type": "string"}}}
		}
	}`)
	want := []schema.Problem{{Pointer: "/actions/0/steps/0/tagret", Message: `unknown field "tagret"; did you mean "target"?`}}
	if diff := cmp.Diff(want, problems(t, sch, `{"actions": [{"name": "a", "steps": [{"name": "b", "tagret": "c"}]}]}`)); diff != "" {
		t.Errorf("(-want +got):\n%s", diff)
	}
}

func TestNewValidationErrorSortsAndDropsDuplicates(t *testing.T) {
	t.Parallel()
	if err := schema.NewValidationError(nil); err != nil {
		t.Errorf("NewValidationError(nil) = %v, want nil", err)
	}
	err := schema.NewValidationError([]schema.Problem{
		{Pointer: "/b", Message: "x"},
		{Pointer: "/a/10", Message: "y"},
		{Pointer: "/a/9", Message: "y"},
		{Pointer: "/b", Message: "x"},
	})
	var ve *schema.ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("NewValidationError = %T, want a *ValidationError", err)
	}
	want := []schema.Problem{{Pointer: "/a/9", Message: "y"}, {Pointer: "/a/10", Message: "y"}, {Pointer: "/b", Message: "x"}}
	if diff := cmp.Diff(want, ve.Problems); diff != "" {
		t.Errorf("(-want +got):\n%s", diff)
	}
}

func TestValidateIsSafeForConcurrentUse(t *testing.T) {
	t.Parallel()
	sch := compile(t, `{"properties": {"a": {"type": "string"}}}`)
	ok, bad := decode(t, `{"a": "x"}`), decode(t, `{"b": 1}`)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 100 {
				if sch.Validate(ok) != nil || sch.Validate(bad) == nil {
					t.Error("unexpected result")
					return
				}
			}
		})
	}
	wg.Wait()
}

func FuzzCompileAndValidate(f *testing.F) {
	for _, s := range []string{
		`{"properties": {"a": {"$ref": "#/$defs/x"}}, "$defs": {"x": {"type": "string"}}}`,
		`{"items": {"$ref": "#"}, "properties": {"n": {}}}`,
		`{"allOf": [{"properties": {"a": {}}}], "if": {"required": ["a"]}, "then": {"properties": {"b": {}}}}`,
		`{"$defs": {"x": {"$id": "urn:a", "$anchor": "z"}}, "$ref": "urn:a#z"}`,
		`{"format": "up1x-file", "pattern": "^a"}`,
	} {
		f.Add([]byte(s), []byte(`{"a": "x", "b": [1, {"c": null}]}`))
	}
	f.Fuzz(func(_ *testing.T, schemaText, instanceText []byte) {
		doc, err := value.Decode(schemaText)
		if err != nil {
			return
		}
		sch, err := schema.Compile(doc)
		if err != nil {
			return
		}
		instance, err := value.Decode(instanceText)
		if err != nil {
			return
		}
		_ = sch.Validate(instance)
	})
}

func TestFieldNameProblemsKeepTheirPointerAmongSiblings(t *testing.T) {
	t.Parallel()
	sch := compile(t, `{
		"propertyNames": {"not": {"enum": ["zz"]}},
		"additionalProperties": {"type": "object", "propertyNames": {"pattern": "^[a-z]+$"}}
	}`)
	// Many siblings make the validator reuse the storage of the location of
	// one failure for the next member it visits.
	instance := `{"apps": {"Bad": {}}, "a": {}, "b": {}, "c": {}, "d": {}, "e": {}, "f": {}, "g": {}, "zz": {}}`
	want := []schema.Problem{
		{Pointer: "/apps/Bad", Message: `field name "Bad" is not valid: 'Bad' does not match pattern '^[a-z]+$'`},
		{Pointer: "/zz", Message: `field name "zz" is not allowed here`},
	}
	for range 50 {
		if diff := cmp.Diff(want, problems(t, sch, instance)); diff != "" {
			t.Fatalf("(-want +got):\n%s", diff)
		}
	}
	// The same bad name in two objects at the same depth.
	ps := problems(t, sch, `{"apps": {"Bad": {}}, "libs": {"Bad": {}}}`)
	for _, p := range ps {
		if p.Pointer != "/apps/Bad" && p.Pointer != "/libs/Bad" && p.Pointer != "/Bad" {
			t.Errorf("problem %v points at no object that has the name", p)
		}
	}
}

func TestAProblemSuggestsTheNameThatIsClose(t *testing.T) {
	t.Parallel()
	const list = `{"type": "array", "items": {"type": "object", "properties": {"image": {"type": "string"}}, "additionalProperties": false}}`
	for name, tc := range map[string]struct{ schema, instance, want string }{
		"a field":                {`{"type": "object", "properties": {"image": {}, "env": {}}}`, `{"imag": 1}`, `/imag: unknown field "imag"; did you mean "image"?`},
		"a field far from any":   {`{"type": "object", "properties": {"image": {}, "env": {}}}`, `{"zzz": 1}`, `/zzz: unknown field "zzz"`},
		"two that are as close":  {`{"type": "object", "properties": {"sort": {}, "fort": {}}}`, `{"port": 1}`, `/port: unknown field "port"`},
		"in a map of arrays":     {`{"type": "object", "additionalProperties": ` + list + `}`, `{"a": [{}, {"imgae": "x"}]}`, `/a/1/imgae: unknown field "imgae"; did you mean "image"?`},
		"in a branch":            {`{"type": "object", "oneOf": [{"properties": {"image": {}}, "required": ["image"]}, {"properties": {"build": {}}, "required": ["build"]}]}`, `{"build": 1, "imag": 1}`, `/imag: unknown field "imag"; did you mean "image"?`},
		"an option":              {`{"enum": ["docker", "process", 1]}`, `"dokcer"`, `did you mean "docker"?`},
		"an option far from any": {`{"enum": ["docker", "process"]}`, `"x"`, `'process'`},
	} {
		err := compile(t, tc.schema).Validate(decode(t, tc.instance))
		if err == nil || !strings.HasSuffix(err.Error(), tc.want) {
			t.Errorf("%s: Validate = %v, want %s", name, err, tc.want)
		}
	}
}

func TestADefaultThatHoldsItselfIsFilledOnce(t *testing.T) {
	t.Parallel()
	for doc, want := range map[string]map[string]any{
		`{"properties": {"next": {"$ref": "#", "default": {}}, "size": {"default": 1}}}`: {
			"size": json.Number("1"), "next": map[string]any{"size": json.Number("1")},
		},
		`{"properties": {"a": {"properties": {"b": {"$ref": "#", "default": {}}}, "default": {}}}}`: {
			"a": map[string]any{"b": map[string]any{}},
		},
		`{"properties": {"list": {"items": {"$ref": "#"}, "default": [{}]}}}`: {
			"list": []any{map[string]any{}},
		},
		// Two fields with one schema are not within each other.
		`{"$defs": {"s": {"properties": {"on": {"default": true}}, "default": {}}}, "properties": {"a": {"$ref": "#/$defs/s"}, "b": {"$ref": "#/$defs/s"}}}`: {
			"a": map[string]any{"on": true}, "b": map[string]any{"on": true},
		},
	} {
		if diff := cmp.Diff(any(want), compile(t, doc).Normalize(map[string]any{}, nil)); diff != "" {
			t.Errorf("%s (-want +got):\n%s", doc, diff)
		}
	}
}
