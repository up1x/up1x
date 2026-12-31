package apply_test

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
)

// The manifests of patchedEnv: the Run of a Db fails unless the Overlay works patches it.
const (
	dbBase = "---\napiVersion: svc.example.com/v1\nkind: Db\nmetadata: { name: main, labels: { tier: db%s } }\nspec: { size: 1, test: { do: fail } }\n"
	works  = "---\napiVersion: up1x.dev/v1alpha1\nkind: Overlay\nmetadata: { name: works }\n" +
		"spec: { target: { kind: Db, %s }, patch: { spec: { test: { do: succeed } } } }\n"
	byName1 = "name: main"
	byTier  = "labelSelector: { tier: db }"
)

// patchedEnv applies the workspace of svcFiles with the manifests more, waits for the Runs
// that this makes, and returns the entry file without more.
func patchedEnv(t *testing.T, more string, files map[string]string, layer *apply.Layer) (*wsEnv, *runner, string) {
	t.Helper()
	all := maps.Clone(svcFiles())
	without := all["up1x.yaml"]
	all["up1x.yaml"] = without + more
	maps.Copy(all, files)
	e := newWorkspace(t, all)
	conf(t, e, "one")
	e.trust()
	res := e.apply(apply.WorkspaceRequest{Layer: layer})
	e.ws.Current = res.Installed
	e.current.Store(res.Installed)
	x := &runner{t: t, store: e.store, executor: startExecutor(t, e.store, e.current.Load, "svc", svcKinds, svcActions)}
	x.succeed(res.Runs...)
	return e, x, without
}

// conf writes content to web.conf, which a spec may name.
func conf(t *testing.T, e *wsEnv, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(e.store.Workspace(), "web.conf"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// succeed hands the Runs named names to the Executor, and checks that they succeed.
func (e *runner) succeed(names ...string) {
	e.t.Helper()
	for _, n := range names {
		e.executor.Submit(n)
	}
	for _, n := range names {
		if c := e.settled(n); c.Status.Phase != kinds.PhaseSucceeded {
			e.t.Fatalf("%s of %s = %s %+v, want Succeeded", c.Spec.Action, c.Spec.Target.Name, c.Status.Phase, c.Status.Error)
		}
	}
}

// did returns the actions of the Runs on the object rec, oldest first.
func (e *runner) did(rec store.Record) string {
	e.t.Helper()
	var out []string
	err := e.store.Tx(e.t.Context(), func(tx *store.Tx) error {
		for _, step := range []string{run.LifecycleConverge, run.LifecycleDelete} {
			cs, err := run.ForTarget(e.t.Context(), tx, rec.Object.Metadata.UID, step)
			if err != nil {
				return err
			}
			for _, c := range cs {
				out = append(out, c.Spec.Action)
			}
		}
		return nil
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return fmt.Sprint(out)
}

// db returns the record of the Db named name.
func (e *wsEnv) db(name string) store.Record {
	e.t.Helper()
	rec, err := e.record(svcAPI, "Db", name)
	if err != nil {
		e.t.Fatal(err)
	}
	return rec
}

func TestAnObjectThatGoesWithItsOverlayIsDeletedAsTheOverlayMadeIt(t *testing.T) {
	t.Parallel()
	unfit := "---\napiVersion: svc.example.com/v1\nkind: Db\nmetadata: { name: main }\nspec: { size: one }\n" +
		"---\napiVersion: up1x.dev/v1alpha1\nkind: Overlay\nmetadata: { name: works }\nspec: { target: { kind: Db, name: main }, patch: { spec: { size: 2 } } }\n"
	for name, tc := range map[string]struct {
		more string
		// noPrune first applies that without the prune.
		noPrune bool
	}{
		"in one apply":                         {more: fmt.Sprintf(dbBase, "") + fmt.Sprintf(works, byName1)},
		"when it fits its kind with it only":   {more: unfit},
		"when the prune waits for a later one": {more: fmt.Sprintf(dbBase, "") + fmt.Sprintf(works, byName1), noPrune: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, x, without := patchedEnv(t, tc.more, nil, nil)
			main := e.db("main")
			e.write("up1x.yaml", without)
			if tc.noPrune {
				if res := e.apply(apply.WorkspaceRequest{NoPrune: true}); len(res.Runs) != 0 || res.PrunePostponed != 1 {
					t.Errorf("the apply without a prune = %+v, want no Run", res)
				}
			}
			for _, dry := range []bool{true, false} {
				res := e.apply(apply.WorkspaceRequest{DryRun: dry})
				if c := change(t, res.Changes, "Db"); c.Op != apply.OpDelete || c.Prune == nil || c.Converge != nil || len(c.Diff) != 0 {
					t.Errorf("dry run %t: change of the Db = %+v, want its delete alone", dry, c)
				}
				if !dry {
					x.succeed(res.Runs...)
				}
			}
			if did := x.did(main); did != "[up down]" {
				t.Errorf("Runs on the Db = %s, want one converge and one delete", did)
			}
		})
	}
}

func TestAnObjectThatGoesAsItsKindGetsADefaultIsDeletedWithIt(t *testing.T) {
	t.Parallel()
	const def = "pkgs/svc/defs/db.yaml"
	e, x, without := patchedEnv(t, fmt.Sprintf(dbBase, "")+fmt.Sprintf(works, byName1), nil, nil)
	main := e.db("main")
	e.write(def, strings.NewReplacer("size: { type: integer }", "size: { type: integer }\n            forever: { type: boolean, default: false }",
		"    - name: down\n", "    - name: down\n      traitsWhen: [{ when: self.spec.forever, set: { reversibility: irreversible } }]\n").Replace(svcFiles()[def]))
	e.write("up1x.yaml", without)
	res := e.applied(nil)
	if c := e.db("main").Effective; fmt.Sprint(c["forever"]) != "false" || fmt.Sprint(c["test"]) != "map[do:succeed]" {
		t.Errorf("what is deleted = %v, want it as it was, with the default", c)
	}
	x.succeed(res.Runs...)
	if did := x.did(main); did != "[up down]" {
		t.Errorf("Runs on the Db = %s, want one converge and one delete", did)
	}
}

func TestAnotherObjectOfAnOverlayThatGoesConvergesWithoutIt(t *testing.T) {
	t.Parallel()
	const other = "---\napiVersion: svc.example.com/v1\nkind: Db\nmetadata: { name: other, labels: { tier: db } }\nspec: { test: { do: status } }\n"
	e, x, without := patchedEnv(t, fmt.Sprintf(dbBase, "")+other+fmt.Sprintf(works, byTier), nil, nil)
	main := e.db("main")
	e.write("up1x.yaml", without+other)
	res := e.applied(nil)
	x.succeed(res.Runs...)
	if did := x.did(main); did != "[up down]" {
		t.Errorf("Runs on what is deleted = %s, want one converge and one delete", did)
	}
	rec := e.db("other")
	if did := x.did(rec); did != "[up up]" || fmt.Sprint(rec.Effective["test"]) != "map[do:status]" {
		t.Errorf("the other Db = %v after %s, want it converged again without the patch", rec.Effective, did)
	}
}

func TestAnotherLayerLeavesWhatIsBeingDeletedAsItWas(t *testing.T) {
	t.Parallel()
	const other = "---\napiVersion: svc.example.com/v1\nkind: Db\nmetadata: { name: other, labels: { tier: db } }\nspec: { test: { do: status } }\n"
	layer := fmt.Sprintf(works, byTier)[len("---\n"):]
	e, x, without := patchedEnv(t, fmt.Sprintf(dbBase, ", hold: \"yes\"")+other, map[string]string{"up1x.prod.yaml": layer}, &apply.Layer{Name: "prod"})
	main := e.db("main")
	e.write("up1x.yaml", without+other)
	goes := e.applied(x).Runs
	if len(goes) != 1 {
		t.Fatalf("Runs = %v, want the delete", goes)
	}
	x.awaiting(goes[0])
	res := e.apply(apply.WorkspaceRequest{Layer: &apply.Layer{None: true}})
	for _, n := range res.Runs {
		if c := x.run(n); c.Spec.Target.Name != "other" && n != goes[0] {
			t.Errorf("the other layer made %s of %s", c.Spec.Action, c.Spec.Target.Name)
		}
	}
	x.approve(goes[0])
	x.succeed(goes...)
	if did := x.did(main); did != "[up down]" {
		t.Errorf("Runs on what is deleted = %s, want one converge and one delete", did)
	}
	if rec := e.db("other"); x.did(rec) != "[up up]" {
		t.Errorf("Runs on the other Db = %s, want it converged again", x.did(rec))
	}
}

func TestAnOverlayThatChangesWhileADeleteWaitsLeavesItAsItWas(t *testing.T) {
	t.Parallel()
	patch := func(name, kind, target, patch string) object.Object {
		o := overlay(t, name, `"name": "`+target+`"`, patch)
		o.Spec["target"].(map[string]any)["kind"] = kind
		return o
	}
	for name, tc := range map[string]struct {
		kind, spec string
		// was is there before the delete, and is comes while that waits.
		was, is *object.Object
		// effective is the field that the Overlay changes, and what it is once the
		// object converges with it.
		field, effective string
	}{
		"a new one": {
			kind: "Db", spec: `{"size": 1}`, is: new(patch("late", "Db", "goes", `{"spec": {"size": 5}}`)), field: "size", effective: "5",
		},
		"one that changes": {
			kind: "Db", spec: `{"size": 1}`, was: new(patch("late", "Db", "goes", `{"spec": {"size": 4}}`)),
			is: new(patch("late", "Db", "goes", `{"spec": {"size": 5}}`)), field: "size", effective: "5",
		},
		"one with a label and an annotation too": {
			kind: "Db", spec: `{"size": 1}`,
			is: new(patch("late", "Db", "goes", `{"metadata": {"labels": {"keep": "yes"}, "annotations": {"a": "b"}}, "spec": {"size": 5}}`)), field: "size", effective: "5",
		},
		"one with which it reads another object": {
			kind: "App", spec: `{"db": "db/main"}`, is: new(patch("late", "App", "goes", `{"spec": {"db": "db/spare"}}`)), field: "db", effective: "db/spare",
		},
		"one of a Composition": {
			kind: "Shop", spec: `{"db": "db/main"}`, is: new(patch("late", "Shop", "goes", `{"spec": {"db": "db/spare"}}`)), field: "db", effective: "db/spare",
		},
	} {
		for _, approved := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, approved %t", name, approved), func(t *testing.T) {
				t.Parallel()
				e := newLifecycleEnvWith(t, shopFiles())
				goes := e.object(tc.kind, "goes", tc.spec)
				goes.Metadata.Labels = map[string]string{"hold": "yes"}
				objs := []object.Object{e.object("Db", "main", `{}`), e.object("Db", "spare", `{}`), goes}
				if tc.was != nil {
					objs = append(objs, *tc.was)
				}
				e.succeed(e.apply(objs...).Runs...)
				before, _ := e.lookup(goes)
				res, err := e.delete(goes)
				if err != nil {
					t.Fatal(err)
				}
				e.awaiting(res.Runs[0])

				if late := e.apply(*tc.is); len(late.Runs) != 0 || len(late.Changes) != 1 {
					t.Errorf("the apply of the Overlay = %+v, want it alone, without a Run", late)
				}
				rec, _ := e.lookup(goes)
				if fmt.Sprint(rec.Effective) != fmt.Sprint(before.Effective) || rec.Object.Metadata.Generation != before.Object.Metadata.Generation {
					t.Errorf("what is deleted = %v, want %v as before", rec.Effective, before.Effective)
				}
				if approved {
					e.approve(res.Runs[0])
					e.succeed(res.Runs[0])
					if _, ok := e.lookup(goes); ok {
						t.Error("the object is still there")
					}
					return
				}
				e.reject(res.Runs[0])
				again := e.apply(goes)
				if len(again.Runs) != 1 {
					t.Fatalf("Runs of the next apply = %v, want the converge", again.Runs)
				}
				e.succeed(again.Runs...)
				if rec, _ = e.lookup(goes); fmt.Sprint(rec.Effective[tc.field]) != tc.effective || converged(rec) != rec.Object.Metadata.Generation {
					t.Errorf("after the next apply = %v, converged at %d of %d; want %s %s", rec.Effective, converged(rec), rec.Object.Metadata.Generation, tc.field, tc.effective)
				}
			})
		}
	}
}

func TestADeleteIsJudgedByTheOverlayThatMadeTheObject(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnv(t)
	db, by := e.object("Db", "main", `{}`), resizing(t, "main")
	db.Metadata.Labels = map[string]string{"hold": "yes"}
	e.succeed(e.apply(db).Runs...)
	res, err := e.try(apply.Request{Objects: []object.Object{by}, FieldManager: "mcp", Principal: agent})
	if err != nil {
		t.Fatal(err)
	}
	e.succeed(res.Runs...)
	if res, err = e.delete(db); err != nil {
		t.Fatal(err)
	}
	e.awaiting(res.Runs[0])
	// The files take it over, with nothing in it: what the agent wrote is what is deleted.
	none := by
	none.Spec = map[string]any{"target": by.Spec["target"], "patch": map[string]any{}}
	if _, err := e.try(apply.Request{Objects: []object.Object{none}, Force: true}); err != nil {
		t.Fatal(err)
	}
	rec, _ := e.lookup(db)
	rd, _, err := render.ReadRendered(rec)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(rec.Effective["size"]) != "5" || len(rd.APIContribution) != 1 || rd.APIContribution[0].Overlay != by.Metadata.Name {
		t.Errorf("size %v, written through the API by %+v; want what the agent wrote, told as that", rec.Effective["size"], rd.APIContribution)
	}
	e.approve(res.Runs[0])
	e.succeed(res.Runs...)
}

func TestAnOverlayOfAnotherObjectGoesWhileADeleteWaits(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnv(t)
	held, spare := e.object("Db", "main", `{"size": 1}`), resizing(t, "spare")
	held.Metadata.Labels = map[string]string{"hold": "yes"}
	e.succeed(e.apply(held, e.object("Db", "spare", `{}`), spare).Runs...)
	waiting, err := e.delete(held)
	if err != nil {
		t.Fatal(err)
	}
	e.awaiting(waiting.Runs[0])
	late := resizing(t, "main")
	e.apply(late)
	// Neither shapes what is deleted, which was made before the second.
	for _, o := range []object.Object{spare, late} {
		res, err := e.delete(o)
		if err != nil {
			t.Fatalf("delete of %s: %v", o.Metadata.Name, err)
		}
		e.succeed(res.Runs...)
	}
	e.approve(waiting.Runs[0])
	e.succeed(waiting.Runs...)
}

func TestAnObjectWhosePruneWasRejectedRendersWithTheOverlaysOfNow(t *testing.T) {
	t.Parallel()
	const held = "---\napiVersion: svc.example.com/v1\nkind: Db\nmetadata: { name: main, labels: { hold: \"yes\" } }\nspec: { test: { do: status } }\n"
	patch := fmt.Sprintf(works, byName1)
	e, x, without := patchedEnv(t, held+patch, nil, nil)
	e.write("up1x.yaml", without+patch)
	goes := e.applied(x).Runs
	x.awaiting(goes[0])
	if err := x.answer(goes[0], kinds.AnswerReject); err != nil {
		t.Fatal(err)
	}
	x.settled(goes[0])

	e.write("up1x.yaml", without)
	res := e.applied(nil)
	if len(res.Held) != 1 || len(res.Runs) != 1 {
		t.Fatalf("the next apply holds %+v and made the Runs %v, want the Db held and its converge", res.Held, res.Runs)
	}
	x.succeed(res.Runs...)
	if rec := e.db("main"); fmt.Sprint(rec.Effective["test"]) != "map[do:status]" || converged(rec) != rec.Object.Metadata.Generation {
		t.Errorf("the Db that stays = %v, converged at %d of %d; want it without the patch", rec.Effective, converged(rec), rec.Object.Metadata.Generation)
	}
}

func TestAnObjectGoesInTheApplyThatRemovesTheKindOfAnOverlay(t *testing.T) {
	t.Parallel()
	const note = "---\napiVersion: up1x.dev/v1alpha1\nkind: Overlay\nmetadata: { name: notes }\nspec: { target: { kind: Note, name: any }, patch: { spec: { email: a } } }\n"
	files := map[string]string{
		"pkgs/notes/up1x-package.yaml": "package: { name: notes, version: 1.0.0 }\ndefinitions: [\"defs/*.yaml\"]\n",
		"pkgs/notes/defs/note.yaml": strings.NewReplacer("Person", "Note", "people", "notes", "person", "note", "svc.example.com", "notes.example.com").
			Replace(svcFiles()["pkgs/svc/defs/person.yaml"]),
	}
	entry := strings.Replace(svcFiles()["up1x.yaml"], "[./pkgs/svc]", "[./pkgs/svc, ./pkgs/notes]", 1) +
		fmt.Sprintf(dbBase, "") + fmt.Sprintf(works, byName1) + note
	files["up1x.yaml"] = entry
	e, x, without := patchedEnv(t, "", files, nil)
	main := e.db("main")
	e.write("up1x.yaml", without)
	x.succeed(e.applied(nil).Runs...)
	if did := x.did(main); did != "[up down]" {
		t.Errorf("Runs on the Db = %s, want one converge and one delete", did)
	}
}

func TestADeleteTakesTheFilesAndTheOutputsThatTheObjectWasMadeWith(t *testing.T) {
	t.Parallel()
	const db = "---\napiVersion: svc.example.com/v1\nkind: Db\nmetadata: { name: db }\nspec: { test: { do: status, status: { outputs: { host: db.local } } } }\n"
	app := "---\napiVersion: svc.example.com/v1\nkind: App\nmetadata: { name: web }\nspec: { host: \"${refs['db/db'].status.outputs.host}\", config: web.conf }\n" +
		"---\napiVersion: up1x.dev/v1alpha1\nkind: Overlay\nmetadata: { name: size }\nspec: { target: { kind: App, name: web }, patch: { spec: { size: 5 } } }\n"
	files := map[string]string{"pkgs/svc/defs/app.yaml": strings.Replace(svcFiles()["pkgs/svc/defs/app.yaml"],
		"            size: { type: integer }\n", "            size: { type: integer }\n            config: { type: string, format: up1x-file }\n", 1)}
	e, x, without := patchedEnv(t, db+app, files, nil)
	web, err := e.record(svcAPI, "App", "web")
	if err != nil {
		t.Fatal(err)
	}
	conf(t, e, "two")
	e.write("up1x.yaml", without+db)
	res := e.applied(nil)
	if c := change(t, res.Changes, "App"); c.Prune == nil || len(res.Runs) != 1 {
		t.Fatalf("the apply = %+v, want the delete of the App alone", res.Changes)
	}
	now, err := e.record(svcAPI, "App", "web")
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(now.Effective) != fmt.Sprint(web.Effective) || web.Effective["host"] != "db.local" {
		t.Errorf("what is deleted = %v, want %v", now.Effective, web.Effective)
	}
	x.succeed(res.Runs...)
}
