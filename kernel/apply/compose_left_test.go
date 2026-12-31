package apply_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
)

// leftFiles are teamFiles with a kind Tool that has a delete and no converge, and the
// children more in the Team, which nothing converges. Policies deny the delete of a Tool
// labelled keep, and ask for an approval of that of one labelled hold.
func leftFiles(more string) map[string]string {
	files := teamFiles(more)
	files["pkgs/svc/up1x-package.yaml"] = strings.Replace(files["pkgs/svc/up1x-package.yaml"], "[Db, App, Node]", "[Db, App, Node, Step]", 1)
	files["pkgs/svc/defs/step.yaml"] = strings.NewReplacer("Node", "Step", "nodes", "steps", "node", "step",
		"converge: up, ", "").Replace(files["pkgs/svc/defs/node.yaml"])
	files["up1x.yaml"] = strings.ReplaceAll(files["up1x.yaml"], "svc.example.com/Db]", "svc.example.com/Db, svc.example.com/Step]")
	files["up1x.yaml"] = strings.ReplaceAll(files["up1x.yaml"], "svc.example.com/App], actions: [down]", "svc.example.com/App, svc.example.com/Step], actions: [down]")
	return files
}

const leftSteps = "    - { id: ran, template: { apiVersion: svc.example.com/v1, kind: Step, spec: { hosts: [a.local] } } }\n" +
	"    - { id: idle, template: { apiVersion: svc.example.com/v1, kind: Step, spec: {} } }\n"

// leave applies the Team shop with the labels labels, runs up on its Step ran, and applies
// the Team again with a Definition that has no Step any more.
func leave(t *testing.T, labels map[string]string) (*lcEnv, object.Object) {
	t.Helper()
	return leaveFor(t, labels, leftFiles(""))
}

// leaveFor is leave with files as those that the Team is applied again with.
func leaveFor(t *testing.T, labels, files map[string]string) (*lcEnv, object.Object) {
	t.Helper()
	e := newLifecycleEnvWith(t, leftFiles(leftSteps))
	team := e.object("Team", "shop", `{"email": "a@example.com"}`)
	team.Metadata.Labels = labels
	e.apply(team)
	ran, ok := e.child("Step", "ran")
	if !ok {
		t.Fatal("ran is not stored")
	}
	if c := e.settled(e.request(ran.Object, "up")); c.Status.Phase != kinds.PhaseSucceeded {
		t.Fatalf("up of ran = %s %+v", c.Status.Phase, c.Status.Error)
	}
	e.stop()
	next, _ := newEnvOn(t, e.store, files, nil)
	next.apply(team)
	return next, team
}

func TestAChildThatWasRunAndHasADeleteStaysOnceTheDefinitionNoLongerHasIt(t *testing.T) {
	t.Parallel()
	e, _ := leave(t, nil)
	if _, ok := e.child("Step", "ran"); !ok {
		t.Error("ran, on which a Run was invoked, is forgotten")
	}
	if _, ok := e.child("Step", "idle"); ok {
		t.Error("idle, on which no Run was invoked, is still there")
	}
}

// deletedOnce deletes obj and checks that this invokes the delete of its kind once and
// that the object is gone then.
func (e *lcEnv) deletedOnce(obj object.Object) {
	e.t.Helper()
	rec, ok := e.lookup(obj)
	if !ok {
		e.t.Fatalf("%s is not stored", obj.Metadata.Name)
	}
	before := e.invoked(rec)
	res, err := e.delete(obj)
	if err != nil {
		e.t.Fatalf("delete of %s: %v", obj.Metadata.Name, err)
	}
	if len(res.Runs) != 1 {
		e.t.Fatalf("Runs of the delete of %s = %v, want one", obj.Metadata.Name, res.Runs)
	}
	if c := e.settled(res.Runs[0]); c.Status.Phase != kinds.PhaseSucceeded || c.Lifecycle() != run.LifecycleDelete {
		e.t.Fatalf("delete of %s = %s %s %+v, want Succeeded", obj.Metadata.Name, c.Spec.Action, c.Status.Phase, c.Status.Error)
	}
	if n := e.invoked(rec) - before; n != 1 {
		e.t.Errorf("the delete of %s was invoked %d times, want once", obj.Metadata.Name, n)
	}
	if _, ok := e.lookup(obj); ok {
		e.t.Errorf("%s is still there", obj.Metadata.Name)
	}
}

func TestAChildThatItsParentNoLongerHasIsDeletedByARun(t *testing.T) {
	t.Parallel()
	for name, parentGoes := range map[string]bool{"the parent is there": false, "the parent is deleted": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, team := leave(t, nil)
			if parentGoes {
				if _, err := e.delete(team); err != nil {
					t.Fatal(err)
				}
				if _, ok := e.lookup(team); ok {
					t.Fatal("the Team is still there")
				}
			}
			ran, _ := e.child("Step", "ran")
			e.deletedOnce(ran.Object)
		})
	}
}

func TestAChildThatAConvergedCompositionNoLongerHasIsDeletedByARun(t *testing.T) {
	t.Parallel()
	const db = "    - { id: db, template: { apiVersion: svc.example.com/v1, kind: Db, spec: { size: 1 } } }\n"
	const extra = "    - { id: extra, template: { apiVersion: svc.example.com/v1, kind: Db, spec: { size: 2 } } }\n"
	files := func(more string) map[string]string {
		files := pairFiles(byName)
		files["pkgs/svc/defs/crew.yaml"] = composedKind("Crew", "crews", "size: { type: integer }", db+more)
		return files
	}
	e := newLifecycleEnvWith(t, files(extra))
	crew := e.object("Crew", "shop", `{}`)
	e.converge(crew)
	e.stop()
	next, _ := newEnvOn(t, e.store, files(""), nil)
	next.converge(crew)
	left, ok := next.child("Db", "extra")
	if !ok {
		t.Fatal("extra, which was converged, is forgotten")
	}
	next.deletedOnce(left.Object)
}

func TestACompositionThatItsParentNoLongerHasIsDeletedWithItsChildren(t *testing.T) {
	t.Parallel()
	files := func(more string) map[string]string {
		files := pairFiles(byName)
		files["pkgs/svc/defs/box.yaml"] = composedKind("Box", "boxes", "size: { type: integer }",
			"    - { id: db, template: { apiVersion: svc.example.com/v1, kind: Db, spec: { size: \"${self.spec.size}\" } } }\n")
		files["pkgs/svc/defs/crew.yaml"] = composedKind("Crew", "crews", "size: { type: integer }",
			"    - { id: db, template: { apiVersion: svc.example.com/v1, kind: Db, spec: { size: 1 } } }\n"+more)
		return files
	}
	for name, whole := range map[string]bool{"the Composition": true, "a child of it": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newLifecycleEnvWith(t, files("    - { id: box, template: { apiVersion: svc.example.com/v1, kind: Box, spec: { size: 2 } } }\n"))
			crew := e.object("Crew", "shop", `{}`)
			e.converge(crew)
			e.stop()
			next, _ := newEnvOn(t, e.store, files(""), nil)
			next.converge(crew)
			box, _ := next.child("Box", "box")
			db, ok := next.child("Db", "box-db")
			if !ok {
				t.Fatal("the Db of the Box is not stored")
			}
			if !whole {
				next.deletedOnce(db.Object)
				return
			}
			res, err := next.delete(box.Object)
			if err != nil || len(res.Runs) != 1 {
				t.Fatalf("delete of the Box = %+v, %v; want one Run", res, err)
			}
			if c := next.settled(res.Runs[0]); c.Status.Phase != kinds.PhaseSucceeded || len(c.Status.Calls) != 1 {
				t.Fatalf("delete of the Box = %s %+v with calls %+v, want Succeeded with one", c.Status.Phase, c.Status.Error, c.Status.Calls)
			}
			for _, rec := range []object.Object{box.Object, db.Object} {
				if _, ok := next.lookup(rec); ok {
					t.Errorf("%s is still there", rec.Metadata.Name)
				}
			}
		})
	}
}

func TestAPolicyJudgesTheDeleteOfAChildThatItsParentNoLongerHas(t *testing.T) {
	t.Parallel()
	for name, parentGoes := range map[string]bool{"the parent is there": false, "the parent is deleted": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			start := func(label string) (*lcEnv, object.Object, string) {
				e, team := leave(t, map[string]string{label: "yes"})
				if parentGoes {
					if _, err := e.delete(team); err != nil {
						t.Fatal(err)
					}
				}
				ran, _ := e.child("Step", "ran")
				res, err := e.delete(ran.Object)
				if err != nil || len(res.Runs) != 1 {
					t.Fatalf("delete of ran = %+v, %v; want one Run", res, err)
				}
				return e, ran.Object, res.Runs[0]
			}
			e, ran, name := start("keep")
			if c := e.settled(name); c.Status.Phase != kinds.PhaseDenied {
				t.Errorf("delete that a Policy denies = %s, want Denied", c.Status.Phase)
			}
			if _, ok := e.lookup(ran); !ok {
				t.Error("ran is gone, though a Policy denies its delete")
			}

			e, ran, name = start("hold")
			e.eventually("the delete to ask", func() bool { return e.inputsOf(name) == 1 })
			if _, ok := e.lookup(ran); !ok {
				t.Error("ran is gone before the approval")
			}
			e.approve(name)
			if c := e.settled(name); c.Status.Phase != kinds.PhaseSucceeded {
				t.Errorf("approved delete = %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
			}
			if _, ok := e.lookup(ran); ok {
				t.Error("ran is still there")
			}
		})
	}
}

// wipeStepFiles are leftFiles where a down of a Step cannot be undone, and a Policy allows it.
func wipeStepFiles(more string) map[string]string {
	files := leftFiles(more)
	step := files["pkgs/svc/defs/step.yaml"]
	i := strings.LastIndex(step, "reversibility: reversible")
	files["pkgs/svc/defs/step.yaml"] = step[:i] + strings.Replace(step[i:], "reversible", "irreversible", 1)
	files["up1x.yaml"] += "---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: wipe }\n" +
		"spec: { match: { kinds: [svc.example.com/Step], actions: [down] }, decision: allow }\n"
	return files
}

func TestAnAllowNeverFreesTheDeleteOfAChildLeftThatReferredToWhatTheAPIWrote(t *testing.T) {
	t.Parallel()
	for by, asks := range map[string]bool{root: false, "web": true} {
		t.Run(by, func(t *testing.T) {
			t.Parallel()
			e := newLifecycleEnvWith(t, wipeStepFiles("    - { id: ran, template: { apiVersion: svc.example.com/v1, kind: Step, spec: { net: db/theirs } } }\n"))
			if _, err := e.try(apply.Request{Objects: []object.Object{e.object("Db", "theirs", `{}`)}, FieldManager: by, SaveOnly: true}); err != nil {
				t.Fatal(err)
			}
			team := e.object("Team", "shop", `{"email": "a@example.com"}`)
			e.apply(team)
			ran, _ := e.child("Step", "ran")
			e.settled(e.request(ran.Object, "up"))
			e.stop()
			// The kind says no more that net refers to an object.
			files := wipeStepFiles("")
			files["pkgs/svc/defs/step.yaml"] = strings.Replace(files["pkgs/svc/defs/step.yaml"], "net: { type: string, x-up1x-ref: { kind: svc.example.com/Db } }", "net: { type: string }", 1)
			next, _ := newEnvOn(t, e.store, files, nil)
			next.apply(team)
			res, err := next.delete(ran.Object)
			if err != nil || len(res.Runs) != 1 {
				t.Fatalf("delete of ran = %+v, %v; want one Run", res, err)
			}
			if asks {
				next.eventually("the delete to ask", func() bool { return next.inputsOf(res.Runs[0]) == 1 })
			} else if c := next.settled(res.Runs[0]); c.Status.Phase != kinds.PhaseSucceeded {
				t.Errorf("delete = %s %+v, want Succeeded without an approval", c.Status.Phase, c.Status.Error)
			}
		})
	}
}

func TestAnAllowNeverFreesTheDeleteOfAChildLeftWhoseReferenceToWhatTheAPIWroteIsGone(t *testing.T) {
	t.Parallel()
	for by, asks := range map[string]bool{root: false, "web": true} {
		t.Run(by, func(t *testing.T) {
			t.Parallel()
			e := newLifecycleEnvWith(t, wipeStepFiles("    - { id: ran, template: { apiVersion: svc.example.com/v1, kind: Step, spec: { net: db/theirs } } }\n"))
			theirs := e.object("Db", "theirs", `{}`)
			if _, err := e.try(apply.Request{Objects: []object.Object{theirs}, FieldManager: by, SaveOnly: true}); err != nil {
				t.Fatal(err)
			}
			team := e.object("Team", "shop", `{"email": "a@example.com"}`)
			e.apply(team)
			ran, _ := e.child("Step", "ran")
			e.settled(e.request(ran.Object, "up"))
			e.stop()
			next, _ := newEnvOn(t, e.store, wipeStepFiles(""), nil)
			next.apply(team)
			next.goneByDelete(team)
			next.goneByDelete(theirs)
			res, err := next.delete(ran.Object)
			if err != nil || len(res.Runs) != 1 {
				t.Fatalf("delete of ran = %+v, %v; want one Run", res, err)
			}
			if asks {
				next.eventually("the delete to ask", func() bool { return next.inputsOf(res.Runs[0]) == 1 })
			} else if c := next.settled(res.Runs[0]); c.Status.Phase != kinds.PhaseSucceeded {
				t.Errorf("delete = %s %+v, want Succeeded without an approval", c.Status.Phase, c.Status.Error)
			}
		})
	}
}

func TestAnAllowNeverFreesTheDeleteOfAChildLeftWithWhatTheAPIWrote(t *testing.T) {
	t.Parallel()
	for by, asks := range map[string]bool{root: false, "web": true} {
		t.Run(by, func(t *testing.T) {
			t.Parallel()
			e := newLifecycleEnvWith(t, wipeStepFiles(leftSteps))
			req := apply.Request{Objects: []object.Object{e.object("Team", "shop", `{"email": "a@example.com"}`)}, FieldManager: by}
			if _, err := e.try(req); err != nil {
				t.Fatal(err)
			}
			ran, _ := e.child("Step", "ran")
			e.settled(e.request(ran.Object, "up"))
			e.stop()
			next, _ := newEnvOn(t, e.store, wipeStepFiles(""), nil)
			if _, err := next.try(req); err != nil {
				t.Fatal(err)
			}
			res, err := next.delete(ran.Object)
			if err != nil || len(res.Runs) != 1 {
				t.Fatalf("delete of ran = %+v, %v; want one Run", res, err)
			}
			if !asks {
				if c := next.settled(res.Runs[0]); c.Status.Phase != kinds.PhaseSucceeded {
					t.Errorf("delete = %s %+v, want Succeeded without an approval", c.Status.Phase, c.Status.Error)
				}
				return
			}
			next.eventually("the delete to ask", func() bool { return next.inputsOf(res.Runs[0]) == 1 })
			if r := next.run(res.Runs[0]); len(r.Status.Obligations) == 0 {
				t.Error("the delete asks for no approval")
			}
		})
	}
}

// stepOf returns leftFiles without a Step in the Team, whose kind Step has the
// changes, each an old text and a new one.
func stepOf(changes ...string) map[string]string {
	files := leftFiles("")
	files["pkgs/svc/defs/step.yaml"] = strings.NewReplacer(changes...).Replace(files["pkgs/svc/defs/step.yaml"])
	return files
}

const stepHosts = "            hosts: { type: array, items: { type: string } }\n"

func TestAChildLeftIsDeletedWithTheSpecThatIsStoredWhateverItsKindIsByNow(t *testing.T) {
	t.Parallel()
	noPlan := "runsPrograms: false }"
	for name, changes := range map[string][]string{
		// The plugin fails when it gets that default.
		"a new default":        {stepHosts, stepHosts + "            region: { type: string, default: production }\n            test: { type: object, additionalProperties: true, default: { do: fail } }\n"},
		"a new required field": {"          type: object\n          properties:\n", "          type: object\n          required: [net]\n          properties:\n"},
		"another type":         {stepHosts, "            hosts: { type: string }\n"},
		"a field less":         {stepHosts, "", "          type: object\n          properties:\n", "          type: object\n          additionalProperties: false\n          properties:\n"},
	} {
		for parent, goes := range map[string]bool{"the parent is there": false, "the parent is deleted": true} {
			t.Run(name+", "+parent, func(t *testing.T) {
				t.Parallel()
				e, team := leaveFor(t, map[string]string{"hold": "yes"}, stepOf(append(changes, noPlan, "runsPrograms: false, dryRun: false }")...))
				if goes {
					if _, err := e.delete(team); err != nil {
						t.Fatal(err)
					}
				}
				ran, _ := e.child("Step", "ran")
				stored := map[string]any{"hosts": []any{"a.local"}}
				if !reflect.DeepEqual(ran.Effective, stored) {
					t.Fatalf("ran is stored with %v, want %v", ran.Effective, stored)
				}
				res, err := e.delete(ran.Object)
				if err != nil || len(res.Runs) != 1 {
					t.Fatalf("delete of ran = %+v, %v; want one Run", res, err)
				}
				e.eventually("the delete to ask", func() bool { return e.inputsOf(res.Runs[0]) == 1 })
				if plan := e.planOf(res.Runs[0]); !reflect.DeepEqual(plan["spec"], stored) {
					t.Errorf("the approval shows %v, want what is stored, %v", plan["spec"], stored)
				}
				e.approve(res.Runs[0])
				if c := e.settled(res.Runs[0]); c.Status.Phase != kinds.PhaseSucceeded {
					t.Errorf("delete = %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
				}
				if _, ok := e.lookup(ran.Object); ok {
					t.Error("ran is still there")
				}
			})
		}
	}
}

// planOf returns the plan of the one Input of the Run named name.
func (e *lcEnv) planOf(name string) map[string]any {
	e.t.Helper()
	var plan map[string]any
	err := e.store.Tx(e.t.Context(), func(tx *store.Tx) error {
		page, err := tx.List(e.t.Context(), store.ListOptions{APIVersion: kinds.APIVersion, Kind: kinds.Input})
		for _, rec := range page.Items {
			if rec.Object.Spec["runRef"] == name {
				plan, _ = rec.Object.Spec["plan"].(map[string]any)
			}
		}
		return err
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return plan
}

func TestTheDeleteOfAChildLeftAsksWhenItsKindJudgesItByWhatIsNotStored(t *testing.T) {
	t.Parallel()
	down := "    - name: down\n"
	e, _ := leaveFor(t, nil, stepOf(down, down+"      traitsWhen: [{ when: \"self.spec.region == 'production'\", set: { reversibility: irreversible } }]\n",
		stepHosts, stepHosts+"            region: { type: string }\n", "          type: object\n          properties:\n", "          type: object\n          required: [region]\n          properties:\n"))
	ran, _ := e.child("Step", "ran")
	res, err := e.delete(ran.Object)
	if err != nil || len(res.Runs) != 1 {
		t.Fatalf("delete of ran = %+v, %v; want one Run", res, err)
	}
	e.eventually("the delete to ask", func() bool { return e.inputsOf(res.Runs[0]) == 1 })
}

func TestAChildLeftWhoseStoredSpecHoldsWhatIsSecretByNowIsNotShown(t *testing.T) {
	t.Parallel()
	e, _ := leaveFor(t, nil, stepOf("hosts: { type: array, items: { type: string } }", "hosts: { type: array, items: { type: object, x-up1x-sensitive: true, x-up1x-ref: { kind: up1x.dev/Secret } } }"))
	ran, _ := e.child("Step", "ran")
	_, err := e.delete(ran.Object)
	if err == nil || !strings.Contains(err.Error(), "/spec/hosts/0: a sensitive value is never written as it is") || strings.Contains(err.Error(), "a.local") {
		t.Errorf("delete = %v, want it refused for the value at /spec/hosts/0, without that", err)
	}
}

func TestACompositionLeftIsDeletedWithWhatIsStoredOfItsChildren(t *testing.T) {
	t.Parallel()
	files := func(box, size, hold, more string) map[string]string {
		files := pairFiles(byName)
		files["pkgs/svc/defs/box.yaml"] = composedKind("Box", "boxes", box,
			"    - { id: db, template: { apiVersion: svc.example.com/v1, kind: Db, metadata: { labels: { hold: \""+hold+"\" } }, spec: { size: \"${self.spec."+size+"}\" } } }\n")
		files["pkgs/svc/defs/crew.yaml"] = composedKind("Crew", "crews", "size: { type: integer }",
			"    - { id: db, template: { apiVersion: svc.example.com/v1, kind: Db, spec: { size: 1 } } }\n"+more)
		return files
	}
	for name, id := range map[string]string{"the Composition": "box", "a child of it": "box-db"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newLifecycleEnvWith(t, files("size: { type: integer }", "size", "yes", "    - { id: box, template: { apiVersion: svc.example.com/v1, kind: Box, spec: { size: 2 } } }\n"))
			crew := e.object("Crew", "shop", `{}`)
			e.converge(crew)
			e.stop()
			// What is stored of the Box has no width, which its child reads by now. The
			// plugin fails when it gets the new default of a Db, and no Policy asks about
			// one with the new label.
			now := files("width: { type: integer }", "width", "no", "")
			now["pkgs/svc/defs/db.yaml"] = strings.NewReplacer("size: { type: integer }", "size: { type: integer }\n            zone: { type: string, default: a }",
				"test: { type: object, additionalProperties: true }", "test: { type: object, additionalProperties: true, default: { do: fail } }").Replace(now["pkgs/svc/defs/db.yaml"])
			// The Crew keeps a Db of its own, which has to converge.
			now["pkgs/svc/defs/crew.yaml"] = strings.Replace(now["pkgs/svc/defs/crew.yaml"], "spec: { size: 1 }", "spec: { size: 1, test: {} }", 1)
			next, _ := newEnvOn(t, e.store, now, nil)
			next.converge(crew)
			box, _ := next.child("Box", "box")
			db, ok := next.child("Db", "box-db")
			if !ok {
				t.Fatal("the Db of the Box is not stored")
			}
			if stored := map[string]any{"size": json.Number("2")}; !reflect.DeepEqual(db.Effective, stored) || db.Object.Metadata.Labels["hold"] != "yes" {
				t.Fatalf("the Db of the Box is stored with %#v and the labels %v, want %v and hold: yes", db.Effective, db.Object.Metadata.Labels, stored)
			}
			target, objs := box.Object, []object.Object{box.Object, db.Object}
			if id == "box-db" {
				target, objs = db.Object, objs[1:]
			}
			res, err := next.delete(target)
			if err != nil || len(res.Runs) != 1 {
				t.Fatalf("delete of %s = %+v, %v; want one Run", id, res, err)
			}
			next.eventually("the delete to ask", func() bool {
				if c := next.run(res.Runs[0]); c.Status.Phase.Final() {
					t.Fatalf("delete of %s = %s %+v, want it to ask for the label that is stored", id, c.Status.Phase, c.Status.Error)
				}
				return next.inputsOf(res.Runs[0]) == 1
			})
			judged := next.planOf(res.Runs[0])
			if nodes, _ := judged["nodes"].([]any); id == "box" && len(nodes) == 1 {
				judged, _ = nodes[0].(map[string]any)
			}
			if !reflect.DeepEqual(judged["spec"], db.Effective) {
				t.Errorf("the approval of the delete of %s shows the Db with %v, want what is stored, %v", id, judged["spec"], db.Effective)
			}
			next.approve(res.Runs[0])
			if c := next.settled(res.Runs[0]); c.Status.Phase != kinds.PhaseSucceeded {
				t.Errorf("delete of %s = %s %+v, want Succeeded", id, c.Status.Phase, c.Status.Error)
			}
			if n := next.invoked(db); n != 2 {
				t.Errorf("the Db of the Box was invoked %d times, want its converge and its delete", n)
			}
			for _, obj := range objs {
				if _, ok := next.lookup(obj); ok {
					t.Errorf("%s is still there", obj.Metadata.Name)
				}
			}
		})
	}
}
