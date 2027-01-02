package apply_test

import (
	"fmt"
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
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
)

// resizing returns an Overlay that gives the Db named db the size 5.
func resizing(t *testing.T, db string) object.Object {
	t.Helper()
	return object.Object{APIVersion: kinds.APIVersion, Kind: kinds.Overlay, Metadata: object.Meta{Name: "size-of-" + db}, Spec: kerneltest.Map(t,
		`{"target": {"kind": "Db", "name": "`+db+`"}, "patch": {"spec": {"size": 5}}}`)}
}

func TestADeletedOverlayLeavesNothingOfItsPatch(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnv(t)
	db, by := e.object("Db", "main", `{"size": 1}`), resizing(t, "main")
	e.settled(e.apply(db).Runs[0])
	res, err := e.try(apply.Request{Objects: []object.Object{by}, FieldManager: "mcp", Principal: agent, Surface: principal.MCP})
	if err != nil {
		t.Fatal(err)
	}
	e.settled(res.Runs[0])

	target := apply.DeleteRequest{Targets: []render.ObjectRef{{APIVersion: by.APIVersion, Kind: by.Kind, Name: by.Metadata.Name}}, Principal: agent, Surface: principal.MCP}
	target.DryRun = true
	plan, err := e.applier.Delete(t.Context(), target)
	if err != nil {
		t.Fatal(err)
	}
	target.DryRun, target.Expect = false, plan.Digest
	res, err = e.applier.Delete(t.Context(), target)
	if err != nil {
		t.Fatal(err)
	}
	e.submit(res.Runs)
	for name, r := range map[string]*apply.Result{"the dry run": plan, "the delete": res} {
		if len(r.Changes) != 2 || r.Changes[1].Op != apply.OpUpdate || fmt.Sprint(r.Changes[1].Diff) != "[{replace /size 1 5}]" || r.Changes[1].Converge == nil {
			t.Errorf("%s = %+v, want the Db updated too, with its converge", name, r.Changes)
		}
	}
	if len(res.Runs) != 1 {
		t.Fatalf("Runs = %v, want the converge of the Db", res.Runs)
	}
	if c := e.settled(res.Runs[0]); c.Status.Phase != kinds.PhaseSucceeded || c.Spec.Principal != agent.String() {
		t.Errorf("the converge is %s for %s, want Succeeded for the agent", c.Status.Phase, c.Spec.Principal)
	}
	rec, _ := e.lookup(db)
	rd, _, err := render.ReadRendered(rec)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(rec.Effective["size"]) != "1" || len(rd.APIContribution) != 0 || converged(rec) != rec.Object.Metadata.Generation {
		t.Errorf("size = %v, written through the API by %v, converged at %d of %d; want what the files declare", rec.Effective["size"], rd.APIContribution, converged(rec), rec.Object.Metadata.Generation)
	}
}

func TestAnObjectThatNeedsADeletedOverlayRunsNothing(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnv(t)
	// Only as the Overlay patches it does it fit its kind.
	db, by := e.object("Db", "main", `{"size": "one"}`), resizing(t, "main")
	e.settled(e.apply(by, db).Runs[0])
	res, err := e.delete(by)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Runs) != 0 || !slices.ContainsFunc(res.Changes, func(c apply.Change) bool { return c.Target.Kind == "Db" && len(c.Warnings) == 1 }) {
		t.Errorf("the delete = %+v, want a warning of the Db, and no Run", res)
	}
	rec, _ := e.lookup(db)
	if c := condition(rec, render.ConditionReady); c["reason"] != render.ReasonRenderFailed {
		t.Errorf("Ready = %v, want RenderFailed", c)
	}
	if name, err := e.tryRequest(db, "up"); err == nil {
		t.Errorf("Run %s was made on a Db that does not render", name)
	}
}

func TestAnOverlayStaysUntilWhatItPatchesIsGone(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnv(t)
	db, person := e.object("Db", "main", `{"size": 1}`), e.object("Person", "ani", `{"email": "a@example.com"}`)
	by, other := resizing(t, "main"), resizing(t, "none")
	e.settled(e.apply(by, other, db, person).Runs[0])
	// The Run that deletes the Db is judged by the patched spec, which made it.
	_, err := e.delete(by, db)
	refused(t, err, apply.ReasonObjectInUse)
	if _, ok := e.lookup(by); !ok {
		t.Error("the refused delete took the Overlay away")
	}
	// Those that are only forgotten go with it, and an Overlay of others keeps nothing.
	res, err := e.delete(other, person, db)
	if err != nil {
		t.Fatal(err)
	}
	e.settled(res.Runs[0])
	if _, ok := e.lookup(db); ok || len(res.Runs) != 1 {
		t.Errorf("the delete made the Runs %v and left the Db: %t", res.Runs, ok)
	}
	if res, err = e.delete(by); err != nil || len(res.Changes) != 1 {
		t.Errorf("the delete of the Overlay once the Db is gone = %+v, %v; want it alone", res, err)
	}
}

// shopFiles are svcFiles with a Composition Shop of an App, web, that refers to the Db
// that the Shop names, and whose delete asks for an approval.
func shopFiles() map[string]string {
	files := svcFiles()
	files["pkgs/svc/defs/shop.yaml"] = composedKind("Shop", "shops", "db: { type: string }",
		"    - { id: web, template: { apiVersion: svc.example.com/v1, kind: App, metadata: { labels: { hold: \"yes\" } }, spec: { db: \"${self.spec.db}\" } } }\n")
	return files
}

func TestAnOverlayStaysWhileADeleteGoesByIt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		// kind is that of what is deleted: the Db main, which the Overlay patches, an App
		// that refers to it, or a Composition whose child does.
		kind string
		// together puts both in one delete; else the Overlay goes while the Run waits
		// for an approval, or with started while it runs.
		together, started bool
	}{
		"what it patches waits":                               {kind: "Db"},
		"what it patches is being deleted":                    {kind: "Db", started: true},
		"what refers to that waits":                           {kind: "App"},
		"what refers to that is being deleted":                {kind: "App", started: true},
		"what refers to that, in one delete":                  {kind: "App", together: true},
		"a Composition whose child refers to it waits":        {kind: "Shop"},
		"a Composition whose child refers to it, in one also": {kind: "Shop", together: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newLifecycleEnvWith(t, shopFiles())
			release := filepath.Join(t.TempDir(), "release")
			if err := os.WriteFile(release, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			waits := `"test": {"do": "wait", "file": "` + release + `"}`
			by, db := resizing(t, "main"), e.object("Db", "main", `{"size": 1, `+waits+`}`)
			objs := []object.Object{by, db}
			switch tc.kind {
			case "App":
				objs = append(objs, e.object("App", "web", `{"db": "db/main", `+waits+`}`))
			case "Shop":
				objs = append(objs, e.object("Shop", "shop", `{"db": "db/main"}`))
			}
			goes := &objs[len(objs)-1]
			if !tc.started {
				goes.Metadata.Labels = map[string]string{"hold": "yes"}
			}
			for _, r := range e.apply(objs...).Runs {
				e.settled(r)
			}
			if err := os.Remove(release); err != nil {
				t.Fatal(err)
			}
			converges := len(e.runs(*goes, run.LifecycleConverge))
			if tc.together {
				_, err := e.delete(by, *goes)
				staysFor(t, err, *goes)
			}
			res, err := e.delete(*goes)
			if err != nil {
				t.Fatal(err)
			}
			if tc.started {
				e.eventually("the delete to start", func() bool { return e.run(res.Runs[0]).Status.Phase == kinds.PhaseRunning })
			} else {
				e.awaiting(res.Runs[0])
			}
			_, err = e.delete(by)
			staysFor(t, err, *goes)
			if n := len(e.runs(*goes, run.LifecycleConverge)); n != converges {
				t.Errorf("%d converges of what is being deleted, want %d as before", n, converges)
			}
			if err := os.WriteFile(release, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if !tc.started {
				e.approve(res.Runs[0])
			}
			if c := e.settled(res.Runs[0]); c.Status.Phase != kinds.PhaseSucceeded {
				t.Errorf("the delete is %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
			}
			// Now nothing goes by it any more.
			if _, err := e.delete(by); err != nil {
				t.Errorf("the Overlay stays once %s is gone: %v", goes.Metadata.Name, err)
			}
		})
	}
}

// staysFor fails the test unless err says that an Overlay stays for obj, which is being
// deleted.
func staysFor(t *testing.T, err error, obj object.Object) {
	t.Helper()
	ae := refused(t, err, apply.ReasonObjectInUse)
	d, _ := ae.Details.(apply.InUseByDetails)
	if len(d.Objects) != 1 || d.Objects[0].Target.Kind != kinds.Overlay || len(d.Objects[0].Referrers) != 1 || d.Objects[0].Referrers[0].Name != obj.Metadata.Name {
		t.Errorf("details = %+v, want the Overlay for %s alone", ae.Details, obj.Metadata.Name)
	}
	if !strings.Contains(ae.Message, obj.Kind+" "+obj.Metadata.Name) {
		t.Errorf("message = %q, want it to name %s %s", ae.Message, obj.Kind, obj.Metadata.Name)
	}
}

func TestADeleteThatAnOverlayDoesNotShapeGoesOnWithoutIt(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, shopFiles())
	db, by := e.object("Db", "main", `{"size": 1}`), resizing(t, "main")
	// What refers to the Db reads nothing of its labels.
	labels := resizing(t, "main")
	labels.Metadata.Name, labels.Spec["patch"] = "labels-of-main", map[string]any{"metadata": map[string]any{"labels": map[string]any{"team": "a"}}}
	spare, held := e.object("Db", "spare", `{}`), e.object("Db", "held", `{"size": 1}`)
	held.Metadata.Labels = map[string]string{"hold": "yes"}
	web, shop, other := e.object("App", "web", `{"db": "db/main"}`), e.object("Shop", "shop", `{"db": "db/main"}`), e.object("Shop", "other", `{"db": "db/spare"}`)
	web.Metadata.Labels = held.Metadata.Labels
	for _, r := range e.apply(by, labels, db, spare, held, web, shop, other).Runs {
		e.settled(r)
	}
	// goes deletes the Overlay o while the Runs that delete objs wait, which then succeed.
	goes := func(o object.Object, objs ...object.Object) {
		t.Helper()
		waiting, err := e.delete(objs...)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range waiting.Runs {
			e.awaiting(r)
		}
		res, err := e.delete(o)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range res.Runs {
			if c := e.settled(r); c.Status.Phase != kinds.PhaseSucceeded || c.Spec.Target.Name != "main" {
				t.Errorf("%s of %s is %s %+v, want the converge of the Db alone", c.Spec.Action, c.Spec.Target.Name, c.Status.Phase, c.Status.Error)
			}
		}
		for _, r := range waiting.Runs {
			e.approve(r)
			if c := e.settled(r); c.Status.Phase != kinds.PhaseSucceeded {
				t.Errorf("the delete of %s is %s %+v, want Succeeded", c.Spec.Target.Name, c.Status.Phase, c.Status.Error)
			}
		}
	}
	goes(labels, web, shop)
	goes(by, held, other)
}

func TestADryRunOfTheDeleteOfAnOverlayIsOfTheObjectsItSaw(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(e *lcEnv, db object.Object) *lcEnv{
		"another object of the name": func(e *lcEnv, db object.Object) *lcEnv {
			res, err := e.delete(db)
			if err != nil {
				e.t.Fatal(err)
			}
			e.settled(res.Runs[0])
			e.settled(e.apply(db).Runs[0])
			return e
		},
		"a converge with other traits": func(e *lcEnv, _ object.Object) *lcEnv {
			e.stop()
			files := svcFiles()
			files["pkgs/svc/defs/db.yaml"] = strings.Replace(files["pkgs/svc/defs/db.yaml"], "reversibility: reversible", "reversibility: irreversible", 1)
			next, _ := newEnvOn(e.t, e.store, files, nil)
			return next
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newLifecycleEnv(t)
			db, by := e.object("Db", "main", `{"size": 1}`), resizing(t, "main")
			e.settled(e.apply(by, db).Runs[0])
			req := apply.DeleteRequest{Targets: []render.ObjectRef{{APIVersion: by.APIVersion, Kind: by.Kind, Name: by.Metadata.Name}}, Principal: upik, Surface: principal.CLI, DryRun: true}
			plan, err := e.applier.Delete(t.Context(), req)
			if err != nil {
				t.Fatal(err)
			}
			e = change(e, db)
			req.DryRun, req.Expect = false, plan.Digest
			_, err = e.applier.Delete(t.Context(), req)
			refused(t, err, apply.ReasonDiffChanged)
		})
	}
}
