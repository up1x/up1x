package catalog_test

import (
	"encoding/json"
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
	want := kinds.Traits{Effect: kinds.EffectRead, Reversibility: kinds.Reversible, Idempotent: new(true), DryRun: new(true), Privilege: kinds.PrivilegeUser, RunsPrograms: new(false)}
	if diff := cmp.Diff(want, a.Traits.Complete()); diff != "" {
		t.Errorf("traits of resolve (-want +got):\n%s", diff)
	}
	iface, action, err := r.cat.SecretSource()
	if err != nil || iface != k || action != "resolve" {
		t.Errorf("SecretSource() = %v, %q, %v; want the Interface and resolve", iface, action, err)
	}
}

// kernelInterfaces returns the files of the Interfaces that the kernel
// brings, each named by the group of its Interface.
func kernelInterfaces(t *testing.T) []string {
	t.Helper()
	files, err := fs.Glob(spec.Interfaces(), "*.yaml")
	if err != nil || len(files) == 0 {
		t.Fatalf("Interfaces of the kernel = %v, %v", files, err)
	}
	return files
}

// interfaceOf returns the name of the Interface in the file of the kernel
// named file.
func interfaceOf(file string) string {
	return strings.TrimSuffix(file, ".yaml") + ".up1x.dev/v1"
}

func TestAProjectWithoutPackagesHasEveryInterfaceOfTheKernel(t *testing.T) {
	t.Parallel()
	r := mustInstall(t, map[string]string{"up1x.yaml": workspaceFile("")})
	for _, file := range kernelInterfaces(t) {
		k, err := r.cat.Interface(interfaceOf(file))
		if err != nil {
			t.Errorf("%s: %v", file, err)
			continue
		}
		if !k.BuiltIn() || k.Package != nil || !strings.HasPrefix(k.SchemaDigest, "sha256:") {
			t.Errorf("%s: built in %v, Package %v, digest %q; want an Interface of the kernel with a digest", file, k.BuiltIn(), k.Package, k.SchemaDigest)
		}
	}
}

func TestAPackageCannotDeclareAnInterfaceTheKernelBrings(t *testing.T) {
	t.Parallel()
	for _, file := range kernelInterfaces(t) {
		t.Run(file, func(t *testing.T) {
			t.Parallel()
			data, err := fs.ReadFile(spec.Interfaces(), file)
			if err != nil {
				t.Fatal(err)
			}
			files := map[string]string{
				"up1x.yaml":                   workspaceFile("", "copy"),
				"pkgs/copy/up1x-package.yaml": "package: { name: copy, version: 1.0.0 }\ndefinitions: [\"defs/*.yaml\"]\n",
				"pkgs/copy/defs/iface.yaml":   string(data),
			}
			group, _, _ := strings.Cut(interfaceOf(file), "/")
			// Not from a third party, and not from an official source either.
			for name, cfg := range map[string]func(string) *userconfig.Config{"third party": nil, "official source": officialHere} {
				r := install(t, files, cfg)
				if r.err == nil {
					t.Errorf("%s: the Package was installed", name)
					continue
				}
				wantProblem(t, r.err, "pkgs/copy/defs/iface.yaml", "group "+group+" is that of an Interface the kernel brings")
			}
		})
	}
}

func TestAChangedSchemaOfAnInterfaceOfTheKernelChangesItsDigest(t *testing.T) {
	t.Parallel()
	for _, file := range kernelInterfaces(t) {
		t.Run(file, func(t *testing.T) {
			t.Parallel()
			data, err := fs.ReadFile(spec.Interfaces(), file)
			if err != nil {
				t.Fatal(err)
			}
			changed := strings.Replace(string(data), "{ type: string, description: ", "{ type: string, minLength: 0, description: ", 1)
			if changed == string(data) {
				t.Fatalf("the schema of %s did not change", file)
			}
			if before, after := kernelDigest(t, file, string(data), interfaceOf(file)), kernelDigest(t, file, changed, interfaceOf(file)); before == after {
				t.Errorf("the digest stays %s when the schema changes", before)
			}
		})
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

// implementors returns a Package of a plugin, without dependencies, whose
// kinds implement the Interfaces connection, notify and statestore of the
// kernel; apiDef is the Definition of its kind Api.
func implementors(apiDef string) map[string]string {
	def := func(kind, plural, more string) string {
		return "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: " + plural + ".impl.example.com }\nspec:\n" +
			"  group: impl.example.com\n  names: { kind: " + kind + ", plural: " + plural + " }\n  owner: { plugin: impl }\n" + more
	}
	const str = "{ type: string }"
	const num = "{ type: integer }"
	const readTraits = "{ effect: read, reversibility: reversible, idempotent: true, dryRun: true, privilege: user }"
	const writeTraits = "{ effect: write, reversibility: irreversible, idempotent: true, privilege: user }"
	const lockTraits = "{ effect: write, reversibility: reversible, idempotent: false, privilege: user }"
	const unlockTraits = "{ effect: write, reversibility: reversible, idempotent: true, privilege: user }"
	return map[string]string{
		"up1x.yaml":                   workspaceFile("", "impl"),
		"pkgs/impl/up1x-package.yaml": pluginPackage("impl", "1.0.0", "{ kinds: [Api, Channel, Store], actions: true }", ""),
		"pkgs/impl/bin/plugin":        "#!/bin/sh\n",
		"pkgs/impl/defs/api.yaml":     def("Api", "apis", apiDef),
		"pkgs/impl/defs/channel.yaml": def("Channel", "channels",
			"  implements: [{ interface: notify.up1x.dev/v1, map: { status.outputs.ready: 'true' } }]\n"+
				"  versions: [{ name: v1, served: true, storage: true, schema: { spec: { type: object } } }]\n"+
				"  actions:\n    - { name: send, inputs: { type: object, required: [text], properties: { text: "+str+", level: "+str+" } }, traits: { effect: write, reversibility: irreversible, privilege: user } }\n"),
		"pkgs/impl/defs/store.yaml": def("Store", "stores",
			"  implements: [{ interface: statestore.up1x.dev/v1 }]\n"+
				"  versions: [{ name: v1, served: true, storage: true, schema: { spec: { type: object } } }]\n"+
				"  actions:\n"+
				"    - { name: get, inputs: { type: object, required: [key], properties: { key: "+str+" } }, outputs: { type: object, required: [found], properties: { found: { type: boolean }, value: "+str+", version: "+str+" } }, traits: "+readTraits+" }\n"+
				"    - { name: put, inputs: { type: object, required: [key, value], properties: { key: "+str+", value: "+str+", ifVersion: "+str+" } }, outputs: { type: object, required: [version], properties: { version: "+str+" } }, traits: "+writeTraits+" }\n"+
				"    - { name: delete, inputs: { type: object, required: [key], properties: { key: "+str+", ifVersion: "+str+" } }, traits: "+writeTraits+" }\n"+
				"    - { name: lock, inputs: { type: object, required: [key, holder], properties: { key: "+str+", holder: "+str+", ttlSeconds: "+num+" } }, outputs: { type: object, required: [acquired], properties: { acquired: { type: boolean }, token: "+num+" } }, traits: "+lockTraits+" }\n"+
				"    - { name: unlock, inputs: { type: object, required: [key, holder, token], properties: { key: "+str+", holder: "+str+", token: "+num+" } }, traits: "+unlockTraits+" }\n"),
	}
}

// api is a kind Api that implements connection.up1x.dev/v1 from its spec.
const api = "  implements: [{ interface: connection.up1x.dev/v1, map: { status.outputs.endpoint: self.spec.baseURL, status.outputs.auth: self.spec.auth } }]\n" +
	"  versions:\n    - name: v1\n      served: true\n      storage: true\n      schema:\n        spec:\n          type: object\n          required: [baseURL]\n" +
	"          properties:\n            baseURL: { type: string }\n            auth: { type: object }\n"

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
}

func TestTheOutputsOfAConnectionFitTheInterface(t *testing.T) {
	t.Parallel()
	r := mustInstall(t, implementors(api))
	k, err := r.cat.Kind("impl.example.com/Api")
	if err != nil {
		t.Fatal(err)
	}
	i, err := r.cat.Interface("connection.up1x.dev/v1")
	if err != nil {
		t.Fatal(err)
	}
	const url = "https://api.example.com"
	tests := []struct {
		name string
		auth any // the spec.auth of the object, or nil for none
		want map[string]any
		err  string
	}{
		{"without auth", nil, map[string]any{"endpoint": url}, ""},
		{"bearer", map[string]any{"type": "bearer", "secret": "api", "key": "token"}, map[string]any{"endpoint": url, "auth": map[string]any{"type": "bearer", "secret": "api", "key": "token"}}, ""},
		{"header with its name", map[string]any{"type": "header", "secret": "api", "key": "token", "name": "X-Api-Key"}, map[string]any{"endpoint": url, "auth": map[string]any{"type": "header", "secret": "api", "key": "token", "name": "X-Api-Key"}}, ""},
		{"header without its name", map[string]any{"type": "header", "secret": "api", "key": "token"}, nil, "name"},
		{"bearer with a name", map[string]any{"type": "bearer", "secret": "api", "key": "token", "name": "X"}, nil, "auth"},
		{"auth without its key", map[string]any{"type": "bearer", "secret": "api"}, nil, "key"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			objSpec := map[string]any{"baseURL": url}
			if tt.auth != nil {
				objSpec["auth"] = tt.auth
			}
			got, err := k.Implementation(i).Outputs(map[string]any{"spec": objSpec})
			if tt.err != "" {
				if err == nil || !strings.Contains(err.Error(), tt.err) {
					t.Errorf("Outputs = %v, %v; want an error naming %s", got, err, tt.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("outputs (-want +got):\n%s", diff)
			}
		})
	}
}

func TestAConnectionWithoutItsEndpointIsRefused(t *testing.T) {
	t.Parallel()
	r := install(t, implementors(strings.Replace(api, "status.outputs.endpoint: self.spec.baseURL, ", "", 1)), nil)
	wantProblem(t, r.err, "pkgs/impl/defs/api.yaml", "Interface connection.up1x.dev/v1 requires output endpoint")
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

func TestTheOutputsOfAStateStoreNeedTheirValueOnceFoundOrAcquired(t *testing.T) {
	t.Parallel()
	r := mustInstall(t, implementors(api))
	i, err := r.cat.Interface("statestore.up1x.dev/v1")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		action  string
		outputs map[string]any
		valid   bool
	}{
		{"get", map[string]any{"found": false}, true},
		{"get", map[string]any{"found": true, "value": "v", "version": "1"}, true},
		{"get", map[string]any{"found": true, "value": "v"}, false},
		{"get", map[string]any{"found": true}, false},
		{"lock", map[string]any{"acquired": false, "holder": "other"}, true},
		{"lock", map[string]any{"acquired": true, "token": json.Number("3")}, true},
		{"lock", map[string]any{"acquired": true}, false},
	} {
		err := i.Outputs(tc.action).Validate(tc.outputs)
		if (err == nil) != tc.valid {
			t.Errorf("%s outputs %v: error %v, want valid %v", tc.action, tc.outputs, err, tc.valid)
		}
	}
}
