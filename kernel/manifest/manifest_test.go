package manifest_test

import (
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/manifest"
	"github.com/up1x/up1x/kernel/yamlval"
)

// document parses data as the one document of the file f.yaml.
func document(t *testing.T, data string) *yamlval.Document {
	t.Helper()
	docs, err := yamlval.Parse("f.yaml", []byte(data))
	if err != nil || len(docs) != 1 {
		t.Fatalf("Parse = %d documents, %v; want one", len(docs), err)
	}
	return &docs[0]
}

// wantProblem fails unless errs has a problem at line and column whose
// message contains msg.
func wantProblem(t *testing.T, errs yamlval.Errors, line, column int, msg string) {
	t.Helper()
	for _, e := range errs {
		if e.Pos.Line == line && e.Pos.Column == column && strings.Contains(e.Msg, msg) {
			return
		}
	}
	t.Errorf("problems:\n%v\nwant one at %d:%d containing %q", errs, line, column, msg)
}

func TestIs(t *testing.T) {
	for _, tc := range []struct {
		doc  map[string]any
		want bool
	}{
		{map[string]any{"apiVersion": "a/v1", "kind": "K"}, true},
		{map[string]any{"kind": "K"}, false},
		{map[string]any{"kind": "Definition"}, true},
		{map[string]any{"up1x": 1}, false},
	} {
		if got := manifest.Is(tc.doc); got != tc.want {
			t.Errorf("Is(%v) = %v, want %v", tc.doc, got, tc.want)
		}
	}
}

func TestDecodeReportsProblemsAtTheirPosition(t *testing.T) {
	_, errs := manifest.Decode(document(t, "apiVersion: up1x.dev/v1alpha1\nkind: Secret\nmetadata:\n  name: x\n  labelz: {}\n"))
	wantProblem(t, errs, 5, 3, `unknown field "labelz"`)
	_, errs = manifest.Decode(document(t, "apiVersion: up1x.dev/v1alpha1\nkind: Secret\nmetadata: [x]\n"))
	wantProblem(t, errs, 3, 1, "got array, want object")
}

func TestValidatePointsAtTheMember(t *testing.T) {
	m, errs := manifest.Decode(document(t, "apiVersion: up1x.dev/v1alpha1\nkind: Package\nmetadata: { name: Bad_Name }\nspec:\n  version: 1.0.0\n  colour: red\n"))
	if errs != nil {
		t.Fatalf("Decode: %v", errs)
	}
	errs = m.Validate()
	wantProblem(t, errs, 3, 13, "Bad_Name")
	wantProblem(t, errs, 6, 3, "colour")
	if m.Position("/spec/version").Line != 5 {
		t.Errorf("Position(/spec/version) = %v, want line 5", m.Position("/spec/version"))
	}
}

func TestCheckIdentity(t *testing.T) {
	m, errs := manifest.Decode(document(t, "apiVersion: example.com\nkind: webApp\nmetadata: {}\n"))
	if errs != nil {
		t.Fatalf("Decode: %v", errs)
	}
	errs = m.CheckIdentity()
	wantProblem(t, errs, 1, 1, "example.com")
	wantProblem(t, errs, 2, 1, "webApp")
	wantProblem(t, errs, 3, 1, "name")
	m, _ = manifest.Decode(document(t, "apiVersion: example.com/v1\nkind: WebApp\nmetadata: { name: shop }\n"))
	if errs := m.CheckIdentity(); errs != nil {
		t.Errorf("CheckIdentity of a valid manifest = %v", errs)
	}
}

func TestSourceWithin(t *testing.T) {
	d := document(t, "items:\n  a:\n    image: x\n")
	src := manifest.NewSource(d, func(ptr string) string { return "/items" + ptr }).
		Within(func(ptr string) string { return "/a" + strings.TrimPrefix(ptr, "/spec") })
	if got := src.Position("/spec/image"); got.Line != 3 || got.Column != 5 {
		t.Errorf("Position = %v, want 3:5", got)
	}
}
