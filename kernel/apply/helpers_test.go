package apply_test

import (
	"errors"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/store"
)

var now = time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)

// files are a workspace with a Package dev whose plugin owns Host and
// Command: a Command runs on the Host its field host names, and may read
// the address a Host writes.
var files = map[string]string{
	"up1x.yaml": "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/dev]\n",
	"pkgs/dev/up1x-package.yaml": "package: { name: dev, version: 1.0.0 }\n" +
		"plugin: { type: exec, entry: bin/plugin, protocol: \"1\", roles: { kinds: [Host, Command], actions: true } }\n" +
		"definitions: [\"defs/*.yaml\"]\n",
	"pkgs/dev/bin/plugin": "#!/bin/sh\n",
	"pkgs/dev/defs/host.yaml": `apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: hosts.dev.example.com }
spec:
  group: dev.example.com
  names: { kind: Host, plural: hosts, singular: host }
  owner: { plugin: dev }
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
            workdir: { type: string }
            env: { type: object, additionalProperties: { type: string } }
        status: { type: object, properties: { addr: { type: string } } }
  actions:
    - name: deploy
      traits: { effect: write, reversibility: reversible, idempotent: true, dryRun: true, privilege: user }
    - name: remove
      traits: { effect: write, reversibility: irreversible, idempotent: true, privilege: user }
`,
	"pkgs/dev/defs/command.yaml": `apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: commands.dev.example.com }
spec:
  group: dev.example.com
  names: { kind: Command, plural: commands, singular: command }
  owner: { plugin: dev }
  versions:
    - name: v1
      served: true
      storage: true
      schema:
        spec:
          type: object
          properties:
            host: { type: string, x-up1x-ref: { kind: dev.example.com/Host } }
            run: { type: string }
  actions:
    - name: deploy
      traits: { effect: write, reversibility: reversible, idempotent: true, privilege: user }
`,
}

type env struct {
	t       *testing.T
	cat     *catalog.Catalog
	store   *store.Store
	applier *apply.Applier
}

func newEnv(t *testing.T) *env {
	t.Helper()
	ws := kerneltest.Install(t, files)
	s := kerneltest.Store(t, store.Options{})
	return &env{t: t, cat: ws.Catalog, store: s, applier: &apply.Applier{
		Store: s, Catalog: ws.Catalog, Project: render.Project{Name: "shop"}, Now: func() time.Time { return now },
	}}
}

var (
	upik  = principal.User("upik")
	agent = principal.Agent("upik")
)

// object returns an object of the kind written Kind or group/Kind, with
// the spec written as JSON.
func (e *env) object(kind, name, spec string) object.Object {
	e.t.Helper()
	obj := kerneltest.Object(e.t, e.cat, kind, name, spec)
	obj.Metadata.UID = ""
	return obj
}

// apply applies objs as the field manager m for p and fails the test when
// the apply fails.
func (e *env) apply(m string, p principal.Principal, objs ...object.Object) *apply.Result {
	e.t.Helper()
	res, err := e.try(apply.Request{FieldManager: m, Principal: p, Objects: objs})
	if err != nil {
		e.t.Fatalf("apply as %s: %v", m, err)
	}
	return res
}

func (e *env) try(req apply.Request) (*apply.Result, error) {
	if req.Surface == "" {
		req.Surface = principal.CLI
	}
	return e.applier.Apply(e.t.Context(), req)
}

func (e *env) get(obj object.Object) store.Record {
	e.t.Helper()
	rec, err := e.store.Get(e.t.Context(), obj.Key())
	if err != nil {
		e.t.Fatal(err)
	}
	return rec
}

// refused checks that err is an *apply.Error with the code and the reason.
func refused(t *testing.T, err error, reason string) apply.Error {
	t.Helper()
	ae, ok := errors.AsType[*apply.Error](err)
	if !ok || ae.Reason != reason {
		t.Fatalf("error = %v, want one with the reason %s", err, reason)
	}
	return *ae
}
