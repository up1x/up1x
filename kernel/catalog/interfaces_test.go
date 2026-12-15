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
	if before, after := kernelDigest(t, "secretsource.yaml", string(data), "secretsource.up1x.dev/v1"), kernelDigest(t, "secretsource.yaml", changed, "secretsource.up1x.dev/v1"); before == after {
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

func TestAProjectWithoutPackagesHasEveryInterfaceOfTheKernel(t *testing.T) {
	t.Parallel()
	r := mustInstall(t, map[string]string{"up1x.yaml": workspaceFile("")})
	for _, name := range []string{"connection.up1x.dev/v1", "notify.up1x.dev/v1", "secretsource.up1x.dev/v1", "statestore.up1x.dev/v1"} {
		k, err := r.cat.Interface(name)
		if err != nil {
			t.Errorf("Interface(%s): %v", name, err)
			continue
		}
		if !k.BuiltIn() || k.Package != nil || !strings.HasPrefix(k.SchemaDigest, "sha256:") {
			t.Errorf("%s: built in %v, Package %v, digest %q; want an Interface of the kernel with a digest", name, k.BuiltIn(), k.Package, k.SchemaDigest)
		}
	}
}

func TestAThirdPartyCannotDeclareTheConnectionInterface(t *testing.T) {
	t.Parallel()
	files := map[string]string{
		"up1x.yaml":                   workspaceFile("", "conn"),
		"pkgs/conn/up1x-package.yaml": "package: { name: conn, version: 1.0.0 }\ndefinitions: [\"defs/*.yaml\"]\n",
		"pkgs/conn/defs/connection.yaml": "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: connections.connection.up1x.dev }\nspec:\n" +
			"  abstract: true\n  group: connection.up1x.dev\n  names: { kind: Connection, plural: connections }\n" +
			"  versions: [{ name: v1, served: true, storage: true }]\n",
	}
	r := install(t, files, nil)
	wantProblem(t, r.err, "pkgs/conn/defs/connection.yaml", "group connection.up1x.dev is that of an Interface the kernel brings")
}

// implementors returns a Package of a plugin, without dependencies, whose
// kinds implement the Interfaces connection, notify and statestore of the
// kernel; api is the Definition of its kind Api.
func implementors(api string) map[string]string {
	def := func(kind, plural, more string) string {
		return "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: " + plural + ".impl.example.com }\nspec:\n" +
			"  group: impl.example.com\n  names: { kind: " + kind + ", plural: " + plural + " }\n  owner: { plugin: impl }\n" + more
	}
	const key = "{ type: string }"
	const readTraits = "{ effect: read, reversibility: reversible, idempotent: true, dryRun: true, privilege: user }"
	const writeTraits = "{ effect: write, reversibility: irreversible, idempotent: true, privilege: user }"
	return map[string]string{
		"up1x.yaml":                   workspaceFile("", "impl"),
		"pkgs/impl/up1x-package.yaml": pluginPackage("impl", "1.0.0", "{ kinds: [Api, Channel, Store], actions: true }", ""),
		"pkgs/impl/bin/plugin":        "#!/bin/sh\n",
		"pkgs/impl/defs/api.yaml":     def("Api", "apis", api),
		"pkgs/impl/defs/channel.yaml": def("Channel", "channels",
			"  implements: [{ interface: notify.up1x.dev/v1, map: { status.outputs.ready: 'true' } }]\n"+
				"  versions: [{ name: v1, served: true, storage: true, schema: { spec: { type: object } } }]\n"+
				"  actions:\n    - { name: send, inputs: { type: object, required: [text], properties: { text: "+key+", level: { type: string } } }, traits: { effect: write, reversibility: irreversible, privilege: user } }\n"),
		"pkgs/impl/defs/store.yaml": def("Store", "stores",
			"  implements: [{ interface: statestore.up1x.dev/v1 }]\n"+
				"  versions: [{ name: v1, served: true, storage: true, schema: { spec: { type: object } } }]\n"+
				"  actions:\n"+
				"    - { name: get, inputs: { type: object, required: [key], properties: { key: "+key+" } }, outputs: { type: object, required: [found], properties: { found: { type: boolean }, value: "+key+" } }, traits: "+readTraits+" }\n"+
				"    - { name: put, inputs: { type: object, required: [key, value], properties: { key: "+key+", value: "+key+" } }, traits: "+writeTraits+" }\n"+
				"    - { name: delete, inputs: { type: object, required: [key], properties: { key: "+key+" } }, traits: "+writeTraits+" }\n"+
				"    - { name: lock, inputs: { type: object, required: [key, holder], properties: { key: "+key+", holder: "+key+", ttlSeconds: { type: integer } } }, outputs: { type: object, required: [acquired], properties: { acquired: { type: boolean } } }, traits: "+writeTraits+" }\n"+
				"    - { name: unlock, inputs: { type: object, required: [key, holder], properties: { key: "+key+", holder: "+key+" } }, traits: "+writeTraits+" }\n"),
	}
}

// api is a kind Api that implements connection.up1x.dev/v1 from its spec.
const api = "  implements: [{ interface: connection.up1x.dev/v1, map: { status.outputs.endpoint: self.spec.baseURL, status.outputs.auth: self.spec.auth } }]\n" +
	"  versions:\n    - name: v1\n      served: true\n      storage: true\n      schema:\n        spec:\n          type: object\n          required: [baseURL]\n" +
	"          properties:\n            baseURL: { type: string }\n            auth: { type: object, properties: { secret: { type: string }, key: { type: string } } }\n"

func TestImplementorsOfTheInterfacesOfTheKernelNeedNoDependencies(t *testing.T) {
	t.Parallel()
	r := mustInstall(t, implementors(api))
	for kind, iface := range map[string]string{"Api": "connection.up1x.dev/v1", "Channel": "notify.up1x.dev/v1", "Store": "statestore.up1x.dev/v1"} {
		k, err := r.cat.Kind("impl.example.com/" + kind)
		if err != nil {
			t.Fatal(err)
		}
		i, err := r.cat.Interface(iface)
		if err != nil {
			t.Fatal(err)
		}
		if k.Implementation(i) == nil {
			t.Errorf("%s does not implement %s", kind, iface)
		}
	}
	k, err := r.cat.Kind("impl.example.com/Api")
	if err != nil {
		t.Fatal(err)
	}
	i, err := r.cat.Interface("connection.up1x.dev/v1")
	if err != nil {
		t.Fatal(err)
	}
	got, err := k.Implementation(i).Outputs(map[string]any{"spec": map[string]any{"baseURL": "https://api.example.com", "auth": map[string]any{"secret": "api", "key": "token"}}})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"endpoint": "https://api.example.com", "auth": map[string]any{"secret": "api", "key": "token"}}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("outputs of the Connection (-want +got):\n%s", diff)
	}
}

func TestAConnectionWithoutItsEndpointIsRefused(t *testing.T) {
	t.Parallel()
	r := install(t, implementors(strings.Replace(api, "status.outputs.endpoint: self.spec.baseURL, ", "", 1)), nil)
	wantProblem(t, r.err, "pkgs/impl/defs/api.yaml", "Interface connection.up1x.dev/v1 requires output endpoint")
}

func TestAChangedSchemaOfTheConnectionInterfaceChangesItsDigest(t *testing.T) {
	t.Parallel()
	data, err := fs.ReadFile(spec.Interfaces(), "connection.yaml")
	if err != nil {
		t.Fatal(err)
	}
	changed := strings.Replace(string(data), "required: [endpoint]", "required: [endpoint, auth]", 1)
	if changed == string(data) {
		t.Fatal("the schema of connection.yaml did not change")
	}
	if before, after := kernelDigest(t, "connection.yaml", string(data), "connection.up1x.dev/v1"), kernelDigest(t, "connection.yaml", changed, "connection.up1x.dev/v1"); before == after {
		t.Errorf("the digest stays %s when the schema changes", before)
	}
}

// kernelDigest returns the digest of the Interface iface when the kernel
// brings only the file name, holding content.
func kernelDigest(t *testing.T, name, content, iface string) string {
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
	cat, _, err := catalog.InstallWithInterfaces(&ws.Project, []*packages.Package{}, nil, fstest.MapFS{name: {Data: []byte(content)}})
	if err != nil {
		t.Fatal(err)
	}
	k, err := cat.Interface(iface)
	if err != nil {
		t.Fatal(err)
	}
	return k.SchemaDigest
}
