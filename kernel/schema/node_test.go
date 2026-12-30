package schema_test

import (
	"encoding/json"
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestNodeFollowsReferencesAndAllOf(t *testing.T) {
	t.Parallel()
	sch := compile(t, `{
		"$defs": {"base": {"properties": {"image": {"type": "string", "x-up1x-ref": {"kind": "a.example.com/B"}}}}},
		"allOf": [{"$ref": "#/$defs/base"}],
		"properties": {
			"port": {"type": "integer"},
			"env": {"type": "object", "additionalProperties": {"type": "string"}},
			"tags": {"type": "array", "items": {"type": "string"}},
			"pair": {"type": "array", "prefixItems": [{"type": "string"}, {"type": "boolean"}]}
		},
		"patternProperties": {"^x-": {"type": "boolean"}}
	}`)
	root := sch.Root()
	if diff := cmp.Diff([]string{"env", "image", "pair", "port", "tags"}, root.Properties()); diff != "" {
		t.Errorf("Properties (-want +got):\n%s", diff)
	}
	if root.Closed() {
		t.Error("an object with patternProperties is closed")
	}
	image := root.Property("image")
	if !image.Known() || len(image.Keyword("x-up1x-ref")) != 1 {
		t.Errorf("image is not found through allOf and $ref: %+v", image.Keyword("x-up1x-ref"))
	}
	if got, _ := root.Property("x-debug").Types(); !cmp.Equal(got, []string{"boolean"}) {
		t.Errorf("x-debug types = %v, want boolean from patternProperties", got)
	}
	if root.Property("nope").Known() {
		t.Error("a member the schema does not describe is known")
	}
	if ap, ok := root.Property("env").AdditionalProperties(); !ok || !cmp.Equal(must(ap.Types()), []string{"string"}) {
		t.Error("env has no additionalProperties of type string")
	}
	if items, ok := root.Property("tags").Items(); !ok || !cmp.Equal(must(items.Types()), []string{"string"}) {
		t.Error("tags has no items of type string")
	}
	if _, ok := root.Property("pair").Items(); ok {
		t.Error("an array described by prefixItems has a single item schema")
	}
	if got := must(root.Property("pair").Item(1).Types()); !cmp.Equal(got, []string{"boolean"}) {
		t.Errorf("pair[1] types = %v", got)
	}
}

func must[T any](v T, _ bool) T { return v }

func TestNodeTypesEnumAndNull(t *testing.T) {
	t.Parallel()
	sch := compile(t, `{"properties": {
		"n": {"type": "number"},
		"ni": {"allOf": [{"type": ["number", "string"]}, {"type": "integer"}]},
		"s": {"type": ["string", "null"]},
		"e": {"enum": ["a", "b", null]},
		"c": {"const": "x"},
		"ec": {"allOf": [{"enum": ["a", "b", "c"]}, {"enum": ["c", "b"]}]},
		"any": {"anyOf": [{"type": "string"}, {"type": "null"}]},
		"strict": {"anyOf": [{"type": "string"}, {"type": "integer"}]},
		"closed": {"type": "object", "properties": {"a": {}}},
		"open": {"type": "object", "properties": {"a": {}}, "additionalProperties": true}
	}}`)
	root := sch.Root()
	if got := must(root.Property("n").Types()); !cmp.Equal(got, []string{"number"}) {
		t.Errorf("n = %v", got)
	}
	if got := must(root.Property("ni").Types()); !cmp.Equal(got, []string{"integer"}) {
		t.Errorf("ni = %v, want integer", got)
	}
	if v, ok := root.Property("ec").Enum(); !ok || !cmp.Equal(v, []any{"b", "c"}) {
		t.Errorf("ec = %v, want [b c]", v)
	}
	if v, ok := root.Property("c").Enum(); !ok || !cmp.Equal(v, []any{"x"}) {
		t.Errorf("c = %v", v)
	}
	for name, want := range map[string]bool{"n": false, "s": true, "e": true, "c": false, "any": true, "strict": false, "nope": true} {
		if got := root.Property(name).NullAllowed(); got != want {
			t.Errorf("%s: NullAllowed = %v, want %v", name, got, want)
		}
	}
	for name, want := range map[string]bool{"n": false, "ni": false, "s": true, "e": true, "c": true, "ec": true, "any": true, "strict": false, "closed": false, "nope": false} {
		if got := root.Property(name).OnlyStrings(); got != want {
			t.Errorf("%s: OnlyStrings = %v, want %v", name, got, want)
		}
	}
	if !root.Property("closed").Closed() || root.Property("open").Closed() {
		t.Error("Closed is wrong for closed or open")
	}
	if !root.Property("any").Branches() || root.Property("n").Branches() {
		t.Error("Branches is wrong")
	}
}

func TestNormalizeFillsDefaultsAndDropsNull(t *testing.T) {
	t.Parallel()
	sch := compile(t, `{"properties": {
		"image": {"type": "string"},
		"port": {"type": "integer", "default": 80},
		"patch": {"type": ["object", "null"]},
		"opts": {"type": "object", "default": {}, "properties": {"retries": {"type": "integer", "default": 3}}},
		"list": {"type": "array", "items": {"type": "object", "properties": {"x": {"default": "d"}}}},
		"branch": {"anyOf": [{"properties": {"z": {"default": 1}}}]},
		"later": {"type": "string", "default": "${project.name}"}
	}}`)
	in := decode(t, `{"image": null, "patch": null, "list": [{}, null], "branch": {}, "port": null}`)
	want := map[string]any{
		"patch":  nil,
		"port":   json.Number("80"),
		"opts":   map[string]any{"retries": json.Number("3")},
		"list":   []any{map[string]any{"x": "d"}, nil},
		"branch": map[string]any{},
		"later":  "${project.name}",
	}
	got := sch.Normalize(in, nil)
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("Normalize (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff(decode(t, `{"image": null, "patch": null, "list": [{}, null], "branch": {}, "port": null}`), in); diff != "" {
		t.Errorf("Normalize changed its input:\n%s", diff)
	}
}

func TestNormalizeKeepsOpaqueValues(t *testing.T) {
	t.Parallel()
	sch := compile(t, `{"properties": {"opts": {"type": "object", "properties": {"retries": {"default": 3}}}}}`)
	marker := map[string]any{"up1x.dev/unknown": []any{"db.status.outputs"}}
	opaque := func(v any) bool {
		m, ok := v.(map[string]any)
		_, has := m["up1x.dev/unknown"]
		return ok && has
	}
	got := sch.Normalize(map[string]any{"opts": marker}, opaque)
	if diff := cmp.Diff(map[string]any{"opts": marker}, got); diff != "" {
		t.Errorf("Normalize (-want +got):\n%s", diff)
	}
}

func TestPlacedFollowsWhatNodesSee(t *testing.T) {
	t.Parallel()
	sch := compile(t, `{
		"$defs": {
			"seen": {"type": "string"},
			"unused": {"type": "string"},
			"shared": {"type": "string"}
		},
		"properties": {
			"a": {"$ref": "#/$defs/seen"},
			"b": {"allOf": [{"type": "string"}]},
			"c": {"anyOf": [{"type": "string"}, {"$ref": "#/$defs/shared"}]},
			"d": {"$ref": "#/$defs/shared"},
			"e": {"type": "array", "items": {"type": "string"}, "contains": {"type": "string"}},
			"f": {"if": {"type": "string"}, "then": {"properties": {"x": {}}}}
		},
		"patternProperties": {"^x-": {"type": "boolean"}}
	}`)
	for ptr, want := range map[string]bool{
		"":                                true,
		"/properties/a":                   true,
		"/$defs/seen":                     true,
		"/properties/b/allOf/0":           true,
		"/patternProperties/^x-":          true,
		"/properties/e/items":             true,
		"/$defs/unused":                   false,
		"/properties/c/anyOf/0":           false,
		"/properties/c/anyOf/1":           false,
		"/$defs/shared":                   false,
		"/properties/e/contains":          false,
		"/properties/f/if":                false,
		"/properties/f/then/properties/x": false,
	} {
		if got := sch.Placed(ptr); got != want {
			t.Errorf("Placed(%q) = %v, want %v", ptr, got, want)
		}
	}
}

func TestKeywordsKeepWhatEverySchemaOfTheNodeSays(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ schema, want string }{
		{
			`{"properties": {"x": {}}, "required": ["x"], "allOf": [{"properties": {"y": {}}, "required": ["y"]}]}`,
			`{"properties": {"x": {}}, "required": ["x"], "allOf": [{"properties": {"y": {}}, "required": ["y"]}]}`,
		},
		{
			`{"$defs": {"t": {"type": "string", "description": "theirs"}}, "description": "ours", "$ref": "#/$defs/t"}`,
			`{"$defs": {"t": {"type": "string", "description": "theirs"}}, "description": "ours", "type": "string"}`,
		},
	} {
		var want map[string]any
		if err := json.Unmarshal([]byte(tt.want), &want); err != nil {
			t.Fatal(err)
		}
		if diff := cmp.Diff(want, compile(t, tt.schema).Root().Keywords()); diff != "" {
			t.Errorf("Keywords of %s (-want +got):\n%s", tt.schema, diff)
		}
	}
}

func TestVariantsOfASchemaThatReachesItselfEnd(t *testing.T) {
	t.Parallel()
	root := compile(t, `{"oneOf": [{"type": "string"}, {"type": "array", "items": {"$ref": "#"}}], "properties": {"no": false}}`).Root()
	if n := len(root.Variants()); n != 4 {
		t.Errorf("variants = %d, want the root, two branches and the items", n)
	}
	if !root.Property("no").Never() || root.Never() {
		t.Error("only the member that false describes is never valid")
	}
}
