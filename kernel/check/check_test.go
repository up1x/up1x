package check_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/up1x/up1x/kernel/check"
	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/policy"
)

func TestTheObjectsOfADataKindAreCounted(t *testing.T) {
	ws := kerneltest.Install(t, map[string]string{
		"up1x.yaml":                   "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/site]\n",
		"pkgs/site/up1x-package.yaml": "package: { name: site, version: 1.0.0 }\ndefinitions: [\"defs/*.yaml\"]\n",
		"pkgs/site/defs/note.yaml": "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: notes.site.example.com }\nspec:\n" +
			"  group: site.example.com\n  names: { kind: Note, plural: notes }\n  owner: { data: true }\n" +
			"  versions: [{ name: v1, served: true, storage: true, schema: { spec: { type: object, properties: { text: { type: string } } } } }]\n",
	})
	kind, err := ws.Catalog.Kind("site.example.com/Note")
	if err != nil {
		t.Fatal(err)
	}
	near := check.MaxDataObjects * 8 / 10
	var notes []check.Object
	for i := range near {
		notes = append(notes, check.Object{Object: kerneltest.Object(t, ws.Catalog, "site.example.com/Note", fmt.Sprintf("n%d", i), `{"text": "x"}`), Kind: kind})
	}
	for n, want := range map[int][]string{near - 1: nil, near: {check.DataNearLimit}} {
		var got []string
		for _, f := range check.Run(&check.Workspace{Catalog: ws.Catalog, Policies: &policy.Set{}, Objects: notes[:n]}) {
			got = append(got, f.Code)
		}
		if !slices.Equal(got, want) {
			t.Errorf("check of %d objects found %v, want %v", n, got, want)
		}
	}
}
