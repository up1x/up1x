package catalog_test

import (
	"io/fs"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/packages"
	"github.com/up1x/up1x/kernel/userconfig"
	"github.com/up1x/up1x/kernel/workspace"
	"github.com/up1x/up1x/spec"
)

func TestAProjectWithoutPackagesHasTheSecretSourceInterface(t *testing.T) {
	t.Parallel()
	r := mustInstall(t, map[string]string{"up1x.yaml": workspaceFile("")})
	k, err := r.cat.Interface("secretsource.up1x.dev/v1")
	if err != nil {
		t.Fatal(err)
	}
	if !k.Abstract() || !k.BuiltIn() || k.Origin != kinds.OriginKernel || k.Package != nil {
		t.Errorf("kind %s: abstract %v, built in %v, origin %s, Package %v; want an abstract kind of the kernel without a Package",
			k.Name(), k.Abstract(), k.BuiltIn(), k.Origin, k.Package)
	}
	if k.Name() != "secretsource.up1x.dev/SecretSource" || k.Definition.Object.Metadata.Name != "secretsources.secretsource.up1x.dev" {
		t.Errorf("kind %s from Definition %s", k.Name(), k.Definition.Object.Metadata.Name)
	}
	if !strings.HasPrefix(k.SchemaDigest, "sha256:") {
		t.Errorf("schema digest = %q, want sha256:<hex>", k.SchemaDigest)
	}
	a := k.Action("resolve")
	if a == nil {
		t.Fatal("the Interface has no action resolve")
	}
	want := kinds.Traits{Effect: kinds.EffectRead, Reversibility: kinds.Reversible, Idempotent: new(true), DryRun: new(true), Privilege: kinds.PrivilegeUser}
	if diff := cmp.Diff(want, a.Traits.Complete()); diff != "" {
		t.Errorf("traits of resolve (-want +got):\n%s", diff)
	}
	iface, action, err := r.cat.SecretSource()
	if err != nil || iface != k || action != "resolve" {
		t.Errorf("SecretSource() = %v, %q, %v; want the Interface and resolve", iface, action, err)
	}
}

func TestAPackageCannotDeclareAnInterfaceTheKernelBrings(t *testing.T) {
	t.Parallel()
	files := map[string]string{
		"up1x.yaml":                      workspaceFile("", "secrets"),
		"pkgs/secrets/up1x-package.yaml": "package: { name: secrets, version: 1.0.0 }\ndefinitions: [\"defs/*.yaml\"]\n",
		"pkgs/secrets/defs/source.yaml": "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: secretsources.secretsource.up1x.dev }\nspec:\n" +
			"  abstract: true\n  group: secretsource.up1x.dev\n  names: { kind: SecretSource, plural: secretsources }\n" +
			"  versions: [{ name: v1, served: true, storage: true }]\n",
	}
	// Not from a third party, and not from an official source either.
	for name, cfg := range map[string]func(string) *userconfig.Config{"third party": nil, "official source": officialHere} {
		r := install(t, files, cfg)
		wantProblem(t, r.err, "pkgs/secrets/defs/source.yaml", "group secretsource.up1x.dev is that of an Interface the kernel brings")
		if r.err == nil {
			t.Errorf("%s: the Package was installed", name)
		}
	}
}

func TestAChangedSchemaOfAnInterfaceOfTheKernelChangesItsDigest(t *testing.T) {
	t.Parallel()
	data, err := fs.ReadFile(spec.Interfaces(), "secretsource.yaml")
	if err != nil {
		t.Fatal(err)
	}
	changed := strings.Replace(string(data), "required: [value]", "required: [value]\n        additionalProperties: false", 1)
	if changed == string(data) {
		t.Fatal("the schema of secretsource.yaml did not change")
	}
	digest := func(file string) string {
		t.Helper()
		root, err := os.OpenRoot(writeFiles(t, map[string]string{"up1x.yaml": workspaceFile("")}))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = root.Close() })
		ws, err := workspace.Load(root, "up1x.yaml")
		if err != nil {
			t.Fatal(err)
		}
		cat, _, err := catalog.InstallWithInterfaces(&ws.Project, []*packages.Package{}, nil, fstest.MapFS{"secretsource.yaml": {Data: []byte(file)}})
		if err != nil {
			t.Fatal(err)
		}
		k, err := cat.Interface("secretsource.up1x.dev/v1")
		if err != nil {
			t.Fatal(err)
		}
		return k.SchemaDigest
	}
	if before, after := digest(string(data)), digest(changed); before == after {
		t.Errorf("the digest stays %s when the schema changes", before)
	}
}

func TestTheKernelRefusesABrokenInterfaceOfItsOwn(t *testing.T) {
	t.Parallel()
	root, err := os.OpenRoot(writeFiles(t, map[string]string{"up1x.yaml": workspaceFile("")}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	ws, err := workspace.Load(root, "up1x.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for name, file := range map[string]string{
		"not abstract": "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: stores.store.up1x.dev }\nspec:\n" +
			"  group: store.up1x.dev\n  names: { kind: Store, plural: stores }\n  owner: { data: true }\n  versions: [{ name: v1, served: true, storage: true }]\n",
		"not a Definition": "apiVersion: up1x.dev/v1alpha1\nkind: Secret\nmetadata: { name: token }\nspec: {}\n",
	} {
		_, _, err := catalog.InstallWithInterfaces(&ws.Project, nil, nil, fstest.MapFS{"store.yaml": {Data: []byte(file)}})
		if err == nil {
			t.Errorf("%s: the kernel installed it", name)
		}
	}
}
