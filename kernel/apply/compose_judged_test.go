package apply_test

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/expr"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
)

// modeFiles are pairFiles where the up of a Node is irreversible in the mode
// apply, with a Composition Crew of a Db, db, that gives the mode of the Crew,
// and a Node, app, that reads it there.
func modeFiles() map[string]string {
	files := pairFiles(byName)
	node := strings.Replace(files["pkgs/svc/defs/node.yaml"], "            hosts:", "            mode: { type: string }\n            hosts:", 1)
	files["pkgs/svc/defs/node.yaml"] = strings.Replace(node, "    - name: up\n",
		"    - name: up\n      traitsWhen: [{ when: \"has(self.spec.mode) && self.spec.mode == 'apply'\", set: { reversibility: irreversible } }]\n", 1)
	files["pkgs/svc/defs/crew.yaml"] = composedKind("Crew", "crews", "mode: { type: string }",
		"    - { id: db, template: { apiVersion: svc.example.com/v1, kind: Db, spec: { test: { do: status, status: { outputs: { mode: \"${self.spec.mode}\" } } } } } }\n"+
			"    - { id: app, template: { apiVersion: svc.example.com/v1, kind: Node, spec: { mode: \"${db.status.outputs.mode}\" } } }\n")
	return files
}

func TestTraitsThatReadAnOutputOfTheLastConvergeAreJudgedAsTheHeaviest(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, modeFiles())
	for i, mode := range []string{"inspect", "apply", "inspect"} {
		crew := e.object("Crew", "shop", `{"mode": "`+mode+`"}`)
		name := e.apply(crew).Runs[0]
		e.awaiting(name)
		if n := len(e.childRuns(name)); n != 0 {
			t.Fatalf("%d child Runs with the mode %s before the approval, want none", n, mode)
		}
		e.approve(name)
		if c := e.settled(name); c.Status.Phase != kinds.PhaseSucceeded || len(c.Status.Obligations) != 1 {
			t.Fatalf("converge with the mode %s = %s %+v, want Succeeded with one approval", mode, c.Status.Phase, c.Status.Error)
		}
		if n := e.childInvokes("Node", "app"); n != i+1 {
			t.Errorf("app was invoked %d times, want %d", n, i+1)
		}
		if again := e.apply(crew); len(again.Runs) != 0 {
			t.Errorf("apply again made Runs %v, want none", again.Runs)
		}
	}
}

// slotFiles are siteFiles with a Composition Crew, whose action begin calls its
// child wait and then the Channel in its slot notifier.
func slotFiles() map[string]string {
	files := siteFiles("")
	files["pkgs/svc/defs/crew.yaml"] = composedKind("Crew", "crews",
		"netTest: { type: object, additionalProperties: true }, notifier: { type: string, x-up1x-ref: { interface: notify.example.com/v1 } }",
		"    - { id: wait, template: "+waits+" }\n"+
			"  actions:\n    - { name: begin, steps: [{ name: first, target: compose/wait, action: up }, { name: second, target: \"${self.spec.notifier}\", action: send, with: { text: hi } }] }\n")
	return files
}

func TestASlotThatHoldsAnotherObjectAfterTheJudgementIsNeverInvoked(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		target string
		// steps is how many steps began: none does once the spec of the Crew is another.
		steps  int
		change func(e *lcEnv, save func(objs ...object.Object), crew func(notifier string) object.Object)
	}{
		"another object just like it": {target: "audit", steps: 1, change: func(_ *lcEnv, save func(...object.Object), crew func(string) object.Object) {
			save(crew(`, "notifier": "channel/audit"`))
		}},
		"the object, deleted and made again": {target: "ops", steps: 2, change: func(e *lcEnv, save func(...object.Object), crew func(string) object.Object) {
			ops := e.object("Channel", "ops", `{"chat": "x"}`)
			save(crew(""))
			if _, err := e.delete(ops); err != nil {
				e.t.Fatal(err)
			}
			save(ops, crew(`, "notifier": "channel/ops"`))
		}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newLifecycleEnvWith(t, slotFiles())
			file := filepath.Join(t.TempDir(), "go")
			save := func(objs ...object.Object) {
				if _, err := e.try(apply.Request{Objects: objs, SaveOnly: true}); err != nil {
					t.Fatal(err)
				}
			}
			crew := func(notifier string) object.Object {
				return e.object("Crew", "shop", `{"netTest": {"do": "wait", "file": "`+file+`"}`+notifier+`}`)
			}
			save(e.object("Channel", "ops", `{"chat": "x"}`), e.object("Channel", "audit", `{"chat": "x"}`), crew(`, "notifier": "channel/ops"`))
			c := e.settled(e.whileWaiting(crew(""), file, func() { tt.change(e, save, crew) }))
			if c.Status.Phase != kinds.PhaseFailed || len(c.Status.Calls) != tt.steps {
				t.Fatalf("begin = %s steps %+v, want Failed at the slot", c.Status.Phase, c.Status.Calls)
			}
			for _, rc := range c.Status.Calls[1:] {
				tell := e.run(rc.Run)
				if tell.Status.Phase != kinds.PhaseStale || tell.Status.StartedAt != "" {
					t.Errorf("step of the slot = %s started %q, want Stale, never invoked", tell.Status.Phase, tell.Status.StartedAt)
				}
			}
			rec, _ := e.lookup(e.object("Channel", tt.target, `{}`))
			if n := e.invoked(rec); n != 0 {
				t.Errorf("%s was invoked %d times, want none", tt.target, n)
			}
		})
	}
}

func TestTheDeleteOfAChildIsJudgedByTheSpecThatItsPluginGets(t *testing.T) {
	t.Parallel()
	for denied, want := range map[string]kinds.Phase{"db/old": kinds.PhaseDenied, "db/new": kinds.PhaseSucceeded} {
		t.Run("a Policy denies "+denied, func(t *testing.T) {
			t.Parallel()
			files := pairFiles(byName)
			files["up1x.yaml"] += "---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: keep }\nspec:\n" +
				"  match: { kinds: [svc.example.com/App], actions: [down] }\n" +
				"  when: 'object.spec.db == \"" + denied + "\"'\n  decision: deny\n  message: kept\n"
			files["pkgs/svc/defs/crew.yaml"] = composedKind("Crew", "crews", "db: { type: string }",
				"    - { id: app, template: { apiVersion: svc.example.com/v1, kind: App, spec: { db: \"${self.spec.db}\" } } }\n")
			e := newLifecycleEnvWith(t, files)
			e.converge(e.object("Db", "old", `{}`), e.object("Db", "new", `{}`))
			e.converge(e.object("Crew", "shop", `{"db": "db/old"}`))
			crew := e.object("Crew", "shop", `{"db": "db/new"}`)
			if _, err := e.try(apply.Request{Objects: []object.Object{crew}, SaveOnly: true}); err != nil {
				t.Fatal(err)
			}
			app, _ := e.child("App", "app")
			if app.Effective["db"] != "db/old" {
				t.Fatalf("db of app = %v, want what was converged", app.Effective["db"])
			}
			before := e.invoked(app)
			res, err := e.delete(crew)
			if err != nil {
				t.Fatal(err)
			}
			c := e.settled(res.Runs[0])
			if c.Status.Phase != want {
				t.Fatalf("delete = %s %+v, want %s", c.Status.Phase, c.Status.Error, want)
			}
			invokes := 0
			if want == kinds.PhaseSucceeded {
				invokes = 1
			}
			if n := e.invoked(app) - before; n != invokes {
				t.Errorf("app was invoked %d times, want %d", n, invokes)
			}
		})
	}
}

func TestAnotherAttemptChecksWhatTheRunWasJudgedByAgain(t *testing.T) {
	t.Parallel()
	for size, want := range map[string]kinds.Phase{"1": kinds.PhaseSucceeded, "2": kinds.PhaseStale} {
		t.Run("main of size "+size, func(t *testing.T) {
			t.Parallel()
			files := pairFiles(byName)
			files["pkgs/svc/defs/node.yaml"] = strings.Replace(files["pkgs/svc/defs/node.yaml"], "            hosts:",
				"            test: { type: object, additionalProperties: true }\n            hosts:", 1)
			files["pkgs/svc/defs/crew.yaml"] = composedKind("Crew", "crews", "netTest: { type: object, additionalProperties: true }",
				"    - { id: app, template: { apiVersion: svc.example.com/v1, kind: Node, spec: { peer: db/main, test: \"${self.spec.netTest}\" } } }\n")
			e := newLifecycleEnvWith(t, files)
			e.converge(e.object("Db", "main", `{"size": 1}`))
			// The plugin dies in the first attempt.
			crew := e.object("Crew", "shop", `{"netTest": {"do": "crash", "untilAttempt": 2}}`)
			parent := e.apply(crew).Runs[0]
			e.eventually("the first attempt of app to end", func() bool {
				cs := e.childRuns(parent)
				return len(cs) == 1 && cs[0].Status.Phase == kinds.PhaseRunning && cs[0].Status.Attempt == 2
			})
			if _, err := e.try(apply.Request{Objects: []object.Object{e.object("Db", "main", `{"size": `+size+`}`), crew}, SaveOnly: true}); err != nil {
				t.Fatal(err)
			}
			// The second attempt waits for its backoff.
			e.within(run.RetryBackoff(2)+10*time.Second, "the Crew to end", func() bool { return e.run(parent).Status.Phase.Final() })
			app := e.childRuns(parent)[0]
			if app.Status.Phase != want || app.Status.Attempt != 2 {
				t.Errorf("Run of app = %s %+v at attempt %d, want %s at attempt 2", app.Status.Phase, app.Status.Error, app.Status.Attempt, want)
			}
		})
	}
}

// estateFiles are pairFiles with a Composition Box of a Db, db, and a
// Composition Estate of a Node, app, that refers to the Db of its Box, box, and
// to the Db that peer names, app being declared first or last.
func estateFiles(appFirst bool, peer string) map[string]string {
	files := pairFiles(byName)
	files["pkgs/svc/defs/box.yaml"] = composedKind("Box", "boxes", "size: { type: integer }",
		"    - { id: db, template: { apiVersion: svc.example.com/v1, kind: Db, spec: { size: \"${self.spec.size}\" } } }\n")
	app := "    - { id: app, template: { apiVersion: svc.example.com/v1, kind: Node, spec: { net: \"db/${self.metadata.name}-box-db\", peer: " + peer + " } } }\n"
	box := "    - { id: box, template: { apiVersion: svc.example.com/v1, kind: Box, spec: { size: \"${self.spec.size}\" } } }\n"
	compose := box + app
	if appFirst {
		compose = app + box
	}
	files["pkgs/svc/defs/estate.yaml"] = composedKind("Estate", "estates", "size: { type: integer }", compose)
	return files
}

func TestAChildMayReferToAChildOfAnInnerComposition(t *testing.T) {
	t.Parallel()
	for name, appFirst := range map[string]bool{"declared after it": false, "declared before it": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newLifecycleEnvWith(t, estateFiles(appFirst, "db/main"))
			e.converge(e.object("Db", "main", `{}`))
			estate := e.object("Estate", "shop", `{"size": 1}`)
			parent := e.apply(estate).Runs[0]
			c := e.settled(parent)
			if c.Status.Phase != kinds.PhaseSucceeded || c.Status.Calls[0].ID != "box" {
				t.Fatalf("converge = %s %+v calls %+v, want Succeeded with box first", c.Status.Phase, c.Status.Error, c.Status.Calls)
			}
			if n := len(e.runs(estate, run.LifecycleConverge)); n != 1 {
				t.Errorf("%d converges of the Estate, want 1", n)
			}
			if db, app := e.childInvokes("Db", "box-db"), e.childInvokes("Node", "app"); db != 1 || app != 1 {
				t.Errorf("invokes: db %d, app %d; want one each", db, app)
			}
			res, err := e.delete(estate)
			if err != nil {
				t.Fatal(err)
			}
			if c := e.settled(res.Runs[0]); c.Status.Phase != kinds.PhaseSucceeded || c.Status.Calls[0].ID != "app" {
				t.Errorf("delete = %s %+v calls %+v, want Succeeded with app first", c.Status.Phase, c.Status.Error, c.Status.Calls)
			}
		})
	}
}

func TestAReferenceOutOfTheCompositionToNothingFailsBeforeAnyChildRuns(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, estateFiles(false, "db/nowhere"))
	parent := e.apply(e.object("Estate", "shop", `{"size": 1}`)).Runs[0]
	c := e.settled(parent)
	if c.Status.Phase != kinds.PhaseFailed || c.Status.Error.Reason != run.ReasonRefsFailed || !strings.Contains(c.Status.Error.Message, "Db nowhere, which it refers to, does not exist") {
		t.Errorf("converge = %s %+v, want Failed %s for the Db nowhere", c.Status.Phase, c.Status.Error, run.ReasonRefsFailed)
	}
	if n := len(e.childRuns(parent)); n != 0 {
		t.Errorf("%d child Runs, want none", n)
	}
}

// hostCrew is a Composition Crew of a Db, db, that gives a host, and an App, app,
// that reads it there, up to five characters long.
func hostCrew() map[string]string {
	files := pairFiles(byName)
	files["pkgs/svc/defs/app.yaml"] = strings.Replace(files["pkgs/svc/defs/app.yaml"], "host: { type: string }", "host: { type: string, maxLength: 5 }", 1)
	files["pkgs/svc/defs/crew.yaml"] = composedKind("Crew", "crews", "host: { type: string }, test: { type: object, additionalProperties: true, default: {} }",
		"    - { id: db, template: { apiVersion: svc.example.com/v1, kind: Db, spec: { test: { do: status, status: { outputs: { host: \"${self.spec.host}\" } } } } } }\n"+
			"    - { id: app, template: { apiVersion: svc.example.com/v1, kind: App, spec: { host: \"${db.status.outputs.host}\", test: \"${self.spec.test}\" } } }\n")
	return files
}

func TestACompositionThatDoesNotRenderIsDeletedOnlyOnceItDoes(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, hostCrew())
	crew := e.object("Crew", "shop", `{"host": "a"}`)
	e.converge(crew)
	db, _ := e.child("Db", "db")
	e.outputs(db.Object, map[string]any{"host": "too long"})
	e.failsToRender(crew, "maxLength")
	_, err := e.delete(crew)
	refused(t, err, render.ReasonRenderFailed)
	for kind, id := range map[string]string{"Db": "db", "App": "app"} {
		if n := e.childInvokes(kind, id); n != 1 {
			t.Errorf("%s was invoked %d times, want only by its converge", id, n)
		}
	}
	e.outputs(db.Object, map[string]any{"host": "b"})
	e.goneByDelete(crew)
}

// goneByDelete deletes obj and checks that this succeeds.
func (e *lcEnv) goneByDelete(obj object.Object) {
	e.t.Helper()
	res, err := e.delete(obj)
	if err != nil {
		e.t.Fatal(err)
	}
	for _, name := range res.Runs {
		if c := e.settled(name); c.Status.Phase != kinds.PhaseSucceeded {
			e.t.Fatalf("delete = %s %+v calls %+v, want Succeeded", c.Status.Phase, c.Status.Error, c.Status.Calls)
		}
	}
	if _, ok := e.lookup(obj); ok {
		e.t.Errorf("%s %s is still there", obj.Kind, obj.Metadata.Name)
	}
}

func TestAChildThatWasNeverStoredHoldsUpNoDelete(t *testing.T) {
	t.Parallel()
	const deny = "  decision: deny\n  message: kept\n"
	for name, when := range map[string]string{
		"a Policy denies it":                  "",
		"a Policy needs a value it never got": "  when: 'object.spec.host == \"x\"'\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			files := hostCrew()
			files["up1x.yaml"] += "---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: keep }\nspec:\n" +
				"  match: { kinds: [svc.example.com/App], actions: [down] }\n" + when + deny
			files["pkgs/svc/defs/crew.yaml"] = strings.Replace(files["pkgs/svc/defs/crew.yaml"], "do: status, status:", "do: \"${self.spec.host}\", status:", 1)
			e := newLifecycleEnvWith(t, files)
			crew := e.object("Crew", "shop", `{"host": "succeed"}`)
			if c := e.settled(e.apply(crew).Runs[0]); c.Status.Phase != kinds.PhaseFailed {
				t.Fatalf("converge = %s, want Failed, as db gives no host", c.Status.Phase)
			}
			if _, ok := e.child("App", "app"); ok {
				t.Fatal("app was stored")
			}
			e.goneByDelete(crew)
		})
	}
	t.Run("none was", func(t *testing.T) {
		t.Parallel()
		// One of them is a Composition of its own.
		e := newLifecycleEnvWith(t, estateFiles(false, "db/main"))
		estate := e.object("Estate", "shop", `{"size": 1}`)
		if _, err := e.try(apply.Request{Objects: []object.Object{e.object("Db", "main", `{}`), estate}, SaveOnly: true}); err != nil {
			t.Fatal(err)
		}
		e.goneByDelete(estate)
	})
}

func TestAChildWhoseStoredSpecItsSchemaNoLongerTakesIsDeletedAsItRendersNow(t *testing.T) {
	t.Parallel()
	for denied, want := range map[string]kinds.Phase{"x": kinds.PhaseSucceeded, "y": kinds.PhaseDenied} {
		t.Run("a Policy denies "+denied, func(t *testing.T) {
			t.Parallel()
			filesOf := func(field string) map[string]string {
				files := pairFiles(byName)
				node := strings.Replace(files["pkgs/svc/defs/node.yaml"], "            hosts:",
					"            "+field+": { type: string }\n            test: { type: object, additionalProperties: true }\n            hosts:", 1)
				files["pkgs/svc/defs/node.yaml"] = strings.Replace(node, "          type: object\n", "          type: object\n          additionalProperties: false\n", 1)
				files["pkgs/svc/defs/crew.yaml"] = composedKind("Crew", "crews", "v: { type: string }, netTest: { type: object, additionalProperties: true }",
					"    - { id: app, template: { apiVersion: svc.example.com/v1, kind: Node, spec: { "+field+": \"${self.spec.v}\", test: \"${self.spec.netTest}\" } } }\n")
				if field == "after" {
					files["up1x.yaml"] += "---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: keep }\nspec:\n" +
						"  match: { kinds: [svc.example.com/Node], actions: [down] }\n  when: 'object.spec.after == \"" + denied + "\"'\n  decision: deny\n  message: kept\n"
				}
				return files
			}
			old, stop := newStoppableEnv(t, filesOf("before"), nil)
			old.converge(old.object("Crew", "shop", `{"v": "x", "netTest": {}}`))
			stop()
			e, _ := newEnvOn(t, old.store, filesOf("after"), nil)
			file := filepath.Join(t.TempDir(), "go")
			crew := e.object("Crew", "shop", `{"v": "y", "netTest": {"do": "wait", "file": "`+file+`"}}`)
			if _, err := e.try(apply.Request{Objects: []object.Object{crew}, SaveOnly: true}); err != nil {
				t.Fatal(err)
			}
			res, err := e.delete(crew)
			if err != nil {
				t.Fatal(err)
			}
			if want == kinds.PhaseSucceeded {
				e.eventually("app to be deleted", func() bool {
					cs := e.childRuns(res.Runs[0])
					return len(cs) == 1 && cs[0].Status.Phase == kinds.PhaseRunning
				})
				if app, _ := e.child("Node", "app"); app.Effective["after"] != "y" || app.Effective["before"] != nil {
					t.Errorf("the plugin gets %v, want what was judged", app.Effective)
				}
				touch(t, file)
			}
			if c := e.settled(res.Runs[0]); c.Status.Phase != want {
				t.Fatalf("delete = %s %+v, want %s", c.Status.Phase, c.Status.Error, want)
			}
		})
	}
}

// plan returns what the first approval of the Run named name is about.
func (e *lcEnv) plan(name string) map[string]any {
	e.t.Helper()
	in, _ := e.lookup(object.Object{APIVersion: kinds.APIVersion, Kind: kinds.Input, Metadata: object.Meta{Name: name + "-0"}})
	plan, _ := in.Object.Spec["plan"].(map[string]any)
	return plan
}

func TestTheApprovalOfAnActionShowsTheInputsOfTheStepsItAsksAbout(t *testing.T) {
	t.Parallel()
	files := svcFiles()
	files["up1x.yaml"] += "---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: look }\nspec:\n" +
		"  match: { kinds: [svc.example.com/App], actions: [up] }\n  decision: require\n  require: { input: { type: approval, from: [group:owner] } }\n"
	files["pkgs/svc/defs/app.yaml"] = strings.Replace(files["pkgs/svc/defs/app.yaml"], "    - name: up\n",
		"    - name: up\n      inputs: { type: object, properties: { argv: { type: array, items: { type: string } }, host: { type: string }, token: { type: string, x-up1x-sensitive: true } } }\n", 1)
	files["pkgs/svc/defs/crew.yaml"] = composedKind("Crew", "crews", "size: { type: integer }",
		"    - { id: db, template: { apiVersion: svc.example.com/v1, kind: Db, spec: {} } }\n"+
			"    - { id: web, template: { apiVersion: svc.example.com/v1, kind: App, spec: {} } }\n"+
			"  actions:\n    - name: seed\n      inputs: { type: object, properties: { script: { type: string }, word: { type: string } } }\n"+
			"      steps:\n        - { name: first, target: compose/db, action: up }\n"+
			"        - { name: second, target: compose/web, action: up, with: { argv: [sh, -c, \"${inputs.script}\"], host: \"${steps.first.outputs.host}\", token: \"${inputs.word}\" } }\n")
	e := newLifecycleEnvWith(t, files)
	crew := e.object("Crew", "shop", `{}`)
	if _, err := e.try(apply.Request{Objects: []object.Object{crew}, SaveOnly: true}); err != nil {
		t.Fatal(err)
	}
	seed := func(script string) map[string]any {
		t.Helper()
		name, err := e.tryRequestWith(crew, "seed", map[string]any{"script": script, "word": "hunter2"})
		if err != nil {
			t.Fatal(err)
		}
		e.executor.Submit(name)
		e.awaiting(name)
		nodes, _ := e.plan(name)["nodes"].([]any)
		if len(nodes) != 2 {
			t.Fatalf("the approval is about the nodes %v, want two", nodes)
		}
		if first, _ := nodes[0].(map[string]any); first["inputs"] != nil {
			t.Errorf("a node that nobody asks about shows the inputs %v", first["inputs"])
		}
		second, _ := nodes[1].(map[string]any)
		return second
	}
	want := map[string]any{"argv": []any{"sh", "-c", "rm -rf data"}, "host": map[string]any{expr.UnknownKey: []any{"steps.first"}}, "token": "***"}
	if got := seed("rm -rf data"); !cmp.Equal(got["inputs"], any(want)) {
		t.Errorf("the approval shows the inputs %v, want %v", got["inputs"], want)
	}
	// They are cut as a spec is.
	got := seed(strings.Repeat("x", 300<<10))
	inputs, _ := got["inputs"].(map[string]any)
	argv, _ := inputs["argv"].([]any)
	if len(argv) != 3 || !strings.HasSuffix(argv[2].(string), "more bytes are left out here") || got["inputsCut"] != true || got["specCut"] != nil {
		t.Errorf("a long input shows as %.300v, cut %v", argv, got["inputsCut"])
	}
}

func TestANodeOfATreeIsTypedWhenAPersonWroteItsObjectAndWhatCallsItLast(t *testing.T) {
	t.Parallel()
	files := slotFiles()
	for _, name := range []string{"db", "channel"} {
		def := "pkgs/svc/defs/" + name + ".yaml"
		files[def] = strings.ReplaceAll(files[def], "reversibility: reversible, ", "")
	}
	agent := principal.Agent(upik.Name)
	for name, tt := range map[string]struct {
		crew, ops principal.Principal
		// asked are the nodes that the approval is asked for.
		asked []string
	}{
		"both by a person":              {crew: upik, ops: upik},
		"the Composition by an agent":   {crew: agent, ops: upik, asked: []string{"first", "second"}},
		"the object in the slot by one": {crew: upik, ops: agent, asked: []string{"second"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newLifecycleEnvWith(t, files)
			ops, crew := e.object("Channel", "ops", `{"chat": "x"}`), e.object("Crew", "shop", `{"netTest": {"do": "succeed"}, "notifier": "channel/ops"}`)
			for _, w := range []struct {
				by  principal.Principal
				obj object.Object
			}{{tt.ops, ops}, {tt.crew, crew}} {
				if _, err := e.try(apply.Request{Objects: []object.Object{w.obj}, Principal: w.by, SaveOnly: true}); err != nil {
					t.Fatal(err)
				}
			}
			run := e.request(crew, "begin")
			if len(tt.asked) == 0 {
				if c := e.settled(run); c.Status.Phase != kinds.PhaseSucceeded || len(c.Status.Obligations) != 0 {
					t.Errorf("begin = %s with %d approvals, want Succeeded without one", c.Status.Phase, len(c.Status.Obligations))
				}
				return
			}
			e.awaiting(run)
			var asked []string
			nodes, _ := e.plan(run)["nodes"].([]any)
			for _, n := range nodes {
				if n, _ := n.(map[string]any); n["policies"] != nil && n["name"] != "." {
					asked = append(asked, n["name"].(string))
				}
			}
			if !cmp.Equal(asked, tt.asked) {
				t.Errorf("the approval is about %v, want %v", asked, tt.asked)
			}
		})
	}
}
