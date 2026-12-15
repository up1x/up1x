package apply

import (
	"testing"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/manifest"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/packages"
)

func TestAKindOwnedByThePluginOfAnotherPackageIsNotValidatedByIt(t *testing.T) {
	t.Parallel()
	pkg := &packages.Package{
		Manifest: manifest.Manifest{Object: object.Object{Metadata: object.Meta{Name: "a"}}},
		Spec:     kinds.PackageSpec{Plugin: &kinds.PackagePlugin{Roles: kinds.Roles{Kinds: []string{"X"}}}},
	}
	kind := func(group, owner string) *catalog.Kind {
		return &catalog.Kind{
			Group: group, Names: kinds.Names{Kind: "X"}, Origin: kinds.OriginPackage, Package: pkg,
			Spec: &kinds.DefinitionSpec{Owner: kinds.Owner{Plugin: owner}},
		}
	}
	if got := validates(kind("g1.example.com", "a")); got != "a" {
		t.Errorf("validates the kind of its own plugin = %q, want a", got)
	}
	if got := validates(kind("g2.example.com", "b")); got != "" {
		t.Errorf("validates the kind of plugin b = %q, want none", got)
	}
}
