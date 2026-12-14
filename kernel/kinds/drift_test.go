package kinds_test

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/value"
	"github.com/up1x/up1x/spec"
)

// fields are the JSON paths of the fields of a spec, such as
// /actions/[]/traits/effect: [] stands for the items of an array and * for
// the values of a map. free holds the paths whose value is free-form, where
// a Go type stops describing fields.
type fields struct {
	paths map[string]bool
	free  map[string]bool
}

func newFields() fields {
	return fields{paths: map[string]bool{}, free: map[string]bool{}}
}

// customShapes are the fields of the Go types that decode themselves.
var customShapes = map[reflect.Type][]string{
	reflect.TypeFor[kinds.SecretSource]():  {"/ref"},
	reflect.TypeFor[kinds.CacheDuration](): {},
}

// typeFields returns the fields of the Go type t, read from its json tags.
func typeFields(t reflect.Type) fields {
	f := newFields()
	f.addType(t, "")
	return f
}

// addType adds the fields inside a value of type t at the path at.
func (f fields) addType(t reflect.Type, at string) {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if shape, ok := customShapes[t]; ok {
		for _, p := range shape {
			f.paths[at+p] = true
		}
		return
	}
	switch t.Kind() {
	case reflect.Interface:
		f.free[at] = true
	case reflect.Slice:
		f.addValue(t.Elem(), at+"/[]")
	case reflect.Map:
		if t.Elem().Kind() == reflect.Interface {
			f.free[at] = true
			return
		}
		f.addValue(t.Elem(), at+"/*")
	case reflect.Struct:
		for sf := range t.Fields() {
			f.addStructField(sf, at)
		}
	default:
	}
}

// addStructField adds the struct field sf of a value at the path at.
func (f fields) addStructField(sf reflect.StructField, at string) {
	if !sf.IsExported() {
		return
	}
	name, opts, _ := strings.Cut(sf.Tag.Get("json"), ",")
	if name == "-" && opts == "" {
		return
	}
	if slices.Contains(strings.Split(opts, ","), "embed") {
		if sf.Type.Kind() == reflect.Map {
			f.addValue(sf.Type.Elem(), at+"/*")
			return
		}
		f.addType(sf.Type, at)
		return
	}
	if name == "" {
		name = sf.Name
	}
	f.addValue(sf.Type, at+"/"+name)
}

// addValue adds the path at of a value of type t and the fields inside it.
func (f fields) addValue(t reflect.Type, at string) {
	f.paths[at] = true
	f.addType(t, at)
}

// schemaFields returns the fields a JSON Schema describes.
func schemaFields(doc map[string]any) fields {
	defs, _ := doc["$defs"].(map[string]any)
	f := newFields()
	f.addSchema(doc, defs, "", 0)
	return f
}

// addSchema adds the fields that the schema s describes for a value at the
// path at. References point into defs.
func (f fields) addSchema(s any, defs map[string]any, at string, depth int) {
	obj, ok := s.(map[string]any)
	if !ok || depth > 64 {
		return
	}
	if ref, ok := obj["$ref"].(string); ok {
		f.addSchema(defs[strings.TrimPrefix(ref, "#/$defs/")], defs, at, depth+1)
	}
	if props, ok := obj["properties"].(map[string]any); ok {
		for name, p := range props {
			f.paths[at+"/"+name] = true
			f.addSchema(p, defs, at+"/"+name, depth+1)
		}
	}
	if items, ok := obj["items"].(map[string]any); ok {
		f.paths[at+"/[]"] = true
		f.addSchema(items, defs, at+"/[]", depth+1)
	}
	switch ap := obj["additionalProperties"].(type) {
	case map[string]any:
		f.paths[at+"/*"] = true
		f.addSchema(ap, defs, at+"/*", depth+1)
	case bool:
		if ap {
			f.paths[at+"/*"] = true
		}
	}
	for _, k := range []string{"allOf", "anyOf", "oneOf"} {
		branches, _ := obj[k].([]any)
		for _, b := range branches {
			f.addSchema(b, defs, at, depth+1)
		}
	}
}

// drift lists the fields that only one side has. A field of the schema
// inside a value that the Go type leaves free-form is not drift.
func drift(goType, schema fields) []string {
	var out []string
	for p := range goType.paths {
		if !schema.paths[p] {
			out = append(out, "only in the Go type: "+p)
		}
	}
	for p := range schema.paths {
		if !goType.paths[p] && !insideFree(p, goType.free) {
			out = append(out, "only in the schema: "+p)
		}
	}
	slices.Sort(out)
	return out
}

// insideFree reports whether a value that holds the path p is free-form.
func insideFree(p string, free map[string]bool) bool {
	for i := strings.LastIndexByte(p, '/'); i >= 0; i = strings.LastIndexByte(p, '/') {
		p = p[:i]
		if free[p] {
			return true
		}
	}
	return false
}

// kindSchema returns the decoded schema of the spec of kind.
func kindSchema(t *testing.T, kind string) map[string]any {
	t.Helper()
	b, err := spec.KindSchema(kind)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := value.Decode(b)
	if err != nil {
		t.Fatal(err)
	}
	return doc.(map[string]any)
}

func TestSchemasAndGoTypesHaveTheSameFields(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{kinds.Project, kinds.Package, kinds.Definition, kinds.Policy, kinds.Role, kinds.RoleBinding, kinds.Secret, kinds.Overlay} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			goType := typeFields(reflect.TypeOf(kinds.NewSpec(kind)))
			if d := drift(goType, schemaFields(kindSchema(t, kind))); len(d) > 0 {
				t.Errorf("the schema and the Go type of %s differ:\n%s", kind, strings.Join(d, "\n"))
			}
		})
	}
}

func TestKernelWrittenSchemasMatchGoTypes(t *testing.T) {
	t.Parallel()
	types := map[string]reflect.Type{
		kinds.Run: reflect.TypeFor[struct {
			Spec   kinds.RunSpec   `json:"spec"`
			Status kinds.RunStatus `json:"status"`
		}](),
		kinds.Input: reflect.TypeFor[struct {
			Spec   kinds.InputSpec   `json:"spec"`
			Status kinds.InputStatus `json:"status"`
		}](),
		kinds.Plugin: reflect.TypeFor[struct {
			Spec   kinds.PluginSpec   `json:"spec"`
			Status kinds.PluginStatus `json:"status"`
		}](),
	}
	for kind, goType := range types {
		if d := drift(typeFields(goType), schemaFields(kindSchema(t, kind))); len(d) > 0 {
			t.Errorf("the schema and the Go type of %s differ:\n%s", kind, strings.Join(d, "\n"))
		}
	}
}

func TestDriftIsFoundOnEitherSide(t *testing.T) {
	t.Parallel()
	goType := typeFields(reflect.TypeFor[kinds.SecretSpec]())

	withoutKeys := kindSchema(t, kinds.Secret)
	delete(withoutKeys["properties"].(map[string]any), "keys")
	got := drift(goType, schemaFields(withoutKeys))
	want := []string{"only in the Go type: /keys", "only in the Go type: /keys/[]"}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("field left out of the schema (-want +got):\n%s", diff)
	}

	type secretWithoutKeys struct {
		Source *kinds.SecretSource `json:"source,omitzero"`
	}
	got = drift(typeFields(reflect.TypeFor[secretWithoutKeys]()), schemaFields(kindSchema(t, kinds.Secret)))
	want = []string{"only in the schema: /keys", "only in the schema: /keys/[]"}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("field left out of the Go type (-want +got):\n%s", diff)
	}
}
