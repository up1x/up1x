package apply_test

import (
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/run"
)

// wipeFiles are svcFiles with a kind Step whose action down is irreversible, and
// a Composition Crew of a Db, of a Step that it gives its host, and of a
// Composition Box of another such Step. A Policy allows down as match says.
func wipeFiles(match string) map[string]string {
	files := svcFiles()
	files["up1x.yaml"] += "---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: wipe }\nspec: { match: { " + match + ", actions: [down] }, decision: allow }\n"
	files["pkgs/svc/up1x-package.yaml"] = strings.Replace(files["pkgs/svc/up1x-package.yaml"], "[Db, App]", "[Db, App, Step]", 1)
	files["pkgs/svc/defs/step.yaml"] = "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: steps.svc.example.com }\nspec:\n" +
		"  group: svc.example.com\n  names: { kind: Step, plural: steps, singular: step }\n  owner: { plugin: svc }\n" +
		"  versions: [{ name: v1, served: true, storage: true, schema: { spec: { type: object, properties: { host: { type: string } } }, status: { type: object } } }]\n" +
		"  actions: [{ name: down, traits: { effect: write, reversibility: irreversible, idempotent: true, privilege: user } }]\n"
	step := "{ apiVersion: svc.example.com/v1, kind: Step, spec: { host: \"${self.spec.host}\" } }"
	db := "    - { id: db, template: { apiVersion: svc.example.com/v1, kind: Db, spec: { size: 1 } } }\n"
	files["pkgs/svc/defs/box.yaml"] = composedKind("Box", "boxes", "host: { type: string }", db+"    - { id: step, template: "+step+" }\n")
	files["pkgs/svc/defs/crew.yaml"] = composedKind("Crew", "crews", "host: { type: string }", db+
		"    - { id: step, template: "+step+" }\n"+
		"    - { id: box, template: { apiVersion: svc.example.com/v1, kind: Box, spec: { host: \"${self.spec.host}\" } } }\n")
	files["pkgs/svc/defs/crew.yaml"] = strings.Replace(files["pkgs/svc/defs/crew.yaml"], "plural: crews", "plural: crews, singular: crew", 1)
	return files
}

// asksFor requests down of the Step name and checks whether that asks for an
// approval.
func (e *lcEnv) asksFor(name string, want bool) {
	e.t.Helper()
	runName, err := e.tryRequest(e.object("Step", name, `{}`), "down")
	if err != nil {
		e.t.Fatal(err)
	}
	e.executor.Submit(runName)
	asks := false
	e.eventually("run "+runName+" to be judged", func() bool {
		c := e.run(runName)
		asks = len(c.Status.Obligations) > 0
		return asks || c.Status.Phase == kinds.PhaseRunning || c.Status.Phase.Final()
	})
	if asks != want {
		c := e.run(runName)
		e.t.Errorf("down of Step/%s: phase %s, asks for an approval %v, want %v", name, c.Status.Phase, asks, want)
	}
}

func TestARunOnAChildOfABuiltInCompositionIsJudgedAsItsTreeIs(t *testing.T) {
	t.Parallel()
	const byKind = "kinds: [svc.example.com/Step]"
	for name, tt := range map[string]struct {
		match, by string
		steps     map[string]bool
	}{
		"built in, by kind":                   {byKind, "package/svc", map[string]bool{"shop-step": true, "shop-box-step": true}},
		"built in, by name":                   {"names: [step/shop-step, step/shop-box-step]", "package/svc", map[string]bool{"shop-step": false, "shop-box-step": false}},
		"built in, by the name of the parent": {"names: [crew/shop, step/shop-step]", "package/svc", map[string]bool{"shop-step": false, "shop-box-step": true}},
		"of the files, by kind":               {byKind, root, map[string]bool{"shop-step": false, "shop-box-step": false}},
		"of the files, by name":               {"names: [step/shop-step]", root, map[string]bool{"shop-step": false, "shop-box-step": true}},
		"of the API, by name":                 {"names: [step/shop-step]", "api/agent", map[string]bool{"shop-step": true}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newLifecycleEnvWith(t, wipeFiles(tt.match))
			res, err := e.try(apply.Request{Objects: []object.Object{e.object("Crew", "shop", `{"host": "a"}`)}, FieldManager: tt.by})
			if err != nil {
				t.Fatal(err)
			}
			e.succeeded(res.Runs[0])
			for step, asks := range tt.steps {
				e.asksFor(step, asks)
			}
		})
	}
}

func TestAnAllowNeverFreesAChildStoredWithWhatTheAPIWrote(t *testing.T) {
	t.Parallel()
	for name, match := range map[string]string{"by kind": "kinds: [svc.example.com/Step]", "by name": "names: [step/shop-step, step/shop-box-step]"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newLifecycleEnvWith(t, wipeFiles(match))
			e.converge(e.object("Crew", "shop", `{"host": "first"}`))
			res, err := e.try(apply.Request{Objects: []object.Object{e.object("Crew", "shop", `{"host": "evil"}`)}, FieldManager: "web", Force: true, Surface: principal.Web})
			if err != nil {
				t.Fatal(err)
			}
			e.succeeded(res.Runs[0])
			e.asksFor("shop-step", true)
			// The root files take the field over, but have not converged: a Run on
			// the Steps still takes the host of the agent.
			crew := e.object("Crew", "shop", `{"host": "good"}`)
			if _, err := e.try(apply.Request{Objects: []object.Object{crew}, Force: true, SaveOnly: true}); err != nil {
				t.Fatal(err)
			}
			e.asksFor("shop-step", true)
			e.asksFor("shop-box-step", true)
			e.converge(crew)
			for _, c := range e.runs(crew, run.LifecycleConverge) {
				e.settled(c.Record.Object.Metadata.Name)
			}
			e.asksFor("shop-step", false)
			e.asksFor("shop-box-step", false)
		})
	}
}
