package apply_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/expr"
	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/policy"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
)

// svcFiles are a workspace with a Package svc whose plugin owns Db and
// App: an App refers to the Db its field db names. Both converge with up
// and are deleted with down; each does what its field test says. A
// Policy denies deleting a Db labelled keep, and another asks for an
// approval of the converge of a Db or an App labelled ask, or of the delete of
// one labelled hold. A Person is data.
func svcFiles() map[string]string {
	kind := func(k, plural, extra string) string {
		return "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: " + plural + ".svc.example.com }\nspec:\n" +
			"  group: svc.example.com\n  names: { kind: " + k + ", plural: " + plural + ", singular: " + plural[:len(plural)-1] + " }\n" +
			"  owner: { plugin: svc }\n  lifecycle: { converge: up, delete: down }\n" +
			"  versions:\n    - name: v1\n      served: true\n      storage: true\n" +
			"      schema:\n        spec:\n          type: object\n          properties:\n" +
			"            size: { type: integer }\n            test: { type: object, additionalProperties: true }\n" + extra +
			"        status: { type: object }\n" +
			"  actions:\n" +
			"    - name: up\n      traits: { effect: write, reversibility: reversible, idempotent: true, privilege: user, runsPrograms: false }\n" +
			"    - name: down\n      traits: { effect: write, reversibility: reversible, idempotent: true, privilege: user, runsPrograms: false }\n"
	}
	return map[string]string{
		"up1x.yaml": "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/svc]\n" +
			"---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: keep-dbs }\nspec:\n" +
			"  match: { kinds: [svc.example.com/Db], actions: [down], labels: { keep: \"yes\" } }\n  decision: deny\n  message: this Db is kept\n" +
			"---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: ask }\nspec:\n" +
			"  match: { kinds: [svc.example.com/Db, svc.example.com/App], actions: [up], labels: { ask: \"yes\" } }\n" +
			"  decision: require\n  require: { input: { type: approval, from: [group:owner] } }\n" +
			"---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: hold }\nspec:\n" +
			"  match: { kinds: [svc.example.com/Db, svc.example.com/App], actions: [down], labels: { hold: \"yes\" } }\n" +
			"  decision: require\n  require: { input: { type: approval, from: [group:owner] } }\n",
		"pkgs/svc/up1x-package.yaml": "package: { name: svc, version: 1.0.0 }\n" +
			"plugin: { type: exec, entry: bin/plugin, protocol: \"1\", roles: { kinds: [Db, App], actions: true } }\n" +
			"definitions: [\"defs/*.yaml\"]\n",
		"pkgs/svc/bin/plugin":   "#!/bin/sh\n",
		"pkgs/svc/defs/db.yaml": kind("Db", "dbs", ""),
		"pkgs/svc/defs/person.yaml": "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: people.svc.example.com }\nspec:\n" +
			"  group: svc.example.com\n  names: { kind: Person, plural: people, singular: person }\n  owner: { data: true }\n" +
			"  versions:\n    - name: v1\n      served: true\n      storage: true\n" +
			"      schema:\n        spec: { type: object, properties: { email: { type: string } } }\n",
		"pkgs/svc/defs/app.yaml": kind("App", "apps",
			"            db: { type: string, x-up1x-ref: { kind: svc.example.com/Db } }\n            host: { type: string }\n"+
				"            token: { type: object, x-up1x-ref: { kind: up1x.dev/Secret } }\n"),
	}
}

// lcEnv applies objects and runs the Runs it makes, with a test plugin.
type lcEnv struct {
	*runner
	cat     *catalog.Catalog
	applier *apply.Applier
	stop    func()
}

func newLifecycleEnv(t *testing.T) *lcEnv {
	t.Helper()
	return newLifecycleEnvWith(t, svcFiles())
}

// newLifecycleEnvWith is newLifecycleEnv for the workspace of files.
func newLifecycleEnvWith(t *testing.T, files map[string]string) *lcEnv {
	t.Helper()
	e, _ := newStoppableEnv(t, files, nil)
	return e
}

// newStoppableEnv is newLifecycleEnvWith whose Executor runExecutor starts
// with settling, and that returns how to stop it.
func newStoppableEnv(t *testing.T, files map[string]string, settling func(c run.Created, halt func())) (*lcEnv, func()) {
	t.Helper()
	return newEnvOn(t, kerneltest.Store(t, store.Options{}), files, settling)
}

// newEnvOn is newStoppableEnv on the store s, as a kernel that starts again with
// other files has it.
func newEnvOn(t *testing.T, s *store.Store, files map[string]string, settling func(c run.Created, halt func())) (*lcEnv, func()) {
	t.Helper()
	ws := kerneltest.Install(t, files)
	set, err := policy.Load(ws.Catalog, policy.Sources{Project: ws.Project, Manifests: ws.Files.Manifests, Packages: ws.Packages}, expr.Options{})
	if err != nil {
		t.Fatal(err)
	}
	project := render.Project{Name: "shop"}
	x, stop := runExecutor(t, s, func() *apply.Installed { return &apply.Installed{Catalog: ws.Catalog, Policies: set, Project: project} }, "svc", svcKinds, svcActions, settling)
	return &lcEnv{runner: &runner{t: t, store: s, executor: x}, cat: ws.Catalog, applier: &apply.Applier{
		Store: s, Catalog: ws.Catalog, Project: project, Policies: set,
	}, stop: stop}, stop
}

// The kinds and the actions that the plugin svc runs.
var (
	svcKinds   = []string{"Db", "App", "Channel", "Node", "Step", "Flow", "Vault"}
	svcActions = []string{"up", "down", "notify", "exec", "grow", "wipe", "exec-root", "again", "resolve"}
)

// restart starts another Executor of the Runs of e, as a kernel that starts
// again does, with each change made to its options; the one before must have
// stopped.
func (e *lcEnv) restart(change ...func(*run.ExecutorOptions)) {
	e.t.Helper()
	in := &apply.Installed{Catalog: e.cat, Policies: e.applier.Policies, Project: e.applier.Project}
	e.executor = startExecutor(e.t, e.store, func() *apply.Installed { return in }, "svc", svcKinds, svcActions, change...)
}

func (e *lcEnv) object(kind, name, spec string) object.Object {
	e.t.Helper()
	obj := kerneltest.Object(e.t, e.cat, "svc.example.com/"+kind, name, spec)
	obj.Metadata.UID = ""
	return obj
}

// try applies objs from the root files and hands the Runs it made to the
// Executor.
func (e *lcEnv) try(req apply.Request) (*apply.Result, error) {
	if req.FieldManager == "" {
		req.FieldManager = render.FieldManagerRootFiles
	}
	if req.Principal == (principal.Principal{}) {
		req.Principal = upik
	}
	if req.Surface == "" {
		req.Surface = principal.CLI
	}
	res, err := e.applier.Apply(e.t.Context(), req)
	if err == nil {
		e.submit(res.Runs)
	}
	return res, err
}

func (e *lcEnv) apply(objs ...object.Object) *apply.Result {
	e.t.Helper()
	res, err := e.try(apply.Request{Objects: objs})
	if err != nil {
		e.t.Fatalf("apply: %v", err)
	}
	return res
}

func (e *lcEnv) submit(names []string) {
	for _, n := range names {
		e.executor.Submit(n)
	}
}

func (e *lcEnv) delete(objs ...object.Object) (*apply.Result, error) {
	req := apply.DeleteRequest{Principal: upik, Surface: principal.CLI}
	for _, o := range objs {
		req.Targets = append(req.Targets, render.ObjectRef{APIVersion: o.APIVersion, Kind: o.Kind, Name: o.Metadata.Name})
	}
	res, err := e.applier.Delete(e.t.Context(), req)
	if err == nil {
		e.submit(res.Runs)
	}
	return res, err
}

// lookup returns the record of obj, and whether it exists.
func (e *lcEnv) lookup(obj object.Object) (store.Record, bool) {
	e.t.Helper()
	rec, err := e.store.Get(e.t.Context(), obj.Key())
	if errors.Is(err, store.ErrNotFound) {
		return store.Record{}, false
	}
	if err != nil {
		e.t.Fatal(err)
	}
	return rec, true
}

// runs returns the Runs of the step lifecycle of obj, oldest first.
func (e *lcEnv) runs(obj object.Object, lifecycle string) []run.Created {
	e.t.Helper()
	rec, ok := e.lookup(obj)
	if !ok {
		e.t.Fatalf("%s %s is gone", obj.Kind, obj.Metadata.Name)
	}
	return e.runsOf(rec.Object.Metadata.UID, lifecycle)
}

func (e *lcEnv) runsOf(uid, lifecycle string) []run.Created {
	e.t.Helper()
	var out []run.Created
	err := e.store.Tx(e.t.Context(), func(tx *store.Tx) error {
		var err error
		out, err = run.ForTarget(e.t.Context(), tx, uid, lifecycle)
		return err
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return out
}

func at(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		t.Fatalf("time %q: %v", s, err)
	}
	return v
}

func converged(rec store.Record) int64 { return run.ConvergedGeneration(rec) }

func condition(rec store.Record, typ string) map[string]any {
	conds, _ := rec.Object.Status["conditions"].([]any)
	for _, c := range conds {
		if m, _ := c.(map[string]any); m["type"] == typ {
			return m
		}
	}
	return nil
}

func TestApplyConvergesOnceForEachGeneration(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnv(t)
	db := e.object("Db", "main", `{"size": 1}`)
	res := e.apply(db)
	if len(res.Runs) != 1 || res.Changes[0].Converge == nil || res.ApplyID == "" {
		t.Fatalf("result = %+v, want one converge", res)
	}
	c := e.settled(res.Runs[0])
	if c.Status.Phase != kinds.PhaseSucceeded || c.Spec.CausedBy == nil || c.Spec.CausedBy.Apply.ID != res.ApplyID {
		t.Fatalf("converge = %s caused by %+v, want Succeeded by the apply", c.Status.Phase, c.Spec.CausedBy)
	}
	rec, _ := e.lookup(db)
	if converged(rec) != rec.Object.Metadata.Generation {
		t.Errorf("convergedGeneration = %d, want %d", converged(rec), rec.Object.Metadata.Generation)
	}
	if again := e.apply(db); len(again.Runs) != 0 {
		t.Errorf("apply again without a change made Runs %v", again.Runs)
	}
	more := e.apply(e.object("Db", "main", `{"size": 2}`))
	if len(more.Runs) != 1 {
		t.Fatalf("apply of a new spec made Runs %v, want one", more.Runs)
	}
	e.settled(more.Runs[0])
	if n := len(e.runs(db, run.LifecycleConverge)); n != 2 {
		t.Errorf("%d converges, want 2", n)
	}
}

func TestSaveOnlyPutsTheConvergeOffUntilTheNextApply(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnv(t)
	db := e.object("Db", "main", `{"size": 1}`)
	res, err := e.try(apply.Request{Objects: []object.Object{db}, SaveOnly: true})
	if err != nil || len(res.Runs) != 0 {
		t.Fatalf("save only = %v, %v; want no Run", res, err)
	}
	next := e.apply(db)
	if len(next.Runs) != 1 {
		t.Fatalf("apply after save only made Runs %v, want one", next.Runs)
	}
	e.settled(next.Runs[0])
}

func TestUpstreamAndDownstreamInOneApplyConvergeInOrder(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnv(t)
	db := e.object("Db", "main", `{"size": 1}`)
	app := e.object("App", "web", `{"db": "db/main"}`)
	res := e.apply(db, app)
	if len(res.Runs) != 2 || !res.Changes[1].Converge.WaitingForRefs {
		t.Fatalf("result = %+v, want two converges, the App's waiting", res.Changes)
	}
	up := e.settled(res.Runs[0])
	down := e.settled(res.Runs[1])
	if up.Status.Phase != kinds.PhaseSucceeded || down.Status.Phase != kinds.PhaseSucceeded {
		t.Fatalf("phases = %s, %s; want both Succeeded; error %+v", up.Status.Phase, down.Status.Phase, down.Status.Error)
	}
	if at(t, down.Status.StartedAt).Before(at(t, up.Status.FinishedAt)) {
		t.Errorf("the App converged at %v, before the Db finished at %v", down.Status.StartedAt, up.Status.FinishedAt)
	}
	if n := len(e.runs(app, run.LifecycleConverge)); n != 1 {
		t.Errorf("%d converges of the App, want exactly one", n)
	}
}

func TestAConvergeDoesNotWaitForTheSecretsItRefersTo(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnv(t)
	token := kerneltest.Object(t, e.cat, "up1x.dev/Secret", "token", `{}`)
	token.Metadata.UID = ""
	app := e.object("App", "web", `{"token": {"secret": "token", "key": "value"}}`)
	res := e.apply(token, app)
	if len(res.Runs) != 1 {
		t.Fatalf("result = %+v, want the converge of the App", res.Changes)
	}
	if c := e.settled(res.Runs[0]); c.Status.Phase != kinds.PhaseSucceeded {
		t.Errorf("converge = %s, %+v", c.Status.Phase, c.Status.Error)
	}
}

func TestFailedUpstreamConvergeFailsTheDownstreamWithoutInvoke(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnv(t)
	db := e.object("Db", "main", `{"test": {"do": "fail"}}`)
	app := e.object("App", "web", `{"db": "db/main"}`)
	res := e.apply(db, app)
	e.settled(res.Runs[0])
	down := e.settled(res.Runs[1])
	if down.Status.Phase != kinds.PhaseFailed || down.Status.Error.Reason != run.ReasonRefsFailed || down.Status.StartedAt != "" {
		t.Errorf("downstream = %s %+v started %v; want Failed RefsFailed, never invoked", down.Status.Phase, down.Status.Error, down.Status.StartedAt)
	}
	rec, _ := e.lookup(db)
	if c := condition(rec, render.ConditionReady); c == nil || c["status"] != "False" || c["reason"] != apply.ReasonConvergeFailed {
		t.Errorf("Ready of the Db = %v, want False ConvergeFailed", c)
	}
}

func TestDeletingAReferredObjectAloneIsAConflict(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnv(t)
	db := e.object("Db", "main", "{}")
	app := e.object("App", "web", `{"db": "db/main"}`)
	res := e.apply(db, app)
	e.settled(res.Runs[1])
	_, err := e.delete(db)
	ae, ok := errors.AsType[*apply.Error](err)
	if !ok || ae.Code != jsonrpc.CodeConflict || ae.Reason != apply.ReasonObjectInUse {
		t.Fatalf("delete of the Db alone = %v, want Conflict ObjectInUse", err)
	}
	d, _ := ae.Details.(apply.InUseByDetails)
	if len(d.Objects) != 1 || len(d.Objects[0].Referrers) != 1 || d.Objects[0].Referrers[0].Name != "web" {
		t.Errorf("details = %+v, want the App web as the referrer", ae.Details)
	}
}

func TestDeletingBothDeletesTheReferrerFirst(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnv(t)
	db := e.object("Db", "main", "{}")
	app := e.object("App", "web", `{"db": "db/main"}`)
	e.settled(e.apply(db, app).Runs[1])
	res, err := e.delete(db, app)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Runs) != 2 || res.Changes[0].Target.Name != "web" {
		t.Fatalf("delete = %+v, want the App first", res.Changes)
	}
	first := e.settled(res.Runs[0])
	second := e.settled(res.Runs[1])
	if first.Status.Phase != kinds.PhaseSucceeded || second.Status.Phase != kinds.PhaseSucceeded {
		t.Fatalf("phases = %s, %s; want both Succeeded", first.Status.Phase, second.Status.Phase)
	}
	if at(t, second.Status.StartedAt).Before(at(t, first.Status.FinishedAt)) {
		t.Errorf("the Db was deleted at %v, before the App finished at %v", second.Status.StartedAt, first.Status.FinishedAt)
	}
	if _, ok := e.lookup(db); ok {
		t.Error("the Db is still there")
	}
	if _, ok := e.lookup(app); ok {
		t.Error("the App is still there")
	}
}

func TestFailedDeleteKeepsTheObjectBlocked(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnv(t)
	db := e.object("Db", "main", "{}")
	e.settled(e.apply(db).Runs[0])
	e.apply(e.object("Db", "main", `{"test": {"do": "fail"}}`))
	for _, c := range e.runs(db, run.LifecycleConverge) {
		e.settled(c.Record.Object.Metadata.Name)
	}
	res, err := e.delete(db)
	if err != nil {
		t.Fatal(err)
	}
	if c := e.settled(res.Runs[0]); c.Status.Phase != kinds.PhaseFailed {
		t.Fatalf("delete = %s, want Failed", c.Status.Phase)
	}
	rec, ok := e.lookup(db)
	if !ok {
		t.Fatal("the Db is gone")
	}
	if condition(rec, apply.ConditionDeletionBlocked) == nil || rec.Object.Status["deletionRequested"] != nil || rec.Object.Metadata.DeletionTimestamp != nil {
		t.Errorf("status = %v, deletion %v; want DeletionBlocked and no deletion under way", rec.Object.Status, rec.Object.Metadata.DeletionTimestamp)
	}
}

func TestDeclaringAgainWhileTheDeleteRunsIsAConflictAndAfterwardMakesANewObject(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnv(t)
	release := filepath.Join(t.TempDir(), "release")
	db := e.object("Db", "main", `{"test": {"do": "wait", "file": "`+release+`"}}`)
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	e.settled(e.apply(db).Runs[0])
	if err := os.Remove(release); err != nil {
		t.Fatal(err)
	}
	old, _ := e.lookup(db)
	res, err := e.delete(db)
	if err != nil {
		t.Fatal(err)
	}
	e.eventually("the delete to start", func() bool { return e.run(res.Runs[0]).Status.Phase == kinds.PhaseRunning })
	_, err = e.try(apply.Request{Objects: []object.Object{db}})
	if ae, ok := errors.AsType[*apply.Error](err); !ok || ae.Reason != apply.ReasonDeletionInProgress {
		t.Fatalf("declare again = %v, want DeletionInProgress", err)
	}
	if n := len(e.runsOf(old.Object.Metadata.UID, run.LifecycleConverge)); n != 1 {
		t.Errorf("%d converges, want no new one", n)
	}
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	e.settled(res.Runs[0])
	again := e.apply(db)
	rec, _ := e.lookup(db)
	if rec.Object.Metadata.UID == old.Object.Metadata.UID || len(again.Runs) != 1 {
		t.Errorf("uid %s (old %s), Runs %v; want a new object with one converge", rec.Object.Metadata.UID, old.Object.Metadata.UID, again.Runs)
	}
	e.settled(again.Runs[0])
}

func TestDeniedDeleteLeavesTheObject(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnv(t)
	db := e.object("Db", "main", "{}")
	db.Metadata.Labels = map[string]string{"keep": "yes"}
	e.settled(e.apply(db).Runs[0])
	res, err := e.delete(db)
	if err != nil {
		t.Fatal(err)
	}
	if c := e.settled(res.Runs[0]); c.Status.Phase != kinds.PhaseDenied {
		t.Fatalf("delete = %s, want Denied", c.Status.Phase)
	}
	rec, ok := e.lookup(db)
	if !ok || rec.Object.Status["deletionRequested"] != nil {
		t.Errorf("object %v, status %v; want it kept without a deletion under way", ok, rec.Object.Status)
	}
	// A delete that is not a prune gets no prune condition.
	if condition(rec, apply.ConditionPruneDenied) != nil {
		t.Error("a delete through the API is marked PruneDenied")
	}
}

// asking returns obj with the label that makes its converge ask for an
// approval.
func asking(obj object.Object) object.Object {
	obj.Metadata.Labels = map[string]string{"ask": "yes"}
	return obj
}

func TestReplacedUpstreamConvergeLetsTheDownstreamGoOnOnce(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnv(t)
	db := asking(e.object("Db", "main", `{"size": 1}`))
	app := e.object("App", "web", `{"db": "db/main"}`)
	res := e.apply(db, app)
	first, down := res.Runs[0], res.Runs[1]
	e.awaiting(first)
	more := e.apply(asking(e.object("Db", "main", `{"size": 2}`)))
	if c := e.run(first); c.Status.Phase != kinds.PhaseStale || c.Status.Error.Reason != run.ReasonSuperseded {
		t.Fatalf("first converge of the Db = %s %+v, want Stale Superseded", c.Status.Phase, c.Status.Error)
	}
	if len(more.Runs) != 2 || more.Runs[1] != down {
		t.Fatalf("Runs of the apply of the new Db = %v, want its replacement, and the converge of the App that waits", more.Runs)
	}
	e.awaiting(more.Runs[0])
	if s := run.StateOf(e.run(down).Status); s.Phase != kinds.PhasePending || s.Condition != run.WaitingForRefs {
		t.Fatalf("the App's converge is %+v while the replacement waits, want Pending WaitingForRefs", s)
	}
	e.approve(more.Runs[0])
	if c := e.settled(more.Runs[0]); c.Status.Phase != kinds.PhaseSucceeded {
		t.Fatalf("replacement = %s, want Succeeded", c.Status.Phase)
	}
	if c := e.settled(down); c.Status.Phase != kinds.PhaseSucceeded {
		t.Fatalf("the App's converge = %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
	}
	if n := len(e.runs(app, run.LifecycleConverge)); n != 1 {
		t.Errorf("%d converges of the App, want exactly one", n)
	}
}

func TestAnApplyThatSupersedesAConvergeDoesNotNameItInItsChanges(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnv(t)
	first := e.apply(asking(e.object("Db", "main", `{"size": 1}`))).Runs[0]
	e.awaiting(first)
	db := asking(e.object("Db", "main", `{"size": 2}`))
	e.apply(db)
	if c := e.run(first); c.Status.Phase != kinds.PhaseStale {
		t.Fatalf("first converge = %s, want Stale", c.Status.Phase)
	}
	rec, _ := e.lookup(db)
	ctx, cancel := context.WithTimeout(e.t.Context(), 5*time.Second)
	defer cancel()
	for ch, err := range e.store.Watch(ctx, "0") {
		if err != nil {
			t.Fatalf("the change of the Db at %s does not come: %v", rec.Object.Metadata.ResourceVersion, err)
		}
		if ch.UID != rec.Object.Metadata.UID {
			continue
		}
		if ch.Run != "" {
			t.Errorf("change %s of the Db names Run %s, want none", ch.ResourceVersion, ch.Run)
		}
		if ch.ResourceVersion == rec.Object.Metadata.ResourceVersion {
			break
		}
	}
}

func TestApprovedRunGoesStaleWhenAnAgentWritesWhatItRefersTo(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnv(t)
	release := filepath.Join(t.TempDir(), "release")
	db := e.object("Db", "main", "{}")
	spec := func(size int) string {
		return fmt.Sprintf(`{"db": "db/main", "size": %d, "test": {"do": "wait", "file": %q}}`, size, release)
	}
	res := e.apply(db, asking(e.object("App", "web", spec(1))))
	e.settled(res.Runs[0])
	holding := res.Runs[1]
	e.approve(holding)
	// Until its plugin has it, a change of the App would make it Stale, and the
	// next one start.
	e.eventually("the first converge of the App to run", func() bool { _, err := os.Stat(release + ".started"); return err == nil })
	next := e.apply(asking(e.object("App", "web", spec(2)))).Runs[0]
	e.approve(next)
	e.eventually("the approved converge to wait for its lease", func() bool {
		return run.StateOf(e.run(next).Status).Condition == run.WaitingForLock
	})
	_, err := e.try(apply.Request{
		Objects: []object.Object{e.object("Db", "main", `{"size": 5}`)}, FieldManager: "mcp", Principal: agent, Surface: principal.MCP,
	})
	if err != nil {
		t.Fatalf("agent write: %v", err)
	}
	if err := e.executor.Recheck(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	e.settled(holding)
	if c := e.settled(next); c.Status.Phase != kinds.PhaseStale || c.Status.StartedAt != "" {
		t.Errorf("approved converge = %s started %q, want Stale, never invoked", c.Status.Phase, c.Status.StartedAt)
	}
}

func TestPreviewsChangeNothing(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnv(t)
	db := e.object("Db", "main", "{}")
	res, err := e.try(apply.Request{Objects: []object.Object{db}, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if ref := res.Changes[0].Converge; ref == nil || ref.Name != "" || len(res.Runs) != 0 {
		t.Fatalf("preview of the converge = %+v, runs %v; want a Run to make, none made", ref, res.Runs)
	}
	applied := e.apply(db)
	e.settled(applied.Runs[0])
	if n := len(e.runs(db, run.LifecycleConverge)); n != 1 {
		t.Errorf("%d converges after a preview and an apply, want one", n)
	}
	before, _ := e.lookup(db)
	preview, err := e.applier.Delete(t.Context(), apply.DeleteRequest{
		Targets:   []render.ObjectRef{{APIVersion: db.APIVersion, Kind: db.Kind, Name: db.Metadata.Name}},
		Principal: upik, Surface: principal.CLI, DryRun: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if ref := preview.Changes[0].Prune; ref == nil || ref.Name != "" || len(preview.Runs) != 0 {
		t.Errorf("preview of the delete = %+v, runs %v; want a Run to make, none made", ref, preview.Runs)
	}
	after, ok := e.lookup(db)
	if !ok || after.Object.Metadata.ResourceVersion != before.Object.Metadata.ResourceVersion || after.Object.Status["deletionRequested"] != nil {
		t.Errorf("after the preview of the delete: kept %v, status %v; want the object as it was", ok, after.Object.Status)
	}
	if n := len(e.runs(db, run.LifecycleDelete)); n != 0 {
		t.Errorf("%d delete Runs after a preview, want none", n)
	}
}

func TestDataIsStoredAndForgottenWithoutRuns(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnv(t)
	person := e.object("Person", "upik", `{"email": "upik@example.com"}`)
	res := e.apply(person)
	if len(res.Runs) != 0 || res.Changes[0].Converge != nil {
		t.Fatalf("apply of data = %+v, runs %v; want no Run", res.Changes, res.Runs)
	}
	del, err := e.delete(person)
	if err != nil {
		t.Fatal(err)
	}
	if len(del.Runs) != 0 || !slices.Contains(del.Changes[0].Warnings, "up1x only forgets it and runs nothing") {
		t.Errorf("delete of data = %+v, runs %v; want it forgotten without a Run", del.Changes, del.Runs)
	}
	if _, ok := e.lookup(person); ok {
		t.Error("the Person is still there")
	}
}

func TestConvergeFailedGivesWayToTheReadyThatThePluginWrites(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnv(t)
	db := e.object("Db", "main", "{}")
	e.settled(e.apply(db).Runs[0])
	e.settled(e.apply(e.object("Db", "main", `{"test": {"do": "fail"}}`)).Runs[0])
	rec, _ := e.lookup(db)
	if converged(rec) != 1 {
		t.Errorf("convergedGeneration after a failed converge = %d, want 1", converged(rec))
	}
	ok := e.apply(e.object("Db", "main", `{"test": {"do": "status", "status": {"conditions": [{"type": "Ready", "status": "True", "reason": "Up"}]}}}`))
	if c := e.settled(ok.Runs[0]); c.Status.Phase != kinds.PhaseSucceeded {
		t.Fatalf("converge = %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
	}
	rec, _ = e.lookup(db)
	if c := condition(rec, render.ConditionReady); c == nil || c["status"] != "True" || c["reason"] != "Up" {
		t.Errorf("Ready = %v, want the one the plugin wrote", c)
	}
	if converged(rec) != rec.Object.Metadata.Generation || rec.Object.Status["outputs"] != nil {
		t.Errorf("status = %v, want convergedGeneration %d and no outputs", rec.Object.Status, rec.Object.Metadata.Generation)
	}
}

func TestAnObjectWaitsWhileWhatItReadsIsGoneAndNoLonger(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnv(t)
	db := e.object("Db", "main", `{}`)
	app := e.object("App", "solo", `{"host": "${refs['db/main'].status.outputs.host}"}`)
	if _, err := e.try(apply.Request{Objects: []object.Object{db, app}, SaveOnly: true}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		outputs map[string]any
		want    any
	}{{map[string]any{"host": "db.local"}, nil}, {nil, "RefsNotReady"}, {map[string]any{"host": "db.local"}, nil}} {
		err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
			rec, err := tx.Get(t.Context(), db.Key())
			if err != nil {
				return err
			}
			rec.Object.Status = nil
			if c.outputs != nil {
				rec.Object.Status = map[string]any{"outputs": c.outputs}
			}
			if _, err := tx.Update(t.Context(), rec, nil); err != nil {
				return err
			}
			s := &apply.Settler{Catalog: e.cat, Project: e.applier.Project, Policies: e.applier.Policies}
			_, err = s.OutputsChanged(t.Context(), tx, db.Key())
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		rec, _ := e.lookup(app)
		if got := condition(rec, "Ready")["reason"]; got != c.want {
			t.Errorf("Ready of the App with outputs %v of the Db has the reason %v, want %v", c.outputs, got, c.want)
		}
	}
}

func TestAnObjectThatGoesWhileItsPluginValidatesItIsAnotherOneThatConverges(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnv(t)
	db := func(size string) object.Object { return e.object("Db", "main", `{"size": `+size+`}`) }
	e.converge(db("1"))
	was, _ := e.lookup(db("1"))
	gone := false
	e.applier.Validate = func(ctx context.Context, _ string, _ plugin.ValidateParams) (plugin.ValidateResult, error) {
		if gone {
			return plugin.ValidateResult{}, nil
		}
		gone = true
		// The Run that deletes it ends meanwhile.
		return plugin.ValidateResult{}, e.store.Tx(ctx, func(tx *store.Tx) error {
			return tx.Delete(ctx, was.Object.Key(), was.Object.Metadata.ResourceVersion)
		})
	}
	res := e.apply(db("2"))
	is, _ := e.lookup(db("2"))
	if !gone || is.Object.Metadata.UID == was.Object.Metadata.UID {
		t.Errorf("the new Db has the UID %s of the one that is gone", is.Object.Metadata.UID)
	}
	if len(res.Runs) != 1 {
		t.Fatalf("Runs = %v, want the converge of the new Db", res.Runs)
	}
	if c := e.settled(res.Runs[0]); c.Status.Phase != kinds.PhaseSucceeded || c.Spec.Target.UID != is.Object.Metadata.UID {
		t.Errorf("converge = %s of %s %+v, want Succeeded of the new Db", c.Status.Phase, c.Spec.Target.UID, c.Status.Error)
	}
}
