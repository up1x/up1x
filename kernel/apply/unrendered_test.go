package apply_test

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
)

const (
	warnNeverRun = "never run, no effect in the tool: the object is only forgotten"
	svcAPI       = "svc.example.com/v1"
	// readsDb are a Db and an App that reads an output of it.
	readsDb = "---\napiVersion: svc.example.com/v1\nkind: Db\nmetadata: { name: db }\nspec: { size: 1 }\n" +
		"---\napiVersion: svc.example.com/v1\nkind: App\nmetadata: { name: web }\nspec: { host: \"${refs['db/db'].status.outputs.host}\" }\n"
)

// newReader is a workspace whose files declare readsDb, saved without a Run.
// It returns the entry file without them.
func newReader(t *testing.T) (*wsEnv, string) {
	t.Helper()
	files := maps.Clone(svcFiles())
	without := files["up1x.yaml"]
	files["up1x.yaml"] = without + readsDb
	e := newWorkspace(t, files)
	e.trust()
	e.apply(apply.WorkspaceRequest{SaveOnly: true})
	return e, without
}

// dbOutputs sets the outputs of the Db, or takes them away.
func (e *wsEnv) dbOutputs(outputs map[string]any) {
	e.t.Helper()
	rec, err := e.record(svcAPI, "Db", "db")
	if err != nil {
		e.t.Fatal(err)
	}
	rec.Object.Status = nil
	if outputs != nil {
		rec.Object.Status = map[string]any{"outputs": outputs}
	}
	e.update(rec)
}

func (e *wsEnv) update(rec store.Record) {
	e.t.Helper()
	if err := e.store.Tx(e.t.Context(), func(tx *store.Tx) error {
		_, err := tx.Update(e.t.Context(), rec, nil)
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
}

// change returns the change of res whose target is of kind.
func change(t *testing.T, changes []apply.Change, kind string) apply.Change {
	t.Helper()
	i := slices.IndexFunc(changes, func(c apply.Change) bool { return c.Target.Kind == kind })
	if i < 0 {
		t.Fatalf("changes = %+v, want one of the %s", changes, kind)
	}
	return changes[i]
}

func TestAnObjectThatDoesNotRenderAndNeverRanIsForgottenByThePrune(t *testing.T) {
	e, without := newReader(t)
	web, err := e.record(svcAPI, "App", "web")
	if err != nil {
		t.Fatal(err)
	}
	e.write("up1x.yaml", without)

	res := e.apply(apply.WorkspaceRequest{DryRun: true})
	if c := change(t, res.Changes, "App"); c.Op != apply.OpDelete || c.Prune != nil || !slices.Equal(c.Warnings, []string{warnNeverRun}) {
		t.Errorf("change of the App in a dry run = %+v, want it forgotten with a warning", c)
	}
	if c := change(t, res.Changes, "Db"); c.Prune == nil || len(c.Warnings) != 0 {
		t.Errorf("change of the Db in a dry run = %+v, want a Run that deletes it", c)
	}
	if _, err := e.record(svcAPI, "App", "web"); err != nil {
		t.Errorf("the App after a dry run: %v", err)
	}
	if got := e.check(nil); len(got) != 0 {
		t.Errorf("check = %+v, want nothing", got)
	}

	res = e.applied(nil)
	if len(res.Runs) != 1 {
		t.Fatalf("runs = %v, want the delete of the Db alone", res.Runs)
	}
	x := &runner{t: t, store: e.store, executor: startExecutor(t, e.store, e.current.Load, "svc", svcKinds, svcActions)}
	x.executor.Submit(res.Runs[0])
	if c := x.settled(res.Runs[0]); c.Status.Phase != kinds.PhaseSucceeded || c.Spec.Target.Kind != "Db" {
		t.Errorf("delete of the %s = %s %+v, want the Db deleted", c.Spec.Target.Kind, c.Status.Phase, c.Status.Error)
	}
	for kind, name := range map[string]string{"App": "web", "Db": "db"} {
		if _, err := e.record(svcAPI, kind, name); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("%s/%s after the apply: %v, want it gone", kind, name, err)
		}
	}
	page, err := e.store.List(t.Context(), store.ListOptions{APIVersion: kinds.APIVersion, Kind: kinds.Run, Labels: map[string]string{run.LabelTarget: web.Object.Metadata.UID}})
	if err != nil || len(page.Items) != 0 {
		t.Errorf("%d Runs on the App, %v; want none", len(page.Items), err)
	}
}

func TestDeletingAnObjectThatDoesNotRenderDependsOnWhetherItRan(t *testing.T) {
	started := now.Format(time.RFC3339Nano)
	for _, tt := range []struct {
		name string
		// spec and status are what the converge of the App has besides.
		spec, status map[string]any
		// prunedAt, when set, is when the retention deletes Runs.
		prunedAt time.Time
		// lost are the outputs of the Db from then on.
		lost    map[string]any
		refused bool
	}{
		{name: "converged", status: map[string]any{"phase": "Succeeded", "startedAt": started, "finishedAt": started}, refused: true},
		{name: "failed", status: map[string]any{"phase": "Failed", "startedAt": started, "finishedAt": started}, refused: true},
		{name: "outcome unknown", status: map[string]any{"phase": "Unknown", "startedAt": started}, refused: true},
		{
			name: "converged so long ago that its Run is gone", status: map[string]any{"phase": "Succeeded", "startedAt": started, "finishedAt": started},
			prunedAt: now.Add(run.LongRetention + time.Hour), refused: true,
		},
		{name: "judged but never invoked"},
		{
			name: "converged, and reads an output that is no longer there", status: map[string]any{"phase": "Succeeded", "startedAt": started, "finishedAt": started},
			lost: map[string]any{"unit": "db.service"}, refused: true,
		},
		{name: "never invoked, and reads an output that is no longer there", lost: map[string]any{"unit": "db.service"}},
		{
			name: "cancelled before it was invoked, so long ago that its Run is gone", status: map[string]any{"phase": "Cancelled", "finishedAt": started},
			prunedAt: now.Add(run.LongRetention + time.Hour),
		},
		{name: "only as a dry run", spec: map[string]any{"dryRun": true}, status: map[string]any{"phase": "Succeeded", "startedAt": started, "finishedAt": started}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e, without := newReader(t)
			e.dbOutputs(map[string]any{"host": "db.local"})
			res := e.applied(nil)
			converge := change(t, res.Changes, "App").Converge
			if converge == nil {
				t.Fatalf("changes = %+v, want a converge of the App", res.Changes)
			}
			rec, err := e.record(kinds.APIVersion, kinds.Run, converge.Name)
			if err != nil {
				t.Fatal(err)
			}
			by := &store.Author{Principal: principal.Kernel, FieldManager: render.FieldManagerKernel}
			maps.Copy(rec.Object.Spec, tt.spec)
			maps.Copy(rec.Object.Status, tt.status)
			if err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
				if _, err := tx.Update(t.Context(), rec, by); err != nil || tt.prunedAt.IsZero() {
					return err
				}
				n, err := run.PruneRuns(t.Context(), tx, tt.prunedAt)
				if n != 1 {
					t.Errorf("the retention deleted %d Runs, want the converge of the App", n)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
			e.dbOutputs(tt.lost)
			e.write("up1x.yaml", without)
			reason, why := render.ReasonRefsNotReady, "db/db"
			if tt.lost != nil {
				reason, why = render.ReasonRenderFailed, "/spec/host: no such key: host"
			}

			before, err := e.store.List(t.Context(), store.ListOptions{})
			if err != nil {
				t.Fatal(err)
			}
			in := e.current.Load()
			a := &apply.Applier{Store: e.store, Catalog: in.Catalog, Project: in.Project, Policies: in.Policies}
			del := func() (*apply.Result, error) {
				return a.Delete(t.Context(), apply.DeleteRequest{
					Targets: []render.ObjectRef{{APIVersion: svcAPI, Kind: "App", Name: "web"}}, Principal: upik, Surface: principal.CLI,
				})
			}
			if !tt.refused {
				if got := e.check(nil); len(got) != 0 {
					t.Errorf("check = %+v, want nothing", got)
				}
				pruned := e.apply(apply.WorkspaceRequest{DryRun: true})
				deleted, err := del()
				if err != nil {
					t.Fatalf("delete: %v", err)
				}
				for _, changes := range [][]apply.Change{pruned.Changes, deleted.Changes} {
					if c := change(t, changes, "App"); c.Prune != nil || !slices.Equal(c.Warnings, []string{warnNeverRun}) {
						t.Errorf("change of the App = %+v, want it forgotten with a warning", c)
					}
				}
				if _, err := e.record(svcAPI, "App", "web"); !errors.Is(err, store.ErrNotFound) {
					t.Errorf("the App after the delete: %v, want it gone", err)
				}
				return
			}
			_, applied := e.try(apply.WorkspaceRequest{})
			_, deleted := del()
			for what, err := range map[string]error{"apply": applied, "delete": deleted} {
				if ae := refused(t, err, reason); !strings.Contains(ae.Message, "App/web") || !strings.Contains(ae.Message, why) {
					t.Errorf("%s = %v, want it to name App/web and %s", what, err, why)
				}
			}
			got := e.check(nil)
			if !slices.Equal(brief(got), []string{"error " + reason}) || got[0].Object != "App/web" || got[0].Message != refused(t, applied, reason).Message {
				t.Errorf("check = %+v, want what refuses the apply", got)
			}
			after, err := e.store.List(t.Context(), store.ListOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if !slices.EqualFunc(before.Items, after.Items, func(a, b store.Record) bool {
				return a.Object.Key() == b.Object.Key() && a.Object.Metadata.ResourceVersion == b.Object.Metadata.ResourceVersion
			}) {
				t.Error("the refused deletes changed the store")
			}
		})
	}
}

// waitsForNone is an App that waits for an output of a Db that does not exist.
const waitsForNone = "apiVersion: svc.example.com/v1\nkind: App\nmetadata: { name: web }\nspec: { host: \"${refs['db/none'].status.outputs.host}\" }\n"

// takenOut is a workspace whose files no longer have the Package svc, whose
// built-in objects are objs, installed without a Run.
func takenOut(t *testing.T, objs string) *wsEnv {
	t.Helper()
	const without = "up1x: 1\nproject: { name: shop }\n"
	files := svcFiles()
	files["up1x.yaml"] = without + "packages: [./pkgs/svc]\n"
	files["pkgs/svc/up1x-package.yaml"] += "objects: [{ path: objects/*.yaml, profiles: [local] }]\n"
	files["pkgs/svc/objects/all.yaml"] = objs
	e := newWorkspace(t, files)
	e.trust()
	e.ws.Current = e.apply(apply.WorkspaceRequest{SaveOnly: true}).Installed
	e.write("up1x.yaml", without)
	return e
}

func TestAPackageWhoseBuiltInsNeedNoRunGoesInOneApply(t *testing.T) {
	t.Run("in the kernel that installed it", func(t *testing.T) { goesInOneApply(t, false) })
	t.Run("in one that started since", func(t *testing.T) { goesInOneApply(t, true) })
}

func goesInOneApply(t *testing.T, started bool) {
	e := takenOut(t, waitsForNone+"---\napiVersion: svc.example.com/v1\nkind: Person\nmetadata: { name: alice }\nspec: {}\n")
	if started {
		e.ws.Current = nil
	}
	if got := e.check(nil); len(got) != 0 {
		t.Errorf("check = %+v, want nothing", got)
	}
	for _, dry := range []bool{true, false} {
		res := e.apply(apply.WorkspaceRequest{DryRun: dry})
		web, alice := change(t, res.Changes, "App"), change(t, res.Changes, "Person")
		if !slices.Equal(web.Warnings, []string{warnNeverRun}) || len(alice.Warnings) != 1 || len(res.Runs) != 0 || len(res.Warnings) != 0 {
			t.Errorf("dry run %t: changes %+v, runs %v, warnings %v; want both forgotten with a warning each", dry, res.Changes, res.Runs, res.Warnings)
		}
	}
	if keys := e.keys(); !slices.Equal(keys, []string{"Project/shop"}) {
		t.Errorf("store = %v, want the Project alone", keys)
	}
}

func TestAPackageWithABuiltInThatNeedsARunTellsWhatItForgot(t *testing.T) {
	e := takenOut(t, waitsForNone+"---\napiVersion: svc.example.com/v1\nkind: App\nmetadata: { name: api }\nspec: {}\n")
	_, err := e.try(apply.WorkspaceRequest{})
	ae := refused(t, err, apply.ReasonPackageInUse)
	if d, _ := ae.Details.(apply.InUseDetails); len(d.Runs) != 1 || !strings.Contains(ae.Message, "already gone: App/web ("+warnNeverRun+")") {
		t.Errorf("error = %v with %+v, want the Run that deletes App/api, and App/web told as gone", err, ae.Details)
	}
}

func TestAPackageWhoseBuiltInsReferToEachOtherAcrossKindsGoesInOneApply(t *testing.T) {
	// The kind App comes before the kind Db, whose object refers to the App.
	e := takenOut(t, waitsForNone+"---\napiVersion: svc.example.com/v1\nkind: Db\nmetadata: { name: main }\nspec: { test: { host: \"${refs['app/web'].status.outputs.host}\" } }\n")
	res := e.apply(apply.WorkspaceRequest{})
	for _, kind := range []string{"App", "Db"} {
		if c := change(t, res.Changes, kind); !slices.Equal(c.Warnings, []string{warnNeverRun}) {
			t.Errorf("change of the %s = %+v, want it forgotten with a warning", kind, c)
		}
	}
	if keys := e.keys(); !slices.Equal(keys, []string{"Project/shop"}) {
		t.Errorf("store = %v, want the Project alone", keys)
	}
}

func TestAPackageWithABuiltInOfAnotherKindThatNeedsARunTellsWhatItForgot(t *testing.T) {
	e := takenOut(t, waitsForNone+"---\napiVersion: svc.example.com/v1\nkind: Db\nmetadata: { name: main }\nspec: {}\n")
	res := e.apply(apply.WorkspaceRequest{DryRun: true})
	if web, db := change(t, res.Changes, "App"), change(t, res.Changes, "Db"); !slices.Equal(web.Warnings, []string{warnNeverRun}) || web.Prune != nil || db.Prune == nil || len(res.Changes) != 2 || len(res.Warnings) != 1 {
		t.Errorf("dry run = %+v, warnings %v; want the App forgotten, a Run that deletes the Db, and that the rest waits", res.Changes, res.Warnings)
	}
	if _, err := e.record(svcAPI, "App", "web"); err != nil {
		t.Errorf("the App after a dry run: %v", err)
	}

	_, err := e.try(apply.WorkspaceRequest{})
	ae := refused(t, err, apply.ReasonPackageInUse)
	d, _ := ae.Details.(apply.InUseDetails)
	if len(d.Objects) != 2 || len(d.Runs) != 1 || !strings.Contains(ae.Message, "already gone: App/web ("+warnNeverRun+")") {
		t.Errorf("error = %v with %+v, want both objects, the Run that deletes Db/main, and App/web told as gone", err, ae.Details)
	}
	if _, err := e.record(svcAPI, "App", "web"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("the App after the apply: %v, want it gone", err)
	}
	if db, err := e.record(svcAPI, "Db", "main"); err != nil || len(d.Runs) != 1 || db.Object.Status["deletionRequested"] != d.Runs[0] {
		t.Errorf("Db/main = %v, %v; want it kept until its Run ends", db.Object.Status, err)
	}
}

func TestAPackageWhoseBuiltInCompositionHasChildrenOfItsKindsGoesAfterItsRun(t *testing.T) {
	const without = "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/notify]\n"
	files := siteFiles("")
	files["up1x.yaml"] = strings.Replace(without, "notify]", "notify, ./pkgs/svc]", 1)
	files["pkgs/svc/up1x-package.yaml"] += "objects: [{ path: objects/*.yaml, profiles: [local] }]\n"
	files["pkgs/svc/objects/all.yaml"] = "apiVersion: svc.example.com/v1\nkind: Site\nmetadata: { name: shop }\nspec: { " + dbGivesHost + ", webTest: {} }\n"
	e := newWorkspace(t, files)
	e.trust()
	res := e.applied(nil)
	x := &runner{t: t, store: e.store, executor: startExecutor(t, e.store, e.current.Load, "svc", svcKinds, svcActions)}
	x.executor.Submit(res.Runs[0])
	if c := x.settled(res.Runs[0]); c.Status.Phase != kinds.PhaseSucceeded {
		t.Fatalf("converge = %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
	}
	if keys := e.keys(); !slices.Contains(keys, "App/shop-web") || !slices.Contains(keys, "Db/shop-db") {
		t.Fatalf("store = %v, want the children of the Site", keys)
	}

	e.write("up1x.yaml", without)
	_, err := e.try(apply.WorkspaceRequest{})
	d, _ := refused(t, err, apply.ReasonPackageInUse).Details.(apply.InUseDetails)
	if len(d.Objects) != 1 || d.Objects[0].Kind != "Site" || len(d.Runs) != 1 {
		t.Fatalf("details = %+v, want the Site alone and the Run that deletes it", d)
	}
	x.executor.Submit(d.Runs[0])
	if c := x.settled(d.Runs[0]); c.Status.Phase != kinds.PhaseSucceeded {
		t.Fatalf("delete = %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
	}
	e.apply(apply.WorkspaceRequest{})
	if keys := e.keys(); slices.Contains(keys, "Package/svc") || slices.Contains(keys, "App/shop-web") {
		t.Errorf("store = %v, want nothing of the Package svc", keys)
	}
}

func TestDeletingTheRunsOfAnObjectKeepsThatItRan(t *testing.T) {
	for _, started := range []bool{true, false} {
		e, without := newReader(t)
		e.dbOutputs(map[string]any{"host": "db.local"})
		converge := change(t, e.applied(nil).Changes, "App").Converge
		rec, err := e.record(kinds.APIVersion, kinds.Run, converge.Name)
		if err != nil {
			t.Fatal(err)
		}
		rec.Object.Status["phase"], rec.Object.Status["finishedAt"] = "Cancelled", now.Format(time.RFC3339Nano)
		if started {
			rec.Object.Status["phase"], rec.Object.Status["startedAt"] = "Succeeded", now.Format(time.RFC3339Nano)
		}
		e.update(rec)
		e.dbOutputs(nil)

		in := e.current.Load()
		a := &apply.Applier{Store: e.store, Catalog: in.Catalog, Project: in.Project, Policies: in.Policies}
		if _, err := a.Delete(t.Context(), apply.DeleteRequest{
			Targets: []render.ObjectRef{{APIVersion: kinds.APIVersion, Kind: kinds.Run, Name: converge.Name}}, Principal: upik, Surface: principal.CLI,
		}); err != nil {
			t.Fatalf("delete of the Run: %v", err)
		}
		if _, err := e.record(kinds.APIVersion, kinds.Run, converge.Name); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("the Run after its delete: %v, want it gone", err)
		}

		e.write("up1x.yaml", without)
		_, err = e.try(apply.WorkspaceRequest{})
		if !started {
			if err != nil {
				t.Errorf("apply after the delete of a Run that was never invoked: %v, want the App forgotten", err)
			}
			continue
		}
		refused(t, err, render.ReasonRefsNotReady)
		if _, err := e.record(svcAPI, "App", "web"); err != nil {
			t.Errorf("the App after the refused apply: %v", err)
		}
	}
}

func TestACompositionThatDoesNotRenderAndNeverRanIsForgotten(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, siteFiles(""))
	db := e.object("Db", "main", "{}")
	site := e.site(`{"dbTest": {}, "webTest": {}}`, map[string]string{})
	site.Spec["webTest"] = map[string]any{"note": "${refs['db/main'].status.outputs.host}"}
	if _, err := e.try(apply.Request{Objects: []object.Object{db, site}, SaveOnly: true}); err != nil {
		t.Fatal(err)
	}
	res, err := e.delete(site)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Runs) != 0 || !slices.Equal(res.Changes[0].Warnings, []string{warnNeverRun}) {
		t.Errorf("delete = %+v, runs %v; want the Site forgotten with a warning", res.Changes, res.Runs)
	}
	if _, ok := e.lookup(site); ok {
		t.Error("the Site is still there")
	}
}
