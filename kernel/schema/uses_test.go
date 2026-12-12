package schema_test

import (
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/schema"
)

func TestUsesFindsKeywordsOnlyInSchemas(t *testing.T) {
	t.Parallel()
	s := compile(t, `{
		"properties": {
			"format": {"type": "string", "format": "date"},
			"items": {"type": "array", "items": {"format": "uuid"}}
		},
		"$defs": {"unused": {"format": "email"}}
	}`)
	want := []schema.Use{
		{Pointer: "/$defs/unused/format", Value: "email"},
		{Pointer: "/properties/format/format", Value: "date"},
		{Pointer: "/properties/items/items/format", Value: "uuid"},
	}
	if diff := cmp.Diff(want, s.Uses("format")); diff != "" {
		t.Errorf("Uses(format) (-want +got):\n%s", diff)
	}
	if got := s.Uses("x-up1x-ref"); got != nil {
		t.Errorf("Uses(x-up1x-ref) = %v, want none", got)
	}
}

func TestRootPropertiesFollowsSchemasOfTheSameValue(t *testing.T) {
	t.Parallel()
	s := compile(t, `{
		"$ref": "#/$defs/base",
		"allOf": [{"properties": {"image": {"type": "string"}}}],
		"properties": {"port": {"type": "integer"}, "nested": {"properties": {"inner": {}}}},
		"$defs": {"base": {"properties": {"metadata": {"type": "object"}}}}
	}`)
	want := map[string]string{
		"image":    "/allOf/0/properties/image",
		"metadata": "/$defs/base/properties/metadata",
		"nested":   "/properties/nested",
		"port":     "/properties/port",
	}
	if diff := cmp.Diff(want, s.RootProperties()); diff != "" {
		t.Errorf("RootProperties (-want +got):\n%s", diff)
	}
}
