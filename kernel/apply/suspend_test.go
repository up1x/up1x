package apply_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
)

// newSuspendEnv is newLifecycleEnv whose Dbs and Apps have suspend, and stop,
// which writes it through the API as up1x stop does, or takes it back.
func newSuspendEnv(t *testing.T) (e *lcEnv, stop func(obj object.Object, on bool) *apply.Result) {
	t.Helper()
	files := svcFiles()
	for _, f := range []string{"pkgs/svc/defs/db.yaml", "pkgs/svc/defs/app.yaml"} {
		files[f] = strings.Replace(files[f], "            size:", "            suspend: { type: boolean, default: false }\n            size:", 1)
	}
	e = newLifecycleEnvWith(t, files)
	return e, func(obj object.Object, on bool) *apply.Result {
		t.Helper()
		spec := "{}"
		if on {
			spec = `{"suspend": true}`
		}
		res, err := e.try(apply.Request{Objects: []object.Object{e.object(obj.Kind, obj.Metadata.Name, spec)}, FieldManager: "suspend"})
		if err != nil {
			t.Fatalf("stop %v: %v", on, err)
		}
		for _, name := range res.Runs {
			e.settled(name)
		}
		return res
	}
}

func TestAnApplyOfTheFilesTakesBackASuspendOfTheAPI(t *testing.T) {
	t.Parallel()
	e, stop := newSuspendEnv(t)
	db, own := e.object("Db", "main", `{"size": 1}`), e.object("Db", "own", `{"size": 1}`)
	e.settled(e.apply(db).Runs[0])
	for obj, spec := range map[string]string{"main": `{"test": {"a": 1}}`, "own": `{"size": 1}`} {
		res, err := e.try(apply.Request{Objects: []object.Object{e.object("Db", obj, spec)}, FieldManager: "cli"})
		if err != nil {
			t.Fatal(err)
		}
		e.settled(res.Runs[0])
	}
	stop(db, true)
	stop(own, true)
	suspend := func(obj object.Object) any {
		t.Helper()
		rec, _ := e.lookup(obj)
		return rec.Effective["suspend"]
	}
	converges := len(e.runs(db, run.LifecycleConverge))

	if res, err := e.try(apply.Request{Objects: []object.Object{db}, SaveOnly: true}); err != nil || res.Changes[0].Started || suspend(db) != true {
		t.Errorf("save only = %+v (%v), suspend %v; want it left stopped", res, err, suspend(db))
	}
	dry, err := e.try(apply.Request{Objects: []object.Object{db}, DryRun: true})
	if err != nil || !dry.Changes[0].Started || dry.Changes[0].Converge == nil || suspend(db) != true {
		t.Errorf("dry run = %+v (%v), suspend %v; want it told to start, and left stopped", dry, err, suspend(db))
	}

	res := e.apply(db)
	if !res.Changes[0].Started || len(res.Runs) != 1 {
		t.Fatalf("apply = %+v, want it started with one Run", res)
	}
	e.settled(res.Runs[0])
	rec, _ := e.lookup(db)
	if suspend(db) != false || len(e.runs(db, run.LifecycleConverge)) != converges+1 {
		t.Errorf("after the apply: suspend %v, %d converges; want false and one more than %d", suspend(db), len(e.runs(db, run.LifecycleConverge)), converges)
	}
	if diff := cmp.Diff(map[string]string{"size": render.FieldManagerRootFiles, "test": "cli"}, rec.Owners.Spec); diff != "" {
		t.Errorf("owners (-want +got):\n%s", diff)
	}
	if again := e.apply(db); again.Changes[0].Op != apply.OpNone || again.Changes[0].Started || len(again.Runs) != 0 {
		t.Errorf("apply again = %+v, want nothing", again.Changes[0])
	}
	// What only the API declares stays as it is.
	if suspend(own) != true {
		t.Error("an object that no file declares was started")
	}

	// So do the built-in objects of a Package.
	builtIn := e.object("Db", "built-in", `{"size": 1}`)
	of := apply.Request{Objects: []object.Object{builtIn}, FieldManager: "package/svc"}
	if res, err = e.try(of); err != nil {
		t.Fatal(err)
	}
	e.settled(res.Runs[0])
	stop(builtIn, true)
	if res, err := e.try(of); err != nil || !res.Changes[0].Started || suspend(builtIn) != false {
		t.Errorf("apply of the Package = %+v (%v), suspend %v; want it started", res, err, suspend(builtIn))
	}
}

func TestASuspendOfTheFilesStaysAndIsTheirsToChange(t *testing.T) {
	t.Parallel()
	e, stop := newSuspendEnv(t)
	db := e.object("Db", "main", `{"size": 1, "suspend": true}`)
	e.settled(e.apply(db).Runs[0])
	if res := e.apply(db); res.Changes[0].Op != apply.OpNone || res.Changes[0].Started {
		t.Errorf("apply again = %+v, want nothing", res.Changes[0])
	}
	_, err := e.try(apply.Request{Objects: []object.Object{e.object("Db", "main", `{"suspend": false}`)}, FieldManager: "suspend"})
	ae := refused(t, err, apply.ReasonFieldConflict)
	if d, _ := ae.Details.(apply.ConflictDetails); len(d.Conflicts) != 1 || d.Conflicts[0].Field != "/spec/suspend" || d.Conflicts[0].Owner != render.FieldManagerRootFiles {
		t.Errorf("details = %+v, want the conflict of /spec/suspend with the files", ae.Details)
	}

	// The files that come to say so take over what the API wrote.
	db = e.object("Db", "main", `{"size": 1}`)
	e.settled(e.apply(db).Runs[0])
	stop(db, true)
	db = e.object("Db", "main", `{"size": 1, "suspend": true}`)
	if res := e.apply(db); res.Changes[0].Started || len(res.Runs) != 0 {
		t.Errorf("apply = %+v, want it left stopped", res.Changes[0])
	}
	if rec, _ := e.lookup(db); rec.Owners.Spec["suspend"] != render.FieldManagerRootFiles {
		t.Errorf("owners = %v, want suspend of the files", rec.Owners.Spec)
	}
}

func TestARenderingAgainForAReferenceStartsNothing(t *testing.T) {
	t.Parallel()
	e, stop := newSuspendEnv(t)
	db, app := e.object("Db", "main", givesHost), e.object("App", "solo", readsHost)
	for _, name := range e.apply(db, app).Runs {
		e.settled(name)
	}
	for _, c := range e.runs(app, run.LifecycleConverge) {
		e.settled(c.Record.Object.Metadata.Name)
	}
	stop(app, true)
	made := e.outputs(db, map[string]any{"host": "other.example.com"})
	if len(made) != 1 {
		t.Fatalf("runs = %v, want the converge of the App", made)
	}
	e.settled(made[0])
	if rec, _ := e.lookup(app); rec.Effective["suspend"] != true || rec.Effective["host"] != "other.example.com" {
		t.Errorf("spec = %v, want it stopped still, with the new host for when it goes on", rec.Effective)
	}
	if res := e.apply(db, app); !res.Changes[1].Started || len(res.Runs) != 1 {
		t.Errorf("apply = %+v, want the App started", res.Changes)
	}
}

func TestAStoppedObjectThatDoesNotRenderHoldsUpNoApply(t *testing.T) {
	t.Parallel()
	e, stop := newSuspendEnv(t)
	db, app := e.object("Db", "main", givesHost), e.object("App", "solo", readsHost)
	for _, name := range e.apply(db, app).Runs {
		e.settled(name)
	}
	stop(app, true)
	e.outputs(db, map[string]any{"host": []any{"db.local"}})
	e.failsToRender(app, "/spec/host")
	res, err := e.try(apply.Request{Objects: []object.Object{db, app}})
	if err != nil || len(res.Changes[1].Warnings) != 1 {
		t.Errorf("apply = %+v (%v), want a warning alone", res, err)
	}
}

func TestARevertToAStoppedRevisionStopsAgain(t *testing.T) {
	t.Parallel()
	e, stop := newSuspendEnv(t)
	db := e.object("Db", "main", `{"size": 1}`)
	e.settled(e.apply(db).Runs[0])
	stop(db, true)
	e.settled(e.apply(db).Runs[0])
	revs, err := e.store.Revisions(t.Context(), db.Key())
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(revs, func(r store.Revision) bool { return r.Spec["suspend"] == true })
	if i < 0 {
		t.Fatalf("revisions = %+v, want the stopped one", revs)
	}
	_, err = e.applier.Revert(t.Context(), apply.RevertRequest{Target: db.Key(), Revision: revs[i].Number, Principal: upik, Surface: "cli"})
	if rec, _ := e.lookup(db); err != nil || rec.Object.Spec["suspend"] != true || rec.Owners.Spec["suspend"] != "cli" {
		t.Errorf("revert = %v, spec %v owned by %v; want it stopped by cli", err, rec.Object.Spec, rec.Owners.Spec)
	}
}

func TestADeleteDoesOnlyWhatTheDryRunSaid(t *testing.T) {
	t.Parallel()
	files := svcFiles()
	const file = "pkgs/svc/defs/db.yaml"
	files[file] = strings.Replace(files[file], "    - name: down\n", "    - name: down\n      traitsWhen: [{ when: \"has(self.spec.size) && self.spec.size > 5\", set: { reversibility: irreversible } }]\n", 1)
	// Nothing asks before a delete.
	files["up1x.yaml"] += "---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: free }\nspec: { match: { kinds: [svc.example.com/Db], actions: [down] }, decision: allow }\n"
	for name, change := range map[string]func(e *lcEnv, db object.Object){
		"nothing": nil,
		"another object of its name": func(e *lcEnv, db object.Object) {
			res, err := e.delete(db)
			if err != nil {
				t.Fatal(err)
			}
			e.settled(res.Runs[0])
			e.settled(e.apply(db).Runs[0])
		},
		"heavier traits": func(e *lcEnv, _ object.Object) {
			e.settled(e.apply(e.object("Db", "main", `{"size": 9}`)).Runs[0])
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newLifecycleEnvWith(t, files)
			db, person := e.object("Db", "main", `{"size": 1}`), e.object("Person", "p", `{"email": "a@example.com"}`)
			e.settled(e.apply(db, person).Runs[0])
			req := apply.DeleteRequest{Principal: upik, Surface: "cli", DryRun: true}
			for _, o := range []object.Object{person, db} {
				req.Targets = append(req.Targets, render.ObjectRef{APIVersion: o.APIVersion, Kind: o.Kind, Name: o.Metadata.Name})
			}
			dry, err := e.applier.Delete(t.Context(), req)
			if err != nil || dry.Digest == "" {
				t.Fatalf("dry run = %+v, %v; want a digest", dry, err)
			}
			if change != nil {
				change(e, db)
			}
			rec, _ := e.lookup(db)
			runs := len(e.runsOf(rec.Object.Metadata.UID, run.LifecycleDelete))
			req.DryRun, req.Expect = false, dry.Digest
			res, err := e.applier.Delete(t.Context(), req)
			_, there := e.lookup(person)
			if change == nil {
				if err != nil || len(res.Runs) != 1 || there || res.Digest != dry.Digest {
					t.Fatalf("delete = %+v, %v, the Person there %v; want what the dry run said", res, err, there)
				}
				e.submit(res.Runs)
				e.settled(res.Runs[0])
				return
			}
			refused(t, err, apply.ReasonDiffChanged)
			if n := len(e.runsOf(rec.Object.Metadata.UID, run.LifecycleDelete)); n != runs || !there {
				t.Errorf("%d Runs of the delete, the Person there %v; want nothing deleted", n-runs, there)
			}
		})
	}
}

func TestAStopDoesNotWaitForWhatTheObjectRefersTo(t *testing.T) {
	t.Parallel()
	e, stop := newSuspendEnv(t)
	db, app := e.object("Db", "main", `{"size": 1}`), e.object("App", "web", `{"db": "db/main"}`)
	for _, name := range e.apply(db, app).Runs {
		e.settled(name)
	}
	broken := e.object("Db", "main", `{"size": 2, "test": {"do": "fail", "reason": "Broken", "code": -32603}}`)
	if c := e.settled(e.apply(broken).Runs[0]); c.Status.Phase != kinds.PhaseFailed {
		t.Fatalf("converge of the Db = %s, want Failed", c.Status.Phase)
	}
	res := stop(app, true)
	if len(res.Runs) != 1 {
		t.Fatalf("stop made the Runs %v, want one", res.Runs)
	}
	if c := e.settled(res.Runs[0]); c.Status.Phase != kinds.PhaseSucceeded {
		t.Errorf("the stop = %s (%+v), want Succeeded though its Db is broken", c.Status.Phase, c.Status.Error)
	}
	// What goes on needs it as ever.
	res = stop(app, false)
	if c := e.settled(res.Runs[0]); c.Status.Phase != kinds.PhaseFailed || c.Status.Error.Reason != "RefsFailed" {
		t.Errorf("the start = %s (%+v), want RefsFailed", c.Status.Phase, c.Status.Error)
	}
}
