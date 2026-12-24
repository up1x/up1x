package run_test

import (
	"os"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
)

// files is a workspace with a kind Service that refers to a Database, and
// a kind TelegramChannel that implements the Interface notify.up1x.dev/v1.
func files(t *testing.T) map[string]string {
	t.Helper()
	impl, err := os.ReadFile("../../spec/examples/definition-implementor.json")
	if err != nil {
		t.Fatal(err)
	}
	return map[string]string{
		"up1x.yaml": "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/web, ./pkgs/telegram]\n",
		"pkgs/web/up1x-package.yaml": "package: { name: web, version: 1.0.0 }\n" +
			"plugin: { type: exec, entry: bin/plugin, protocol: \"1\", roles: { kinds: [Service, Database], actions: true } }\n" +
			"definitions: [\"defs/*.yaml\"]\n",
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
            db: { type: string, x-up1x-ref: { kind: web.example.com/Database } }
  actions:
    - name: deploy
      inputs: { properties: { strategy: { type: string, default: rolling } } }
      traits: { effect: write, reversibility: reversible, idempotent: true, dryRun: true, privilege: user }
    - name: remove
      traits: { effect: write, reversibility: irreversible, idempotent: true, privilege: user }
    - name: status
      traits: { effect: read, reversibility: reversible, idempotent: true, dryRun: true, privilege: user }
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
        status: { type: object, properties: { host: { type: string } } }
`,
		"pkgs/telegram/up1x-package.yaml": "package: { name: telegram, version: 1.0.0 }\nplugin: { type: exec, entry: bin/plugin, protocol: \"1\", roles: { kinds: [TelegramChannel], actions: true } }\ndefinitions: [\"defs/*.yaml\"]\n",
		"pkgs/telegram/bin/plugin":        "#!/bin/sh\n",
		"pkgs/telegram/defs/channel.yaml": string(impl),
	}
}

// env is a workspace with a store and objects to render.
type env struct {
	ws       *kerneltest.Workspace
	objects  *kerneltest.Objects
	renderer *render.Renderer
	store    *store.Store
}

func newEnv(t *testing.T) *env {
	t.Helper()
	ws := kerneltest.Install(t, files(t))
	objs := kerneltest.NewObjects(ws.Catalog)
	return &env{ws: ws, objects: objs, renderer: &render.Renderer{Catalog: ws.Catalog, Objects: objs}, store: kerneltest.Store(t, store.Options{})}
}

// target renders obj, owned by the root files unless owners says otherwise,
// and returns its record with the rendering.
func (e *env) target(t *testing.T, obj object.Object, owners *store.Owners) (store.Record, *render.Result) {
	t.Helper()
	o := kerneltest.RootOwned(obj)
	if owners != nil {
		o = *owners
	}
	res, err := kerneltest.Render(t, e.renderer, render.Input{Object: obj, Owners: o})
	if err != nil {
		t.Fatalf("render %s: %v", obj.Metadata.Name, err)
	}
	return store.Record{Object: obj}, res
}

// request returns a request by user:budi on the CLI for action on obj.
func (e *env) request(t *testing.T, obj object.Object, action string) run.Request {
	t.Helper()
	rec, res := e.target(t, obj, nil)
	return run.Request{
		Target: rec, Render: res, Action: action,
		Principal: principal.User("budi"), CreatedBy: "user:budi", Surface: principal.CLI,
		Direct: true, PolicyDigest: "sha256:policies",
	}
}

// create runs run.Create in a transaction.
func (e *env) create(t *testing.T, req run.Request) (run.Created, error) {
	t.Helper()
	var out run.Created
	err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		var err error
		out, err = run.Create(t.Context(), tx, req)
		return err
	})
	return out, err
}

// mustCreate is create that fails the test on an error.
func (e *env) mustCreate(t *testing.T, req run.Request) run.Created {
	t.Helper()
	c, err := e.create(t, req)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	return c
}

// eventually waits until ok, which what describes.
func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(patience); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("it never happened: %s", what)
		}
	}
}
