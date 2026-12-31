package apply_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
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

// siteDefinition is a Composition Site of a Db, db, and an App, web, that
// reads the host the Db gives. Each child does what the field of the Site
// for it says. Its action deploy calls up on db and then on web.
const siteDefinition = `apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: sites.svc.example.com }
spec:
  group: svc.example.com
  names: { kind: Site, plural: sites, singular: site }
  owner: { compose: true }
  versions:
    - name: v1
      served: true
      storage: true
      schema:
        spec:
          type: object
          properties:
            dbTest: { type: object, additionalProperties: true }
            webTest: { type: object, additionalProperties: true }
            notifier: { type: string, x-up1x-ref: { interface: notify.example.com/v1 } }
  compose:
    - id: db
      template: { apiVersion: svc.example.com/v1, kind: Db, spec: { test: "${self.spec.dbTest}" } }
    - id: web
      template: { apiVersion: svc.example.com/v1, kind: App, spec: { test: "${self.spec.webTest}", host: "${db.status.outputs.host}" } }
  actions:
    - name: deploy
      steps:
        - { name: first, target: compose/db, action: up }
        - { name: second, target: compose/web, action: up }
    - name: announce
      steps:
        - { name: tell, target: "${self.spec.notifier}", action: send, with: { text: "deployed" } }
`

// notifyFiles are a Package notify with the Interface Notifier, whose action
// send takes a text, and a kind Channel of the Package svc that implements
// it with its action notify.
var notifyFiles = map[string]string{
	"pkgs/notify/up1x-package.yaml": "package: { name: notify, version: 1.0.0 }\ndefinitions: [\"defs/*.yaml\"]\n",
	"pkgs/notify/defs/notifier.yaml": `apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: notifiers.notify.example.com }
spec:
  abstract: true
  group: notify.example.com
  names: { kind: Notifier, plural: notifiers }
  versions: [{ name: v1, served: true, storage: true }]
  actions:
    - name: send
      inputs: { type: object, required: [text], properties: { text: { type: string } } }
      traits: { effect: write, reversibility: reversible, idempotent: true, privilege: user, runsPrograms: false }
`,
	"pkgs/svc/defs/channel.yaml": `apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: channels.svc.example.com }
spec:
  group: svc.example.com
  names: { kind: Channel, plural: channels, singular: channel }
  owner: { plugin: svc }
  implements:
    - interface: notify.example.com/v1
      actions: { send: notify }
  versions:
    - name: v1
      served: true
      storage: true
      schema: { spec: { type: object, properties: { chat: { type: string } } } }
  actions:
    - name: notify
      inputs: { type: object, required: [text], properties: { text: { type: string } } }
      traits: { effect: write, reversibility: reversible, idempotent: true, privilege: user, runsPrograms: false }
`,
}

// siteFiles are svcFiles with the Composition Site, and the Policies
// policies besides.
func siteFiles(policies string) map[string]string {
	files := svcFiles()
	maps.Copy(files, notifyFiles)
	files["pkgs/svc/defs/site.yaml"] = siteDefinition
	files["up1x.yaml"] = strings.Replace(files["up1x.yaml"], "packages: [./pkgs/svc]", "packages: [./pkgs/notify, ./pkgs/svc]", 1) + policies
	return files
}

// dbGivesHost makes the Db write the output host as it converges.
const dbGivesHost = `"dbTest": {"do": "status", "status": {"outputs": {"host": "db.local"}}}`

func (e *lcEnv) site(spec string, labels map[string]string) object.Object {
	e.t.Helper()
	obj := e.object("Site", "shop", spec)
	obj.Metadata.Labels = maps.Clone(labels)
	return obj
}

// child returns the record of the child of the Site shop of kind.
func (e *lcEnv) child(kind, id string) (store.Record, bool) {
	e.t.Helper()
	return e.lookup(object.Object{APIVersion: "svc.example.com/v1", Kind: kind, Metadata: object.Meta{Name: "shop-" + id}})
}

// childRuns returns the child Runs of the Run named parent.
func (e *lcEnv) childRuns(parent string) []run.Created {
	e.t.Helper()
	var out []run.Created
	err := e.store.Tx(e.t.Context(), func(tx *store.Tx) error {
		page, err := tx.List(e.t.Context(), store.ListOptions{APIVersion: kinds.APIVersion, Kind: kinds.Run, Labels: map[string]string{run.LabelParentRun: parent, run.LabelChildOf: parent}})
		if err != nil {
			return err
		}
		for _, rec := range page.Items {
			c, err := run.Decode(rec)
			if err != nil {
				return err
			}
			out = append(out, c)
		}
		return nil
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return out
}

// invoked counts the Runs on the object of rec that were invoked, which is
// how often the tool saw them.
func (e *lcEnv) invoked(rec store.Record) int {
	e.t.Helper()
	n := 0
	err := e.store.Tx(e.t.Context(), func(tx *store.Tx) error {
		page, err := tx.List(e.t.Context(), store.ListOptions{APIVersion: kinds.APIVersion, Kind: kinds.Run, Labels: map[string]string{run.LabelTarget: rec.Object.Metadata.UID}})
		if err != nil {
			return err
		}
		for _, r := range page.Items {
			c, err := run.Decode(r)
			if err != nil {
				return err
			}
			if c.Status.StartedAt != "" {
				n += c.Status.Attempt
			}
		}
		return nil
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return n
}

func TestCompositionConvergesEachChildOnceWithOneApproval(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, siteFiles(""))
	site := e.site("{"+dbGivesHost+`, "webTest": {}}`, map[string]string{"ask": "yes"})
	res := e.apply(site)
	if len(res.Runs) != 1 {
		t.Fatalf("apply made Runs %v, want one converge of the Site", res.Runs)
	}
	if _, ok := e.child("Db", "db"); ok {
		t.Fatal("the apply wrote a child; the converge of its parent writes it")
	}
	e.awaiting(res.Runs[0])
	if n := len(e.run(res.Runs[0]).Status.Obligations); n != 1 {
		t.Fatalf("%d approvals, want one for the tree", n)
	}
	if err := e.answer(res.Runs[0], "approve"); err != nil {
		t.Fatal(err)
	}
	c := e.settled(res.Runs[0])
	if c.Status.Phase != kinds.PhaseSucceeded {
		t.Fatalf("converge of the Site = %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
	}
	db, ok := e.child("Db", "db")
	web, ok2 := e.child("App", "web")
	if !ok || !ok2 {
		t.Fatal("the converge of the Site wrote no child")
	}
	if web.Effective["host"] != "db.local" {
		t.Errorf("web host = %v, want the output of db", web.Effective["host"])
	}
	if !render.IsChild(db) || db.Object.Metadata.Labels["ask"] != "yes" {
		t.Errorf("db = owners %+v labels %v, want a child with the labels of its parent", db.Owners, db.Object.Metadata.Labels)
	}
	if e.invoked(db) != 1 || e.invoked(web) != 1 {
		t.Errorf("invokes: db %d, web %d; want one each", e.invoked(db), e.invoked(web))
	}
	if n := len(e.childRuns(res.Runs[0])); n != 2 {
		t.Errorf("%d child Runs, want 2", n)
	}
	rec, _ := e.lookup(site)
	if converged(rec) != rec.Object.Metadata.Generation {
		t.Errorf("convergedGeneration = %d, generation %d; want the Site converged", converged(rec), rec.Object.Metadata.Generation)
	}
	if n := len(e.runs(site, run.LifecycleConverge)); n != 1 {
		t.Errorf("%d converges of the Site, want 1", n)
	}
	if n := len(e.runs(object.Object{APIVersion: db.Object.APIVersion, Kind: db.Object.Kind, Metadata: db.Object.Metadata}, run.LifecycleConverge)); n != 1 {
		t.Errorf("%d converges of db, want only the child Run", n)
	}
	if again := e.apply(site); len(again.Runs) != 0 {
		t.Errorf("apply again made Runs %v", again.Runs)
	}
}

// request makes a Run of action on obj, as the owner asks for it through the
// CLI, and hands it to the Executor.
func (e *lcEnv) request(obj object.Object, action string) string {
	e.t.Helper()
	name, err := e.tryRequest(obj, action)
	if err != nil {
		e.t.Fatalf("run %s: %v", action, err)
	}
	e.executor.Submit(name)
	return name
}

// tryRequest makes the Run of request, and leaves it to the caller.
func (e *lcEnv) tryRequest(obj object.Object, action string) (string, error) {
	e.t.Helper()
	return e.tryRequestWith(obj, action, nil)
}

// tryRequestWith is tryRequest with inputs.
func (e *lcEnv) tryRequestWith(obj object.Object, action string, inputs map[string]any) (string, error) {
	e.t.Helper()
	return e.tryRequestBy(upik, obj, action, inputs)
}

// tryRequestBy is tryRequestWith for the principal p.
func (e *lcEnv) tryRequestBy(p principal.Principal, obj object.Object, action string, inputs map[string]any) (string, error) {
	e.t.Helper()
	sealer, err := e.secrets().Sealer(e.t.Context())
	if err != nil {
		e.t.Fatal(err)
	}
	var name string
	err = e.store.Tx(e.t.Context(), func(tx *store.Tx) error {
		rec, err := tx.Get(e.t.Context(), obj.Key())
		if err != nil {
			return err
		}
		r, err := apply.NewRenderer(e.t.Context(), tx, e.cat, e.applier.Project)
		if err != nil {
			return err
		}
		res, renderErr := r.AsStored(rec.Object.Metadata.UID).Render(e.t.Context(), rec)
		c, err := run.Create(e.t.Context(), tx, run.Request{
			Target: rec, Render: res, RenderErr: renderErr, Action: action, Inputs: inputs, Principal: p, CreatedBy: p.String(), Surface: principal.CLI,
			Direct: true, PolicyDigest: e.applier.Policies.Digest(), Sealer: sealer,
		})
		name = c.Record.Object.Metadata.Name
		return err
	})
	return name, err
}

// converge applies objs and waits for each Run it made to settle.
func (e *lcEnv) converge(objs ...object.Object) {
	e.t.Helper()
	for _, n := range e.apply(objs...).Runs {
		if c := e.settled(n); c.Status.Phase != kinds.PhaseSucceeded {
			e.t.Fatalf("run %s = %s %+v, want Succeeded", n, c.Status.Phase, c.Status.Error)
		}
	}
}

func TestChildDriftConvergesItsParentOnce(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, siteFiles(""))
	site := e.site("{"+dbGivesHost+`, "webTest": {}}`, nil)
	e.converge(site)
	db, _ := e.child("Db", "db")
	before := len(e.runs(site, run.LifecycleConverge))
	// The Db drifts: its plugin writes another host outside a Run.
	var made []string
	err := e.store.Tx(e.t.Context(), func(tx *store.Tx) error {
		rec, err := tx.Get(e.t.Context(), db.Object.Key())
		if err != nil {
			return err
		}
		rec.Object.Status = map[string]any{"outputs": map[string]any{"host": "db.elsewhere"}}
		if _, err := tx.Update(e.t.Context(), rec, nil); err != nil {
			return err
		}
		s := &apply.Settler{Catalog: e.cat, Project: e.applier.Project, Policies: e.applier.Policies}
		made, err = s.OutputsChanged(e.t.Context(), tx, rec.Object.Key())
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(made) != 1 {
		t.Fatalf("the drift made Runs %v, want one converge of the Site", made)
	}
	e.submit(made)
	c := e.settled(made[0])
	if c.Status.Phase != kinds.PhaseSucceeded || c.Spec.CausedBy == nil || c.Spec.CausedBy.Object == nil || c.Spec.Principal != upik.String() {
		t.Fatalf("converge = %s %+v caused by %+v principal %s, want Succeeded by the drift on behalf of upik", c.Status.Phase, c.Status.Error, c.Spec.CausedBy, c.Spec.Principal)
	}
	if n := len(e.runs(site, run.LifecycleConverge)); n != before+1 {
		t.Errorf("%d converges of the Site, want %d", n, before+1)
	}
	// The converge of db gives its host again, which web then reads.
	web, _ := e.child("App", "web")
	if web.Effective["host"] != "db.local" {
		t.Errorf("web host = %v, want what the converge of db gave", web.Effective["host"])
	}
}

func TestPolicyOnAValueOfAnotherChildFailsBeforeAnything(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, siteFiles("---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: no-local-db }\nspec:\n"+
		"  match: { kinds: [svc.example.com/App], actions: [up] }\n  when: \"object.spec.host == 'db.local'\"\n  decision: deny\n  message: no local database\n"))
	site := e.site("{"+dbGivesHost+`, "webTest": {}}`, nil)
	res := e.apply(site)
	c := e.settled(res.Runs[0])
	if c.Status.Phase != kinds.PhaseFailed || c.Status.Error.Reason != run.ReasonPolicyNeedsRuntimeValue {
		t.Fatalf("converge = %s %+v, want Failed %s", c.Status.Phase, c.Status.Error, run.ReasonPolicyNeedsRuntimeValue)
	}
	if !strings.Contains(c.Status.Error.Message, "no-local-db") {
		t.Errorf("message %q names no Policy", c.Status.Error.Message)
	}
	if _, ok := e.child("Db", "db"); ok || len(e.childRuns(res.Runs[0])) != 0 {
		t.Error("something ran before the Run failed")
	}
}

func TestCallThatFailsFailsItsParentWithTheCalls(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, siteFiles(""))
	site := e.site("{"+dbGivesHost+`, "webTest": {"do": "fail"}}`, nil)
	if _, err := e.try(apply.Request{Objects: []object.Object{site}, SaveOnly: true}); err != nil {
		t.Fatal(err)
	}
	c := e.settled(e.request(site, "deploy"))
	if c.Status.Phase != kinds.PhaseFailed || c.Status.Error.Reason != run.ReasonCallFailed {
		t.Fatalf("deploy = %s %+v, want Failed %s", c.Status.Phase, c.Status.Error, run.ReasonCallFailed)
	}
	d, _ := c.Status.Error.Details.(map[string]any)
	if ok, _ := d["succeeded"].([]any); len(ok) != 1 || ok[0] != "first" || d["failed"] != "second" {
		t.Errorf("details = %v, want first succeeded and second failed", d)
	}
	if len(c.Status.Calls) != 2 || c.Status.Calls[0].Phase != kinds.PhaseSucceeded || c.Status.Calls[1].Phase != kinds.PhaseFailed {
		t.Errorf("calls = %+v", c.Status.Calls)
	}
}

// inputsOf returns the Inputs of the Run named name.
func (e *lcEnv) inputsOf(name string) int {
	e.t.Helper()
	n := 0
	err := e.store.Tx(e.t.Context(), func(tx *store.Tx) error {
		page, err := tx.List(e.t.Context(), store.ListOptions{APIVersion: kinds.APIVersion, Kind: kinds.Input})
		if err != nil {
			return err
		}
		for _, rec := range page.Items {
			if rec.Object.Spec["runRef"] == name {
				n++
			}
		}
		return nil
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return n
}

func TestParentGoesOnAfterTheKernelStopsBetweenTwoChildren(t *testing.T) {
	t.Parallel()
	var halted atomic.Bool
	e, stop := newStoppableEnv(t, siteFiles(""), func(c run.Created, halt func()) {
		// The kernel stops once the Run of db has ended, before it writes
		// that outcome, so before the Run of web is made.
		if c.Spec.Target.Name == "shop-db" && halted.CompareAndSwap(false, true) {
			halt()
		}
	})
	site := e.site("{"+dbGivesHost+`, "webTest": {}}`, nil)
	parent := e.apply(site).Runs[0]
	e.eventually("the kernel to stop", halted.Load)
	stop()
	if n := len(e.childRuns(parent)); n != 1 {
		t.Fatalf("%d child Runs before the restart, want only that of db", n)
	}
	e.restart()
	c := e.settled(parent)
	if c.Status.Phase != kinds.PhaseSucceeded {
		t.Fatalf("converge = %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
	}
	db, _ := e.child("Db", "db")
	web, _ := e.child("App", "web")
	if e.invoked(db) != 1 || e.invoked(web) != 1 {
		t.Errorf("invokes: db %d, web %d; want one each", e.invoked(db), e.invoked(web))
	}
	if n := len(e.childRuns(parent)); n != 2 {
		t.Errorf("%d child Runs, want 2", n)
	}
	if n := e.inputsOf(parent); n != 0 {
		t.Errorf("the parent asked %d Inputs, want none", n)
	}
}

func TestParentWaitsForAChildThatWasRunningWhenTheKernelStopped(t *testing.T) {
	t.Parallel()
	e, stop := newStoppableEnv(t, siteFiles(""), nil)
	file := filepath.Join(t.TempDir(), "go")
	site := e.site(`{"dbTest": {"do": "wait", "file": "`+file+`"}, "webTest": {}}`, nil)
	parent := e.apply(site).Runs[0]
	e.eventually("db to run", func() bool {
		cs := e.childRuns(parent)
		return len(cs) == 1 && cs[0].Status.Phase == kinds.PhaseRunning
	})
	stop()
	e.restart(func(o *run.ExecutorOptions) { o.Backoff = func(int) time.Duration { return 10 * time.Millisecond } })
	e.eventually("db to run again", func() bool {
		cs := e.childRuns(parent)
		return len(cs) == 1 && cs[0].Status.Phase == kinds.PhaseRunning && cs[0].Status.Attempt == 2
	})
	if p := e.run(parent); p.Status.Phase != kinds.PhaseRunning {
		t.Fatalf("parent = %s, want it to wait for db", p.Status.Phase)
	}
	// db gives its host while it runs, as its plugin would.
	err := e.store.Tx(e.t.Context(), func(tx *store.Tx) error {
		rec, err := tx.Get(e.t.Context(), object.Key{APIVersion: "svc.example.com/v1", Kind: "Db", Namespace: object.DefaultNamespace, Name: "shop-db"})
		if err != nil {
			return err
		}
		rec.Object.Status = map[string]any{"outputs": map[string]any{"host": "db.local"}}
		_, err = tx.Update(e.t.Context(), rec, nil)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	e.eventually("the parent to end", func() bool { return !e.run(parent).Unsettled() && e.run(parent).Status.Phase.Final() })
	c := e.settled(parent)
	if c.Status.Phase != kinds.PhaseSucceeded {
		t.Fatalf("converge = %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
	}
	if n := len(e.childRuns(parent)); n != 2 {
		t.Errorf("%d child Runs, want 2", n)
	}
	if n := e.inputsOf(parent); n != 0 {
		t.Errorf("the parent asked %d Inputs, want none", n)
	}
}

func TestAWholeNumberIsTextToASlotWhoseInterfaceTakesText(t *testing.T) {
	t.Parallel()
	files := siteFiles("")
	files["pkgs/svc/defs/site.yaml"] = strings.Replace(siteDefinition, "    - name: announce\n      steps:\n        - { name: tell, target: \"${self.spec.notifier}\", action: send, with: { text: \"deployed\" } }\n",
		"    - name: announce\n      inputs: { type: object, properties: { count: { type: integer } } }\n      steps:\n        - { name: tell, target: \"${self.spec.notifier}\", action: send, with: { text: \"${inputs.count}\" } }\n", 1)
	e := newLifecycleEnvWith(t, files)
	site := e.site(`{"dbTest": {}, "webTest": {}, "notifier": "channel/ops"}`, nil)
	if _, err := e.try(apply.Request{Objects: []object.Object{e.object("Channel", "ops", `{"chat": "ops"}`), site}, SaveOnly: true}); err != nil {
		t.Fatal(err)
	}
	name, err := e.tryRequestWith(site, "announce", map[string]any{"count": json.Number("3")})
	if err != nil {
		t.Fatal(err)
	}
	e.executor.Submit(name)
	c := e.settled(name)
	if c.Status.Phase != kinds.PhaseSucceeded || len(c.Status.Calls) != 1 {
		t.Fatalf("announce = %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
	}
	if got := e.run(c.Status.Calls[0].Run).Spec.Inputs["text"]; got != "3" {
		t.Errorf("text = %#v, want the text 3", got)
	}
}

func TestSlotWhoseLabelsChangeAfterTheJudgementIsNeverInvoked(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, siteFiles("---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: ask-to-tell }\nspec:\n"+
		"  match: { kinds: [svc.example.com/Channel], actions: [notify] }\n  decision: require\n  require: { input: { type: approval, from: [group:owner] } }\n"))
	ops := e.object("Channel", "ops", `{"chat": "ops"}`)
	site := e.site(`{"dbTest": {}, "webTest": {}, "notifier": "channel/ops"}`, nil)
	if _, err := e.try(apply.Request{Objects: []object.Object{ops, site}, SaveOnly: true}); err != nil {
		t.Fatal(err)
	}
	name := e.request(site, "announce")
	e.awaiting(name)
	relabelled := ops
	relabelled.Metadata.Labels = map[string]string{"team": "other"}
	if _, err := e.try(apply.Request{Objects: []object.Object{relabelled, site}, SaveOnly: true}); err != nil {
		t.Fatal(err)
	}
	if err := e.answer(name, "approve"); err != nil {
		t.Fatal(err)
	}
	c := e.settled(name)
	if c.Status.Phase != kinds.PhaseFailed || len(c.Status.Calls) != 1 {
		t.Fatalf("announce = %s calls %+v, want Failed at its call", c.Status.Phase, c.Status.Calls)
	}
	tell := e.run(c.Status.Calls[0].Run)
	if tell.Status.Phase != kinds.PhaseStale || tell.Status.StartedAt != "" {
		t.Errorf("call of the slot = %s started %q, want Stale, never invoked", tell.Status.Phase, tell.Status.StartedAt)
	}
	rec, _ := e.lookup(ops)
	if n := e.invoked(rec); n != 0 {
		t.Errorf("the slot was invoked %d times, want none", n)
	}
}

func TestDeleteOfAParentDeletesItsChildrenInReverse(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, siteFiles(""))
	site := e.site("{"+dbGivesHost+`, "webTest": {}}`, nil)
	e.converge(site)
	res, err := e.delete(site)
	if err != nil || len(res.Runs) != 1 {
		t.Fatalf("delete = %v, %v; want one Run", res, err)
	}
	c := e.settled(res.Runs[0])
	if c.Status.Phase != kinds.PhaseSucceeded || len(c.Status.Calls) != 2 || c.Status.Calls[0].ID != "web" {
		t.Fatalf("delete = %s calls %+v, want web deleted, then db", c.Status.Phase, c.Status.Calls)
	}
	for _, k := range []string{"Db", "App"} {
		id := map[string]string{"Db": "db", "App": "web"}[k]
		if _, ok := e.child(k, id); ok {
			t.Errorf("child %s is still there", id)
		}
	}
	if _, ok := e.lookup(site); ok {
		t.Error("the Site is still there")
	}
}

// passwordInputs returns how many Inputs of the Run named name ask for the
// password of a privilege.
func (e *lcEnv) passwordInputs(name string) int {
	e.t.Helper()
	n := 0
	err := e.store.Tx(e.t.Context(), func(tx *store.Tx) error {
		page, err := tx.List(e.t.Context(), store.ListOptions{APIVersion: kinds.APIVersion, Kind: kinds.Input})
		if err != nil {
			return err
		}
		for _, rec := range page.Items {
			if rec.Object.Spec["runRef"] == name && rec.Object.Spec["purpose"] == kinds.PurposePrivilege {
				n++
			}
		}
		return nil
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return n
}

func TestTheChildThatNeedsRootAsksForThePasswordNotItsComposition(t *testing.T) {
	t.Parallel()
	files := siteFiles("")
	files["up1x.yaml"] = strings.Replace(files["up1x.yaml"], "packages: [", "traits: [{ kind: svc.example.com/Db, action: up, set: { privilege: root } }]\npackages: [", 1)
	e := newLifecycleEnvWith(t, files)
	site := e.site("{"+dbGivesHost+`, "webTest": {}}`, nil)
	res := e.apply(site)
	parent := res.Runs[0]
	e.awaiting(parent)
	if n := e.passwordInputs(parent); n != 0 {
		t.Fatalf("the converge of the Site asks for %d passwords, want none", n)
	}
	if err := e.answer(parent, "approve"); err != nil {
		t.Fatal(err)
	}
	e.eventually("the child Db asks for the password", func() bool {
		for _, c := range e.childRuns(parent) {
			if c.Spec.Target.Kind == "Db" && e.passwordInputs(c.Record.Object.Metadata.Name) == 1 {
				return true
			}
		}
		return false
	})
}

// settled is what the outcome of a Run changed, before any other Run moves.
type settled struct {
	// made are the targets of the Runs it made, as <Kind>/<name>.
	made []string
	// host is the effective host of the object that reads it.
	host any
}

// settleWith settles a Run of the step lifecycle on obj, that a person or a
// controller asked for and that wrote host as an output, and returns what
// that changed, with the host that reader then has. Nothing of it is kept.
func (e *lcEnv) settleWith(obj object.Object, lifecycle, host string, reader object.Object) settled {
	e.t.Helper()
	var out settled
	undo := errors.New("undo")
	err := e.store.Tx(e.t.Context(), func(tx *store.Tx) error {
		ctx := e.t.Context()
		rec, err := tx.Get(ctx, obj.Key())
		if err != nil {
			return err
		}
		r, err := apply.NewRenderer(ctx, tx, e.cat, e.applier.Project)
		if err != nil {
			return err
		}
		res, err := r.Render(ctx, rec)
		if err != nil {
			return err
		}
		c, err := run.Create(ctx, tx, run.Request{
			Target: rec, Render: res, Action: "up", Lifecycle: lifecycle, Principal: upik, CreatedBy: upik.String(), Surface: principal.CLI,
			PolicyDigest: e.applier.Policies.Digest(),
		})
		if err != nil {
			return err
		}
		if c.Lifecycle() != lifecycle {
			return fmt.Errorf("the Run is a %q, want %q", c.Lifecycle(), lifecycle)
		}
		rec.Object.Status = maps.Clone(rec.Object.Status)
		rec.Object.Status["outputs"] = map[string]any{"host": host}
		if _, err := tx.Update(ctx, rec, nil); err != nil {
			return err
		}
		c.Status.Phase = kinds.PhaseSucceeded
		s := &apply.Settler{Catalog: e.cat, Project: e.applier.Project, Policies: e.applier.Policies}
		names, err := s.Settle(ctx, tx, c)
		if err != nil {
			return err
		}
		for _, n := range names {
			m, err := run.Get(ctx, tx, n)
			if err != nil {
				return err
			}
			out.made = append(out.made, m.Spec.Target.Kind+"/"+m.Spec.Target.Name)
		}
		read, err := tx.Get(ctx, reader.Key())
		out.host = read.Effective["host"]
		return errors.Join(err, undo)
	})
	if !errors.Is(err, undo) {
		e.t.Fatal(err)
	}
	return out
}

func TestARepairOfAChildThatChangesItsOutputsConvergesItsParent(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, siteFiles(""))
	site := e.site("{"+dbGivesHost+`, "webTest": {}}`, nil)
	e.converge(site)
	if n := len(e.runs(site, run.LifecycleConverge)); n != 1 {
		t.Errorf("%d converges of the Site after its children wrote their outputs in it, want 1", n)
	}
	db, _ := e.child("Db", "db")
	web, _ := e.child("App", "web")
	if got := e.settleWith(db.Object, run.LifecycleConverge, "db.elsewhere", web.Object); !slices.Equal(got.made, []string{"Site/shop"}) {
		t.Errorf("a repair of db with another host made converges of %v, want one of the Site", got.made)
	}
	if got := e.settleWith(db.Object, run.LifecycleConverge, "db.local", web.Object); got.made != nil {
		t.Errorf("a repair of db with the same host made converges of %v, want none", got.made)
	}
}

// stackFiles are siteFiles with a Composition Stack of a Db, db, whose host it
// gives as an output, and a Composition Estate of a Stack, stack, and an App,
// web, that reads the host of the Stack. Both are Ready once their children are.
func stackFiles() map[string]string {
	def := func(kind, plural, status, compose string) string {
		return "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: " + plural + ".svc.example.com }\nspec:\n" +
			"  group: svc.example.com\n  names: { kind: " + kind + ", plural: " + plural + ", singular: " + plural[:len(plural)-1] + " }\n  owner: { compose: true }\n" +
			"  versions:\n    - name: v1\n      served: true\n      storage: true\n      schema:\n" +
			"        spec: { type: object, properties: { dbTest: { type: object, additionalProperties: true }, webTest: { type: object, additionalProperties: true } } }\n" +
			status + "  compose:\n" + compose
	}
	files := siteFiles("")
	files["pkgs/svc/defs/stack.yaml"] = def("Stack", "stacks", "        status: { type: object, properties: { host: { type: string } } }\n",
		"    - { id: db, template: { apiVersion: svc.example.com/v1, kind: Db, spec: { test: \"${self.spec.dbTest}\" } } }\n"+
			"  composeStatus: { outputs: { host: \"${db.status.outputs.host}\" } }\n")
	files["pkgs/svc/defs/estate.yaml"] = def("Estate", "estates", "",
		"    - { id: stack, template: { apiVersion: svc.example.com/v1, kind: Stack, spec: { dbTest: \"${self.spec.dbTest}\" } } }\n"+
			"    - { id: web, template: { apiVersion: svc.example.com/v1, kind: App, spec: { test: \"${self.spec.webTest}\", host: \"${stack.status.outputs.host}\" } } }\n")
	return files
}

// child of the Estate top, of kind and named top-<id>.
func (e *lcEnv) ofTop(kind, id string) store.Record {
	e.t.Helper()
	rec, ok := e.lookup(object.Object{APIVersion: svcAPI, Kind: kind, Metadata: object.Meta{Name: "top-" + id}})
	if !ok {
		e.t.Fatalf("no %s top-%s", kind, id)
	}
	return rec
}

func TestARepairOfAGrandchildReachesEveryCompositionAboveIt(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, stackFiles())
	const ready = `"conditions": [{"type": "Ready", "status": "True", "reason": "Up"}]`
	estate := e.object("Estate", "top", `{"dbTest": {"do": "status", "status": {"outputs": {"host": "db.local"}, `+ready+`}}, "webTest": {"do": "status", "status": {`+ready+`}}}`)
	reader := e.object("App", "solo", `{"host": "${refs['stack/top-stack'].status.outputs.host}"}`)
	e.converge(estate)
	e.converge(reader)
	db := e.ofTop("Db", "stack-db")

	// The Db fails and comes back with another host.
	for _, host := range []string{"db.dead", "db.local"} {
		if host == "db.dead" {
			rec := db
			rec.Object.Status = map[string]any{"outputs": map[string]any{"host": host}, "conditions": []any{map[string]any{"type": "Ready", "status": "False", "reason": "Down"}}}
			if err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
				if _, err := tx.Update(t.Context(), rec, nil); err != nil {
					return err
				}
				s := &apply.Settler{Catalog: e.cat, Project: e.applier.Project, Policies: e.applier.Policies}
				// The Runs it makes wait: only the repair moves.
				_, err := s.OutputsChanged(t.Context(), tx, db.Object.Key())
				return err
			}); err != nil {
				t.Fatal(err)
			}
		} else {
			e.settled(e.request(db.Object, "up"))
		}
		stack := e.ofTop("Stack", "stack")
		if out, _ := stack.Object.Status["outputs"].(map[string]any); out["host"] != host || render.ConditionTrue(stack.Object, render.ConditionReady) != (host == "db.local") {
			t.Errorf("status of the Stack with the host %s of its Db = %v, want it to follow the Db", host, stack.Object.Status)
		}
		if rec, _ := e.lookup(reader); rec.Effective["host"] != host {
			t.Errorf("host of the reader of the Stack = %v, want %s", rec.Effective["host"], host)
		}
		top, _ := e.lookup(estate)
		if runs := e.runs(estate, run.LifecycleConverge); runs[len(runs)-1].Status.Generation != top.Object.Metadata.Generation {
			t.Errorf("the last converge of the Estate is of generation %d, want one of %d", runs[len(runs)-1].Status.Generation, top.Object.Metadata.Generation)
		}
	}
	runs := e.runs(estate, run.LifecycleConverge)
	e.settled(runs[len(runs)-1].Record.Object.Metadata.Name)
	if web := e.ofTop("App", "web"); web.Effective["host"] != "db.local" {
		t.Errorf("host of web = %v, want that of the Db", web.Effective["host"])
	}
	if top, _ := e.lookup(estate); converged(top) != top.Object.Metadata.Generation || !render.ConditionTrue(top.Object, render.ConditionReady) {
		t.Errorf("Estate = %v of generation %d, want it converged and Ready", top.Object.Status, top.Object.Metadata.Generation)
	}
}

// startFiles are siteFiles with an Interface Starter, whose action start the up
// of a Db implements, a slot source of it in the Site, and an action restart
// that calls it there.
func startFiles() map[string]string {
	files := siteFiles("")
	files["pkgs/notify/defs/starter.yaml"] = `apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: starters.start.example.com }
spec:
  abstract: true
  group: start.example.com
  names: { kind: Starter, plural: starters }
  versions: [{ name: v1, served: true, storage: true }]
  actions:
    - name: start
      traits: { effect: write, reversibility: reversible, idempotent: true, privilege: user, runsPrograms: false }
`
	files["pkgs/svc/defs/db.yaml"] = strings.Replace(files["pkgs/svc/defs/db.yaml"], "  owner: { plugin: svc }\n",
		"  owner: { plugin: svc }\n  implements: [{ interface: start.example.com/v1, actions: { start: up } }]\n", 1)
	site := strings.Replace(siteDefinition, "            notifier: ", "            source: { type: string, x-up1x-ref: { interface: start.example.com/v1 } }\n            notifier: ", 1)
	files["pkgs/svc/defs/site.yaml"] = site + "    - { name: restart, steps: [{ name: again, target: \"${self.spec.source}\", action: start }] }\n"
	return files
}

func TestAConvergeOfASlotConvergesWhatReadsItsOutputs(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, startFiles())
	db, app := e.object("Db", "main", givesHost), e.object("App", "solo", readsHost)
	site := e.site(`{"dbTest": {}, "webTest": {}, "source": "db/main"}`, nil)
	if _, err := e.try(apply.Request{Objects: []object.Object{db, app, site}, SaveOnly: true}); err != nil {
		t.Fatal(err)
	}
	if c := e.settled(e.request(site, "restart")); c.Status.Phase != kinds.PhaseSucceeded {
		t.Fatalf("restart = %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
	}
	runs := e.runs(app, run.LifecycleConverge)
	if len(runs) != 1 {
		t.Fatalf("%d converges of the App, want one once the slot gave its host", len(runs))
	}
	if c := e.settled(runs[0].Record.Object.Metadata.Name); c.Status.Phase != kinds.PhaseSucceeded {
		t.Errorf("converge of the App = %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
	}
}

func TestAConvergeOfASlotThatIsAChildConvergesItsOwnParent(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, startFiles())
	site := e.site("{"+dbGivesHost+`, "webTest": {}}`, nil)
	e.converge(site)
	db, _ := e.child("Db", "db")
	other := e.object("Site", "other", `{"dbTest": {}, "webTest": {}, "source": "db/shop-db"}`)
	if _, err := e.try(apply.Request{Objects: []object.Object{other}, SaveOnly: true}); err != nil {
		t.Fatal(err)
	}
	if err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		rec, err := tx.Get(t.Context(), db.Object.Key())
		if err != nil {
			return err
		}
		rec.Object.Status = map[string]any{"outputs": map[string]any{"host": "db.dead"}}
		if _, err := tx.Update(t.Context(), rec, nil); err != nil {
			return err
		}
		s := &apply.Settler{Catalog: e.cat, Project: e.applier.Project, Policies: e.applier.Policies}
		// The converge of this drift is left to wait.
		_, err = s.OutputsChanged(t.Context(), tx, db.Object.Key())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	e.settled(e.request(other, "restart"))
	rec, _ := e.lookup(site)
	runs := e.runs(site, run.LifecycleConverge)
	if last := runs[len(runs)-1]; last.Status.Generation != rec.Object.Metadata.Generation {
		t.Errorf("the last converge of the Site is of generation %d, want one of %d", last.Status.Generation, rec.Object.Metadata.Generation)
	}
}
