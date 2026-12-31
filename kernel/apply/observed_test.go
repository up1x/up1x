package apply_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
)

// says returns obj with the annotation that says it is managed or observed.
func says(obj object.Object, ownership object.Ownership) object.Object {
	obj.Metadata.Annotations = map[string]string{object.AnnotationOwnership: string(ownership)}
	return obj
}

func observed(obj object.Object) object.Object { return says(obj, object.Observed) }

func TestAnObservedObjectIsOnlyReadUntilItNoLongerSaysSo(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnv(t)
	db := e.object("Db", "main", `{"size": 1}`)
	if res := e.apply(observed(db)); len(res.Runs) != 0 {
		t.Errorf("apply of an observed Db made the Runs %v, want none", res.Runs)
	}
	rec, _ := e.lookup(db)
	if got := rec.Object.Status[apply.StatusOwnership]; got != "observed" {
		t.Errorf("status.ownership = %v, want observed", got)
	}
	e.deletes(0, db)
	e.gone(db)

	// Without the annotation up1x manages it again, and so with managed.
	for _, managed := range []object.Object{db, says(db, object.Managed)} {
		e.apply(observed(db))
		res := e.apply(managed)
		if len(res.Runs) != 1 {
			t.Fatalf("apply of a Db that is managed again made the Runs %v, want its converge", res.Runs)
		}
		e.succeeded(res.Runs[0])
		if rec, _ := e.lookup(db); rec.Object.Status[apply.StatusOwnership] != nil {
			t.Errorf("status = %v, want no ownership any more", rec.Object.Status)
		}
		e.succeeded(e.deletes(1, db)[0])
		e.gone(db)
	}
}

// endsUnstarted checks that the Run named name ends Stale without a start.
func (e *lcEnv) endsUnstarted(name string) {
	e.t.Helper()
	if c := e.settled(name); c.Status.Phase != kinds.PhaseStale || c.Status.StartedAt != "" {
		e.t.Errorf("%s of what is only read now = %s, started %q; want Stale, never started", c.Spec.Action, c.Status.Phase, c.Status.StartedAt)
	}
}

func TestARunThatWaitsForApprovalNeverStartsOnceItsObjectIsObserved(t *testing.T) {
	t.Parallel()
	t.Run("converge", func(t *testing.T) {
		t.Parallel()
		e := newLifecycleEnv(t)
		db := asking(e.object("Db", "main", `{"size": 1}`))
		converge := e.apply(db).Runs[0]
		e.awaiting(converge)
		e.apply(observed(db))
		// The approval may still come before the Executor looks at the Run again.
		if err := e.answer(converge, kinds.AnswerApprove); err != nil {
			t.Fatal(err)
		}
		e.endsUnstarted(converge)
	})
	t.Run("delete", func(t *testing.T) {
		t.Parallel()
		e := newLifecycleEnv(t)
		db := holding(e.object("Db", "main", `{"size": 1}`))
		e.succeeded(e.apply(db).Runs[0])
		deletion := e.deletes(1, db)[0]
		e.awaiting(deletion)
		e.apply(observed(db))
		if err := e.answer(deletion, kinds.AnswerApprove); err == nil {
			t.Error("approving the delete of what is only read now worked")
		}
		e.endsUnstarted(deletion)
		e.waitsFor(db)
	})
}

func TestARunThatWaitsForItsTurnNeverStartsOnceItsObjectIsObserved(t *testing.T) {
	t.Parallel()
	for name, waits := range map[string]func(e *lcEnv, db func(size int) object.Object) string{
		"converge": func(e *lcEnv, db func(int) object.Object) string { return e.apply(db(2)).Runs[0] },
		"delete":   func(e *lcEnv, db func(int) object.Object) string { return e.deletes(1, db(1))[0] },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newLifecycleEnv(t)
			release := filepath.Join(t.TempDir(), "release")
			db := func(size int) object.Object {
				return e.object("Db", "main", fmt.Sprintf(`{"size": %d, "test": {"do": "wait", "file": %q}}`, size, release))
			}
			first := e.apply(db(1)).Runs[0]
			e.eventually("the first converge to run", func() bool { _, err := os.Stat(release + ".started"); return err == nil })
			next := waits(e, db)
			e.eventually("the "+name+" to wait for its lease", func() bool { return run.StateOf(e.run(next).Status).Condition == run.WaitingForLock })
			e.apply(observed(db(1)))
			if err := os.WriteFile(release, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			e.settled(first)
			e.endsUnstarted(next)
			if _, ok := e.lookup(db(1)); !ok {
				t.Error("the Db is gone")
			}
		})
	}
}

func TestTheFilesSayThatAVolumeIsObserved(t *testing.T) {
	t.Parallel()
	const legacy = "volumes:\n  data:\n    name: compose_data\n    metadata: { annotations: { up1x.dev/ownership: observed } }\n" +
		"---\napiVersion: runtime.up1x.dev/v1alpha1\nkind: Volume\nmetadata: { name: legacy, annotations: { up1x.dev/ownership: observed } }\n"
	e := newOfficial(t, legacy)
	// Only built-in objects of the Packages get Runs.
	noRunOfAVolume := func(changes []apply.Change) {
		t.Helper()
		volumes := 0
		for _, ch := range changes {
			if ch.Target.Kind == "Volume" {
				volumes++
				if ch.Converge != nil || ch.Prune != nil {
					t.Errorf("%s of %s made a Run", ch.Op, ch.Target.Name)
				}
			}
		}
		if volumes != 2 {
			t.Errorf("changes = %+v, want those of both Volumes", changes)
		}
	}
	noRunOfAVolume(e.apply(apply.WorkspaceRequest{}).Changes)
	for _, name := range []string{"data", "legacy"} {
		rec, err := e.record("runtime.up1x.dev/v1alpha1", "Volume", name)
		if err != nil {
			t.Fatal(err)
		}
		if !rec.Object.Metadata.Observed() || rec.Object.Status[apply.StatusOwnership] != "observed" {
			t.Errorf("Volume %s = %+v with the status %v, want it observed", name, rec.Object.Metadata, rec.Object.Status)
		}
	}
	e.write("up1x.yaml", officialEntry)
	noRunOfAVolume(e.apply(apply.WorkspaceRequest{}).Changes)
	if keys := e.keys(); slices.ContainsFunc(keys, func(k string) bool { return k == "Volume/data" || k == "Volume/legacy" }) {
		t.Errorf("after the prune the store has %v, want no Volume", keys)
	}
}

func TestAnotherFieldManagerCannotChangeWhetherAnObjectIsObserved(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	host := e.object("Host", "build", `{}`)
	e.apply(root, upik, observed(host))
	_, err := e.try(apply.Request{FieldManager: "mcp", Principal: agent, Objects: []object.Object{says(host, object.Managed)}})
	ae := refused(t, err, apply.ReasonFieldConflict)
	want := apply.ConflictDetails{Conflicts: []apply.Conflict{{
		Target: render.ObjectRef{APIVersion: host.APIVersion, Kind: "Host", Name: "build"}, Field: "/metadata/annotations/up1x.dev~1ownership", Owner: root,
	}}}
	if diff := cmp.Diff(want, ae.Details); diff != "" {
		t.Errorf("details (-want +got):\n%s", diff)
	}
	// One that sends nothing about it leaves it.
	e.apply("mcp", agent, host)
	if !e.get(host).Object.Metadata.Observed() {
		t.Error("the Host is not observed any more")
	}
	if _, err := e.try(apply.Request{FieldManager: "cli", Principal: upik, Force: true, Objects: []object.Object{says(host, object.Managed)}}); err != nil {
		t.Fatalf("force by a user: %v", err)
	}
	if rec := e.get(host); rec.Object.Metadata.Observed() || rec.Owners.Annotations[object.AnnotationOwnership] != "cli" {
		t.Errorf("after force: %v owned by %v, want it managed, as cli says", rec.Object.Metadata.Annotations, rec.Owners.Annotations)
	}
}

// crewFiles are the files of a Crew, a Composition of the Db db and of a Box, which is one
// of a Db again, and of the children more.
func crewFiles(more string) map[string]string {
	files := pairFiles(byName)
	files["pkgs/svc/defs/box.yaml"] = composedKind("Box", "boxes", "size: { type: integer }",
		"    - { id: db, template: { apiVersion: svc.example.com/v1, kind: Db, spec: { size: \"${self.spec.size}\" } } }\n")
	files["pkgs/svc/defs/crew.yaml"] = composedKind("Crew", "crews", "size: { type: integer }",
		"    - { id: db, template: { apiVersion: svc.example.com/v1, kind: Db, spec: { size: 1 } } }\n"+more)
	return files
}

const crewBox = "    - { id: box, template: { apiVersion: svc.example.com/v1, kind: Box, spec: { size: 2 } } }\n"

func TestAChildThatItsCompositionHasCannotSayWhetherItIsObserved(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, crewFiles(crewBox))
	crew := e.object("Crew", "shop", `{}`)
	e.converge(crew)
	for id, parent := range map[string]string{"db": "Crew/shop", "box": "Crew/shop", "box-db": "Box/shop-box"} {
		kind := "Db"
		if id == "box" {
			kind = "Box"
		}
		child := e.object(kind, "shop-"+id, `{}`)
		before, ok := e.lookup(child)
		if !ok {
			t.Fatalf("%s is not stored", id)
		}
		for _, ownership := range []object.Ownership{object.Observed, object.Managed} {
			for _, sent := range [][]object.Object{{says(child, ownership)}, {crew, says(child, ownership)}} {
				_, err := e.try(apply.Request{Objects: sent, FieldManager: "mcp", Principal: agent})
				ae := refused(t, err, apply.ReasonReservedLabel)
				for _, want := range []string{child.Kind + "/" + child.Metadata.Name, parent, object.AnnotationOwnership} {
					if !strings.Contains(ae.Message, want) {
						t.Errorf("%s with %s: %q does not name %s", id, ownership, ae.Message, want)
					}
				}
			}
		}
		if after, _ := e.lookup(child); after.Object.Metadata.ResourceVersion != before.Object.Metadata.ResourceVersion {
			t.Errorf("%s was written: %+v", id, after.Object.Metadata)
		}
	}
	if runs := e.runs(crew, run.LifecycleConverge); len(runs) != 1 {
		t.Errorf("the Crew has %d converges, want the first alone", len(runs))
	}
}

func TestAChildThatItsCompositionNoLongerHasMayBeObservedAndIsThenOnlyForgotten(t *testing.T) {
	t.Parallel()
	for name, parentGoes := range map[string]bool{"the parent is there": false, "the parent is deleted": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newLifecycleEnvWith(t, crewFiles(crewBox))
			crew := e.object("Crew", "shop", `{}`)
			e.converge(crew)
			e.stop()
			next, _ := newEnvOn(t, e.store, crewFiles(""), nil)
			next.converge(crew)
			if parentGoes {
				res, err := next.delete(crew)
				if err != nil || len(res.Runs) != 1 {
					t.Fatalf("delete of the Crew = %+v, %v; want one Run", res, err)
				}
				next.succeeded(res.Runs[0])
			}
			for _, child := range []object.Object{next.object("Db", "shop-box-db", `{}`), next.object("Box", "shop-box", `{}`)} {
				was, ok := next.lookup(child)
				if !ok {
					t.Fatalf("%s is not stored", child.Metadata.Name)
				}
				for _, obj := range []object.Object{says(child, object.Managed), child, observed(child)} {
					if _, err := next.try(apply.Request{Objects: []object.Object{obj}, FieldManager: "cli"}); err != nil {
						t.Fatalf("apply of %s, which is left, with %v: %v", child.Metadata.Name, obj.Metadata.Annotations, err)
					}
				}
				sized := next.object("Db", child.Metadata.Name, `{"size": 7}`)
				sized.Kind = child.Kind
				if _, err := next.try(apply.Request{Objects: []object.Object{sized}, FieldManager: "cli"}); err == nil {
					t.Errorf("apply of another spec for %s, which nothing renders, worked", child.Metadata.Name)
				}
				rec, _ := next.lookup(child)
				if got := rec.Object.Status[apply.StatusOwnership]; got != "observed" {
					t.Errorf("status.ownership of %s = %v, want observed", child.Metadata.Name, got)
				}
				if diff := cmp.Diff(was.Effective, rec.Effective); diff != "" {
					t.Errorf("spec of %s (-was +is):\n%s", child.Metadata.Name, diff)
				}
				invoked := next.invoked(rec)
				next.deletes(0, child)
				next.gone(child)
				if n := next.invoked(rec); n != invoked {
					t.Errorf("the delete of %s was invoked", child.Metadata.Name)
				}
			}
		})
	}
}

// observedLeft applies obj, a Composition whose child extra with has and without does not, with
// each of these in turn: with, without, and with again. It says that extra is observed while obj
// does not have it, once a Run of action on it was invoked. It returns the env of now.
func observedLeft(t *testing.T, with, without map[string]string, obj, extra object.Object, action string) *lcEnv {
	t.Helper()
	e := newLifecycleEnvWith(t, with)
	e.converge(obj)
	rec, ok := e.lookup(extra)
	if !ok {
		t.Fatalf("%s is not stored", extra.Metadata.Name)
	}
	if e.invoked(rec) == 0 {
		e.succeeded(e.request(rec.Object, action))
	}
	e.stop()
	e, _ = newEnvOn(t, e.store, without, nil)
	e.converge(obj)
	e.apply(observed(extra))
	e.stop()
	e, _ = newEnvOn(t, e.store, with, nil)
	return e
}

func TestACompositionDoesNotRenderWhileAChildOfItIsObserved(t *testing.T) {
	t.Parallel()
	one := func(id, kind string) string {
		return "    - { id: " + id + ", template: { apiVersion: svc.example.com/v1, kind: " + kind + ", spec: { size: 3 } } }\n"
	}
	extra := one("extra", "Db")
	bySteps := func(more string, on ...string) map[string]string {
		var steps string
		for _, id := range on {
			steps += "        - { target: compose/" + id + ", action: notify }\n"
		}
		files := convergeFiles("size: { type: integer }", one("box", "Node")+more, makeAndDrop,
			"    - name: make\n      steps:\n"+steps+"    - name: drop\n      steps:\n"+steps)
		files["pkgs/svc/defs/crew.yaml"] = composedKind("Crew", "crews", "size: { type: integer }", one("job", "Job"))
		return files
	}
	nested := func(more string) map[string]string {
		files := crewFiles(crewBox)
		files["pkgs/svc/defs/box.yaml"] = composedKind("Box", "boxes", "size: { type: integer }", one("db", "Db")+more)
		return files
	}
	of := func(kind, name string, spec map[string]any) object.Object {
		return object.Object{APIVersion: "svc.example.com/v1", Kind: kind, Metadata: object.Meta{Name: name}, Spec: spec}
	}
	for name, tc := range map[string]struct {
		with, without map[string]string
		obj, extra    object.Object
		action        string
		// converges is how often a converge of obj runs an action of extra.
		converges int
	}{
		"one that converges its children": {crewFiles(extra), crewFiles(""), of("Crew", "shop", nil), of("Db", "shop-extra", nil), "up", 1},
		"one inside another, that converges by steps": {
			bySteps(one("extra", "Node"), "box", "extra"), bySteps("", "box"), of("Crew", "shop", nil), of("Node", "shop-job-extra", nil), "notify", 1,
		},
		"one without a converge": {leftFiles(leftSteps), leftFiles(""), of("Team", "shop", map[string]any{"email": "a"}), of("Step", "shop-ran", nil), "up", 0},
		"one inside another":     {nested(extra), nested(""), of("Crew", "shop", nil), of("Db", "shop-box-extra", nil), "up", 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := observedLeft(t, tc.with, tc.without, tc.obj, tc.extra, tc.action)
			rec, _ := e.lookup(tc.extra)
			invoked, runs := e.invoked(rec), len(e.runsOn(tc.obj))
			refused := func(what string, err error) {
				t.Helper()
				if err == nil {
					t.Errorf("%s worked", what)
					return
				}
				for _, want := range []string{tc.extra.Kind + "/" + tc.extra.Metadata.Name, "up1x.dev/ownership"} {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("%s: %q does not name %s", what, err, want)
					}
				}
			}
			untouched := func() {
				t.Helper()
				if n, m := e.invoked(rec), len(e.runsOn(tc.obj)); n != invoked || m != runs {
					t.Errorf("%d Runs on the child were invoked, and its parent has %d; want %d and %d as before", n, m, invoked, runs)
				}
			}
			_, err := e.try(apply.Request{Objects: []object.Object{tc.obj}})
			refused("the apply", err)
			_, err = e.delete(tc.obj)
			refused("the delete", err)
			_, err = e.tryRequest(rec.Object, tc.action)
			refused("a Run on the child", err)
			_, err = e.try(apply.Request{Objects: []object.Object{says(tc.extra, "managed")}})
			refused("the apply of the child as managed", err)
			untouched()

			// Without the annotation up1x manages it again.
			if _, err := e.try(apply.Request{Objects: []object.Object{tc.extra}}); err != nil {
				t.Fatalf("apply of the child without the annotation: %v", err)
			}
			if rec, _ := e.lookup(tc.extra); rec.Object.Metadata.Observed() || rec.Object.Status[apply.StatusOwnership] != nil {
				t.Errorf("the child is still observed: %v %v", rec.Object.Metadata.Annotations, rec.Object.Status)
			}
			untouched()
			e.converge(tc.obj)
			if n := e.invoked(rec) - invoked; n != tc.converges {
				t.Errorf("the converge ran %d actions of the child, want %d", n, tc.converges)
			}
			e.succeeded(e.deletes(1, tc.obj)[0])
			e.gone(tc.obj, tc.extra)
			if n := e.invoked(rec) - invoked - tc.converges; n != 1 {
				t.Errorf("the delete ran %d actions of the child, want one", n)
			}
		})
	}
}

// observedCrew is the Crew shop with the labels labels, whose Db shop-extra is observed, on the
// store of one whose Definition has no extra: do is what happens there.
func observedCrew(t *testing.T, labels map[string]string, do func(e *lcEnv, crew object.Object)) (e *lcEnv, crew, extra object.Object) {
	t.Helper()
	with := crewFiles("    - { id: extra, template: { apiVersion: svc.example.com/v1, kind: Db, spec: { size: 3 } } }\n")
	e = newLifecycleEnvWith(t, with)
	crew, extra = e.object("Crew", "shop", `{}`), e.object("Db", "shop-extra", `{}`)
	crew.Metadata.Labels = labels
	e.converge(crew)
	e.stop()
	e, _ = newEnvOn(t, e.store, crewFiles(""), nil)
	e.converge(crew)
	e.apply(observed(extra))
	if do != nil {
		do(e, crew)
	}
	e.stop()
	e, _ = newEnvOn(t, e.store, with, nil)
	return e, crew, extra
}

func TestACompositionSaysThatAChildOfItIsObservedUntilThatIsManagedAgain(t *testing.T) {
	t.Parallel()
	e, crew, extra := observedCrew(t, nil, nil)
	if made := e.outputs(e.object("Db", "shop-db", `{}`), map[string]any{"host": "db.local"}); len(made) != 0 {
		t.Errorf("a child that drifts made the Runs %v, want none", made)
	}
	e.failsToRender(crew, "child extra is Db/shop-extra, which is observed")
	// It stays as it was, so an apply of it as it is only says so again.
	res := e.apply(crew)
	if len(res.Runs) != 0 || len(res.Changes) != 1 || len(res.Changes[0].Warnings) != 1 || !strings.Contains(res.Changes[0].Warnings[0], "Db/shop-extra") {
		t.Errorf("apply = %+v with the Runs %v, want a warning that names the child", res.Changes, res.Runs)
	}
	if _, err := e.delete(crew); err == nil || !strings.Contains(err.Error(), "Db/shop-extra") {
		t.Errorf("delete = %v, want it refused", err)
	}
	e.apply(extra)
	e.converge(crew)
	if rec, _ := e.lookup(crew); condition(rec, render.ConditionReady)["reason"] == render.ReasonRenderFailed {
		t.Errorf("the Crew still does not render: %v", rec.Object.Status)
	}
}

func TestADeleteThatWaitedDoesNotReachAChildThatIsObserved(t *testing.T) {
	t.Parallel()
	var deletion string
	e, crew, extra := observedCrew(t, map[string]string{"hold": "yes"}, func(e *lcEnv, crew object.Object) {
		deletion = e.deletes(1, crew)[0]
		e.awaiting(deletion)
	})
	rec, _ := e.lookup(extra)
	invoked := e.invoked(rec)
	_ = e.answer(deletion, kinds.AnswerApprove) // The Executor may have ended it already.
	e.endsUnstarted(deletion)
	if n := e.invoked(rec); n != invoked {
		t.Errorf("%d Runs on the child were invoked, want none", n-invoked)
	}
	if _, ok := e.lookup(crew); !ok {
		t.Error("the Crew is gone")
	}
}

func TestAnApplyKeepsWhatSaysThatAChildLeftIsObserved(t *testing.T) {
	t.Parallel()
	card := "    - { id: badge, template: { apiVersion: svc.example.com/v1, kind: Badge, spec: {} } }\n"
	files := func(more string) map[string]string {
		files := leftFiles(more)
		files["pkgs/svc/defs/badge.yaml"] = composedKind("Badge", "badges", "size: { type: integer }", "    - { id: step, template: { apiVersion: svc.example.com/v1, kind: Step, spec: {} } }\n")
		return files
	}
	e := newLifecycleEnvWith(t, files(leftSteps+card))
	team := e.object("Team", "shop", `{"email": "a@example.com"}`)
	e.converge(team)
	ran, idle, inner := e.object("Step", "shop-ran", `{}`), e.object("Step", "shop-idle", `{}`), e.object("Step", "shop-badge-step", `{}`)
	// Each was run, so that all of them are left.
	for _, step := range []object.Object{ran, idle, inner} {
		rec, _ := e.lookup(step)
		e.succeeded(e.request(rec.Object, "up"))
	}
	e.stop()
	e, _ = newEnvOn(t, e.store, files(""), nil)
	for _, step := range []object.Object{ran, inner} {
		// Before the Team is applied again nothing of it is forgotten.
		e.apply(observed(step))
	}
	e.converge(team)
	e.converge(team)
	for _, step := range []object.Object{ran, inner} {
		if rec, ok := e.lookup(step); !ok || !rec.Object.Metadata.Observed() {
			t.Errorf("%s: there %t with %v, want it still observed", step.Metadata.Name, ok, rec.Object.Metadata.Annotations)
		}
	}
}

func TestACompositionLeftIsNotDeletedWhileAChildOfItIsObserved(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, crewFiles(crewBox))
	crew, box, inner := e.object("Crew", "shop", `{}`), e.object("Box", "shop-box", `{}`), e.object("Db", "shop-box-db", `{}`)
	e.converge(crew)
	e.stop()
	e, _ = newEnvOn(t, e.store, crewFiles(""), nil)
	e.converge(crew)
	e.apply(observed(inner))
	rec, _ := e.lookup(inner)
	invoked := e.invoked(rec)
	if _, err := e.delete(box); err == nil || !strings.Contains(err.Error(), "Db/shop-box-db") {
		t.Errorf("delete = %v, want it refused with the name of the child", err)
	}
	e.apply(inner)
	if n := e.invoked(rec); n != invoked {
		t.Errorf("%d Runs on the child were invoked, want none", n-invoked)
	}
	e.succeeded(e.deletes(1, box)[0])
	e.gone(box, inner)
}
