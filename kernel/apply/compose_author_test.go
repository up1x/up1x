package apply_test

import (
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
)

// towerFiles are pairFiles with a Composition Tower of a Db, db, whose action notify
// changes its outputs, and of what reads its host: a Bell, bell, which has no converge, as
// a Trigger, a Node, app, which has one, and a Composition Floor of the same two.
func towerFiles() map[string]string {
	files := pairFiles(byName)
	files["pkgs/svc/up1x-package.yaml"] = strings.Replace(files["pkgs/svc/up1x-package.yaml"], "[Db, App, Node]", "[Db, App, Node, Step]", 1)
	files["pkgs/svc/defs/db.yaml"] += "    - name: notify\n      inputs: { type: object, additionalProperties: true }\n" +
		"      traits: { effect: write, reversibility: reversible, idempotent: true, privilege: user, runsPrograms: false }\n"
	files["pkgs/svc/defs/step.yaml"] = strings.NewReplacer("Node", "Step", "nodes", "steps", "node", "step",
		"  lifecycle: { converge: up, delete: down }\n", "").Replace(files["pkgs/svc/defs/node.yaml"])
	readers := func(host string) string {
		return "    - { id: bell, template: { apiVersion: svc.example.com/v1, kind: Step, spec: { hosts: [\"" + host + "\"] } } }\n" +
			"    - { id: app, template: { apiVersion: svc.example.com/v1, kind: Node, spec: { hosts: [\"" + host + "\"] } } }\n"
	}
	files["pkgs/svc/defs/floor.yaml"] = composedKind("Floor", "floors", "host: { type: string }", readers("${self.spec.host}"))
	files["pkgs/svc/defs/tower.yaml"] = composedKind("Tower", "towers", "size: { type: integer }",
		"    - { id: db, template: { apiVersion: svc.example.com/v1, kind: Db, spec: {} } }\n"+
			"    - { id: floor, template: { apiVersion: svc.example.com/v1, kind: Floor, spec: { host: \"${db.status.outputs.host}\" } } }\n"+
			readers("${db.status.outputs.host}"))
	return files
}

func TestARunForAChildIsOfWhoeverWroteItsCompositionWhateverChangedAnOutput(t *testing.T) {
	t.Parallel()
	agent := principal.Agent(upik.Name)
	for name, tt := range map[string]struct {
		author, changer principal.Principal
		serve           bool
	}{
		"someone else on a server changes what a person wrote": {budi, siti, true},
		"a person changes what an agent wrote":                 {agent, upik, false},
		"an agent changes what a person wrote":                 {upik, agent, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, stop := newStoppableEnv(t, towerFiles(), nil)
			if tt.serve {
				kernel := func(kind, name, spec string) object.Object {
					return object.Object{APIVersion: kinds.APIVersion, Kind: kind, Metadata: object.Meta{Name: name}, Spec: kerneltest.Map(t, spec)}
				}
				e.apply(kernel(kinds.RoleBinding, "owner", `{"role": "owner", "subjects": ["user:siti", "user:upik"]}`),
					kernel(kinds.RoleBinding, "dev", `{"role": "dev", "subjects": ["user:budi"]}`),
					kernel(kinds.Role, "dev", `{"rules": [{"kinds": ["svc.example.com/Tower"], "verbs": ["apply"]}, {"kinds": ["svc.example.com/App", "svc.example.com/Db"], "verbs": ["get", "run"]}]}`))
				e.applier.Serve = true
				stop()
				e.restart()
			}
			ticks := e.object("Db", "ticks", `{}`)
			e.converge(ticks, e.object("App", "rung", `{}`))
			tower := e.object("Tower", "shop", `{"size": 1}`)
			e.must(tt.author, tower)
			db, _ := e.child("Db", "db")
			// gives has p run the action that gives the host, and returns the converge of the
			// Tower that follows.
			gives := func(p principal.Principal, host string) run.Created {
				t.Helper()
				made, err := e.tryRequestBy(p, db.Object, "notify", map[string]any{"do": "secret", "status": map[string]any{"outputs": map[string]any{"host": host}}})
				if err != nil {
					t.Fatal(err)
				}
				e.executor.Submit(made)
				wantRun(t, e.settled(made), "")
				all := e.runs(tower, run.LifecycleConverge)
				last := e.settled(all[len(all)-1].Record.Object.Metadata.Name)
				wantRun(t, last, "")
				return last
			}
			// The children that read the host are there from now on.
			gives(tt.author, "db.local")
			last := gives(tt.changer, "db.elsewhere")
			// What converges is still of whoever changed the output.
			for _, c := range append(e.childRuns(last.Record.Object.Metadata.Name), last) {
				if c.Spec.Principal != tt.changer.String() {
					t.Errorf("Run on %s for %s, want %s", c.Spec.Target.Name, c.Spec.Principal, tt.changer)
				}
			}

			if err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
				_, err := tx.AppendEvent(t.Context(), "ticks", "1", 0, []byte(`{"specversion":"1.0","source":"ticks","id":"1","type":"example.tick"}`))
				return err
			}); err != nil {
				t.Fatal(err)
			}
			for _, on := range []struct{ kind, id string }{{"Step", "bell"}, {"Node", "app"}, {"Step", "floor-bell"}, {"Node", "floor-app"}} {
				child, ok := e.child(on.kind, on.id)
				if hosts, _ := child.Effective["hosts"].([]any); !ok || len(hosts) != 1 || hosts[0] != "db.elsewhere" {
					t.Fatalf("%s = %v, want the new host", on.id, child.Effective)
				}
				// The plugin has a Run made for an event, as that of a Trigger does.
				asked, err := e.tryRequestBy(siti, ticks, "notify", map[string]any{"do": "create", "create": map[string]any{
					"target": map[string]any{"apiVersion": "svc.example.com/v1", "kind": "App", "name": "rung"}, "action": "up", "outside": true,
					"onBehalfOf": strings.ToLower(on.kind) + "/shop-" + on.id, "event": "ticks/1", "key": "shop-" + on.id + "/ticks/1/0",
				}})
				if err != nil {
					t.Fatal(err)
				}
				e.executor.Submit(asked)
				out := e.settled(asked).Status.Outputs
				rung, _ := out["run"].(string)
				if rung == "" {
					t.Errorf("no Run on behalf of %s: %v", on.id, out)
					continue
				}
				if c := e.run(rung); c.Spec.Principal != tt.author.String() {
					t.Errorf("the Run on behalf of %s is of %s, want %s, who wrote the Tower", on.id, c.Spec.Principal, tt.author)
				}
			}
		})
	}
}
