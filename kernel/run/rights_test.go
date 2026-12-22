package run_test

import (
	"encoding/json"
	"maps"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/rbac"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
)

// newRightsEnv is a server with the Machines ctl and web, whose specs budi
// wrote, and ticks, the source of the events of the plugin, and which grants
// budi what each of rules says.
func newRightsEnv(t *testing.T, rules ...string) *execEnv {
	t.Helper()
	e := newEventEnv(t, mayUseEvents, nil)
	e.machine("ctl", "")
	e.machine("web", "")
	kerneltest.Grant(t, e.store, "user:budi", rules...)
	e.serve.Store(true)
	return e
}

const (
	runWeb   = `{"kinds": ["machines.example.com/Machine"], "verbs": ["run"], "actions": ["run"], "when": "object.metadata.name == 'web'"}`
	getTicks = `{"kinds": ["machines.example.com/Machine"], "verbs": ["get"], "when": "object.metadata.name == 'ticks'"}`
)

func onWeb(more map[string]any) map[string]any {
	req := map[string]any{"target": webRef(), "action": "run", "onBehalfOf": "machine/ctl", "outside": true}
	maps.Copy(req, more)
	return req
}

func TestARunCausedByAnEventNeedsGetOnTheObjectOfTheEvent(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		rules []string
		made  bool
	}{
		"without get": {[]string{runWeb}, false},
		"without run": {[]string{getTicks}, false},
		"with both":   {[]string{runWeb, getTicks}, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newRightsEnv(t, tt.rules...)
			ctl := e.machineNamed("ctl")
			e.do(ctl, map[string]any{"do": "emit", "event": tick("1", nil)})
			out := e.create(ctl, onWeb(map[string]any{"event": "ticks/1"}), runOptions{})
			if !tt.made {
				wantCreateRefused(t, out, "-32010", rbac.ReasonForbidden)
				return
			}
			if c := e.made(out); c.Spec.Principal != "user:budi" || c.Spec.Surface != "event" {
				t.Errorf("spec = %+v, want one of budi through event", c.Spec)
			}
		})
	}
}

func TestARunCausedByAnEventOfTheKernelNeedsGetOnTheObjectItNames(t *testing.T) {
	t.Parallel()
	e := newRightsEnv(t, runWeb, getTicks)
	e.recordEvents()
	ctl := e.machineNamed("ctl")
	for _, name := range []string{"ticks", "web"} {
		m := e.machineNamed(name).Object.Metadata
		id := m.UID + "/" + m.ResourceVersion
		awaitEvent(t, e.store, "system", id)
		out := e.create(ctl, onWeb(map[string]any{"event": "system/" + id}), runOptions{})
		if name == "web" {
			wantCreateRefused(t, out, "-32010", rbac.ReasonForbidden)
		} else {
			e.made(out)
		}
	}
	// The event of a Run is about that Run.
	name := e.submit(ctl, "read", runOptions{})
	c := e.awaitPhase(name, kinds.PhaseSucceeded)
	out := e.do(ctl, map[string]any{"do": "watch", "source": "system", "cursor": "0", "limit": json.Number("1000")})
	for _, ev := range watched(t, out) {
		if ev["subject"] == "run/"+c.Record.Object.Metadata.Name {
			id, _ := ev["id"].(string)
			wantCreateRefused(t, e.create(ctl, onWeb(map[string]any{"event": "system/" + id}), runOptions{}), "-32010", rbac.ReasonForbidden)
			return
		}
	}
	t.Fatal("no event of the Run")
}

func TestAControllerActsOnItsOwnObjectWithTheRightToApplyIt(t *testing.T) {
	t.Parallel()
	const applyMachines = `{"kinds": ["machines.example.com/Machine"], "verbs": ["apply"]}`
	e := newRightsEnv(t, applyMachines)
	ctl := e.machineNamed("ctl")
	e.made(e.create(ctl, onWeb(map[string]any{"onBehalfOf": "machine/web"}), runOptions{}))
	// On another object it needs the right to run the action.
	wantCreateRefused(t, e.create(ctl, onWeb(nil), runOptions{}), "-32010", rbac.ReasonForbidden)
}

func TestAChildRunNeedsTheRightsOfTheOriginPrincipal(t *testing.T) {
	t.Parallel()
	child := map[string]any{"target": webRef(), "action": "run"}
	e := newRightsEnv(t, runWeb)
	ctl := e.machineNamed("ctl")
	e.made(e.create(ctl, child, runOptions{}))
	other := map[string]any{"target": webRef(), "action": "apply"}
	wantCreateRefused(t, e.create(ctl, other, runOptions{}), "-32010", rbac.ReasonForbidden)
	// An agent of budi has no right of its own.
	wantCreateRefused(t, e.create(ctl, child, runOptions{agent: true}), "-32010", rbac.ReasonForbidden)
}

func TestAPluginWritesNoStatusOfAKindItDoesNotOwnWhateverARoleSays(t *testing.T) {
	t.Parallel()
	e := newInvokeEnv(t, invokeOptions{})
	w, g := e.object("Widget", "w"), e.object("Gadget", "g")
	kerneltest.Grant(t, e.store, "plugin:widgets", `{"kinds": ["`+strings.TrimSuffix(g.Object.APIVersion, "/v1")+`/Gadget"], "verbs": ["get", "list", "watch", "apply"]}`)
	status := func(obj map[string]any) run.Created {
		return e.invoke(e.start(e.record(w.Object.Key()), "run", map[string]any{"do": "status", "status": map[string]any{"outputs": map[string]any{"host": "h"}}, "object": obj}))
	}
	c := status(map[string]any{"apiVersion": g.Object.APIVersion, "kind": "Gadget", "name": "g"})
	if c.Status.Error == nil || c.Status.Error.Code != run.CodeDenied {
		t.Errorf("the status of a Gadget written by the plugin of Widgets: %+v, want Denied", c.Status.Error)
	}
	if st := e.record(g.Object.Key()).Object.Status; st != nil {
		t.Errorf("status of the Gadget = %v, want none", st)
	}
	// Its own kind needs no RoleBinding.
	c = status(map[string]any{"apiVersion": w.Object.APIVersion, "kind": "Widget", "name": "w"})
	wantPhase(t, c, kinds.PhaseSucceeded, "")
}

// machineNamed returns the record of the Machine named name.
func (e *execEnv) machineNamed(name string) store.Record {
	e.t.Helper()
	obj := kerneltest.Object(e.t, e.ws.Catalog, "machines.example.com/Machine", name, "")
	rec, err := e.store.Get(e.t.Context(), obj.Key())
	if err != nil {
		e.t.Fatal(err)
	}
	return rec
}

func TestAControllerActsOnAChildWithTheRightToApplyItsComposition(t *testing.T) {
	t.Parallel()
	const applySites = `{"kinds": ["machines.example.com/Site"], "verbs": ["apply"], "when": "object.metadata.name == 'shop'"}`
	for name, rule := range map[string]string{
		"the parent":  applySites,
		"another one": strings.ReplaceAll(applySites, "shop", "other"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			files := machineFiles()
			files["pkgs/machines/defs/site.yaml"] = "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: sites.machines.example.com }\nspec:\n" +
				"  group: machines.example.com\n  names: { kind: Site, plural: sites, singular: site }\n  owner: { compose: true }\n" +
				"  versions:\n    - name: v1\n      served: true\n      storage: true\n      schema: { spec: { type: object } }\n" +
				"  compose:\n    - id: web\n      template: { apiVersion: machines.example.com/v1, kind: Machine, spec: { size: 1 } }\n"
			e := newCreateEnv(t, mayCreate, files)
			ctl, site := e.machine("ctl", ""), e.objectOf("machines.example.com/Site", "shop", "")
			child := e.machine("shop-web", `{"size": 1}`)
			err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
				rec, err := tx.Get(t.Context(), child.Object.Key())
				if err != nil {
					return err
				}
				m := site.Object.Metadata
				rec.Owners = store.Owners{Object: render.FieldManagerComposition}
				rec.Object.Metadata.OwnerReferences = []object.OwnerReference{{APIVersion: site.Object.APIVersion, Kind: site.Object.Kind, Name: m.Name, UID: m.UID}}
				_, err = tx.Update(t.Context(), rec, nil)
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			kerneltest.Grant(t, e.store, "user:budi", rule)
			e.serve.Store(true)
			out := e.create(ctl, map[string]any{
				"target": map[string]any{"apiVersion": "machines.example.com/v1", "kind": "Machine", "name": "shop-web"},
				"action": "run", "onBehalfOf": "machine/shop-web", "outside": true,
			}, runOptions{})
			if name == "the parent" {
				e.made(out)
				return
			}
			wantCreateRefused(t, out, "-32010", rbac.ReasonForbidden)
		})
	}
}
