package schema_test

import (
	"bytes"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/up1x/up1x/kernel/jcs"
)

// embedded returns a general validator of the schema s embedded at
// /$defs/kind.v1 of a document with a template.
func embedded(t *testing.T, s string) *jsonschema.Schema {
	t.Helper()
	doc := map[string]any{
		"$schema": "https://json-schema.org/draft/2020-12/schema", "$ref": "#/$defs/kind.v1",
		"$defs": map[string]any{
			"kind.v1":  compile(t, s).Embed("/$defs/kind.v1", "/$defs/template"),
			"template": map[string]any{"type": "string", "pattern": `\$\{`},
		},
	}
	b, err := jcs.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(b, []byte("up1x-")) {
		t.Errorf("the embedded schema keeps what only up1x reads: %s", b)
	}
	in, err := jsonschema.UnmarshalJSON(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource("file:///schema.json", in); err != nil {
		t.Fatal(err)
	}
	out, err := c.Compile("file:///schema.json")
	if err != nil {
		t.Fatalf("a general validator does not compile %s: %v", b, err)
	}
	return out
}

func TestAnEmbeddedSchemaMeansTheSameToAGeneralValidator(t *testing.T) {
	t.Parallel()
	s := embedded(t, `{
		"$id": "https://example.com/kind",
		"type": "object",
		"required": ["size", "mode"],
		"properties": {
			"size": {"type": "integer"},
			"mode": {"enum": ["a", "b"], "default": "a", "x-up1x-privilege-scope": true},
			"file": {"type": "string", "format": "up1x-file"},
			"tree": {"$ref": "#/$defs/tree"},
			"leaf": {"$ref": "#/properties/box/properties/a~1b c"},
			"named": {"$ref": "#anchored"},
			"box": {"type": "object", "properties": {"a/b c": {"type": "object", "properties": {"id": {"type": "integer"}}}}},
			"part": {"$ref": "#/$defs/part", "properties": {"extra": {"type": "boolean"}}}
		},
		"$defs": {
			"tree": {"type": "object", "properties": {"children": {"type": "array", "items": {"$ref": "#/$defs/tree"}}}},
			"part": {"type": "object", "properties": {"id": {"type": "integer"}}},
			"anchored": {"$anchor": "anchored", "type": "boolean"}
		}
	}`)
	got := map[string]bool{}
	want := map[string]bool{
		`{"size": 1}`:                                    true, // mode has a default
		`{"mode": "a"}`:                                  false,
		`{"size": "${refs.x.status.outputs.n}"}`:         true,
		`{"size": "x"}`:                                  false,
		`{"size": 1, "mode": "c"}`:                       false,
		`{"size": 1, "mode": "${project.name}"}`:         true,
		`{"size": 1, "nope": 1}`:                         false,
		`{"size": 1, "file": "a.txt"}`:                   true,
		`{"size": 1, "tree": {"children": [{}]}}`:        true,
		`{"size": 1, "tree": {"children": ["${x}"]}}`:    true,
		`{"size": 1, "tree": {"children": [{"no": 1}]}}`: false,
		`{"size": 1, "leaf": {"id": 1}}`:                 true,
		`{"size": 1, "leaf": {"id": "x"}}`:               false,
		`{"size": 1, "named": true}`:                     true,
		`{"size": 1, "named": 3}`:                        false,
		`{"size": 1, "part": {"id": 1, "extra": true}}`:  true,
		`{"size": 1, "part": {"id": 1, "other": true}}`:  false,
	}
	for in := range want {
		got[in] = s.Validate(decode(t, in)) == nil
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("valid (-want +got):\n%s", diff)
	}
}

func TestAnEmbeddedSchemaTakesWhatRenderingTakes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		schema string
		want   map[string]bool
	}{
		// A default is filled in wherever it is always reached, and only there.
		{
			`{"type": "object", "required": ["a", "b", "c"], "$defs": {"d": {"type": "integer", "default": 1}},
			 "properties": {"a": {"$ref": "#/$defs/d"}, "b": {"allOf": [{"default": 2}]}, "c": {"type": "integer"}}}`,
			map[string]bool{`{"c": 1}`: true, `{"a": 1}`: false},
		},
		{
			`{"type": "object", "properties": {"port": {}, "sock": {}},
			 "oneOf": [{"properties": {"port": {"default": 80}}, "required": ["port"]}, {"required": ["sock"]}]}`,
			map[string]bool{`{"sock": "x"}`: true, `{"port": 1}`: true, `{}`: false},
		},
		// A template never decides a condition.
		{
			`{"type": "object", "properties": {"type": {"enum": ["header", "basic"]}, "name": {"type": "string"}},
			 "if": {"properties": {"type": {"const": "header"}}}, "then": {"required": ["name"]}, "else": {"not": {"required": ["name"]}}}`,
			map[string]bool{`{"type": "${x}"}`: true, `{"type": "header"}`: false, `{"type": "header", "name": "n"}`: true},
		},
		// It may match more than one branch, also where a reference leads into one.
		{
			`{"type": "object", "properties": {"b": {"$ref": "#/oneOf/1/properties/v"}, "v": {}}, "anyOf": [{}],
			 "oneOf": [{"properties": {"v": {"const": 1}}}, {"properties": {"v": {"const": 2}}}]}`,
			map[string]bool{`{"v": "${x}"}`: true, `{"v": 3}`: false, `{"v": 1, "b": 2}`: true, `{"v": 1, "b": 1}`: false},
		},
		// The limits of a text do not hold for the template that gives it.
		{
			`{"type": "object", "properties": {"token": {"type": "string", "minLength": 20}}}`,
			map[string]bool{`{"token": "${x.y}"}`: true, `{"token": "short"}`: false},
		},
		// Where the kernel renders no template, it is no value.
		{
			`{"type": "object", "$defs": {"step": {"type": "object", "properties": {"n": {"type": "integer"}}}},
			 "properties": {"steps": {"type": "array", "x-up1x-template": false, "items": {"$ref": "#/$defs/step"}}, "n": {"type": "integer"}}}`,
			map[string]bool{`{"steps": "${x}"}`: false, `{"steps": ["${x}"]}`: false, `{"steps": [{"n": "${x}"}]}`: false, `{"steps": [{"n": 1}], "n": "${x}"}`: true},
		},
	} {
		s := embedded(t, tc.schema)
		for in, want := range tc.want {
			if err := s.Validate(decode(t, in)); (err == nil) != want {
				t.Errorf("%s for %s: %v, want valid %t", in, tc.schema, err, want)
			}
		}
	}
}
