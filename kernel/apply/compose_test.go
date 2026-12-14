package apply_test

import (
	"maps"
	"os"
	"path/filepath"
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
      calls:
        - { id: first, child: db, action: up }
        - { id: second, child: web, action: up }
    - name: announce
      calls:
        - { id: tell, slot: notifier, action: send, with: { text: "deployed" } }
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
      traits: { effect: write, reversibility: reversible, idempotent: true, privilege: user }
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
      traits: { effect: write, reversibility: reversible, idempotent: true, privilege: user }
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
		page, err := tx.List(e.t.Context(), store.ListOptions{APIVersion: kinds.APIVersion, Kind: kinds.Run, Labels: map[string]string{run.LabelParentRun: parent}})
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
	var name string
	err := e.store.Tx(e.t.Context(), func(tx *store.Tx) error {
		rec, err := tx.Get(e.t.Context(), obj.Key())
		if err != nil {
			return err
		}
		r, err := apply.NewRenderer(e.t.Context(), tx, e.cat, e.applier.Project)
		if err != nil {
			return err
		}
		res, err := r.Render(e.t.Context(), rec)
		if err != nil {
			return err
		}
		c, err := run.Create(e.t.Context(), tx, run.Request{
			Target: rec, Render: res, Action: action, Principal: upik, CreatedBy: upik.String(), Surface: principal.CLI,
			Direct: true, PolicyDigest: e.applier.Policies.Digest(),
		})
		name = c.Record.Object.Metadata.Name
		return err
	})
	if err != nil {
		e.t.Fatalf("run %s: %v", action, err)
	}
	e.executor.Submit(name)
	return name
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
	e.restart()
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
	// db runs again only after its own backoff.
	e.within(run.RetryBackoff(2)+10*time.Second, "the parent to end", func() bool { return !e.run(parent).Unsettled() && e.run(parent).Status.Phase.Final() })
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
