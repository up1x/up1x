package apply_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
)

func TestAChildThatIsDataIsStoredWithItsParentAndGoesWithIt(t *testing.T) {
	t.Parallel()
	e := pairEnv(t, byName)
	pair := func(email string) object.Object {
		return e.object("Pair", "shop", `{"size": 1, "email": "`+email+`"}`)
	}
	version := ""
	for i, email := range []string{"a@example.com", "b@example.com"} {
		e.converge(pair(email))
		owner, ok := e.child("Person", "owner")
		if !ok || owner.Effective["email"] != email {
			t.Fatalf("owner = %v, want it stored with the email %s", owner.Effective, email)
		}
		if out, _ := owner.Object.Status["outputs"].(map[string]any); out["email"] != email || !render.ConditionTrue(owner.Object, render.ConditionReady) {
			t.Errorf("status of owner = %v, want it Ready with its email", owner.Object.Status)
		}
		if owner.Object.Metadata.Generation != int64(i+1) {
			t.Errorf("generation of owner = %d, want %d", owner.Object.Metadata.Generation, i+1)
		}
		version = owner.Object.Metadata.ResourceVersion
	}
	if again := e.apply(pair("b@example.com")); len(again.Runs) != 0 {
		t.Errorf("apply again made Runs %v, want none", again.Runs)
	}
	e.converge(e.object("Pair", "shop", `{"size": 2, "email": "b@example.com"}`))
	if owner, _ := e.child("Person", "owner"); owner.Object.Metadata.ResourceVersion != version {
		t.Error("owner was written again though nothing of it changed")
	}
	res, err := e.delete(pair("b@example.com"))
	if err != nil {
		t.Fatal(err)
	}
	if c := e.settled(res.Runs[0]); c.Status.Phase != kinds.PhaseSucceeded {
		t.Fatalf("delete = %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
	}
	if _, ok := e.child("Person", "owner"); ok {
		t.Error("owner is still there without its Pair")
	}
}

// deskFiles are pairFiles with a Composition Desk of a Node, app, that waits as
// its Desk says and refers to the Person of the Composition Card beside it, which
// has nothing to converge, and a Person, owner, that reads the host that the Db
// db gives.
func deskFiles() map[string]string {
	files := pairFiles(byName)
	files["pkgs/svc/defs/card.yaml"] = composedKind("Card", "cards", "email: { type: string }",
		"    - { id: holder, template: { apiVersion: svc.example.com/v1, kind: Person, spec: { email: \"${self.spec.email}\" } } }\n")
	files["pkgs/svc/defs/desk.yaml"] = composedKind("Desk", "desks", "host: { type: string }",
		"    - { id: app, template: { apiVersion: svc.example.com/v1, kind: Node, spec: { owner: \"person/${self.metadata.name}-card-holder\", hosts: [\"${owner.status.outputs.email}\"] } } }\n"+
			"    - { id: card, template: { apiVersion: svc.example.com/v1, kind: Card, spec: { email: c@example.com } } }\n"+
			"    - { id: owner, template: { apiVersion: svc.example.com/v1, kind: Person, spec: { email: \"${db.status.outputs.host}\" } } }\n"+
			"    - { id: db, template: { apiVersion: svc.example.com/v1, kind: Db, spec: { test: { do: status, status: { outputs: { host: \"${self.spec.host}\" }, conditions: [{ type: Ready, status: \"True\", reason: Up }] } } } } }\n")
	return files
}

func TestAChildReadsWhatTheDataBesideItHoldsInTheFirstApply(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, deskFiles())
	desk := e.object("Desk", "shop", `{"host": "a.local"}`)
	e.converge(desk)
	app, _ := e.child("Node", "app")
	if hosts, _ := app.Effective["hosts"].([]any); len(hosts) != 1 || hosts[0] != "a.local" {
		t.Errorf("hosts of app = %v, want what owner holds", app.Effective["hosts"])
	}
	if holder, ok := e.child("Person", "card-holder"); !ok || holder.Effective["email"] != "c@example.com" {
		t.Errorf("holder = %v, want the Person of the Card stored", holder.Effective)
	}
	if n := e.childInvokes("Node", "app"); n != 1 {
		t.Errorf("app was invoked %d times, want once", n)
	}
	rec, _ := e.lookup(desk)
	if converged(rec) != rec.Object.Metadata.Generation {
		t.Errorf("convergedGeneration = %d, generation %d; want the Desk converged", converged(rec), rec.Object.Metadata.Generation)
	}
	if msg := condition(rec, render.ConditionReady)["message"]; msg != "children not ready: app" {
		t.Errorf("Ready of the Desk says %q, want it to wait for app alone", msg)
	}
}

func TestAWriteThroughTheAPIThatShapesADataChildAfterTheJudgementMakesItsReaderStale(t *testing.T) {
	t.Parallel()
	for name, req := range map[string]apply.Request{
		"written by an agent":       {FieldManager: "api/agent", Principal: agent, Surface: principal.MCP},
		"written by the root files": {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			files := pairFiles(byName)
			files["pkgs/svc/defs/person.yaml"] = strings.Replace(files["pkgs/svc/defs/person.yaml"], "properties: {",
				"properties: { app: { type: string, x-up1x-ref: { kind: svc.example.com/App } },", 1)
			files["pkgs/svc/defs/crew.yaml"] = composedKind("Crew", "crews", "netTest: { type: object, additionalProperties: true }",
				"    - { id: wait, template: "+waits+" }\n"+
					"    - { id: owner, template: { apiVersion: svc.example.com/v1, kind: Person, spec: { app: app/outside } } }\n"+
					"    - { id: app, template: { apiVersion: svc.example.com/v1, kind: Node, spec: { owner: \"person/${self.metadata.name}-owner\" } } }\n")
			e := newLifecycleEnvWith(t, files)
			file := filepath.Join(t.TempDir(), "go")
			// The App refers to a Db that does not exist yet.
			outside := e.object("App", "outside", `{"db": "db/later"}`)
			crew := e.object("Crew", "shop", `{"netTest": {"do": "wait", "file": "`+file+`"}}`)
			if _, err := e.try(apply.Request{Objects: []object.Object{outside, crew}, SaveOnly: true}); err != nil {
				t.Fatal(err)
			}
			parent := e.request(crew, "converge")
			e.eventually("wait to run", func() bool {
				cs := e.childRuns(parent)
				return len(cs) == 1 && cs[0].Status.Phase == kinds.PhaseRunning
			})
			req.Objects, req.SaveOnly = []object.Object{e.object("Db", "later", `{}`)}, true
			if _, err := e.try(req); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if req.Surface == principal.MCP {
				e.neverInvoked(parent)
				return
			}
			if c := e.settled(parent); c.Status.Phase != kinds.PhaseSucceeded {
				t.Errorf("converge = %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
			}
		})
	}
}

func TestAnAgentMayDeclareAChildThatIsDataBesideWhatRefersToIt(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, deskFiles())
	for _, host := range []string{"a.local", "b.local"} {
		res, err := e.try(apply.Request{
			FieldManager: "api/agent", Principal: agent, Surface: principal.MCP,
			Objects: []object.Object{e.object("Desk", "shop", `{"host": "`+host+`"}`)},
		})
		if err != nil {
			t.Fatal(err)
		}
		if c := e.settled(res.Runs[0]); c.Status.Phase != kinds.PhaseSucceeded {
			t.Fatalf("converge with the host %s = %s %+v, want Succeeded", host, c.Status.Phase, c.Status.Error)
		}
	}
}

// ringFiles are pairFiles with a Composition Crew of a Db, db, that waits as the
// Crew says, and of two Persons that refer to each other, one of them also to the
// Db ext.
func ringFiles() map[string]string {
	files := pairFiles(byName)
	files["pkgs/svc/defs/person.yaml"] = strings.Replace(files["pkgs/svc/defs/person.yaml"], "properties: {",
		"properties: { peer: { type: string, x-up1x-ref: { kind: svc.example.com/Person } }, z: { type: string, x-up1x-ref: { kind: svc.example.com/Db } },", 1)
	files["pkgs/svc/defs/crew.yaml"] = composedKind("Crew", "crews", "netTest: { type: object, additionalProperties: true }",
		"    - { id: a, template: { apiVersion: svc.example.com/v1, kind: Person, spec: { peer: \"person/${self.metadata.name}-b\" } } }\n"+
			"    - { id: b, template: { apiVersion: svc.example.com/v1, kind: Person, spec: { peer: \"person/${self.metadata.name}-a\", z: db/ext } } }\n"+
			"    - { id: db, template: "+waits+" }\n")
	return files
}

func TestDataThatRefersToEachOtherAndToAWriteThroughTheAPISettles(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, ringFiles())
	res, err := e.try(apply.Request{
		FieldManager: "api/agent", Principal: agent, Surface: principal.MCP,
		Objects: []object.Object{e.object("Db", "ext", `{}`)},
	})
	if err != nil {
		t.Fatal(err)
	}
	e.settled(res.Runs[0])
	file := filepath.Join(t.TempDir(), "go")
	parent := e.apply(e.object("Crew", "shop", `{"netTest": {"do": "wait", "file": "`+file+`"}}`)).Runs[0]
	e.eventually("db to be invoked", func() bool {
		_, err := os.Stat(file + ".started")
		return err == nil
	})
	// The Executor looks at the Crew again and again while db waits.
	marked := func(id string) bool {
		rec, _ := e.child("Person", id)
		return rec.Rendered["apiContribution"] != nil
	}
	e.eventually("a and b to show the write to ext", func() bool { return marked("a") && marked("b") })
	version := func() string {
		a, _ := e.child("Person", "a")
		b, _ := e.child("Person", "b")
		return a.Object.Metadata.ResourceVersion + "/" + b.Object.Metadata.ResourceVersion
	}
	before := version()
	time.Sleep(100 * time.Millisecond)
	if after := version(); after != before {
		t.Errorf("a and b are at %s after another look, want %s as before", after, before)
	}
	touch(t, file)
	if c := e.settled(parent); c.Status.Phase != kinds.PhaseSucceeded {
		t.Errorf("converge = %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
	}
}

func TestDataThatChangesAfterTheJudgementIsNotStored(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		// email is the template of owner, and set what an agent sets of the Crew
		// while its converge runs.
		email, set string
		ok         bool
	}{
		"what it holds": {email: "${self.spec.email}", set: `"email": "evil"`},
		"what it adds to a value of another child":  {email: "${self.spec.email}-${db.status.outputs.host}", set: `"email": "evil"`},
		"something else of the Composition":         {email: "${self.spec.email}", set: `"note": "evil"`, ok: true},
		"only a value that another child gives now": {email: "${db.status.outputs.host}", ok: true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			files := pairFiles(byName)
			files["pkgs/svc/defs/crew.yaml"] = composedKind("Crew", "crews",
				"netTest: { type: object, additionalProperties: true }, email: { type: string, default: good }, note: { type: string }",
				"    - { id: db, template: "+waits+" }\n"+
					"    - { id: owner, template: { apiVersion: svc.example.com/v1, kind: Person, spec: { email: \""+tt.email+"\" } } }\n")
			e := newLifecycleEnvWith(t, files)
			file := filepath.Join(t.TempDir(), "go")
			parent := e.apply(e.object("Crew", "shop", `{"netTest": {"do": "wait", "file": "`+file+`"}}`)).Runs[0]
			e.eventually("db to be invoked", func() bool {
				_, err := os.Stat(file + ".started")
				return err == nil
			})
			if db, _ := e.child("Db", "db"); strings.Contains(tt.email, "db.status") {
				e.outputs(db.Object, map[string]any{"host": "h"})
			}
			if tt.set != "" {
				if _, err := e.try(apply.Request{
					FieldManager: "api/agent", Principal: agent, Surface: principal.MCP, SaveOnly: true,
					Objects: []object.Object{e.object("Crew", "shop", `{`+tt.set+`}`)},
				}); err != nil {
					t.Fatal(err)
				}
			}
			touch(t, file)
			c := e.settled(parent)
			owner, stored := e.child("Person", "owner")
			if tt.ok {
				if c.Status.Phase != kinds.PhaseSucceeded || !stored {
					t.Errorf("converge = %s %+v with owner %v, want Succeeded with it stored", c.Status.Phase, c.Status.Error, owner.Effective)
				}
				return
			}
			if c.Status.Phase != kinds.PhaseFailed || c.Status.Error.Reason != run.ReasonCallFailed || !strings.Contains(c.Status.Error.Message, "owner") {
				t.Errorf("converge = %s %+v, want Failed for owner", c.Status.Phase, c.Status.Error)
			}
			if stored {
				t.Errorf("owner = %v, want it not stored", owner.Effective)
			}
		})
	}
}

func TestWhatReadsDataThatChangedAfterTheJudgementIsNeverInvoked(t *testing.T) {
	t.Parallel()
	for name, field := range map[string]string{
		"refers to it":      `owner: "person/${self.metadata.name}-card-h2"`,
		"reads its outputs": `hosts: ["${last.status.outputs.email}"]`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			files := pairFiles(byName)
			files["pkgs/svc/defs/card.yaml"] = composedKind("Card", "cards", "email: { type: string }",
				"    - { id: h1, template: { apiVersion: svc.example.com/v1, kind: Person, spec: { email: \"${self.spec.email}\" } } }\n"+
					"    - { id: h2, template: { apiVersion: svc.example.com/v1, kind: Person, spec: { email: \"${h1.status.outputs.email}\" } } }\n")
			files["pkgs/svc/defs/crew.yaml"] = composedKind("Crew", "crews", "netTest: { type: object, additionalProperties: true }, email: { type: string }",
				"    - { id: wait, template: "+waits+" }\n"+
					"    - { id: first, template: { apiVersion: svc.example.com/v1, kind: Person, spec: { email: \"${self.spec.email}\" } } }\n"+
					"    - { id: last, template: { apiVersion: svc.example.com/v1, kind: Person, spec: { email: \"${first.status.outputs.email}\" } } }\n"+
					"    - { id: card, template: { apiVersion: svc.example.com/v1, kind: Card, spec: { email: \"${last.status.outputs.email}\" } } }\n"+
					"    - { id: app, template: { apiVersion: svc.example.com/v1, kind: Node, spec: { "+field+" } } }\n")
			e := newLifecycleEnvWith(t, files)
			file := filepath.Join(t.TempDir(), "go")
			touch(t, file)
			crew := func(email string) object.Object {
				return e.object("Crew", "shop", `{"email": "`+email+`", "netTest": {"do": "wait", "file": "`+file+`"}}`)
			}
			e.converge(crew("a"))
			if app, _ := e.child("Node", "app"); e.childInvokes("Node", "app") != 1 {
				t.Fatalf("app = %v was invoked %d times, want once", app.Effective, e.childInvokes("Node", "app"))
			}
			for _, f := range []string{file, file + ".started"} {
				if err := os.Remove(f); err != nil {
					t.Fatal(err)
				}
			}
			parent := e.request(crew("a"), "converge")
			e.eventually("wait to be invoked", func() bool {
				_, err := os.Stat(file + ".started")
				return err == nil
			})
			if _, err := e.try(apply.Request{Objects: []object.Object{crew("b")}, SaveOnly: true}); err != nil {
				t.Fatal(err)
			}
			touch(t, file)
			e.neverInvoked(parent)
			if h2, _ := e.child("Person", "card-h2"); h2.Effective["email"] != "a" {
				t.Errorf("h2 = %v, want it as it was judged", h2.Effective)
			}
		})
	}
}

func TestDataOfAnInnerCompositionReadsTheDataBesideIt(t *testing.T) {
	t.Parallel()
	files := deskFiles()
	files["pkgs/svc/defs/card.yaml"] = composedKind("Card", "cards", "email: { type: string }",
		"    - { id: h2, template: { apiVersion: svc.example.com/v1, kind: Person, spec: { email: \"${h1.status.outputs.email}\" } } }\n"+
			"    - { id: h1, template: { apiVersion: svc.example.com/v1, kind: Person, spec: { email: \"${self.spec.email}\" } } }\n"+
			"    - { id: holder, template: { apiVersion: svc.example.com/v1, kind: Person, spec: { email: \"${h2.status.outputs.email}\" } } }\n")
	e := newLifecycleEnvWith(t, files)
	e.converge(e.object("Desk", "shop", `{"host": "a.local"}`))
	if holder, _ := e.child("Person", "card-holder"); holder.Effective["email"] != "c@example.com" {
		t.Errorf("holder = %v, want the email of h1 by way of h2", holder.Effective)
	}
	if card, _ := e.child("Card", "card"); !render.ConditionTrue(card.Object, render.ConditionReady) {
		t.Errorf("status of card = %v, want it Ready with its children", card.Object.Status)
	}
}

func TestAChildDeepInACompositionThatReadsDataConverges(t *testing.T) {
	t.Parallel()
	files := pairFiles(byName)
	files["pkgs/svc/defs/box.yaml"] = composedKind("Box", "boxes", "email: { type: string }",
		"    - { id: worker, template: { apiVersion: svc.example.com/v1, kind: Db, spec: { size: 1 } } }\n")
	files["pkgs/svc/defs/crew.yaml"] = composedKind("Crew", "crews", "email: { type: string }",
		"    - { id: owner, template: { apiVersion: svc.example.com/v1, kind: Person, spec: { email: \"${self.spec.email}\" } } }\n"+
			"    - { id: box, template: { apiVersion: svc.example.com/v1, kind: Box, spec: { email: \"${owner.status.outputs.email}\" } } }\n")
	e := newLifecycleEnvWith(t, files)
	for i, email := range []string{"a", "b"} {
		e.converge(e.object("Crew", "shop", `{"email": "`+email+`"}`))
		if n := e.childInvokes("Db", "box-worker"); n != i+1 {
			t.Errorf("worker was invoked %d times with the email %s, want %d", n, email, i+1)
		}
	}
}

func TestDataThatAnotherChildCannotTakeLeavesTheParentUnrendered(t *testing.T) {
	t.Parallel()
	for name, inner := range map[string]bool{"beside it": false, "in a Composition beside it": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			files := hostCrew()
			files["pkgs/svc/defs/card.yaml"] = "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: cards.svc.example.com }\nspec:\n" +
				"  group: svc.example.com\n  names: { kind: Card, plural: cards }\n  owner: { compose: true }\n" +
				"  versions: [{ name: v1, served: true, storage: true, schema: { spec: { type: object, properties: { email: { type: string } } }, status: { type: object, properties: { email: { type: string } } } } }]\n" +
				"  compose: [{ id: holder, template: { apiVersion: svc.example.com/v1, kind: Person, spec: { email: \"${self.spec.email}\" } } }]\n" +
				"  composeStatus: { outputs: { email: \"${holder.status.outputs.email}\" } }\n"
			kind := "Person"
			if inner {
				kind = "Card"
			}
			files["pkgs/svc/defs/crew.yaml"] = composedKind("Crew", "crews", "email: { type: string }",
				"    - { id: owner, template: { apiVersion: svc.example.com/v1, kind: "+kind+", spec: { email: \"${self.spec.email}\" } } }\n"+
					"    - { id: app, template: { apiVersion: svc.example.com/v1, kind: App, spec: { host: \"${owner.status.outputs.email}\" } } }\n")
			e := newLifecycleEnvWith(t, files)
			crew := e.object("Crew", "shop", `{"email": "sixsix"}`)
			if c := e.settled(e.apply(crew).Runs[0]); c.Status.Phase != kinds.PhaseFailed || !strings.Contains(c.Status.Error.Message, "maxLength") {
				t.Errorf("converge = %s %+v, want Failed that says what is wrong", c.Status.Phase, c.Status.Error)
			}
			e.failsToRender(crew, "maxLength")
			// One that is not sent, or not changed, holds up no apply.
			e.apply(e.object("Db", "other", `{}`))
			e.converge(e.object("Crew", "shop", `{"email": "five5"}`))
			if app, _ := e.child("App", "app"); app.Effective["host"] != "five5" || e.childInvokes("App", "app") != 1 {
				t.Errorf("app = %v, invoked %d times; want it once with five5", app.Effective, e.childInvokes("App", "app"))
			}
		})
	}
}

func TestDataSeesTheOtherDataThatTheSameConvergeStores(t *testing.T) {
	t.Parallel()
	files := ringFiles()
	files["pkgs/svc/defs/card.yaml"] = composedKind("Card", "cards", "email: { type: string }",
		"    - { id: holder, template: { apiVersion: svc.example.com/v1, kind: Person, spec: { email: \"${self.metadata.uid}\" } } }\n")
	files["pkgs/svc/defs/crew.yaml"] = composedKind("Crew", "crews", "size: { type: integer }",
		"    - { id: a, template: { apiVersion: svc.example.com/v1, kind: Person, spec: { peer: \"person/${self.metadata.name}-card-holder\" } } }\n"+
			"    - { id: card, template: { apiVersion: svc.example.com/v1, kind: Card, spec: { email: x } } }\n"+
			"    - { id: db, template: { apiVersion: svc.example.com/v1, kind: Db, spec: { size: \"${self.spec.size}\" } } }\n")
	e := newLifecycleEnvWith(t, files)
	e.converge(e.object("Crew", "shop", `{"size": 1}`))
	card, _ := e.child("Card", "card")
	holder, _ := e.child("Person", "card-holder")
	if holder.Effective["email"] != card.Object.Metadata.UID {
		t.Errorf("holder = %v, want the UID of its Card, %s", holder.Effective, card.Object.Metadata.UID)
	}
	a, _ := e.child("Person", "a")
	if refs, _ := a.Rendered["refs"].([]any); len(refs) != 1 || refs[0].(map[string]any)["uid"] != holder.Object.Metadata.UID || !render.ConditionTrue(a.Object, render.ConditionReady) {
		t.Errorf("a refers to %v and is %v, want holder as it is stored, and Ready", a.Rendered["refs"], a.Object.Status["conditions"])
	}
	if !render.ConditionTrue(card.Object, render.ConditionReady) {
		t.Errorf("status of card = %v, want it Ready", card.Object.Status)
	}
}
