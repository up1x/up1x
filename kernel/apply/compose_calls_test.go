package apply_test

import (
	jsonv2 "encoding/json/v2"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/value"
)

// callingEnv has the Composition Crew shop, converged, of a Db whose host is
// its output, and of a Flow whose plugin said that it calls the Step migrate, a
// kind without a converge and without outputs, with the spec that step gives.
func callingEnv(t *testing.T, step string) (e *lcEnv, crew func(size string) object.Object, migrate object.Object) {
	t.Helper()
	return callingEnvOf(t, step, "", "", "")
}

// hasDelete is the line of a Definition that gives its kind a delete.
const hasDelete = "  lifecycle: { delete: down }\n"

// callingEnvOf is callingEnv with the lines lifecycle in the Definition of the
// Step, and flowLifecycle in that of the Flow, and unless box is empty with the Db
// box of the spec box.
func callingEnvOf(t *testing.T, step, lifecycle, flowLifecycle, box string) (e *lcEnv, crew func(size string) object.Object, migrate object.Object) {
	t.Helper()
	return callingEnvOn(t, callingFiles(lifecycle, flowLifecycle), "svc.example.com/Step", step, box)
}

// callingEnvOn is callingEnvOf on files, in which the Step is of the kind stepKind.
func callingEnvOn(t *testing.T, files map[string]string, stepKind, step, box string) (e *lcEnv, crew func(size string) object.Object, migrate object.Object) {
	t.Helper()
	e = newLifecycleEnvWith(t, files)
	crew = func(size string) object.Object { return e.object("Crew", "shop", `{"size": `+size+`}`) }
	migrate = kerneltest.Object(t, e.cat, stepKind, "migrate", step)
	migrate.Metadata.UID = ""
	e.converge(crew("1"))
	if box != "" {
		e.converge(e.object("Db", "box", box))
	}
	e.converge(migrate)
	nameCall(t, e.store, migrate)
	return e, crew, migrate
}

// nameCall has the Flow of the Crew shop call the action run of migrate, as when
// its plugin named that.
func nameCall(t *testing.T, s *store.Store, migrate object.Object) {
	t.Helper()
	if err := s.Tx(t.Context(), func(tx *store.Tx) error {
		flow, err := tx.Get(t.Context(), object.Key{APIVersion: svcAPI, Kind: "Flow", Namespace: object.DefaultNamespace, Name: "shop-flow"})
		if err != nil {
			return err
		}
		r, _, err := render.ReadRendered(flow)
		if err != nil {
			return err
		}
		if r.CallsFor, err = jcs.Digest(flow.Effective); err != nil {
			return err
		}
		r.Calls = []render.Call{{APIVersion: migrate.APIVersion, Kind: "Step", Name: "migrate", Action: "run"}}
		data, err := jsonv2.Marshal(r)
		if err != nil {
			return err
		}
		v, err := value.Decode(data)
		if err != nil {
			return err
		}
		flow.Rendered = v.(map[string]any)
		_, err = tx.Update(t.Context(), flow, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// callingFiles are the files of callingEnvOf.
func callingFiles(lifecycle, flowLifecycle string) map[string]string {
	files := svcFiles()
	plain := func(kind, plural, props, extra, when string) string {
		return "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: " + plural + ".svc.example.com }\nspec:\n" +
			"  group: svc.example.com\n  names: { kind: " + kind + ", plural: " + plural + " }\n  owner: { plugin: svc }\n" +
			"  versions: [{ name: v1, served: true, storage: true, schema: { spec: { type: object, properties: {" + props + "} }, status: { type: object } } }]\n" +
			"  actions: [{ name: run, " + extra + "traits: { effect: none, reversibility: reversible, idempotent: true, privilege: user }" + when + " }" +
			", { name: down, traits: { effect: write, reversibility: reversible, idempotent: true, privilege: user } }]\n"
	}
	files["pkgs/svc/up1x-package.yaml"] = strings.Replace(files["pkgs/svc/up1x-package.yaml"], "[Db, App]", "[Db, App, Flow, Step]", 1)
	files["pkgs/svc/defs/flow.yaml"] = plain("Flow", "flows", " step: { type: string } ", "orchestrates: true, ", "")
	files["pkgs/svc/defs/step.yaml"] = plain("Step", "steps", " host: { type: string }, box: { type: string, x-up1x-ref: { kind: svc.example.com/Db } } ", "",
		", traitsWhen: [{ when: \"has(self.spec.host) && self.spec.host == 'prod'\", set: { reversibility: irreversible } }]")
	files["pkgs/svc/defs/crew.yaml"] = composedKind("Crew", "crews", "size: { type: integer }",
		"    - { id: db, template: { apiVersion: svc.example.com/v1, kind: Db, spec: { size: \"${self.spec.size}\", test: { do: status, status: { outputs: { host: db.local } } } } } }\n"+
			"    - { id: flow, template: { apiVersion: svc.example.com/v1, kind: Flow, spec: { step: migrate } } }\n") +
		"  composeStatus: { outputs: { host: \"${db.status.outputs.host}\" } }\n" +
		"  actions:\n    - { name: go, steps: [{ name: flow, target: compose/flow, action: run }] }\n"
	files["pkgs/svc/defs/step.yaml"] = strings.Replace(files["pkgs/svc/defs/step.yaml"], "  owner: { plugin: svc }\n", "  owner: { plugin: svc }\n"+lifecycle, 1)
	files["pkgs/svc/defs/flow.yaml"] = strings.Replace(files["pkgs/svc/defs/flow.yaml"], "  owner: { plugin: svc }\n", "  owner: { plugin: svc }\n"+flowLifecycle, 1)
	files["pkgs/svc/defs/db.yaml"] = strings.Replace(files["pkgs/svc/defs/db.yaml"], "            size: { type: integer }\n", "            size: { type: integer }\n            page: { type: string }\n", 1)
	return files
}

func TestACompositionConvergesWithoutWaitingForWhatItsFlowCalls(t *testing.T) {
	t.Parallel()
	e, crew, migrate := callingEnv(t, `{}`)
	e.converge(crew("2"))
	flow, _ := e.child("Flow", "flow")
	if r, _, err := render.ReadRendered(flow); err != nil || len(r.Calls) != 1 || r.Calls[0].UID == "" {
		t.Fatalf("calls of the Flow = %+v, %v, want the Step resolved", r.Calls, err)
	}
	_, err := e.delete(migrate)
	refused(t, err, apply.ReasonObjectInUse)
	traits := func() kinds.Reversibility {
		rec, _ := e.lookup(crew("2"))
		r, _, err := render.ReadRendered(rec)
		if err != nil {
			t.Fatal(err)
		}
		return r.Actions["go"].Traits.Reversibility
	}
	if got := traits(); got != kinds.Reversible {
		t.Errorf("go is %s, want reversible as what the Flow calls", got)
	}
	// Both are sent, the Composition first, as in an apply of the workspace.
	e.apply(crew("2"), e.object("Step", "migrate", `{"host": "prod"}`))
	if got := traits(); got != kinds.Irreversible {
		t.Errorf("go is %s, want irreversible as the Step has become", got)
	}
}

func TestADeleteWaitsForTheDeleteOfWhatCallsItsTarget(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		// box is what the Step refers to, and so in its way the Crew.
		step, box string
		waits     bool
	}{
		"alone":                                {step: `{}`, waits: true},
		"that it reads itself":                 {step: `{"host": "${refs[\"crew/shop\"].status.outputs.host}"}`},
		"that it reads through another object": {step: `{"box": "db/box"}`, box: `{"page": "${refs[\"crew/shop\"].status.outputs.host}"}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, crew, migrate := callingEnvOf(t, tt.step, hasDelete, "", tt.box)
			e.converge(crew("2"))
			step, _ := e.lookup(migrate)
			targets := []object.Object{step.Object, crew("2")}
			if tt.box != "" {
				targets = append(targets, e.object("Db", "box", `{}`))
			}
			res, err := e.delete(targets...)
			if err != nil {
				t.Fatal(err)
			}
			ended := map[string]run.Created{}
			for _, name := range res.Runs {
				c := e.settled(name)
				if c.Status.Phase != kinds.PhaseSucceeded {
					t.Fatalf("delete of %s = %s %+v, want Succeeded", c.Spec.Target.Name, c.Status.Phase, c.Status.Error)
				}
				ended[c.Spec.Target.Name] = c
			}
			if tt.waits && at(t, ended["migrate"].Status.StartedAt).Before(at(t, ended["shop"].Status.FinishedAt)) {
				t.Error("the Step was deleted before the Crew, whose delete may call it")
			}
		})
	}
}

func TestAChildMayReferToItsParent(t *testing.T) {
	t.Parallel()
	files := svcFiles()
	files["pkgs/svc/defs/crew.yaml"] = composedKind("Crew", "crews", "size: { type: integer }",
		"    - { id: db, template: { apiVersion: svc.example.com/v1, kind: Db, spec: { size: \"${self.spec.size}\" } } }\n"+
			"    - { id: owner, template: { apiVersion: svc.example.com/v1, kind: Person, spec: { crew: \"crew/${self.metadata.name}\" } } }\n")
	files["pkgs/svc/defs/person.yaml"] = strings.Replace(files["pkgs/svc/defs/person.yaml"], "properties: {",
		"properties: { crew: { type: string, x-up1x-ref: { kind: svc.example.com/Crew } },", 1)
	e := newLifecycleEnvWith(t, files)
	crew := func(size string) object.Object { return e.object("Crew", "shop", `{"size": `+size+`}`) }
	e.converge(crew("1"))
	e.converge(crew("2"))
	res, err := e.delete(crew("2"))
	if err != nil {
		t.Fatal(err)
	}
	if c := e.settled(res.Runs[0]); c.Status.Phase != kinds.PhaseSucceeded {
		t.Errorf("delete = %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
	}
}

func TestAFlowMayCallWhatReadsTheCompositionThatItIsIn(t *testing.T) {
	t.Parallel()
	e, crew, _ := callingEnv(t, `{"host": "${refs[\"crew/shop\"].status.outputs.host}", "box": "db/box"}`)
	box := e.object("Db", "box", `{"size": 1}`)
	e.converge(box)
	e.converge(crew("2"))
	// The Run on the Db that the Step refers to writes its outcome.
	e.converge(e.object("Db", "box", `{"size": 2}`))
	migrate := e.object("Step", "migrate", `{}`)
	if rec, _ := e.lookup(migrate); rec.Effective["host"] != "db.local" {
		t.Errorf("effective spec of the Step = %v, want the host of the Crew", rec.Effective)
	}
	step, _ := e.lookup(migrate)
	res, err := e.delete(crew("2"), step.Object)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range res.Runs {
		if c := e.settled(name); c.Status.Phase != kinds.PhaseSucceeded {
			t.Errorf("delete = %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
		}
	}
	for _, obj := range []object.Object{crew("2"), step.Object} {
		if _, ok := e.lookup(obj); ok {
			t.Errorf("%s %s is still there", obj.Kind, obj.Metadata.Name)
		}
	}
}

func TestAnActionOfACompositionTellsThatWhatItsFlowCallsIsNotKnown(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, callingFiles("", ""))
	crew := func(size string) object.Object { return e.object("Crew", "shop", `{"size": `+size+`}`) }
	action := func() render.Action {
		rec, _ := e.lookup(crew("1"))
		r, _, err := render.ReadRendered(rec)
		if err != nil {
			t.Fatal(err)
		}
		return r.Actions["go"]
	}
	e.converge(crew("1"))
	if !action().CallsUnknown {
		t.Errorf("go = %+v, want its calls unknown before the plugin of the Flow names them", action())
	}
	migrate := e.object("Step", "migrate", `{}`)
	e.converge(migrate)
	nameCall(t, e.store, migrate)
	e.converge(crew("2"))
	if a := action(); a.CallsUnknown || !*a.Traits.Idempotent {
		t.Errorf("go = %+v, want its calls known, and idempotent as the Step is", a)
	}
}
