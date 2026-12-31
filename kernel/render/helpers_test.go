package render_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/packages"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/workspace"
)

// Packages for the tests: web, whose plugin owns Service and Database, and
// org, which brings the data kinds Person, Organization and Marker.
var testFiles = map[string]string{
	"up1x.yaml": "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/web, ./pkgs/org]\n" +
		"traits: [{ kind: Service, action: restart, set: { reversibility: irreversible } }]\n",
	"pkgs/web/up1x-package.yaml": "package: { name: web, version: 1.0.0 }\n" +
		"plugin: { type: exec, entry: bin/plugin, protocol: \"1\", roles: { kinds: [Service, Database], actions: true }, permissions: [exec, privileged] }\n" +
		"definitions: [\"defs/*.yaml\"]\n",
	"pkgs/web/bin/plugin": "#!/bin/sh\n",
	"pkgs/web/defs/service.yaml": `apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: services.web.example.com }
spec:
  group: web.example.com
  names: { kind: Service, plural: services, singular: service }
  owner: { plugin: web }
  versions:
    - name: v1
      served: true
      storage: true
      schema:
        spec:
          type: object
          properties:
            image: { type: string }
            host: { type: string }
            port: { type: integer, default: 80 }
            patch: { type: [object, "null"] }
            env: { type: object, additionalProperties: { type: string } }
            db: { type: string, x-up1x-ref: { kind: web.example.com/Database } }
            password: { type: object, x-up1x-sensitive: true, x-up1x-ref: { kind: up1x.dev/Secret } }
            privileged: { type: boolean, default: false }
            timeout: { type: string }
            logs: { type: string }
            inputs: { type: object }
            later: { type: object, x-up1x-template: false, additionalProperties: { type: string } }
        status: { type: object, properties: { url: { type: string } } }
  actions:
    - name: deploy
      traits: { effect: write, reversibility: reversible, idempotent: true, dryRun: true, privilege: user }
      traitsWhen: [{ when: self.spec.privileged, set: { privilege: root } }]
      timeoutFrom: { path: spec.timeout, max: 1h }
      logsFrom: { path: spec.logs }
    - name: run
      inputsFrom: { path: spec.inputs }
      traits: { effect: write, reversibility: reversible, privilege: user }
    - name: restart
      logs: ephemeral
      logsFrom: { path: spec.logs }
      traits: { effect: write, reversibility: reversible, privilege: user }
`,
	"pkgs/web/defs/database.yaml": `apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: databases.web.example.com }
spec:
  group: web.example.com
  names: { kind: Database, plural: databases, singular: database }
  owner: { plugin: web }
  versions:
    - name: v1
      served: true
      storage: true
      schema:
        spec: { type: object, properties: { size: { type: integer } } }
        status: { type: object, properties: { host: { type: string }, port: { type: integer } } }
`,
	"pkgs/org/up1x-package.yaml": "package: { name: org, version: 1.0.0 }\ndefinitions: [\"defs/*.yaml\"]\n",
	"pkgs/org/defs/person.yaml": `apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: people.org.example.com }
spec:
  group: org.example.com
  names: { kind: Person, plural: people, singular: person }
  owner: { data: true }
  versions:
    - name: v1
      served: true
      storage: true
      schema:
        spec:
          type: object
          required: [email]
          properties:
            email: { type: string, format: email }
            token: { type: object, x-up1x-sensitive: true, x-up1x-ref: { kind: up1x.dev/Secret } }
            organization: { type: string, x-up1x-ref: { kind: org.example.com/Organization } }
`,
	"pkgs/org/defs/organization.yaml": `apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: organizations.org.example.com }
spec:
  group: org.example.com
  names: { kind: Organization, plural: organizations }
  owner: { data: true }
  versions:
    - name: v1
      served: true
      storage: true
      schema: { spec: { type: object, properties: { title: { type: string } } } }
`,
	"pkgs/org/defs/marker.yaml": `apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: markers.org.example.com }
spec:
  group: org.example.com
  names: { kind: Marker, plural: markers, singular: marker }
  owner: { data: true }
  versions: [{ name: v1, served: true, storage: true }]
`,
}

// newCatalog installs the Packages of files, written under a new folder,
// and returns their catalog.
func newCatalog(t *testing.T, files map[string]string) *catalog.Catalog {
	t.Helper()
	top, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range files {
		p := filepath.Join(top, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		mode := os.FileMode(0o600)
		if strings.Contains(name, "/bin/") {
			mode = 0o700
		}
		if err := os.WriteFile(p, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(top)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	ws, err := workspace.Load(root, "up1x.yaml")
	if err != nil {
		t.Fatalf("load the workspace: %v", err)
	}
	pkgs, err := packages.Load(t.Context(), &ws.Project, top, top, packages.Options{})
	if err != nil {
		t.Fatalf("load the Packages: %v", err)
	}
	cat, _, err := catalog.Install(&ws.Project, pkgs, nil)
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	return cat
}

// memory is an Objects that holds its objects in memory.
type memory struct {
	cat     *catalog.Catalog
	objects map[render.ObjectRef]render.Target
}

func newMemory(cat *catalog.Catalog) *memory {
	return &memory{cat: cat, objects: map[render.ObjectRef]render.Target{}}
}

// put adds an object of the kind written group/Kind named name, with the
// outputs, which may be nil.
func (m *memory) put(t *testing.T, kind, name string, outputs map[string]any) {
	t.Helper()
	k, err := m.cat.Kind(kind)
	if err != nil {
		t.Fatal(err)
	}
	obj := object.Object{APIVersion: k.APIVersion(), Kind: k.Names.Kind, Metadata: object.Meta{Name: name, UID: "uid-" + name}}
	if outputs != nil {
		obj.Status = map[string]any{"outputs": outputs}
	}
	m.objects[ref(k, name)] = render.Target{Object: obj, Digest: "sha256:" + name}
}

// readyTrue is a status condition Ready=True.
var readyTrue = map[string]any{"type": "Ready", "status": "True"}

// putChild adds an object of the kind written group/Kind named name, a
// child of the object with the UID uid-shop, with the outputs, which may be
// nil, and the conditions.
func (m *memory) putChild(t *testing.T, kind, name string, outputs map[string]any, conditions ...map[string]any) {
	t.Helper()
	k, err := m.cat.Kind(kind)
	if err != nil {
		t.Fatal(err)
	}
	obj := object.Object{APIVersion: k.APIVersion(), Kind: k.Names.Kind, Metadata: object.Meta{
		Name: name, UID: "uid-" + name,
		OwnerReferences: []object.OwnerReference{{UID: "uid-shop"}},
	}}
	status := map[string]any{}
	if outputs != nil {
		status["outputs"] = outputs
	}
	if len(conditions) > 0 {
		list := make([]any, len(conditions))
		for i, c := range conditions {
			list[i] = c
		}
		status["conditions"] = list
	}
	obj.Status = status
	m.objects[ref(k, name)] = render.Target{Object: obj, Digest: "sha256:" + name}
}

// putRendered adds an object of the kind written group/Kind named name
// that has been rendered with what its actions are.
func (m *memory) putRendered(t *testing.T, kind, name string, actions map[string]render.Action) {
	t.Helper()
	k, err := m.cat.Kind(kind)
	if err != nil {
		t.Fatal(err)
	}
	obj := object.Object{APIVersion: k.APIVersion(), Kind: k.Names.Kind, Metadata: object.Meta{Name: name, UID: "uid-" + name}}
	m.objects[ref(k, name)] = render.Target{Object: obj, Digest: "sha256:" + name, Actions: actions}
}

func ref(k *catalog.Kind, name string) render.ObjectRef {
	return render.ObjectRef{APIVersion: k.APIVersion(), Kind: k.Names.Kind, Name: name}
}

// Get implements render.Objects.
func (m *memory) Get(_ context.Context, k *catalog.Kind, name string) (render.Target, bool, error) {
	t, ok := m.objects[ref(k, name)]
	return t, ok, nil
}

// Kinds implements render.Objects.
func (m *memory) Kinds(_ context.Context, name string) ([]*catalog.Kind, error) {
	var out []*catalog.Kind
	for _, k := range m.cat.Kinds() {
		if k.Origin != kinds.OriginPackage || k.Abstract() {
			continue
		}
		if _, ok := m.objects[ref(k, name)]; ok {
			out = append(out, k)
		}
	}
	return out, nil
}

// rootOwned returns the owners of obj when the root files declare all of
// it.
func rootOwned(obj object.Object) store.Owners {
	o := store.Owners{Object: render.FieldManagerRootFiles, Spec: map[string]string{}, Labels: map[string]string{}, Annotations: map[string]string{}}
	for k := range obj.Spec {
		o.Spec[k] = render.FieldManagerRootFiles
	}
	for k := range obj.Metadata.Labels {
		o.Labels[k] = render.FieldManagerRootFiles
	}
	for k := range obj.Metadata.Annotations {
		o.Annotations[k] = render.FieldManagerRootFiles
	}
	return o
}

// newObject returns an object of the kind written group/Kind in the
// catalog, named name, with spec written as YAML-like JSON.
func newObject(t *testing.T, cat *catalog.Catalog, kind, name, spec string) object.Object {
	t.Helper()
	k, err := cat.Kind(kind)
	if err != nil {
		t.Fatal(err)
	}
	obj := object.Object{APIVersion: k.APIVersion(), Kind: k.Names.Kind, Metadata: object.Meta{Name: name, UID: "uid-" + name}}
	if spec != "" {
		obj.Spec = decodeMap(t, spec)
	}
	return obj
}

func decodeMap(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	if err := dec.Decode(&m); err != nil {
		t.Fatalf("decode %s: %v", s, err)
	}
	return m
}

// renderObject prepares and renders obj, owned by the root files.
func renderObject(t *testing.T, r *render.Renderer, obj object.Object) (*render.Result, error) {
	t.Helper()
	p, err := r.Prepare(t.Context(), render.Input{Object: obj, Owners: rootOwned(obj)})
	if err != nil {
		return nil, err
	}
	return p.Render(t.Context())
}

// mustRender renders obj and fails the test on an error.
func mustRender(t *testing.T, r *render.Renderer, obj object.Object) *render.Result {
	t.Helper()
	res, err := renderObject(t, r, obj)
	if err != nil {
		t.Fatalf("render %s: %v", obj.Metadata.Name, err)
	}
	return res
}

// wantProblem fails unless err is a *render.Error with a problem at ptr
// whose message contains msg.
func wantProblem(t *testing.T, err error, ptr, msg string) {
	t.Helper()
	re, ok := errors.AsType[*render.Error](err)
	if !ok {
		t.Fatalf("error = %v (%T), want a *render.Error", err, err)
	}
	for _, p := range re.Problems {
		if p.Pointer == ptr && strings.Contains(p.Message, msg) {
			return
		}
	}
	t.Errorf("problems:\n%v\nwant one at %s containing %q", re.Problems, ptr, msg)
}
