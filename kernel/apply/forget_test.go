package apply_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/run"
)

// holding returns obj with the label that makes its delete ask for an approval.
func holding(obj object.Object) object.Object {
	obj.Metadata.Labels = map[string]string{"hold": "yes"}
	return obj
}

// deletes asks for the delete of objs, checks that it makes runs Runs, and
// returns them.
func (e *lcEnv) deletes(runs int, objs ...object.Object) []string {
	e.t.Helper()
	res, err := e.delete(objs...)
	if err != nil {
		e.t.Fatal(err)
	}
	if len(res.Runs) != runs {
		e.t.Fatalf("delete = %+v with the Runs %v, want %d", res.Changes, res.Runs, runs)
	}
	return res.Runs
}

// waitsFor checks that obj is there and marked to be deleted with one of runs, or
// with none that it is there without a mark.
func (e *lcEnv) waitsFor(obj object.Object, runs ...string) {
	e.t.Helper()
	rec, ok := e.lookup(obj)
	mark, marked := rec.Object.Status["deletionRequested"].(string)
	if !ok || marked != (len(runs) > 0) || marked && !slices.Contains(runs, mark) {
		e.t.Errorf("%s %s: there %v, deletionRequested %q; want it there with one of %v", obj.Kind, obj.Metadata.Name, ok, mark, runs)
	}
}

// gone checks that none of objs is there.
func (e *lcEnv) gone(objs ...object.Object) {
	e.t.Helper()
	for _, obj := range objs {
		if rec, ok := e.lookup(obj); ok {
			e.t.Errorf("%s %s is still there: %v", obj.Kind, obj.Metadata.Name, rec.Object.Status)
		}
	}
}

func (e *lcEnv) succeeded(name string) {
	e.t.Helper()
	if c := e.settled(name); c.Status.Phase != kinds.PhaseSucceeded {
		e.t.Fatalf("run %s = %s %+v, want Succeeded", name, c.Status.Phase, c.Status.Error)
	}
}

func (e *lcEnv) reject(name string) {
	e.t.Helper()
	e.awaiting(name)
	if err := e.answer(name, kinds.AnswerReject); err != nil {
		e.t.Fatal(err)
	}
	if c := e.settled(name); c.Status.Phase != kinds.PhaseDenied {
		e.t.Fatalf("run %s = %s, want Denied", name, c.Status.Phase)
	}
}

// stepsApart are callingFiles with a delete of the Flow, and the kind Step, with
// the lines lifecycle, in a Package of its own.
func stepsApart(lifecycle string) map[string]string {
	files := callingFiles(lifecycle, hasDelete)
	files["up1x.yaml"] = strings.Replace(files["up1x.yaml"], "[./pkgs/svc]", "[./pkgs/svc, ./pkgs/steps]", 1)
	files["pkgs/svc/up1x-package.yaml"] = strings.Replace(files["pkgs/svc/up1x-package.yaml"], ", Step]", "]", 1)
	files["pkgs/steps/up1x-package.yaml"] = "package: { name: steps, version: 1.0.0 }\n" +
		"plugin: { type: exec, entry: bin/plugin, protocol: \"1\", roles: { kinds: [Step], actions: true } }\ndefinitions: [\"defs/*.yaml\"]\n"
	files["pkgs/steps/defs/step.yaml"] = strings.NewReplacer("steps.svc.example.com", "steps.ops.example.com", "group: svc.example.com", "group: ops.example.com", "plugin: svc", "plugin: steps").Replace(files["pkgs/svc/defs/step.yaml"])
	files["pkgs/steps/bin/plugin"] = "#!/bin/sh\n"
	delete(files, "pkgs/svc/defs/step.yaml")
	return files
}

// heldCrew is callingEnv whose Flow has a delete and whose Crew shop asks for an approval of its delete, which
// has been asked for with that of the Step migrate that its Flow calls.
func heldCrew(t *testing.T) (e *lcEnv, shop, migrate object.Object, name string) {
	t.Helper()
	e, crew, migrate := callingEnvOn(t, stepsApart(""), "ops.example.com/Step", `{}`, "")
	shop = holding(crew("2"))
	e.converge(shop)
	res, err := e.delete(migrate, shop)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(res.Changes, func(ch apply.Change) bool { return ch.Target.Name == "migrate" })
	if len(res.Runs) != 1 || i < 0 || res.Changes[i].Op != apply.OpDelete || res.Changes[i].Prune != nil || len(res.Changes[i].Warnings) != 2 {
		t.Fatalf("delete = %+v with the Runs %v, want the Run of the Crew alone, and warnings on the Step", res.Changes, res.Runs)
	}
	e.awaiting(res.Runs[0])
	e.waitsFor(migrate, res.Runs[0])
	return e, shop, migrate, res.Runs[0]
}

func TestWhatACompositionCallsIsForgottenOnlyAfterItsDelete(t *testing.T) {
	t.Parallel()
	e, shop, migrate, name := heldCrew(t)
	// The Flow finds the Step, and may run it.
	if _, err := e.tryRequest(migrate, "run"); err != nil {
		t.Errorf("a Run on the Step while the Crew is there: %v", err)
	}
	e.approve(name)
	e.succeeded(name)
	e.gone(shop, migrate)
}

func TestARejectedDeleteKeepsWhatItsObjectCalls(t *testing.T) {
	t.Parallel()
	e, shop, migrate, name := heldCrew(t)
	e.reject(name)
	e.waitsFor(shop)
	e.waitsFor(migrate)
}

func TestDeclaringAgainWhatWaitsToBeForgottenKeepsIt(t *testing.T) {
	t.Parallel()
	e, shop, migrate, name := heldCrew(t)
	e.apply(migrate)
	e.waitsFor(migrate)
	e.approve(name)
	e.succeeded(name)
	e.gone(shop)
	e.waitsFor(migrate)
}

func TestAnObjectThatGetsADeleteWhileItWaitsIsNotForgotten(t *testing.T) {
	t.Parallel()
	for name, again := range map[string]bool{"when its delete is asked for again": true, "when it is not": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, shop, migrate, name := heldCrew(t)
			step, _ := e.lookup(migrate)
			// The kernel that goes on has a version of the Package of the Step whose
			// Step has a delete.
			e.stop()
			e, _ = newEnvOn(t, e.store, stepsApart(hasDelete), nil)
			var own string
			if again {
				res, err := e.delete(migrate, shop)
				if err != nil {
					t.Fatal(err)
				}
				for _, ch := range res.Changes {
					if ch.Prune == nil {
						t.Fatalf("change of %s = %+v, want a Run", ch.Target.Name, ch)
					}
					if ch.Target.Name == "migrate" {
						own = ch.Prune.Name
					}
				}
				if own == name {
					t.Fatalf("the Step is deleted by %s, the Run of the Crew", own)
				}
				e.waitsFor(migrate, own)
			}
			e.approve(name)
			e.succeeded(name)
			e.gone(shop)
			if again {
				e.succeeded(own)
				e.gone(migrate)
			} else {
				e.waitsFor(migrate)
				// It is deleted once that is asked for.
				own = e.deletes(1, migrate)[0]
				e.succeeded(own)
				e.gone(migrate)
			}
			if n := len(e.runsOf(step.Object.Metadata.UID, run.LifecycleDelete)); n != 1 {
				t.Errorf("%d Runs deleted the Step, want 1", n)
			}
		})
	}
}

// readers are the Person first, the Person mid that reads it, and an App of each
// of names that reads mid and asks for an approval of its delete, all converged.
func (e *lcEnv) readers(names ...string) (people, apps []object.Object) {
	e.t.Helper()
	first, mid, solo := e.chain(`{"email": "first@example.com"}`)
	for _, name := range names {
		app := holding(solo)
		app.Metadata.Name = name
		apps = append(apps, app)
	}
	res := e.apply(append([]object.Object{first, mid}, apps...)...)
	for _, name := range res.Runs {
		e.succeeded(name)
	}
	return []object.Object{first, mid}, apps
}

func TestDataIsForgottenOnceEachObjectThatReadsItIsDeleted(t *testing.T) {
	t.Parallel()
	for name, last := range map[string]bool{"all deleted": true, "one kept": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newLifecycleEnv(t)
			people, apps := e.readers("a", "b")
			runs := e.deletes(2, append(slices.Clone(people), apps...)...)
			for _, p := range people {
				e.waitsFor(p, runs...)
			}
			e.approve(runs[1])
			e.succeeded(runs[1])
			for _, p := range people {
				e.waitsFor(p, runs[0])
			}
			if last {
				e.approve(runs[0])
				e.succeeded(runs[0])
				e.gone(append(people, apps...)...)
				return
			}
			e.reject(runs[0])
			for _, p := range people {
				e.waitsFor(p)
			}
		})
	}
}

func TestDataIsForgottenByTheKernelAfterTheOneThatWasAskedTo(t *testing.T) {
	t.Parallel()
	e, stop := newStoppableEnv(t, svcFiles(), nil)
	people, apps := e.readers("a")
	name := e.deletes(1, append(slices.Clone(people), apps...)...)[0]
	e.awaiting(name)
	stop()
	e.restart()
	for _, p := range people {
		e.waitsFor(p, name)
	}
	e.approve(name)
	e.succeeded(name)
	e.gone(append(people, apps...)...)
}

func TestADeleteWaitsForWhatIsForgottenAfterAnother(t *testing.T) {
	t.Parallel()
	for name, reject := range map[string]bool{"deleted": false, "kept": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newLifecycleEnv(t)
			db := e.object("Db", "main", `{"test": {"do": "status", "status": {"outputs": {"host": "db.local"}}}}`)
			person := e.object("Person", "p", `{"email": "${refs['db/main'].status.outputs.host}"}`)
			app := holding(e.object("App", "web", `{"host": "${refs['person/p'].status.outputs.email}"}`))
			e.converge(db)
			e.converge(person, app)
			runs := e.deletes(2, db, person, app)
			e.awaiting(runs[0])
			if s := run.StateOf(e.run(runs[1]).Status); s.Condition != run.WaitingForRefs {
				t.Errorf("the delete of the Db is %+v while the Person waits, want WaitingForRefs", s)
			}
			if reject {
				e.reject(runs[0])
				if c := e.settled(runs[1]); c.Status.Phase != kinds.PhaseFailed || c.Status.Error.Reason != run.ReasonRefsFailed {
					t.Errorf("the delete of the Db = %s %+v, want RefsFailed", c.Status.Phase, c.Status.Error)
				}
				e.waitsFor(person)
				return
			}
			e.approve(runs[0])
			e.succeeded(runs[0])
			e.succeeded(runs[1])
			e.gone(db, person, app)
		})
	}
}

func TestASecretStaysUntilWhatUsesItIsDeleted(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnv(t)
	secret := kerneltest.Object(t, e.cat, "up1x.dev/Secret", "api", `{"source": "store"}`)
	secret.Metadata.UID = ""
	app := holding(e.object("App", "web", `{"token": {"secret": "api", "key": "token"}}`))
	if _, err := e.try(apply.Request{Objects: []object.Object{secret, app}, SaveOnly: true}); err != nil {
		t.Fatal(err)
	}
	name := e.deletes(1, secret, app)[0]
	e.awaiting(name)
	e.waitsFor(secret, name)
	e.reject(name)
	e.waitsFor(secret)
}

func TestAPrunePutsWhatARejectedOneRefersToOffToo(t *testing.T) {
	const web = "---\napiVersion: svc.example.com/v1\nkind: App\nmetadata: { name: web, labels: { hold: \"yes\" } }\nspec: { host: \"${refs['person/mid'].status.outputs.email}\" }\n"
	person := func(name, email string) string {
		return "---\napiVersion: svc.example.com/v1\nkind: Person\nmetadata: { name: " + name + " }\nspec: { email: \"" + email + "\" }\n"
	}
	files := svcFiles()
	without := files["up1x.yaml"]
	files["up1x.yaml"] += web + person("mid", "${refs['person/first'].status.outputs.email}") + person("first", "first@example.com")
	e := newWorkspace(t, files)
	e.trust()
	res := e.applied(nil)
	x := &runner{t: t, store: e.store, executor: startExecutor(t, e.store, e.current.Load, "svc", svcKinds, svcActions)}
	x.executor.Submit(res.Runs[0])
	x.settled(res.Runs[0])

	e.write("up1x.yaml", without)
	res = e.applied(x)
	if len(res.Runs) != 1 || len(res.Prune) != 3 {
		t.Fatalf("apply = %+v with the Runs %v, want three prunes, one with a Run", res.Prune, res.Runs)
	}
	x.awaiting(res.Runs[0])
	// Nothing changes while it waits.
	if again := e.applied(x); !slices.Equal(again.Runs, res.Runs) || again.Changes[0].Prune.Name != res.Runs[0] {
		t.Errorf("apply while the prune waits = %+v, want the same prunes", again.Changes)
	}
	if err := x.answer(res.Runs[0], kinds.AnswerReject); err != nil {
		t.Fatal(err)
	}
	x.settled(res.Runs[0])

	// The rejected prune is not proposed again, and neither are those of what the
	// App still refers to.
	res = e.applied(x)
	var held []string
	for _, h := range res.Held {
		held = append(held, h.Target.Name+" "+h.Condition)
	}
	if slices.Sort(held); !slices.Equal(held, []string{"first PruneRejected", "mid PruneRejected", "web PruneRejected"}) || len(res.Runs) != 0 {
		t.Errorf("held = %v with the Runs %v, want all three held", held, res.Runs)
	}
	res = e.apply(apply.WorkspaceRequest{RetryPrune: true})
	x.executor.Submit(res.Runs[0])
	x.approve(res.Runs[0])
	x.settled(res.Runs[0])
	if keys := strings.Join(e.keys(), " "); strings.Contains(keys, "Person/") || strings.Contains(keys, "App/") {
		t.Errorf("store = %s, want neither the App nor a Person", keys)
	}
}

// calledFiles are callingFiles whose root files declare the Crew shop, with the
// labels labels, and the Step migrate, and more, and those without both.
func calledFiles(labels, more string) (files map[string]string, without string) {
	files = callingFiles("", hasDelete)
	without = files["up1x.yaml"]
	files["up1x.yaml"] += "---\napiVersion: svc.example.com/v1\nkind: Crew\nmetadata: { name: shop, labels: { " + labels + " } }\nspec: { size: 1 }\n" +
		"---\napiVersion: svc.example.com/v1\nkind: Step\nmetadata: { name: migrate }\nspec: {}\n" + more
	return files, without
}

// calledWorkspace applies files, of calledFiles, until the Crew shop has converged,
// and has its Flow call the Step migrate.
func calledWorkspace(t *testing.T, files map[string]string) (*wsEnv, *runner) {
	t.Helper()
	e := newWorkspace(t, files)
	e.trust()
	res := e.applied(nil)
	x := &runner{t: t, store: e.store, executor: startExecutor(t, e.store, e.current.Load, "svc", svcKinds, svcActions)}
	for _, name := range res.Runs {
		x.executor.Submit(name)
		if c := x.settled(name); c.Status.Phase != kinds.PhaseSucceeded {
			t.Fatalf("converge = %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
		}
	}
	step := object.Object{APIVersion: svcAPI, Kind: "Step", Metadata: object.Meta{Name: "migrate"}}
	nameCall(t, e.store, step)
	// As the Crew renders with that.
	shop, err := e.record(svcAPI, "Crew", "shop")
	if err != nil {
		t.Fatal(err)
	}
	shop.Calls = []object.Key{step.Key()}
	e.update(shop)
	return e, x
}

// heldBy returns what res holds, sorted, each as its name, its condition and the
// Policy that denies it.
func heldBy(res *apply.WorkspaceResult) []string {
	var out []string
	for _, h := range res.Held {
		out = append(out, strings.TrimSpace(h.Target.Name+" "+h.Condition+" "+h.Policy))
	}
	slices.Sort(out)
	return out
}

func TestARejectedPruneHoldsWhatItsObjectCallsAndNothingElse(t *testing.T) {
	const others = "---\napiVersion: svc.example.com/v1\nkind: Person\nmetadata: { name: alone }\nspec: { email: a@example.com }\n" +
		"---\napiVersion: svc.example.com/v1\nkind: Db\nmetadata: { name: spare }\nspec: { size: 1 }\n"
	files, without := calledFiles(`hold: "yes"`, others)
	e, x := calledWorkspace(t, files)
	e.write("up1x.yaml", without+others)
	res := e.applied(x)
	if len(res.Runs) != 1 || len(res.Prune) != 2 {
		t.Fatalf("apply = %+v with the Runs %v, want two prunes, one with a Run", res.Prune, res.Runs)
	}
	x.awaiting(res.Runs[0])
	if err := x.answer(res.Runs[0], kinds.AnswerReject); err != nil {
		t.Fatal(err)
	}
	x.settled(res.Runs[0])

	// What the Crew does not call goes in the same apply.
	e.write("up1x.yaml", without)
	res = e.applied(x)
	if got := heldBy(res); !slices.Equal(got, []string{"migrate PruneRejected", "shop PruneRejected"}) {
		t.Errorf("held = %v, want the Crew and the Step", got)
	}
	if len(res.Runs) != 1 {
		t.Fatalf("Runs = %v, want the prune of the Db spare", res.Runs)
	}
	if c := x.settled(res.Runs[0]); c.Spec.Target.Name != "spare" || c.Status.Phase != kinds.PhaseSucceeded {
		t.Errorf("prune of %s = %s, want that of the Db spare to succeed", c.Spec.Target.Name, c.Status.Phase)
	}
	if keys := e.keys(); slices.Contains(keys, "Person/alone") || slices.Contains(keys, "Db/spare") || !slices.Contains(keys, "Crew/shop") || !slices.Contains(keys, "Step/migrate") {
		t.Errorf("store = %v, want the Crew and the Step kept, and the others gone", keys)
	}

	res = e.apply(apply.WorkspaceRequest{RetryPrune: true})
	if len(res.Runs) != 1 || len(res.Held) != 0 {
		t.Fatalf("Runs = %v, held %v; want the prune of the Crew proposed again", res.Runs, res.Held)
	}
	x.executor.Submit(res.Runs[0])
	x.approve(res.Runs[0])
	x.settled(res.Runs[0])
	if keys := e.keys(); slices.Contains(keys, "Crew/shop") || slices.Contains(keys, "Step/migrate") {
		t.Errorf("store = %v, want neither the Crew nor the Step", keys)
	}
}

func TestADeniedPruneHoldsWhatItsObjectCallsUntilNoPolicyDeniesIt(t *testing.T) {
	deny := func(match string) string {
		return "---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: keep-crews }\nspec: { match: { kinds: [svc.example.com/Crew]" + match + " }, decision: deny, message: kept }\n"
	}
	for name, tt := range map[string]struct{ labels, deny, policy string }{
		"of the Crew":              {`team: a`, deny(""), "keep-crews"},
		"of an action that writes": {`team: a`, deny(", traits: { effect: [write] }"), "keep-crews"},
		// svcFiles deny the delete of a Db labelled so, as the one in the Crew is.
		"of its child": {`keep: "yes"`, "", "keep-dbs"},
	} {
		t.Run(name, func(t *testing.T) {
			files, without := calledFiles(tt.labels, "")
			e, x := calledWorkspace(t, files)
			e.write("up1x.yaml", without+tt.deny)
			res := e.applied(x)
			if len(res.Runs) != 1 {
				t.Fatalf("Runs = %v, want the prune of the Crew", res.Runs)
			}
			if c := x.settled(res.Runs[0]); c.Status.Phase != kinds.PhaseDenied {
				t.Fatalf("prune = %s, want Denied", c.Status.Phase)
			}
			for range 2 {
				res = e.applied(x)
				if got := heldBy(res); !slices.Equal(got, []string{"migrate PruneDenied " + tt.policy, "shop PruneDenied " + tt.policy}) || len(res.Runs) != 0 {
					t.Errorf("held = %v with the Runs %v, want the Crew and the Step, and no Run", got, res.Runs)
				}
			}
			e.write("up1x.yaml", strings.Replace(without, `labels: { keep: "yes" }`, `labels: { keep: never }`, 1))
			res = e.applied(x)
			if len(res.Runs) != 1 || len(res.Held) != 0 || len(res.Prune) != 2 {
				t.Fatalf("apply = %+v with the Runs %v, held %v; want both proposed", res.Prune, res.Runs, res.Held)
			}
			if c := x.settled(res.Runs[0]); c.Status.Phase != kinds.PhaseSucceeded {
				t.Fatalf("prune = %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
			}
			if keys := e.keys(); slices.Contains(keys, "Crew/shop") || slices.Contains(keys, "Step/migrate") {
				t.Errorf("store = %v, want neither the Crew nor the Step", keys)
			}
		})
	}
}

func TestAPackageToRemoveTellsNothingAsGoneThatWaits(t *testing.T) {
	e := takenOut(t, "apiVersion: svc.example.com/v1\nkind: App\nmetadata: { name: web }\nspec: { host: \"${refs['person/p'].status.outputs.email}\" }\n"+
		"---\napiVersion: svc.example.com/v1\nkind: Person\nmetadata: { name: p }\nspec: { email: p@example.com }\n")
	_, err := e.try(apply.WorkspaceRequest{})
	ae := refused(t, err, apply.ReasonPackageInUse)
	d, _ := ae.Details.(apply.InUseDetails)
	if len(d.Runs) != 1 || strings.Contains(ae.Message, "already gone") {
		t.Fatalf("error = %v with %+v, want one Run, and nothing told as gone", err, ae.Details)
	}
	x := &runner{t: t, store: e.store, executor: startExecutor(t, e.store, func() *apply.Installed { return e.ws.Current }, "svc", svcKinds, svcActions)}
	x.settled(d.Runs[0])
	e.apply(apply.WorkspaceRequest{})
	if keys := e.keys(); !slices.Equal(keys, []string{"Project/shop"}) {
		t.Errorf("store = %v, want the Project alone", keys)
	}
}
