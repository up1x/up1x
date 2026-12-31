package apply_test

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
)

// pairFiles are svcFiles with a Composition Pair of a Db, net, a Person,
// owner, which is data, and a Node, app, that refers to both, and to the Db
// main outside the Pair. The template of app names net as net says.
func pairFiles(net string) map[string]string {
	files := svcFiles()
	files["pkgs/svc/up1x-package.yaml"] = strings.Replace(files["pkgs/svc/up1x-package.yaml"], "[Db, App]", "[Db, App, Node]", 1)
	files["pkgs/svc/defs/node.yaml"] = `apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: nodes.svc.example.com }
spec:
  group: svc.example.com
  names: { kind: Node, plural: nodes, singular: node }
  owner: { plugin: svc }
  lifecycle: { converge: up, delete: down }
  versions:
    - name: v1
      served: true
      storage: true
      schema:
        spec:
          type: object
          properties:
            hosts: { type: array, items: { type: string } }
            names: { type: object, additionalProperties: { type: string } }
            net: { type: string, x-up1x-ref: { kind: svc.example.com/Db } }
            peer: { type: string, x-up1x-ref: { kind: svc.example.com/Db } }
            app: { type: string, x-up1x-ref: { kind: svc.example.com/App } }
            owner: { type: string, x-up1x-ref: { kind: svc.example.com/Person } }
  actions:
    - name: up
      traits: { effect: write, reversibility: reversible, idempotent: true, privilege: user, runsPrograms: false }
    - name: down
      traits: { effect: write, reversibility: reversible, idempotent: true, privilege: user, runsPrograms: false }
`
	files["pkgs/svc/defs/pair.yaml"] = `apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: pairs.svc.example.com }
spec:
  group: svc.example.com
  names: { kind: Pair, plural: pairs, singular: pair }
  owner: { compose: true }
  versions:
    - name: v1
      served: true
      storage: true
      schema:
        spec:
          type: object
          properties:
            size: { type: integer }
            netTest: { type: object, additionalProperties: true, default: {} }
            email: { type: string }
  compose:
    - id: net
      template: { apiVersion: svc.example.com/v1, kind: Db, spec: { size: "${self.spec.size}", test: "${self.spec.netTest}" } }
    - id: owner
      template: { apiVersion: svc.example.com/v1, kind: Person, spec: { email: "${self.spec.email}" } }
    - id: app
      template:
        apiVersion: svc.example.com/v1
        kind: Node
        spec: { net: "` + net + `", peer: db/main, owner: "person/${self.metadata.name}-owner" }
`
	return files
}

// byName is how the template of a child names its sibling net by the name it
// has, and byID by its id.
const (
	byName = "db/${self.metadata.name}-net"
	byID   = "db/${net.metadata.name}"
)

// pairEnv is the environment of pairFiles, with the Db main converged.
func pairEnv(t *testing.T, net string) *lcEnv {
	t.Helper()
	e := newLifecycleEnvWith(t, pairFiles(net))
	e.converge(e.object("Db", "main", `{"size": 1}`))
	return e
}

// childInvokes returns how often the child of kind and id of the Pair shop was
// invoked.
func (e *lcEnv) childInvokes(kind, id string) int {
	e.t.Helper()
	rec, ok := e.child(kind, id)
	if !ok {
		e.t.Fatalf("no child %s", id)
	}
	return e.invoked(rec)
}

func TestAChildThatRefersToAnotherConvergesInTheFirstApply(t *testing.T) {
	t.Parallel()
	for name, net := range map[string]string{"by its name": byName, "by its id": byID} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := pairEnv(t, net)
			pair := e.object("Pair", "shop", `{"size": 1, "email": "a@example.com"}`)
			e.converge(pair)
			if n := len(e.runs(pair, run.LifecycleConverge)); n != 1 {
				t.Errorf("%d converges of the Pair, want 1", n)
			}
			if net, app := e.childInvokes("Db", "net"), e.childInvokes("Node", "app"); net != 1 || app != 1 {
				t.Errorf("invokes: net %d, app %d; want one each", net, app)
			}

			// The spec of net changes: its digest does too.
			e.converge(e.object("Pair", "shop", `{"size": 2, "email": "a@example.com"}`))
			if net, app := e.childInvokes("Db", "net"), e.childInvokes("Node", "app"); net != 2 || app != 2 {
				t.Errorf("invokes after a change of net: net %d, app %d; want two each", net, app)
			}
		})
	}
}

func TestOneApprovalCoversAChildThatRefersToAnother(t *testing.T) {
	t.Parallel()
	e := pairEnv(t, byName)
	pair := e.object("Pair", "shop", `{"size": 1, "email": "a@example.com"}`)
	pair.Metadata.Labels = map[string]string{"ask": "yes"}
	parent := e.apply(pair).Runs[0]
	e.approve(parent)
	if c := e.settled(parent); c.Status.Phase != kinds.PhaseSucceeded || len(c.Status.Obligations) != 1 {
		t.Fatalf("converge = %s %+v with obligations %+v, want Succeeded with one approval", c.Status.Phase, c.Status.Error, c.Status.Obligations)
	}
	for _, c := range e.childRuns(parent) {
		if n := e.inputsOf(c.Record.Object.Metadata.Name); n != 0 || len(c.Status.Obligations) != 0 {
			t.Errorf("Run of %s asked %d Inputs, want none", c.Spec.Target.Name, n)
		}
	}
}

// An agent that declares a Pair shapes net too once it exists, which app then
// shows as what it refers to.
func TestAChildThatRefersToAnotherConvergesWhenAnAgentDeclaresThem(t *testing.T) {
	t.Parallel()
	e := pairEnv(t, byName)
	res, err := e.try(apply.Request{
		FieldManager: "api/agent", Principal: agent, Surface: principal.MCP,
		Objects: []object.Object{e.object("Pair", "shop", `{"size": 1, "email": "a@example.com"}`)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if c := e.settled(res.Runs[0]); c.Status.Phase != kinds.PhaseSucceeded {
		t.Fatalf("converge = %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
	}
}

// neverInvoked checks that the Run parent on the Pair shop, or on another
// Composition, failed at its last call, that of its child app, whose Run went
// Stale and never started.
func (e *lcEnv) neverInvoked(parent string) {
	e.t.Helper()
	c := e.settled(parent)
	if c.Status.Phase != kinds.PhaseFailed || len(c.Status.Calls) < 2 {
		e.t.Fatalf("%s = %s calls %+v, want Failed at app", c.Spec.Action, c.Status.Phase, c.Status.Calls)
	}
	app := e.run(c.Status.Calls[len(c.Status.Calls)-1].Run)
	if !strings.HasSuffix(app.Spec.Target.Name, "-app") {
		e.t.Fatalf("%s failed at the Run of %s, want that of app", c.Spec.Action, app.Spec.Target.Name)
	}
	if app.Status.Phase != kinds.PhaseStale || app.Status.StartedAt != "" {
		e.t.Errorf("Run of app = %s started %q, want Stale, never invoked", app.Status.Phase, app.Status.StartedAt)
	}
}

// stopsAtTheSpec checks that the Run parent, whose target got another spec under it, failed
// before it made the Run of its child app.
func (e *lcEnv) stopsAtTheSpec(parent string) {
	e.t.Helper()
	c := e.settled(parent)
	if c.Status.Phase != kinds.PhaseFailed || !strings.Contains(c.Status.Error.Message, "changed since the Run was judged") {
		e.t.Errorf("%s = %s %+v, want Failed as the spec changed", c.Spec.Action, c.Status.Phase, c.Status.Error)
	}
	for _, child := range e.childRuns(parent) {
		if strings.HasSuffix(child.Spec.Target.Name, "-app") {
			e.t.Errorf("%s made the Run %s of app", c.Spec.Action, child.Record.Object.Metadata.Name)
		}
	}
}

func TestAChildWhoseReferenceChangesAfterTheJudgementIsNeverInvoked(t *testing.T) {
	t.Parallel()
	tests := map[string]func(e *lcEnv, pair func(email string) object.Object) []object.Object{
		"an object outside the Composition": func(e *lcEnv, pair func(string) object.Object) []object.Object {
			return []object.Object{e.object("Db", "main", `{"size": 2}`), pair("a@example.com")}
		},
		"a child that is data": func(e *lcEnv, pair func(string) object.Object) []object.Object {
			return []object.Object{e.object("Db", "main", `{"size": 1}`), pair("b@example.com")}
		},
	}
	for name, change := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := pairEnv(t, byName)
			file := filepath.Join(t.TempDir(), "go")
			pair := func(email string) object.Object {
				return e.object("Pair", "shop", `{"size": 1, "email": "`+email+`", "netTest": {"do": "wait", "file": "`+file+`"}}`)
			}
			parent := e.apply(e.object("Db", "main", `{"size": 1}`), pair("a@example.com")).Runs[0]
			e.eventually("net to run", func() bool {
				cs := e.childRuns(parent)
				return len(cs) == 1 && cs[0].Status.Phase == kinds.PhaseRunning
			})
			if _, err := e.try(apply.Request{Objects: change(e, pair), SaveOnly: true}); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			e.neverInvoked(parent)
			if n := e.childInvokes("Node", "app"); n != 0 {
				t.Errorf("app was invoked %d times, want none", n)
			}
		})
	}
}

// composedKind returns a Definition of a Composition of kind, whose spec has the
// properties props, with compose and what follows it.
func composedKind(kind, plural, props, compose string) string {
	return "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: " + plural + ".svc.example.com }\nspec:\n" +
		"  group: svc.example.com\n  names: { kind: " + kind + ", plural: " + plural + " }\n  owner: { compose: true }\n" +
		"  versions: [{ name: v1, served: true, storage: true, schema: { spec: { type: object, properties: { " + props + " } } } }]\n" +
		"  compose:\n" + compose
}

// waits is the template of a Db that waits for the file of the spec of its
// parent, and then gives the outputs there.
const waits = `{ apiVersion: svc.example.com/v1, kind: Db, spec: { test: "${self.spec.netTest}" } }`

func TestAReferenceKnownOnlyAfterTheJudgementMayOnlyBeToAChildThatIsJudged(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		field, ref string
		ok         bool
	}{
		"an object outside the Composition": {field: "peer", ref: "db/main"},
		"a child that is data":              {field: "owner", ref: "person/shop-owner"},
		"a child that is judged":            {field: "peer", ref: "db/shop-net", ok: true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			files := pairFiles(byName)
			files["pkgs/svc/defs/late.yaml"] = composedKind("Late", "lates", "netTest: { type: object, additionalProperties: true }",
				"    - { id: net, template: "+waits+" }\n"+
					"    - { id: owner, template: { apiVersion: svc.example.com/v1, kind: Person, spec: { email: a@example.com } } }\n"+
					"    - { id: app, template: { apiVersion: svc.example.com/v1, kind: Node, spec: { "+tt.field+": \"${net.status.outputs.ref}\" } } }\n")
			e := newLifecycleEnvWith(t, files)
			e.converge(e.object("Db", "main", `{"size": 1}`))
			parent := e.apply(e.object("Db", "main", `{"size": 1}`),
				e.object("Late", "shop", `{"netTest": {"do": "status", "status": {"outputs": {"ref": "`+tt.ref+`"}}}}`)).Runs[0]
			if !tt.ok {
				e.neverInvoked(parent)
				return
			}
			if c := e.settled(parent); c.Status.Phase != kinds.PhaseSucceeded {
				t.Errorf("converge = %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
			}
		})
	}
}

func TestAWriteThroughTheAPIThatShapesAReferenceAfterTheJudgementMakesItsChildStale(t *testing.T) {
	t.Parallel()
	files := pairFiles(byName)
	files["pkgs/svc/defs/late.yaml"] = composedKind("Late", "lates", "netTest: { type: object, additionalProperties: true }",
		"    - { id: net, template: "+waits+" }\n"+
			"    - { id: app, template: { apiVersion: svc.example.com/v1, kind: Node, spec: { app: app/outside } } }\n")
	e := newLifecycleEnvWith(t, files)
	// The App refers to a Db that does not exist yet.
	outside := e.object("App", "outside", `{"db": "db/later"}`)
	if _, err := e.try(apply.Request{Objects: []object.Object{outside}, SaveOnly: true}); err != nil {
		t.Fatal(err)
	}
	before, _ := e.lookup(outside)
	file := filepath.Join(t.TempDir(), "go")
	site := e.object("Late", "shop", `{"netTest": {"do": "wait", "file": "`+file+`"}}`)
	if _, err := e.try(apply.Request{Objects: []object.Object{outside, site}, SaveOnly: true}); err != nil {
		t.Fatal(err)
	}
	parent := e.request(site, "converge")
	e.eventually("net to run", func() bool {
		cs := e.childRuns(parent)
		return len(cs) == 1 && cs[0].Status.Phase == kinds.PhaseRunning
	})
	if _, err := e.try(apply.Request{
		FieldManager: "api/agent", Principal: agent, Surface: principal.MCP, SaveOnly: true,
		Objects: []object.Object{e.object("Db", "later", `{}`)},
	}); err != nil {
		t.Fatal(err)
	}
	if after, _ := e.lookup(outside); !maps.EqualFunc(before.Effective, after.Effective, func(a, b any) bool { return a == b }) {
		t.Fatalf("spec of the App = %v, want it as it was, %v", after.Effective, before.Effective)
	}
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	e.neverInvoked(parent)
}

// Crew has an action begin that calls wait and then app, which refers to net,
// and that may run while the Crew converges.
func TestAChildThatTheActionDoesNotCallIsCheckedByThoseThatReferToIt(t *testing.T) {
	t.Parallel()
	files := pairFiles(byName)
	files["pkgs/svc/defs/crew.yaml"] = composedKind("Crew", "crews", "size: { type: integer }, netTest: { type: object, additionalProperties: true }",
		"    - { id: net, template: { apiVersion: svc.example.com/v1, kind: Db, spec: { size: \"${self.spec.size}\" } } }\n"+
			"    - { id: wait, template: "+waits+" }\n"+
			"    - { id: app, template: { apiVersion: svc.example.com/v1, kind: Node, spec: { net: \""+byName+"\" } } }\n"+
			"  actions:\n    - { name: begin, concurrency: none, steps: [{ name: first, target: compose/wait, action: up }, { name: second, target: compose/app, action: up }] }\n")
	e := newLifecycleEnvWith(t, files)
	file := filepath.Join(t.TempDir(), "go")
	crew := func(size string) object.Object {
		return e.object("Crew", "shop", `{"size": `+size+`, "netTest": {"do": "wait", "file": "`+file+`"}}`)
	}
	touch(t, file)
	e.converge(crew("1"))
	if c := e.settled(e.request(crew("1"), "begin")); c.Status.Phase != kinds.PhaseSucceeded {
		t.Fatalf("begin = %s %+v, want Succeeded while net stays as it is", c.Status.Phase, c.Status.Error)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	e.stopsAtTheSpec(e.whileWaiting(crew("1"), file, func() { e.convergeFirst(crew("2")) }))
}

// deepFiles are startFiles with those of pairFiles; the Pair starts net and
// then app as a Starter, which the slot source of a Site may hold. A
// Composition Nest has a Db, net, that gives a host, and a Composition Box, box.
// Of its children, app refers to that net and to the Person owner, and owner
// and web read the host by way of the Box.
func deepFiles() map[string]string {
	files, pair := startFiles(), pairFiles(byName)
	for _, name := range []string{"pkgs/svc/up1x-package.yaml", "pkgs/svc/defs/node.yaml", "pkgs/svc/defs/pair.yaml"} {
		files[name] = pair[name]
	}
	files["pkgs/svc/defs/pair.yaml"] = strings.Replace(files["pkgs/svc/defs/pair.yaml"], "  owner: { compose: true }\n",
		"  owner: { compose: true }\n  implements: [{ interface: start.example.com/v1, actions: { start: begin } }]\n", 1) +
		"  actions:\n    - { name: begin, steps: [{ name: first, target: compose/net, action: up }, { name: second, target: compose/app, action: up }] }\n"
	files["pkgs/svc/defs/box.yaml"] = composedKind("Box", "boxes", "net: { type: string }, host: { type: string }",
		"    - { id: owner, template: { apiVersion: svc.example.com/v1, kind: Person, spec: { email: \"${self.spec.host}\" } } }\n"+
			"    - { id: app, template: { apiVersion: svc.example.com/v1, kind: Node, spec: { net: \"${self.spec.net}\", owner: \"person/${self.metadata.name}-owner\" } } }\n"+
			"    - { id: web, template: { apiVersion: svc.example.com/v1, kind: App, spec: { host: \"${self.spec.host}\" } } }\n")
	files["pkgs/svc/defs/nest.yaml"] = composedKind("Nest", "nests", "host: { type: string }",
		"    - { id: net, template: { apiVersion: svc.example.com/v1, kind: Db, spec: { test: { do: status, status: { outputs: { host: \"${self.spec.host}\" } } } } } }\n"+
			"    - { id: box, template: { apiVersion: svc.example.com/v1, kind: Box, spec: { net: \"db/${self.metadata.name}-net\", host: \"${net.status.outputs.host}\" } } }\n")
	return files
}

func TestAChildOfAnInnerCompositionMayReferToOneOfTheOuter(t *testing.T) {
	t.Parallel()
	for name, req := range map[string]apply.Request{
		"declared by the root files": {},
		"declared by an agent":       {FieldManager: "api/agent", Principal: agent, Surface: principal.MCP},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newLifecycleEnvWith(t, deepFiles())
			for i, host := range []string{"a.local", "b.local"} {
				req.Objects = []object.Object{e.object("Nest", "shop", `{"host": "`+host+`"}`)}
				res, err := e.try(req)
				if err != nil {
					t.Fatal(err)
				}
				if c := e.settled(res.Runs[0]); c.Status.Phase != kinds.PhaseSucceeded {
					t.Fatalf("converge with the host %s = %s %+v, want Succeeded", host, c.Status.Phase, c.Status.Error)
				}
				if net, app := e.childInvokes("Db", "net"), e.childInvokes("Node", "box-app"); net != i+1 || app != i+1 {
					t.Errorf("invokes with the host %s: net %d, app %d; want %d each", host, net, app, i+1)
				}
				if web, _ := e.child("App", "box-web"); web.Effective["host"] != host {
					t.Errorf("host of web = %v, want %s", web.Effective["host"], host)
				}
			}
		})
	}
}

func TestTheChildrenOfACompositionInASlotMayReferToEachOther(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, deepFiles())
	site := e.object("Site", "front", `{"dbTest": {}, "webTest": {}, "source": "pair/shop"}`)
	if _, err := e.try(apply.Request{Objects: []object.Object{
		e.object("Db", "main", `{}`), e.object("Pair", "shop", `{"size": 1, "email": "a@example.com"}`), site,
	}, SaveOnly: true}); err != nil {
		t.Fatal(err)
	}
	if c := e.settled(e.request(site, "restart")); c.Status.Phase != kinds.PhaseSucceeded {
		t.Fatalf("restart = %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
	}
	if net, app := e.childInvokes("Db", "net"), e.childInvokes("Node", "app"); net != 1 || app != 1 {
		t.Errorf("invokes: net %d, app %d; want one each", net, app)
	}
}

func touch(t *testing.T, file string) {
	t.Helper()
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

// convergeFirst applies obj and waits until the first call of its converge
// succeeded. It returns the converge.
func (e *lcEnv) convergeFirst(obj object.Object) string {
	e.t.Helper()
	converge := e.apply(obj).Runs[0]
	e.eventually("the first child to converge", func() bool {
		cs := e.run(converge).Status.Calls
		return len(cs) > 0 && cs[0].Phase == kinds.PhaseSucceeded
	})
	return converge
}

// whileWaiting makes a Run of begin on obj, calls change once its call of wait
// waits for file, and lets it go on. It returns the Run.
func (e *lcEnv) whileWaiting(obj object.Object, file string, change func()) string {
	e.t.Helper()
	begin := e.request(obj, "begin")
	e.eventually("wait to run", func() bool {
		return slices.ContainsFunc(e.childRuns(begin), func(c run.Created) bool {
			return c.Spec.Target.Name == obj.Metadata.Name+"-wait" && c.Status.Phase == kinds.PhaseRunning
		})
	})
	change()
	touch(e.t, file)
	return begin
}

func TestAChildInTheSlotOfAnotherThatChangesAfterTheJudgementMakesItStale(t *testing.T) {
	t.Parallel()
	files := deepFiles()
	files["pkgs/svc/defs/node.yaml"] = strings.Replace(files["pkgs/svc/defs/node.yaml"], "            hosts:",
		"            starter: { type: string, x-up1x-ref: { interface: start.example.com/v1 } }\n            hosts:", 1)
	files["pkgs/svc/defs/crew.yaml"] = composedKind("Crew", "crews", "size: { type: integer }, netTest: { type: object, additionalProperties: true }",
		"    - { id: channel, template: { apiVersion: svc.example.com/v1, kind: Db, spec: { size: \"${self.spec.size}\" } } }\n"+
			"    - { id: wait, template: "+waits+" }\n"+
			"    - { id: app, template: { apiVersion: svc.example.com/v1, kind: Node, spec: { starter: \"db/${self.metadata.name}-channel\" } } }\n"+
			"  actions:\n    - { name: begin, concurrency: none, steps: [{ name: first, target: compose/channel, action: up }, { name: second, target: compose/wait, action: up }, { name: third, target: compose/app, action: up }] }\n")
	e := newLifecycleEnvWith(t, files)
	file := filepath.Join(t.TempDir(), "go")
	touch(t, file)
	crew := func(size string) object.Object {
		return e.object("Crew", "shop", `{"size": `+size+`, "netTest": {"do": "wait", "file": "`+file+`"}}`)
	}
	// What fills a slot counts in full, so app waits for a second converge.
	e.neverInvoked(e.apply(crew("1")).Runs[0])
	e.converge(crew("1"))
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	invoked := e.childInvokes("Node", "app")
	var converge string
	e.stopsAtTheSpec(e.whileWaiting(crew("1"), file, func() { converge = e.convergeFirst(crew("2")) }))
	e.neverInvoked(converge)
	if n := e.childInvokes("Node", "app"); n != invoked {
		t.Errorf("app was invoked %d times more, want none", n-invoked)
	}
}

// hostFiles are pairFiles with a Composition Crew of a Node, app, that refers
// to the App config, which reads the host of the Db db, and to the Person
// owner, which does too. Its action begin calls wait and app, and its action
// renew db and app.
func hostFiles() map[string]string {
	files := pairFiles(byName)
	files["pkgs/svc/defs/crew.yaml"] = composedKind("Crew", "crews", "netTest: { type: object, additionalProperties: true }, host: { type: string }",
		"    - { id: app, template: { apiVersion: svc.example.com/v1, kind: Node, spec: { app: \"app/${self.metadata.name}-config\", owner: \"person/${self.metadata.name}-owner\" } } }\n"+
			"    - { id: db, template: { apiVersion: svc.example.com/v1, kind: Db, spec: { test: { do: status, status: { outputs: { host: \"${self.spec.host}\" } } } } } }\n"+
			"    - { id: config, template: { apiVersion: svc.example.com/v1, kind: App, spec: { host: \"${db.status.outputs.host}\" } } }\n"+
			"    - { id: owner, template: { apiVersion: svc.example.com/v1, kind: Person, spec: { email: \"${db.status.outputs.host}\" } } }\n"+
			"    - { id: wait, template: "+waits+" }\n"+
			"  actions:\n    - { name: begin, steps: [{ name: first, target: compose/wait, action: up }, { name: second, target: compose/app, action: up }] }\n"+
			"    - { name: renew, steps: [{ name: first, target: compose/db, action: up }, { name: second, target: compose/app, action: up }] }\n")
	return files
}

func TestAnOutputThatAnotherRunChangesReachesWhatReadsItAndMakesTheRunStale(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, hostFiles())
	file := filepath.Join(t.TempDir(), "go")
	touch(t, file)
	crew := e.object("Crew", "shop", `{"host": "a.local", "netTest": {"do": "wait", "file": "`+file+`"}}`)
	e.converge(crew)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	e.neverInvoked(e.whileWaiting(crew, file, func() {
		db, _ := e.child("Db", "db")
		db.Object.Status = map[string]any{"outputs": map[string]any{"host": "b.local"}}
		if err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
			_, err := tx.Update(t.Context(), db, nil)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}))
}

func TestAnOutputThatTheRunItselfChangesKeepsItGoing(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, hostFiles())
	crew := e.object("Crew", "shop", `{"host": "a.local", "netTest": {}}`)
	if _, err := e.try(apply.Request{Objects: []object.Object{crew}, SaveOnly: true}); err != nil {
		t.Fatal(err)
	}
	// It gives the host for the first time.
	if c := e.settled(e.request(crew, "renew")); c.Status.Phase != kinds.PhaseSucceeded {
		t.Fatalf("renew = %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
	}
	e.converge(crew)
	// The delete takes the host away before it reaches app.
	res, err := e.delete(crew)
	if err != nil {
		t.Fatal(err)
	}
	e.eventually("the Crew to be gone", func() bool {
		if c := e.run(res.Runs[0]); c.Status.Phase.Final() && c.Status.Phase != kinds.PhaseSucceeded {
			t.Fatalf("delete = %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
		}
		_, ok := e.lookup(crew)
		return !ok
	})
}

// denyOf returns a Policy that denies the up of an object of kind, labelled
// judge, whose spec has the value x at.
func denyOf(kind, at string) string {
	return "---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: no-x }\nspec:\n" +
		"  match: { kinds: [svc.example.com/" + kind + "], actions: [up], labels: { judge: \"yes\" } }\n" +
		"  when: 'object.spec." + at + " == \"x\"'\n  decision: deny\n  message: no x\n"
}

func TestAPolicyNeverJudgesTheOldValueOfAnotherChildInsideAListOrAMap(t *testing.T) {
	t.Parallel()
	for at, field := range map[string]string{
		"hosts[0]":     `hosts: ["${db.status.outputs.host}"]`,
		`names["0"]`:   `names: { "0": "${db.status.outputs.host}" }`,
		`names["a/b"]`: `names: { "a/b": "${db.status.outputs.host}" }`,
	} {
		t.Run(at, func(t *testing.T) {
			t.Parallel()
			files := pairFiles(byName)
			files["up1x.yaml"] += denyOf("Node", at)
			files["pkgs/svc/defs/crew.yaml"] = composedKind("Crew", "crews", "host: { type: string }",
				"    - { id: db, template: { apiVersion: svc.example.com/v1, kind: Db, spec: { test: { do: status, status: { outputs: { host: \"${self.spec.host}\" } } } } } }\n"+
					"    - { id: app, template: { apiVersion: svc.example.com/v1, kind: Node, spec: { "+field+" } } }\n")
			e := newLifecycleEnvWith(t, files)
			e.converge(e.object("Crew", "shop", `{"host": "a.local"}`))
			again := e.object("Crew", "shop", `{"host": "x"}`)
			again.Metadata.Labels = map[string]string{"judge": "yes"}
			c := e.settled(e.apply(again).Runs[0])
			if c.Status.Phase != kinds.PhaseFailed || c.Status.Error.Reason != run.ReasonPolicyNeedsRuntimeValue || len(c.Status.Calls) != 0 {
				t.Errorf("converge = %s %+v calls %v, want Failed %s before any call", c.Status.Phase, c.Status.Error, c.Status.Calls, run.ReasonPolicyNeedsRuntimeValue)
			}
		})
	}
}

func TestTheUIDOfAnInnerCompositionIsKnownOnceItExists(t *testing.T) {
	t.Parallel()
	files := deepFiles()
	files["up1x.yaml"] += denyOf("App", "host")
	files["pkgs/svc/defs/box.yaml"] = strings.ReplaceAll(files["pkgs/svc/defs/box.yaml"], "${self.spec.host}", "${self.metadata.uid}")
	e := newLifecycleEnvWith(t, files)
	// owner, to which app refers, reads the UID that its Box gets in this Run.
	e.converge(e.object("Nest", "shop", `{"host": "a.local"}`))
	again := e.object("Nest", "shop", `{"host": "b.local"}`)
	again.Metadata.Labels = map[string]string{"judge": "yes"}
	e.converge(again)
	box, _ := e.child("Box", "box")
	if web, _ := e.child("App", "box-web"); web.Effective["host"] != box.Object.Metadata.UID {
		t.Errorf("host of web = %v, want the UID of its Box, %s", web.Effective["host"], box.Object.Metadata.UID)
	}
}

func TestAnInnerCompositionThatDoesNotRenderWithItsUIDFailsItsParent(t *testing.T) {
	t.Parallel()
	files := deepFiles()
	files["pkgs/svc/defs/app.yaml"] = strings.Replace(files["pkgs/svc/defs/app.yaml"], "host: { type: string }", "host: { type: string, maxLength: 5 }", 1)
	files["pkgs/svc/defs/box.yaml"] = strings.ReplaceAll(files["pkgs/svc/defs/box.yaml"], "${self.spec.host}", "${self.metadata.uid}")
	e := newLifecycleEnvWith(t, files)
	c := e.settled(e.apply(e.object("Nest", "shop", `{"host": "a"}`)).Runs[0])
	if c.Status.Phase != kinds.PhaseFailed || c.Status.Error.Reason != run.ReasonCallFailed || !strings.Contains(c.Status.Error.Message, "maxLength") {
		t.Errorf("converge = %s %+v, want Failed %s with what is wrong", c.Status.Phase, c.Status.Error, run.ReasonCallFailed)
	}
}

// cycleFiles are pairFiles with a Composition Crew whose children compose gives,
// a Composition Box of a Person, app, whose peer the Box says, and a Person that
// may refer to another one.
func cycleFiles(compose string) map[string]string {
	files := pairFiles(byName)
	files["pkgs/svc/defs/person.yaml"] = strings.Replace(files["pkgs/svc/defs/person.yaml"], "properties: {",
		"properties: { peer: { type: string, x-up1x-ref: { kind: svc.example.com/Person } },", 1)
	files["pkgs/svc/defs/box.yaml"] = composedKind("Box", "boxes", "peer: { type: string }",
		"    - { id: app, template: { apiVersion: svc.example.com/v1, kind: Person, spec: { peer: \"${self.spec.peer}\" } } }\n"+
			"    - { id: web, template: { apiVersion: svc.example.com/v1, kind: Person, spec: {} } }\n")
	files["pkgs/svc/defs/crew.yaml"] = composedKind("Crew", "crews", "size: { type: integer }", compose)
	return files
}

// person is a child id that is a Person with peer as its peer.
func person(id, peer string) string {
	return "    - { id: " + id + ", template: { apiVersion: svc.example.com/v1, kind: Person, spec: { peer: \"" + peer + "\" } } }\n"
}

func TestChildrenThatReferToEachOtherInACycleAreRefused(t *testing.T) {
	t.Parallel()
	box := func(peer string) string {
		return "    - { id: box, template: { apiVersion: svc.example.com/v1, kind: Box, spec: { peer: \"" + peer + "\" } } }\n"
	}
	for name, tt := range map[string]struct {
		compose string
		names   []string
	}{
		"by their names":                      {person("a", "person/${self.metadata.name}-b") + person("b", "person/${self.metadata.name}-a"), []string{"Person/shop-a", "Person/shop-b"}},
		"one by the outputs that it reads":    {person("a", "person/${self.metadata.name}-b") + person("b", "person/x\" , email: \"${a.metadata.name}"), []string{"Person/shop-a", "Person/shop-b"}},
		"by way of the children of a Box":     {person("a", "person/${self.metadata.name}-box-web") + box("person/${self.metadata.name}-a"), []string{"Person/shop-a", "Box/shop-box"}},
		"by one that a Box and another reach": {person("a", "person/${self.metadata.name}-b") + person("b", "person/${self.metadata.name}-box-app") + box("person/${self.metadata.name}-a"), []string{"Person/shop-a", "Person/shop-b", "Box/shop-box"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newLifecycleEnvWith(t, cycleFiles(tt.compose))
			crew := e.object("Crew", "shop", `{"size": 1}`)
			for _, dry := range []bool{true, false} {
				_, err := e.try(apply.Request{Objects: []object.Object{crew, e.object("Person", "alone", `{}`)}, DryRun: dry})
				ae := refused(t, err, apply.ReasonInvalidSpec)
				if !strings.Contains(ae.Message, "Crew/shop") || !strings.Contains(ae.Message, "in a cycle") || slices.ContainsFunc(tt.names, func(n string) bool { return !strings.Contains(ae.Message, n) }) {
					t.Errorf("message = %q, want it to name %v", ae.Message, tt.names)
				}
			}
			for _, obj := range []object.Object{crew, e.object("Person", "alone", `{}`)} {
				if _, ok := e.lookup(obj); ok {
					t.Errorf("%s was stored", obj.Metadata.Name)
				}
			}
		})
	}
}

// outputCycle are the children of a Crew of the Persons a and b that refer to each
// other once the Db db has written its output.
var outputCycle = person("a", "person/${self.metadata.name}-b") + person("b", "${db.status.outputs.peer}") +
	"    - { id: db, template: { apiVersion: svc.example.com/v1, kind: Db, spec: { size: \"${self.spec.size}\", test: { do: status, status: { outputs: { peer: person/shop-a } } } } } }\n"

func TestChildrenThatAnOutputPutsInACycleLeaveTheirParentUnrendered(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, cycleFiles(outputCycle))
	crew := e.object("Crew", "shop", `{"size": 1}`)
	if c := e.settled(e.apply(crew).Runs[0]); c.Status.Phase != kinds.PhaseFailed {
		t.Errorf("converge = %s %+v, want Failed", c.Status.Phase, c.Status.Error)
	}
	e.failsToRender(crew, "in a cycle")
	db, ok := e.child("Db", "db")
	if !ok {
		t.Fatal("the Db, whose converge succeeded, is not stored")
	}
	e.goneByDelete(crew)
	e.gone(db.Object)
	if n := len(e.runsOf(db.Object.Metadata.UID, run.LifecycleDelete)); n != 1 {
		t.Errorf("%d Runs deleted the Db, want 1", n)
	}
}

func TestACompositionWhoseChildrenAnOutputPutsInACycleIsPruned(t *testing.T) {
	files := cycleFiles(outputCycle)
	without := files["up1x.yaml"]
	files["up1x.yaml"] += "---\napiVersion: svc.example.com/v1\nkind: Crew\nmetadata: { name: shop }\nspec: { size: 1 }\n"
	e := newWorkspace(t, files)
	e.trust()
	res := e.applied(nil)
	x := &runner{t: t, store: e.store, executor: startExecutor(t, e.store, e.current.Load, "svc", svcKinds, svcActions)}
	x.executor.Submit(res.Runs[0])
	if c := x.settled(res.Runs[0]); c.Status.Phase != kinds.PhaseFailed {
		t.Fatalf("converge = %s, want Failed", c.Status.Phase)
	}
	e.write("up1x.yaml", without)
	res = e.applied(x)
	if len(res.Runs) != 1 {
		t.Fatalf("Runs = %v, want the prune of the Crew", res.Runs)
	}
	if c := x.settled(res.Runs[0]); c.Status.Phase != kinds.PhaseSucceeded {
		t.Errorf("prune = %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
	}
	if keys := strings.Join(e.keys(), " "); strings.Contains(keys, "shop-") || strings.Contains(keys, "Crew/") {
		t.Errorf("store = %s, want nothing of the Crew", keys)
	}
}

func TestACompositionWhoseChildrenAreInACycleIsDeleted(t *testing.T) {
	t.Parallel()
	const db = "    - { id: db, template: { apiVersion: svc.example.com/v1, kind: Db, spec: { size: \"${self.spec.size}\" } } }\n"
	pair := func(peer string) string {
		return person("a", "person/${self.metadata.name}-b") + person("b", peer) + db
	}
	ring := pair("person/${self.metadata.name}-a")
	nested := func(children string) map[string]string {
		files := cycleFiles("    - { id: nest, template: { apiVersion: svc.example.com/v1, kind: Nest, spec: { size: \"${self.spec.size}\" } } }\n")
		files["pkgs/svc/defs/nest.yaml"] = composedKind("Nest", "nests", "size: { type: integer }", children)
		return files
	}
	for name, tt := range map[string]struct {
		before, after map[string]string
		b, peer, db   string
	}{
		"in what is stored":               {cycleFiles(pair("person/x")), nil, "b", "person/shop-a", "db"},
		"in the Definition":               {cycleFiles(pair("person/x")), cycleFiles(ring), "", "", "db"},
		"in both":                         {cycleFiles(pair("person/x")), cycleFiles(ring), "b", "person/shop-a", "db"},
		"in a Composition within, stored": {nested(pair("person/x")), nil, "nest-b", "person/shop-nest-a", "nest-db"},
		"in the Definition of one within": {nested(pair("person/x")), nested(ring), "", "", "nest-db"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := kerneltest.Store(t, store.Options{})
			e, stop := newEnvOn(t, s, tt.before, nil)
			e.apply(e.object("Person", "x", `{}`))
			crew := e.object("Crew", "shop", `{"size": 1}`)
			e.converge(crew)
			if tt.b != "" {
				// As a kernel left them that let such a Definition pass.
				b, _ := e.child("Person", tt.b)
				b.Effective = map[string]any{"peer": tt.peer}
				if err := s.Tx(t.Context(), func(tx *store.Tx) error {
					_, err := tx.Update(t.Context(), b, nil)
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			if tt.after != nil {
				stop()
				e, _ = newEnvOn(t, s, tt.after, nil)
			}
			db, _ := e.child("Db", tt.db)
			e.goneByDelete(crew)
			e.gone(db.Object)
			if n := len(e.runsOf(db.Object.Metadata.UID, run.LifecycleDelete)); n != 1 {
				t.Errorf("%d Runs deleted the Db, want 1", n)
			}
		})
	}
}
