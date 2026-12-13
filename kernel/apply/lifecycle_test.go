package apply_test

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"os"
	"path/filepath"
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
// Policy denies deleting a Db labelled keep.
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
			"    - name: up\n      traits: { effect: write, reversibility: reversible, idempotent: true, privilege: user }\n" +
			"    - name: down\n      traits: { effect: write, reversibility: reversible, idempotent: true, privilege: user }\n"
	}
	return map[string]string{
		"up1x.yaml": "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/svc]\n" +
			"---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: keep-dbs }\nspec:\n" +
			"  match: { kinds: [svc.example.com/Db], actions: [down], labels: { keep: \"yes\" } }\n  decision: deny\n  message: this Db is kept\n",
		"pkgs/svc/up1x-package.yaml": "package: { name: svc, version: 1.0.0 }\n" +
			"plugin: { type: exec, entry: bin/plugin, protocol: \"1\", roles: { kinds: [Db, App], actions: true } }\n" +
			"definitions: [\"defs/*.yaml\"]\n",
		"pkgs/svc/bin/plugin":   "#!/bin/sh\n",
		"pkgs/svc/defs/db.yaml": kind("Db", "dbs", ""),
		"pkgs/svc/defs/app.yaml": kind("App", "apps",
			"            db: { type: string, x-up1x-ref: { kind: svc.example.com/Db } }\n"),
	}
}

// lcEnv applies objects and runs the Runs it makes, with a test plugin.
type lcEnv struct {
	t        *testing.T
	cat      *catalog.Catalog
	store    *store.Store
	applier  *apply.Applier
	executor *run.Executor
}

func newLifecycleEnv(t *testing.T) *lcEnv {
	t.Helper()
	ws := kerneltest.Install(t, svcFiles())
	set, err := policy.Load(ws.Catalog, policy.Sources{Project: ws.Project, Manifests: ws.Files.Manifests, Packages: ws.Packages}, expr.Options{})
	if err != nil {
		t.Fatal(err)
	}
	s := kerneltest.Store(t, store.Options{})
	project := render.Project{Name: "shop"}
	program := kerneltest.TestPlugin(t, testPlugin, map[string]any{"kinds": []string{"Db", "App"}, "actions": []string{"up", "down"}})
	var iv *run.Invoker
	plugins := plugin.NewManager(plugin.ManagerOptions{
		Launcher: plugin.NewLauncher(plugin.LauncherOptions{Wrapper: kerneltest.Self(), StateDir: t.TempDir()}),
		Store:    s, Kernel: "0.1.0", Project: "shop",
		Lookup: func(name string) (plugin.Spec, bool) {
			return plugin.Spec{Name: name, Program: program, Roles: kinds.Roles{Kinds: []string{"Db", "App"}, Actions: true}}, name == "svc"
		},
		Handler: jsonrpc.HandlerFunc(func(ctx context.Context, method string, params jsontext.Value) (any, error) {
			return iv.Handle(ctx, method, params)
		}),
		Backoff: 10 * time.Millisecond,
	})
	t.Cleanup(func() { plugins.Stop(context.Background()) })
	iv = run.NewInvoker(run.InvokerOptions{Store: s, Catalog: ws.Catalog, Plugins: plugins})
	settler := &apply.Settler{Catalog: ws.Catalog, Project: project, Policies: set}
	x := run.NewExecutor(run.ExecutorOptions{
		Store: s, Invoker: iv, Tick: 5 * time.Millisecond, Settle: settler.Settle,
		Env: func(ctx context.Context, tx *store.Tx) (run.Env, error) {
			r, err := apply.NewRenderer(ctx, tx, ws.Catalog, project)
			if err != nil {
				return run.Env{}, err
			}
			return run.Env{Policies: set, Render: r.Render, Owner: "upik", Catalog: ws.Catalog}, nil
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- x.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run: %v", err)
		}
	})
	return &lcEnv{t: t, cat: ws.Catalog, store: s, executor: x, applier: &apply.Applier{
		Store: s, Catalog: ws.Catalog, Project: project, Policies: set,
	}}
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
	if req.Principal.String() == ":" {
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

// eventually waits until ok holds.
func (e *lcEnv) eventually(what string, ok func() bool) {
	e.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			e.t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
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

func (e *lcEnv) run(name string) run.Created {
	e.t.Helper()
	var c run.Created
	err := e.store.Tx(e.t.Context(), func(tx *store.Tx) error {
		var err error
		c, err = run.Get(e.t.Context(), tx, name)
		return err
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return c
}

// settled waits until the Run named name has ended and its outcome is in
// its target.
func (e *lcEnv) settled(name string) run.Created {
	e.t.Helper()
	var c run.Created
	defer func() {
		if e.t.Failed() {
			e.t.Logf("run %s: %+v labels %v", name, e.run(name).Status, e.run(name).Record.Object.Metadata.Labels)
		}
	}()
	e.eventually("run "+name+" to settle", func() bool {
		c = e.run(name)
		return c.Status.Phase.Final() && !c.Unsettled()
	})
	return c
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
