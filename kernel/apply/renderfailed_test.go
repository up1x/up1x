package apply_test

import (
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
)

const (
	// givesHost is a Db that writes the output host as it converges.
	givesHost = `{"test": {"do": "status", "status": {"outputs": {"host": "db.local"}}}}`
	readsHost = `{"host": "${refs['db/main'].status.outputs.host}"}`
	// readsUnit is an App that reads an output that givesHost never writes.
	readsUnit = `{"host": "${refs['db/main'].status.outputs.unit}"}`
)

// writeOutputs writes the outputs of the object of key as its plugin does
// outside a Run, and returns the Runs that this made.
func writeOutputs(t *testing.T, st *store.Store, s *apply.Settler, key object.Key, outputs map[string]any) []string {
	t.Helper()
	var made []string
	if err := st.Tx(t.Context(), func(tx *store.Tx) error {
		rec, err := tx.Get(t.Context(), key)
		if err != nil {
			return err
		}
		status := maps.Clone(rec.Object.Status)
		if status == nil {
			status = map[string]any{}
		}
		status["outputs"] = outputs
		rec.Object.Status = status
		if _, err := tx.Update(t.Context(), rec, nil); err != nil {
			return err
		}
		made, err = s.OutputsChanged(t.Context(), tx, key)
		return err
	}); err != nil {
		t.Fatalf("write the outputs of %s %s: %v", key.Kind, key.Name, err)
	}
	return made
}

// outputs is writeOutputs, and hands the Runs to the Executor.
func (e *lcEnv) outputs(obj object.Object, outputs map[string]any) []string {
	e.t.Helper()
	made := writeOutputs(e.t, e.store, &apply.Settler{Catalog: e.cat, Project: e.applier.Project, Policies: e.applier.Policies}, obj.Key(), outputs)
	e.submit(made)
	return made
}

// failsToRender checks that obj has Ready=False RenderFailed with a message
// that holds why, and returns its record.
func (e *lcEnv) failsToRender(obj object.Object, why string) store.Record {
	e.t.Helper()
	rec, _ := e.lookup(obj)
	c := condition(rec, render.ConditionReady)
	if msg, _ := c["message"].(string); c["status"] != "False" || c["reason"] != render.ReasonRenderFailed || !strings.Contains(msg, why) {
		e.t.Errorf("Ready of %s %s = %v, want False RenderFailed that says %q", obj.Kind, obj.Metadata.Name, c, why)
	}
	return rec
}

func TestAReaderThatDoesNotRenderLeavesTheConvergeOfWhatItReadsSettled(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnv(t)
	db, app, other := e.object("Db", "main", givesHost), e.object("App", "solo", readsUnit), e.object("App", "other", readsHost)
	res := e.apply(db, app, other)
	if len(res.Runs) != 1 {
		t.Fatalf("runs = %v, want the converge of the Db alone", res.Runs)
	}
	c := e.settled(res.Runs[0])
	if rec, _ := e.lookup(db); c.Status.Phase != kinds.PhaseSucceeded || converged(rec) != rec.Object.Metadata.Generation {
		t.Errorf("converge of the Db = %s, convergedGeneration %d of %d; want it settled", c.Status.Phase, converged(rec), rec.Object.Metadata.Generation)
	}
	// The other reader goes on.
	runs := e.runs(other, run.LifecycleConverge)
	if len(runs) != 1 {
		t.Fatalf("%d converges of the other App, want one", len(runs))
	}
	if c := e.settled(runs[0].Record.Object.Metadata.Name); c.Status.Phase != kinds.PhaseSucceeded {
		t.Errorf("converge of the other App = %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
	}

	rec := e.failsToRender(app, "/spec/host: no such key: unit")
	if n := len(e.runs(app, run.LifecycleConverge)); n != 0 || e.invoked(rec) != 0 {
		t.Errorf("%d converges of the App, invoked %d times; want none", n, e.invoked(rec))
	}
	_, err := e.tryRequest(app, "up")
	if re, ok := errors.AsType[*run.Error](err); !ok || re.Reason != render.ReasonRenderFailed || !strings.Contains(re.Message, "/spec/host") {
		t.Errorf("Run on the App = %v, want it refused with RenderFailed that names /spec/host", err)
	}

	fixed := e.apply(e.object("App", "solo", readsHost))
	if len(fixed.Runs) != 1 {
		t.Fatalf("runs once the App reads what is there = %v, want one converge", fixed.Runs)
	}
	e.settled(fixed.Runs[0])
	rec, _ = e.lookup(app)
	if c := condition(rec, render.ConditionReady); c != nil || render.Waits(rec) || e.invoked(rec) != 1 {
		t.Errorf("the App has Ready %v, waits %t, and was invoked %d times; want it converged once and nothing said of its rendering", c, render.Waits(rec), e.invoked(rec))
	}
}

func TestAnOutputThatTheSchemaOfAReaderRefusesIsKept(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnv(t)
	db, app := e.object("Db", "main", givesHost), e.object("App", "solo", readsHost)
	// Only the Db is written through the API.
	res, err := e.try(apply.Request{Objects: []object.Object{db}, FieldManager: "cli"})
	if err != nil {
		t.Fatal(err)
	}
	e.settled(res.Runs[0])
	e.converge(app)
	before, _ := e.lookup(app)

	for range 2 {
		if made := e.outputs(db, map[string]any{"host": []any{"db.local"}}); len(made) != 0 {
			t.Errorf("runs = %v, want none", made)
		}
		if rec, _ := e.lookup(db); rec.Object.Status["outputs"] == nil {
			t.Errorf("status of the Db = %v, want what its plugin wrote", rec.Object.Status)
		}
		rec := e.failsToRender(app, "/spec/host: ")
		if rec.Effective["host"] != "db.local" || rec.Object.Metadata.Generation != before.Object.Metadata.Generation {
			t.Errorf("the App has the host %v and the generation %d, want those of its last rendering", rec.Effective["host"], rec.Object.Metadata.Generation)
		}
		r, _, err := render.ReadRendered(rec)
		if err != nil || len(r.APIContribution) != 1 || r.APIContribution[0].Ref == nil || !r.Waiting {
			t.Errorf("rendered = %+v, %v; want it to wait, and to show once that the API shaped the Db", r, err)
		}
	}

	if made := e.outputs(db, map[string]any{"host": "db.elsewhere"}); len(made) != 1 {
		t.Errorf("runs once the App renders again = %v, want its converge", made)
	} else {
		e.settled(made[0])
	}
	if rec, _ := e.lookup(app); condition(rec, render.ConditionReady) != nil || rec.Effective["host"] != "db.elsewhere" {
		t.Errorf("the App has Ready %v and the host %v, want it rendered", condition(rec, render.ConditionReady), rec.Effective["host"])
	}
}

func TestAReaderThatFailsBeforeItEverRenderedShowsWritesThroughTheAPI(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnv(t)
	db, app := e.object("Db", "main", `{}`), e.object("App", "solo", readsUnit)
	if _, err := e.try(apply.Request{Objects: []object.Object{db, app}, SaveOnly: true}); err != nil {
		t.Fatal(err)
	}
	e.outputs(db, map[string]any{"host": "db.local"})
	rec, _ := e.lookup(app)
	if r, _, _ := render.ReadRendered(rec); len(r.APIContribution) != 0 {
		t.Fatalf("contribution = %+v, want none", r.APIContribution)
	}
	// A write of the Db through the API renders again the App, which did not
	// render before either.
	if _, err := e.try(apply.Request{Objects: []object.Object{e.object("Db", "main", `{"size": 2}`)}, FieldManager: "cli", SaveOnly: true}); err != nil {
		t.Fatalf("apply of the Db alone: %v, want the App not to hold it up", err)
	}
	if r, _, _ := render.ReadRendered(e.failsToRender(app, "no such key: unit")); len(r.APIContribution) != 1 || r.APIContribution[0].Ref == nil {
		t.Errorf("contribution = %+v, want that of the Db", r.APIContribution)
	}
}

func TestAnApplyThatBreaksAnObjectItDoesNotSendIsRefused(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnv(t)
	person := e.object("Person", "upik", `{"email": "upik@example.com"}`)
	app := e.object("App", "solo", `{"host": "${refs['person/upik'].status.outputs.email}"}`)
	if _, err := e.try(apply.Request{Objects: []object.Object{person, app}, SaveOnly: true}); err != nil {
		t.Fatal(err)
	}
	_, err := e.try(apply.Request{Objects: []object.Object{e.object("Person", "upik", `{}`)}})
	if ae := refused(t, err, apply.ReasonInvalidSpec); !strings.Contains(ae.Message, "App/solo: /spec/host: no such key: email") {
		t.Errorf("error = %v, want what it breaks", ae)
	}
	if rec, _ := e.lookup(person); rec.Object.Spec["email"] == nil {
		t.Error("the refused apply changed the Person")
	}
}

func TestAChildThatDoesNotRenderFailsTheConvergeOfItsParent(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, siteFiles(""))
	site := e.site(`{"dbTest": {"do": "status", "status": {"outputs": {"unit": "db.service"}}}, "webTest": {}}`, nil)
	res := e.apply(site)
	c := e.settled(res.Runs[0])
	if c.Status.Phase != kinds.PhaseFailed || !strings.Contains(c.Status.Error.Message, "child web: /spec/host: no such key: host") {
		t.Errorf("converge of the Site = %s %+v, want it Failed for its child web", c.Status.Phase, c.Status.Error)
	} else if d, _ := c.Status.Error.Details.(map[string]any); !reflect.DeepEqual(d["succeeded"], []any{"db"}) {
		t.Errorf("details = %v, want db among the calls that succeeded", d)
	}
	e.failsToRender(site, "child web: /spec/host: no such key: host")
	db, _ := e.child("Db", "db")
	if _, ok := e.child("App", "web"); ok || e.invoked(db) != 1 || converged(db) == 0 {
		t.Errorf("web written: %t, db invoked %d times and converged %d; want db converged once and no web", ok, e.invoked(db), converged(db))
	}
	// The same outputs again make nothing run; those that web reads do.
	if made := e.outputs(db.Object, map[string]any{"unit": "db.service"}); len(made) != 0 {
		t.Errorf("runs = %v, want none", made)
	}
	if n := len(e.runs(site, run.LifecycleConverge)); n != 1 {
		t.Errorf("%d converges of the Site, want one", n)
	}
	e.outputs(db.Object, map[string]any{"host": "db.local"})
	if rec, _ := e.lookup(site); render.Waits(rec) || condition(rec, render.ConditionReady)["reason"] != render.ReasonChildrenNotReady {
		t.Errorf("Ready of the Site = %v, want it to wait for its children once it renders", condition(rec, render.ConditionReady))
	}
}

func TestDeletingAReaderThatDoesNotRenderAndNeverRanForgetsIt(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnv(t)
	db, app := e.object("Db", "main", givesHost), e.object("App", "solo", readsUnit)
	e.settled(e.apply(db, app).Runs[0])
	e.failsToRender(app, "no such key: unit")
	res, err := e.delete(app)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Runs) != 0 || !slices.Equal(res.Changes[0].Warnings, []string{warnNeverRun}) {
		t.Errorf("delete = %+v, runs %v; want the App forgotten with a warning", res.Changes, res.Runs)
	}
}

// warnsOf checks that changes have one for obj that makes no Run and warns
// once that it does not render, with why.
func warnsOf(t *testing.T, changes []apply.Change, obj object.Object, why string) {
	t.Helper()
	i := slices.IndexFunc(changes, func(c apply.Change) bool { return c.Target.Key() == obj.Key() })
	if i < 0 {
		t.Fatalf("changes = %+v, want one of %s %s", changes, obj.Kind, obj.Metadata.Name)
	}
	if c := changes[i]; len(c.Diff) != 0 || c.Converge != nil || len(c.Warnings) != 1 || !strings.Contains(c.Warnings[0], "still does not render") || !strings.Contains(c.Warnings[0], why) {
		t.Errorf("change of %s %s = %+v, want no Run and a warning that says %q", obj.Kind, obj.Metadata.Name, c, why)
	}
}

func TestARepairedSourceConvergesAndThenItsUnchangedReader(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnv(t)
	app := e.object("App", "solo", readsUnit)
	e.settled(e.apply(e.object("Db", "main", givesHost), app).Runs[0])
	rec := e.failsToRender(app, "no such key: unit")
	// The plugin of the App writes over the condition; what the kernel knows
	// stays.
	rec.Object.Status = map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "True"}}}
	if err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Update(t.Context(), rec, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	db := e.object("Db", "main", `{"test": {"do": "status", "status": {"outputs": {"unit": "db.service"}}}}`)
	dry, err := e.try(apply.Request{Objects: []object.Object{db, app}, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	warnsOf(t, dry.Changes, app, "no such key: unit")
	res, err := e.try(apply.Request{Objects: []object.Object{db, app}, Expect: dry.Digest})
	if err != nil {
		t.Fatalf("the apply of what the dry run showed: %v", err)
	}
	warnsOf(t, res.Changes, app, "no such key: unit")
	if len(res.Runs) != 1 {
		t.Fatalf("runs = %v, want the converge of the Db alone", res.Runs)
	}
	if c := e.settled(res.Runs[0]); c.Status.Phase != kinds.PhaseSucceeded {
		t.Fatalf("converge of the Db = %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
	}
	runs := e.runs(app, run.LifecycleConverge)
	if len(runs) != 1 {
		t.Fatalf("%d converges of the App, want one", len(runs))
	}
	if c := e.settled(runs[0].Record.Object.Metadata.Name); c.Status.Phase != kinds.PhaseSucceeded {
		t.Errorf("converge of the App = %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
	}
	if rec, _ := e.lookup(app); condition(rec, render.ConditionReady) != nil || render.Waits(rec) || rec.Effective["host"] != "db.service" || e.invoked(rec) != 1 {
		t.Errorf("the App has Ready %v and the host %v, want it rendered and converged once", condition(rec, render.ConditionReady), rec.Effective["host"])
	}
}

func TestAChangeOfAReaderThatStillDoesNotRenderIsRefused(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnv(t)
	app := e.object("App", "solo", readsUnit)
	e.settled(e.apply(e.object("Db", "main", givesHost), app).Runs[0])
	e.failsToRender(app, "no such key: unit")

	labelled := e.object("App", "solo", readsUnit)
	labelled.Metadata.Labels = map[string]string{"tier": "web"}
	for what, changed := range map[string]object.Object{
		"its spec":   e.object("App", "solo", `{"size": 2, "host": "${refs['db/main'].status.outputs.unit}"}`),
		"its labels": labelled,
	} {
		_, err := e.try(apply.Request{Objects: []object.Object{e.object("Db", "main", `{"size": 2}`), changed}})
		if ae := refused(t, err, apply.ReasonInvalidSpec); !strings.Contains(ae.Message, "App/solo: /spec/host: no such key: unit") {
			t.Errorf("apply that changes %s = %v, want what is wrong", what, ae)
		}
	}
	if rec, _ := e.lookup(e.object("Db", "main", `{}`)); rec.Object.Spec["size"] != nil {
		t.Error("the refused apply changed the Db")
	}
}

func TestAReaderWhoseReferenceBecameAmbiguousHoldsUpNoApply(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnv(t)
	db, app := e.object("Db", "main", givesHost), e.object("App", "solo", `{"host": "${refs['main'].status.outputs.host}"}`)
	e.converge(db)
	e.converge(app)
	e.converge(e.object("App", "main", `{}`))
	e.outputs(db, map[string]any{"host": "db.elsewhere"})
	e.failsToRender(app, "objects of several kinds are named")
	warnsOf(t, e.apply(db, app).Changes, app, "objects of several kinds are named")
}

func TestAReaderThatDoesNotRenderKeepsTheFilesOfTheLatestApply(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, fileSvcFiles())
	e.files(map[string]string{"p.txt": "one"})
	db, app := e.object("Db", "main", givesHost), e.object("App", "solo", `{"page": "p.txt", "host": "${refs['db/main'].status.outputs.unit}"}`)
	e.settled(e.apply(db, app).Runs[0])
	e.failsToRender(app, "no such key: unit")
	e.files(map[string]string{"p.txt": "three"})
	e.apply(db, app)
	for _, n := range e.outputs(db, map[string]any{"unit": "db.service"}) {
		e.settled(n)
	}
	rec, _ := e.lookup(app)
	if page, _ := rec.Effective["page"].(map[string]any); page == nil || fmt.Sprint(page["size"]) != "5" {
		t.Errorf("page = %v, want the file as the second apply read it", rec.Effective["page"])
	}
}

// newFailedReader is newReader whose App web, which never ran, does not render
// with the outputs that the Db has now.
func newFailedReader(t *testing.T) (e *wsEnv, without string) {
	t.Helper()
	e, without = newReader(t)
	in := e.applied(nil).Installed
	writeOutputs(t, e.store, &apply.Settler{Catalog: in.Catalog, Project: in.Project, Policies: in.Policies},
		object.Key{APIVersion: svcAPI, Kind: "Db", Namespace: object.DefaultNamespace, Name: "db"}, map[string]any{"unit": "db.service"})
	return e, without
}

func TestAnApplyOfFilesGoesOnWithAReaderThatDoesNotRender(t *testing.T) {
	t.Parallel()
	e, without := newFailedReader(t)
	web := object.Object{APIVersion: svcAPI, Kind: "App", Metadata: object.Meta{Name: "web"}}
	person := "---\napiVersion: svc.example.com/v1\nkind: Person\nmetadata: { name: upik }\nspec: {}\n"
	e.write("up1x.yaml", without+readsDb+person)
	if got := e.check(nil); len(got) != 0 {
		t.Errorf("check = %+v, want nothing, as the apply goes on", got)
	}
	for _, req := range []apply.WorkspaceRequest{{DryRun: true}, {SaveOnly: true}, {}} {
		warnsOf(t, e.apply(req).Changes, web, "no such key: host")
	}
	if _, err := e.record(svcAPI, "Person", "upik"); err != nil {
		t.Errorf("the Person after the apply: %v", err)
	}

	// An apply that changes what is installed is still refused.
	e.write("pkgs/svc/defs/person.yaml", strings.Replace(svcFiles()["pkgs/svc/defs/person.yaml"], "email: { type: string }", "email: { type: string }, name: { type: string }", 1))
	_, err := e.try(apply.WorkspaceRequest{DryRun: true})
	if d, ok := refused(t, err, apply.ReasonInvalidSpec).Details.(apply.InvalidDetails); !ok || len(d.Objects) != 1 || d.Objects[0].Target.Name != "web" {
		t.Errorf("upgrade = %v, want it refused for web", err)
	}
}

func TestAReaderThatDoesNotRenderGoesInTheApplyThatChangesWhatItReads(t *testing.T) {
	t.Parallel()
	e, without := newFailedReader(t)
	e.write("up1x.yaml", without+"---\napiVersion: svc.example.com/v1\nkind: Db\nmetadata: { name: db }\nspec: { size: 2 }\n")
	res := e.apply(apply.WorkspaceRequest{})
	if c := change(t, res.Changes, "App"); c.Op != apply.OpDelete || !slices.Equal(c.Warnings, []string{warnNeverRun}) {
		t.Errorf("change of the App = %+v, want it forgotten with a warning", c)
	}
	if n := len(slices.DeleteFunc(res.Changes, func(c apply.Change) bool { return c.Target.Kind != "App" })); n != 1 {
		t.Errorf("%d changes of the App, want one", n)
	}
}

func TestAWarningOfAReaderQuotesNothingToWhoMayNotGetIt(t *testing.T) {
	t.Parallel()
	const applySettings = `{"kinds": ["dev.example.com/Setting"], "verbs": ["apply"]}`
	for told, rules := range map[bool][]string{false: {applySettings}, true: {applySettings, readHosts}} {
		e := newRightsEnv(t, rules...)
		setting, reader := e.object("Setting", "s", `{"host": "h"}`), e.object("Host", "reader", `{"address": "${refs[\"setting/s\"].status.outputs.host}"}`)
		e.apply("cli", principal.User("siti"), setting, reader)
		writeOutputs(t, e.store, &apply.Settler{Catalog: e.cat, Project: e.applier.Project}, setting.Key(), map[string]any{"other": "h"})
		res := e.apply("cli", budi, e.object("Setting", "s", `{"secret": "new"}`))
		if !told {
			if len(res.Changes) != 1 || res.Changes[0].Target.Kind != "Setting" {
				t.Errorf("changes = %+v, want nothing of the Host", res.Changes)
			}
			continue
		}
		if c := change(t, res.Changes, "Host"); len(c.Warnings) != 1 || !strings.Contains(c.Warnings[0], "/spec/address") {
			t.Errorf("warnings = %q, want what is wrong", c.Warnings)
		}
	}
}

// failedHost is a server where budi may apply Hosts, with the Host src, whose
// outputs break the Host reader that reads it.
func failedHost(t *testing.T, address string, outputs map[string]any) (*env, object.Object) {
	t.Helper()
	e := newRightsEnv(t, `{"kinds": ["dev.example.com/Host"], "verbs": ["apply", "get"]}`)
	src, reader := e.object("Host", "src", `{}`), e.object("Host", "reader", `{"address": "`+address+`"}`)
	e.apply(render.FieldManagerRootFiles, siti, src)
	e.setOutputs(src, map[string]any{"addr": "10.0.0.1"})
	e.apply(render.FieldManagerRootFiles, siti, reader)
	// The name src alone is ambiguous from now on.
	e.apply("cli", siti, e.object("Setting", "src", `{}`))
	writeOutputs(t, e.store, &apply.Settler{Catalog: e.cat, Project: e.applier.Project}, src.Key(), outputs)
	if why := e.get(reader).Rendered["failed"]; why == nil {
		t.Fatal("the reader renders, want it RenderFailed")
	}
	return e, reader
}

func TestAReaderThatDoesNotRenderHoldsUpNobodyOnAServer(t *testing.T) {
	t.Parallel()
	const addr = `${refs[\"host/src\"].status.outputs.addr}`
	t.Run("whose source the API now shapes", func(t *testing.T) {
		t.Parallel()
		e, reader := failedHost(t, addr, map[string]any{})
		e.apply("cli", budi, e.object("Host", "src", `{"address": "10.1.1.1"}`))
		if rec := e.get(reader); rec.Rendered["apiContribution"] == nil {
			t.Errorf("rendered = %v, want it to show that the API shaped what it reads", rec.Rendered)
		}
	})
	t.Run("that fails in another way now", func(t *testing.T) {
		t.Parallel()
		e := newRightsEnv(t, `{"kinds": ["dev.example.com/Setting"], "verbs": ["apply"]}`)
		setting, reader := e.object("Setting", "s", `{"host": "h", "secret": "x"}`), e.object("Host", "reader", `{"address": "${refs[\"setting/s\"].status.outputs.host}${refs[\"setting/s\"].status.outputs.secret}"}`)
		e.apply("cli", siti, setting, reader)
		writeOutputs(t, e.store, &apply.Settler{Catalog: e.cat, Project: e.applier.Project}, setting.Key(), map[string]any{"secret": "x"})
		was := e.get(reader).Rendered["failed"]
		e.apply("cli", budi, e.object("Setting", "s", `{"host": "h"}`))
		if is := e.get(reader).Rendered["failed"]; was == nil || is == nil || is == was {
			t.Errorf("failed = %v after %v, want another reason", is, was)
		}
	})
	t.Run("sent as it is, with a reference that became ambiguous", func(t *testing.T) {
		t.Parallel()
		for who, p := range map[string]principal.Principal{"an owner": siti, "who may apply it": budi} {
			e, reader := failedHost(t, `${refs.src.status.outputs.addr}`, map[string]any{"addr": "10.0.0.2"})
			_, err := e.try(apply.Request{FieldManager: render.FieldManagerRootFiles, Principal: p, Objects: []object.Object{reader}})
			if err != nil {
				t.Errorf("apply by %s = %v, want it to go on", who, err)
			}
		}
	})
}

func TestAReaderWhoseFileIsGoneDoesNotConvergeWithWhatItHeld(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, fileSvcFiles())
	e.files(map[string]string{"p.txt": "one"})
	db, app := e.object("Db", "main", givesHost), e.object("App", "solo", `{"page": "p.txt", "host": "${refs['db/main'].status.outputs.unit}"}`)
	e.settled(e.apply(db, app).Runs[0])
	e.failsToRender(app, "no such key: unit")
	e.files(map[string]string{"p.txt": ""})
	res := e.apply(db, app)
	warnsOf(t, res.Changes, app, "no such key: unit")
	warnsOf(t, res.Changes, app, "/spec/page: ")
	if made := e.outputs(db, map[string]any{"unit": "db.service"}); len(made) != 0 {
		t.Errorf("runs = %v, want none while the file is gone", made)
	}
	e.failsToRender(app, "/spec/page: ")
	e.files(map[string]string{"p.txt": "three"})
	e.converge(app)
	if rec, _ := e.lookup(app); condition(rec, render.ConditionReady) != nil || e.invoked(rec) != 1 {
		t.Errorf("Ready of the App = %v, invoked %d times; want it converged once with the new file", condition(rec, render.ConditionReady), e.invoked(rec))
	}
}

func TestAConvergeThatSucceedsLeavesAnObjectThatDoesNotRenderNotReady(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnv(t)
	db := e.object("Db", "main", givesHost)
	e.converge(db)
	app := e.object("App", "solo", `{"host": "${refs['db/main'].status.outputs.host}", "test": {"do": "status", "status": {"conditions": [{"type": "Ready", "status": "True", "reason": "Up"}]}}}`)
	e.converge(app)
	runs := e.runs(app, run.LifecycleConverge)
	e.outputs(db, map[string]any{"unit": "db.service"})
	// The Run of the App was under way when the output went, and its plugin
	// wrote Ready after that.
	rec, _ := e.lookup(app)
	rec.Object.Status = object.SetCondition(rec.Object.Status, object.Condition{Type: render.ConditionReady, Status: object.ConditionTrue, Reason: "Up"}, now)
	if err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Update(t.Context(), rec, nil); err != nil {
			return err
		}
		s := &apply.Settler{Catalog: e.cat, Project: e.applier.Project, Policies: e.applier.Policies}
		_, err := s.Settle(t.Context(), tx, runs[0])
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if rec := e.failsToRender(app, "no such key: host"); converged(rec) != runs[0].Status.Generation {
		t.Errorf("convergedGeneration = %d, want %d", converged(rec), runs[0].Status.Generation)
	}
}

func TestAReaderThatDoesNotRenderLetsGoOfWhatAnOverlayHadItReferTo(t *testing.T) {
	t.Parallel()
	e, without := newFailedReader(t)
	const other = "---\napiVersion: svc.example.com/v1\nkind: Db\nmetadata: { name: other }\nspec: {}\n" +
		"---\napiVersion: up1x.dev/v1alpha1\nkind: Overlay\nmetadata: { name: move }\nspec: { target: { kind: App, name: web }, patch: { spec: { db: db/other } } }\n"
	refersTo := func() []string {
		rec, err := e.record(svcAPI, "App", "web")
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, k := range rec.DependsOn {
			out = append(out, k.Name)
		}
		slices.Sort(out)
		return out
	}
	e.write("up1x.yaml", without+readsDb+other)
	e.apply(apply.WorkspaceRequest{})
	if got := refersTo(); !slices.Equal(got, []string{"db", "other"}) {
		t.Fatalf("web refers to %v, want the Db of the Overlay too", got)
	}
	e.write("up1x.yaml", without+readsDb)
	if _, err := e.try(apply.WorkspaceRequest{}); err != nil {
		t.Errorf("apply without the Overlay and its Db = %v, want it to go on", err)
	}
	if got := refersTo(); !slices.Equal(got, []string{"db"}) {
		t.Errorf("web refers to %v, want what it reads alone", got)
	}
}
