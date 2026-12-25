package apply_test

import (
	"testing"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/run"
)

// rotateFiles are siteFiles whose Db has the action notify, no step of its
// lifecycle, that does what its inputs say.
func rotateFiles() map[string]string {
	f := siteFiles("")
	f["pkgs/svc/defs/db.yaml"] += "    - name: notify\n      inputs: { type: object, additionalProperties: true }\n" +
		"      traits: { effect: write, reversibility: reversible, idempotent: true, privilege: user }\n"
	return f
}

// rotate runs the action notify on db, which writes host as an output and then
// fails when fail is set, and returns it once settled.
func (e *lcEnv) rotate(db object.Object, host, fail string) run.Created {
	e.t.Helper()
	inputs := map[string]any{"do": "secret", "status": map[string]any{"outputs": map[string]any{"host": host}}}
	if fail != "" {
		inputs["fail"] = fail
	}
	name, err := e.tryRequestWith(db, "notify", inputs)
	if err != nil {
		e.t.Fatal(err)
	}
	e.executor.Submit(name)
	return e.settled(name)
}

func TestAnyActionThatChangesOutputsConvergesWhatReadsThemOnceItHasEnded(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, rotateFiles())
	db := e.object("Db", "main", `{"test": {"do": "status", "status": {"outputs": {"host": "db.local"}}}}`)
	app := e.object("App", "solo", `{"host": "${refs['db/main'].status.outputs.host}"}`)
	e.converge(db, app)
	before := len(e.runs(app, run.LifecycleConverge))

	// converges returns the converges of the App since before, ended.
	converges := func() []run.Created {
		all := e.runs(app, run.LifecycleConverge)[before:]
		for i, c := range all {
			all[i] = e.settled(c.Record.Object.Metadata.Name)
		}
		return all
	}
	for i, tt := range []struct {
		host, fail string
		phase      kinds.Phase
	}{{"db.second", "", kinds.PhaseSucceeded}, {"db.third", "boom", kinds.PhaseFailed}} {
		c := e.rotate(db, tt.host, tt.fail)
		if c.Status.Phase != tt.phase {
			t.Fatalf("action = %s %+v, want %s", c.Status.Phase, c.Status.Error, tt.phase)
		}
		got := converges()
		if len(got) != i+1 {
			t.Fatalf("%d converges of the App after action %d, want one more for each", len(got), i+1)
		}
		last := got[i]
		if last.Status.Phase != kinds.PhaseSucceeded || last.Spec.CausedBy == nil || last.Spec.CausedBy.Run != c.Record.Object.Metadata.Name {
			t.Errorf("converge = %s caused by %+v, want Succeeded by the action", last.Status.Phase, last.Spec.CausedBy)
		}
		if at(t, last.Status.StartedAt).Before(at(t, c.Status.FinishedAt)) {
			t.Error("the App converged before the action ended")
		}
		if rec, _ := e.lookup(app); rec.Effective["host"] != tt.host {
			t.Errorf("host of the App = %v, want %s", rec.Effective["host"], tt.host)
		}
	}

	// An action that writes the outputs they are renders nothing.
	rec, _ := e.lookup(app)
	if c := e.rotate(db, "db.third", ""); c.Record.Object.Metadata.Labels[run.LabelSettle] != "" {
		t.Errorf("settle = %q after an action that changed no output", c.Record.Object.Metadata.Labels[run.LabelSettle])
	}
	if got := converges(); len(got) != 2 {
		t.Errorf("%d converges of the App, want none for an action that changed no output", len(got)-2)
	}
	if now, _ := e.lookup(app); now.Object.Metadata.ResourceVersion != rec.Object.Metadata.ResourceVersion {
		t.Error("an action that changed no output wrote the App")
	}
}

func TestAnActionThatChangesTheOutputsOfAChildConvergesItsParentOnce(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, rotateFiles())
	site := e.site("{"+dbGivesHost+`, "webTest": {}}`, nil)
	e.converge(site)
	db, _ := e.child("Db", "db")
	if c := e.rotate(db.Object, "db.elsewhere", ""); c.Status.Phase != kinds.PhaseSucceeded {
		t.Fatalf("action = %s %+v", c.Status.Phase, c.Status.Error)
	}
	runs := e.runs(site, run.LifecycleConverge)
	if len(runs) != 2 {
		t.Fatalf("%d converges of the Site, want one more", len(runs))
	}
	if c := e.settled(runs[1].Record.Object.Metadata.Name); c.Status.Phase != kinds.PhaseSucceeded {
		t.Errorf("converge of the Site = %s %+v", c.Status.Phase, c.Status.Error)
	}
	if n := len(e.runs(site, run.LifecycleConverge)); n != 2 {
		t.Errorf("%d converges of the Site, want 2", n)
	}
}
