package policy_test

import (
	"maps"
	"os"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/expr"
	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/policy"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/store"
)

// base holds the Packages of the tests: web with Service and Database,
// shop with a Composition Site whose children are a Service and a Database,
// and an Interface notify with its implementor TelegramChannel.
func base(t *testing.T) map[string]string {
	t.Helper()
	iface, err := os.ReadFile("../../spec/examples/definition-interface.json")
	if err != nil {
		t.Fatal(err)
	}
	impl, err := os.ReadFile("../../spec/examples/definition-implementor.json")
	if err != nil {
		t.Fatal(err)
	}
	return map[string]string{
		"pkgs/web/up1x-package.yaml": "package: { name: web, version: 1.0.0 }\n" +
			"plugin: { type: exec, entry: bin/plugin, protocol: \"1\", roles: { kinds: [Service, Database], actions: true }, permissions: [privileged] }\n" +
			"definitions: [\"defs/*.yaml\"]\npolicies: [\"policies/*.yaml\"]\n",
		"pkgs/web/bin/plugin": "#!/bin/sh\n",
		"pkgs/web/defs/service.yaml": `apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: services.web.example.com }
spec:
  group: web.example.com
  names: { kind: Service, plural: services, singular: service }
  owner: { plugin: web }
  lifecycle: { converge: deploy, delete: remove }
  versions:
    - name: v1
      served: true
      storage: true
      schema:
        spec:
          type: object
          properties:
            image: { type: string }
            env: { type: object, additionalProperties: { type: string } }
            host: { type: string }
  actions:
    - name: deploy
      traits: { effect: write, reversibility: reversible, idempotent: true, dryRun: true, privilege: user }
    - name: remove
      traits: { effect: write, reversibility: irreversible, idempotent: true, privilege: user }
    - name: status
      traits: { effect: read, reversibility: reversible, idempotent: true, dryRun: true, privilege: user }
    - name: tune
      traits: { effect: write, reversibility: reversible, idempotent: true, privilege: root }
`,
		"pkgs/web/defs/database.yaml": `apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: databases.web.example.com }
spec:
  group: web.example.com
  names: { kind: Database, plural: databases, singular: database }
  owner: { plugin: web }
  lifecycle: { converge: deploy }
  versions:
    - name: v1
      served: true
      storage: true
      schema:
        spec: { type: object, properties: { size: { type: integer } } }
        status: { type: object, properties: { host: { type: string } } }
  actions:
    - name: deploy
      traits: { effect: write, reversibility: reversible, idempotent: true, privilege: user }
`,
		"pkgs/web/policies/limit.yaml": `apiVersion: up1x.dev/v1alpha1
kind: Policy
metadata: { name: no-remove }
spec:
  match: { kinds: [web.example.com/Service], actions: [remove] }
  decision: deny
  message: never remove
`,
		"pkgs/shop/up1x-package.yaml": "package: { name: shop, version: 1.0.0 }\ndefinitions: [\"defs/*.yaml\"]\n",
		"pkgs/shop/defs/site.yaml": `apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: sites.shop.example.com }
spec:
  group: shop.example.com
  names: { kind: Site, plural: sites, singular: site }
  owner: { compose: true }
  versions:
    - name: v1
      served: true
      storage: true
      schema:
        spec: { type: object, properties: { image: { type: string } } }
  compose:
    - id: db
      template: { apiVersion: web.example.com/v1, kind: Database, spec: { size: 1 } }
    - id: web
      template: { apiVersion: web.example.com/v1, kind: Service, spec: { image: "${self.spec.image}", host: "${db.status.outputs.host}" } }
`,
		"pkgs/notify/up1x-package.yaml":   "package: { name: notify, version: 1.0.0 }\ndefinitions: [\"defs/*.yaml\"]\n",
		"pkgs/notify/defs/notifier.yaml":  string(iface),
		"pkgs/telegram/up1x-package.yaml": "package: { name: telegram, version: 1.0.0 }\nplugin: { type: exec, entry: bin/plugin, protocol: \"1\", roles: { kinds: [TelegramChannel], actions: true } }\ndefinitions: [\"defs/*.yaml\"]\n",
		"pkgs/telegram/bin/plugin":        "#!/bin/sh\n",
		"pkgs/telegram/defs/channel.yaml": string(impl),
	}
}

// env is a workspace whose up1x.yaml carries root, after the packages line.
type env struct {
	ws       *kerneltest.Workspace
	objects  *kerneltest.Objects
	renderer *render.Renderer
	set      *policy.Set
}

// load writes a workspace with root appended to up1x.yaml and more files,
// and loads its Policies.
func load(t *testing.T, root string, more map[string]string) (*env, error) {
	t.Helper()
	files := base(t)
	project := "project: { name: shop }\n"
	if p, rest, ok := strings.Cut(root, "\n"); ok && strings.HasPrefix(p, "project:") {
		project, root = p+"\n", rest
	}
	files["up1x.yaml"] = "up1x: 1\n" + project + "packages: [./pkgs/web, ./pkgs/shop, ./pkgs/notify, ./pkgs/telegram]\ninclude: [\"policy-*.yaml\", \"ops/*.yaml\"]\n" + root
	maps.Copy(files, more)
	ws := kerneltest.Install(t, files)
	objs := kerneltest.NewObjects(ws.Catalog)
	e := &env{ws: ws, objects: objs, renderer: &render.Renderer{Catalog: ws.Catalog, Objects: objs}}
	src := policy.Sources{Project: ws.Project, Manifests: ws.Files.Manifests, Packages: ws.Packages}
	root2, err := os.OpenRoot(ws.Dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root2.Close() })
	src.Root = root2
	e.set, err = policy.Load(ws.Catalog, src, expr.Options{})
	return e, err
}

func mustLoad(t *testing.T, root string) *env {
	t.Helper()
	e, err := load(t, root, nil)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return e
}

func wantLoadError(t *testing.T, root string, more map[string]string, want string) {
	t.Helper()
	_, err := load(t, root, more)
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("Load = %v, want an error with %q", err, want)
	}
}

// subject renders obj, owned by owners or by the root files, and returns
// the subject of action on it.
func (e *env) subject(t *testing.T, obj object.Object, owners *store.Owners, action string) policy.Subject {
	t.Helper()
	o := kerneltest.RootOwned(obj)
	if owners != nil {
		o = *owners
	}
	res, err := kerneltest.Render(t, e.renderer, render.Input{Object: obj, Owners: o})
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	s, err := policy.SubjectOf(policy.Target{Object: obj, Result: res, DeclaredBy: o.Object}, action, nil)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func (e *env) service(t *testing.T, name string, labels map[string]string) object.Object {
	t.Helper()
	obj := kerneltest.Object(t, e.ws.Catalog, "web.example.com/Service", name, `{"image": "nginx"}`)
	obj.Metadata.Labels = labels
	return obj
}

var (
	owner = policy.Request{Principal: principal.User("budi"), Surface: principal.CLI, Owner: "budi", CreatedBy: "user:budi"}
	agent = policy.Request{Principal: principal.Agent("budi"), Surface: principal.MCP, Owner: "budi", CreatedBy: "agent:budi"}
)
