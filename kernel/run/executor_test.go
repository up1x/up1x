package run_test

import (
	"cmp"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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
	"github.com/up1x/up1x/kernel/rbac"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/tools"
)

// execActions are the actions of a Machine, one for each way a Run takes
// its lease or is judged.
var execActions = `
  lifecycle: { converge: apply }
  actions:
    - name: apply
      inputs: ` + widgetInputs + `
      traits: { effect: write, reversibility: reversible, idempotent: true, privilege: user, runsPrograms: false }
    - name: run
      inputs: ` + widgetInputs + `
      traits: { effect: write, reversibility: reversible, dryRun: true, privilege: user, runsPrograms: false }
    - name: free
      inputs: ` + widgetInputs + `
      concurrency: none
      traits: { effect: write, reversibility: reversible, privilege: user, runsPrograms: false }
    - name: batch
      inputs: ` + widgetInputs + `
      concurrency: kind
      traits: { effect: write, reversibility: reversible, privilege: user, runsPrograms: false }
    - name: read
      inputs: ` + widgetInputs + `
      traits: { effect: read, reversibility: reversible, idempotent: true, privilege: user, runsPrograms: false }
    - name: root
      inputs: ` + widgetInputs + `
      traits: { effect: write, reversibility: reversible, privilege: root, runsPrograms: false }
    - name: risky
      inputs: ` + widgetInputs + `
      traits: { effect: write, reversibility: irreversible, dryRun: false, privilege: user, runsPrograms: false }
    - name: diffed
      inputs: ` + widgetInputs + `
      traits: { effect: write, reversibility: irreversible, dryRun: true, privilege: user, runsPrograms: false }
`

var execActionNames = []string{"apply", "run", "free", "batch", "read", "root", "risky", "diffed"}

func machineFiles() map[string]string {
	return map[string]string{
		"up1x.yaml": "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/machines]\n" +
			"---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: no-big }\nspec:\n  match: { kinds: [machines.example.com/Machine], actions: [batch], labels: { size: big } }\n  decision: deny\n  message: no batches on big machines\n",
		"pkgs/machines/up1x-package.yaml": "package: { name: machines, version: 1.0.0 }\nplugin: { type: exec, entry: bin/plugin, protocol: \"1\", roles: { kinds: [Machine], actions: true }, permissions: [privileged] }\ndefinitions: [\"defs/*.yaml\"]\n",
		"pkgs/machines/bin/plugin":        "#!/bin/sh\n",
		"pkgs/machines/defs/machine.yaml": "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: machines.machines.example.com }\nspec:\n" +
			"  group: machines.example.com\n  names: { kind: Machine, plural: machines, singular: machine }\n" +
			"  owner: { plugin: machines }\n" +
			"  versions:\n    - name: v1\n      served: true\n      storage: true\n" +
			"      schema:\n        spec: { type: object, properties: { size: { type: integer } } }\n        status: { type: object }\n" + execActions,
	}
}

// clock is a time that tests move by hand.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

// execEnv runs an Executor on the test plugin.
type execEnv struct {
	t        *testing.T
	ws       *kerneltest.Workspace
	store    *store.Store
	storeDir string
	// stateDir holds the HOME and TMPDIR of each plugin.
	stateDir string
	secrets  *secret.Values
	set      *policy.Set
	plugins  *plugin.Manager
	// routes counts the instances the Invoker asks for.
	routes   *routes
	invoker  *run.Invoker
	executor *run.Executor
	clock    *clock
	stop     func()
	// ended is closed once the Executor has ended.
	ended chan struct{}
	// unloaded makes the Env say the workspace is not loaded.
	unloaded atomic.Bool
	// serve makes the Env judge rights, as the kernel of a server.
	serve atomic.Bool
	// upgraded, when set, is the catalog installed in place of that of ws.
	upgraded atomic.Pointer[catalog.Catalog]
	// version is the digest of the Package of the plugin machines.
	version atomic.Value
	// live is the Invoker that plugins call, which restart replaces.
	live      atomic.Pointer[run.Invoker]
	privilege func() run.PrivilegeSettings
	// argvTimeout and argvTotal bound the questions of RootActions.
	argvTimeout, argvTotal time.Duration
	// cancelGrace is the grace of the Invoker after action/cancel.
	cancelGrace time.Duration
	// sourceRetry is the SourceRetry of the Invoker.
	sourceRetry time.Duration
	// resync is the Resync of the Invoker.
	resync time.Duration
	// tools is the Tools of the Invoker.
	tools *tools.Checker
	// webhookTimeout is the WebhookTimeout of the Invoker.
	webhookTimeout time.Duration
	// settle is that of execSetup.
	settle bool
	// followed holds what the ephemeral Runs of the kernel write.
	followed *run.Followed
	// tick is that of execSetup.
	tick time.Duration
}

func newExecEnv(t *testing.T) *execEnv {
	t.Helper()
	return newExecEnvWith(t, execSetup{})
}

// execSetup changes what newExecEnvWith runs: other files, whose plugin
// machines runs kinds, and how the kernel handles passwords.
type execSetup struct {
	files     map[string]string
	kinds     []string
	actions   []string
	privilege func() run.PrivilegeSettings
	// argvs is how the plugin answers action/privilegedArgv, by action.
	argvs map[string]any
	// argvTimeout and argvTotal bound the questions of RootActions.
	argvTimeout, argvTotal time.Duration
	// config is more of the configuration of the test plugin, and
	// cancelGrace the grace of the Invoker after action/cancel.
	config      map[string]any
	cancelGrace time.Duration
	// permissions are those the plugin machines is granted besides secret:resolve.
	permissions []string
	// storeClock makes the store keep the time of the clock of the test.
	storeClock bool
	// idle is how long an instance of a plugin may be idle.
	idle time.Duration
	// sources are the kinds the plugin serves as event sources.
	sources []string
	// sourceRetry is the SourceRetry of the Invoker.
	sourceRetry time.Duration
	// controllers are the kinds the plugin serves as a controller, and
	// resync the Resync of the Invoker.
	controllers []string
	resync      time.Duration
	// settle makes the kernel write the outcome of each converge, and render
	// again what refers to an object whose outputs changed.
	settle bool
	// tools checks the tools of the Package machines.
	tools *tools.Checker
	// capabilities are those that the kernel announces, and webhookTimeout the
	// WebhookTimeout of the Invoker.
	capabilities plugin.Capabilities
	// serve makes the kernel that of a server from the start.
	serve          bool
	webhookTimeout time.Duration
	// tick is the Tick of the Executor, 5 ms when zero.
	tick time.Duration
}

func newExecEnvWith(t *testing.T, o execSetup) *execEnv {
	t.Helper()
	if o.files == nil {
		o.files, o.kinds, o.actions = machineFiles(), []string{"Machine"}, execActionNames
	}
	ws := kerneltest.Install(t, o.files)
	set, err := policy.Load(ws.Catalog, policy.Sources{Project: ws.Project, Manifests: ws.Files.Manifests, Packages: ws.Packages}, expr.Options{})
	if err != nil {
		t.Fatal(err)
	}
	storeDir := t.TempDir()
	clk := &clock{now: time.Now()}
	sopts := store.Options{Workspace: storeDir}
	if o.storeClock {
		sopts.Now = clk.Now
	}
	st, err := store.Open(t.Context(), filepath.Join(storeDir, "store.db"), sopts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	e := &execEnv{t: t, ws: ws, set: set, store: st, storeDir: storeDir, stateDir: t.TempDir(), clock: clk}
	config := map[string]any{"kinds": o.kinds, "actions": o.actions, "privilegedArgv": o.argvs}
	maps.Copy(config, o.config)
	program := kerneltest.TestPlugin(t, testPlugin, config)
	e.plugins = plugin.NewManager(plugin.ManagerOptions{
		Launcher: plugin.NewLauncher(plugin.LauncherOptions{Wrapper: kerneltest.Self(), StateDir: e.stateDir}),
		Store:    e.store, Kernel: "0.1.0", Project: "shop", Capabilities: o.capabilities,
		Lookup: func(name string) (plugin.Spec, bool) {
			version, _ := e.version.Load().(string)
			return plugin.Spec{Name: name, Digest: version, Program: program, Roles: kinds.Roles{Kinds: o.kinds, Actions: true, Sources: o.sources, Controllers: o.controllers}, Permissions: append([]string{"secret:resolve"}, o.permissions...)}, name == "machines"
		},
		Handler: jsonrpc.HandlerFunc(func(ctx context.Context, method string, params jsontext.Value) (any, error) {
			return e.live.Load().Handle(ctx, method, params)
		}),
		Backoff: 10 * time.Millisecond, IdleTimeout: o.idle,
	})
	t.Cleanup(func() { e.plugins.Stop(context.Background()) })
	e.secrets = secret.New(secret.Options{Store: e.store, Dir: t.TempDir(), Keyring: secret.NoKeyring{}})
	e.privilege, e.argvTimeout, e.argvTotal, e.cancelGrace, e.sourceRetry = o.privilege, o.argvTimeout, o.argvTotal, o.cancelGrace, o.sourceRetry
	e.resync, e.tools, e.webhookTimeout = o.resync, o.tools, o.webhookTimeout
	e.serve.Store(o.serve)
	e.settle = o.settle
	e.tick = cmp.Or(o.tick, 5*time.Millisecond)
	e.build()
	return e
}

// build makes the Invoker and the Executor, as a kernel that starts does.
func (e *execEnv) build() {
	ws, set := e.ws, e.set
	e.routes = &routes{Manager: e.plugins}
	env := func(ctx context.Context, tx *store.Tx) (run.Env, error) {
		if e.unloaded.Load() {
			return run.Env{}, fmt.Errorf("%w: the workspace files changed since the latest apply; run up1x apply", run.ErrWorkspaceNotLoaded)
		}
		cat := ws.Catalog
		if up := e.upgraded.Load(); up != nil {
			cat = up
		}
		r, err := apply.NewRenderer(ctx, tx, cat, render.Project{})
		if err != nil {
			return run.Env{}, err
		}
		env := r.Env(run.Env{Policies: set, Owner: "budi", Catalog: cat})
		if e.serve.Load() {
			env.Rights, err = rbac.Load(ctx, tx, cat, "", expr.Options{})
		}
		return env, err
	}
	var settle run.SettleFunc
	var outsideRun func(ctx context.Context, tx *store.Tx, key object.Key) ([]string, error)
	if e.settle {
		s := &apply.Settler{Catalog: ws.Catalog, Policies: set, Now: e.clock.Now}
		settle, outsideRun = s.Settle, s.OutputsChanged
	}
	e.followed = run.NewFollowed(e.clock.Now)
	iv := run.NewInvoker(run.InvokerOptions{
		OutsideRun: outsideRun, Follow: e.followed.Add,
		Store: e.store, Catalog: ws.Catalog, Plugins: e.routes, Secrets: e.secrets, Now: e.clock.Now, Privilege: e.privilege, CancelGrace: e.cancelGrace, SourceRetry: e.sourceRetry,
		WebhookTimeout: e.webhookTimeout, Serve: e.serve.Load(),
		Resync: e.resync, Tools: e.tools, Env: env, Submit: func(name string) { e.executor.Submit(name) },
	})
	e.invoker = iv
	e.live.Store(iv)
	e.executor = run.NewExecutor(run.ExecutorOptions{
		Store: e.store, Invoker: iv, Now: e.clock.Now, Tick: e.tick,
		ArgvTimeout: e.argvTimeout, ArgvTotal: e.argvTotal, Env: env, Settle: settle, Followed: e.followed,
	})
}

// restart makes a new Invoker and Executor, which hold nothing of the
// previous ones, and runs them; the previous Executor must be stopped.
func (e *execEnv) restart() {
	e.t.Helper()
	previous := e.routes.given()
	e.build()
	// Recover kills the plugin of the previous kernel, which the Manager, whose
	// clock is the real one, starts again only after a backoff.
	e.clock.add(time.Minute)
	e.recover()
	if previous != nil {
		// The Manager, which outlives the kernel here, gives it out until it notices, and
		// a Run invoked on it then waits for a backoff of the clock of the test.
		select {
		case <-previous.Gone():
		case <-time.After(patience):
			e.t.Fatal("the plugin of the previous kernel goes on")
		}
	}
	e.run()
}

// start runs the Executor until the test ends.
func (e *execEnv) start() {
	e.t.Helper()
	e.recover()
	e.run()
}

// recover does what the kernel does before anything starts a plugin: it would kill that as
// one that a previous kernel left.
func (e *execEnv) recover() {
	e.t.Helper()
	if err := e.executor.Recover(context.Background()); err != nil {
		e.t.Fatal(err)
	}
}

// run runs the Executor, which recovered, until the test ends.
func (e *execEnv) run() {
	e.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done, ended := make(chan error, 1), make(chan struct{})
	e.ended = ended
	go func() {
		defer close(ended)
		done <- e.executor.Run(ctx)
	}()
	var once sync.Once
	e.stop = func() {
		once.Do(func() {
			cancel()
			if e.t.Failed() {
				// The test did not end what hangs, and the Executor would wait
				// for it until the timeout of its Action.
				e.plugins.Stop(context.Background())
			}
			if err := <-done; err != nil {
				e.t.Errorf("Run: %v", err)
			}
		})
	}
	e.t.Cleanup(e.stop)
}

// machine stores a Machine named name with spec and returns its record.
func (e *execEnv) machine(name, spec string) store.Record {
	e.t.Helper()
	return e.objectOf("machines.example.com/Machine", name, spec)
}

// objectOf stores an object of kind, <group>/<Kind>, named name with spec
// and returns its record.
func (e *execEnv) objectOf(kind, name, spec string) store.Record {
	e.t.Helper()
	obj := kerneltest.Object(e.t, e.ws.Catalog, kind, name, spec)
	ctx := e.t.Context()
	var rec store.Record
	err := e.store.Tx(ctx, func(tx *store.Tx) error {
		var err error
		by := map[string]store.Writer{render.FieldManagerRootFiles: {Principal: "user:budi"}}
		rec, err = tx.Create(ctx, store.Record{Object: obj, Owners: kerneltest.RootOwned(obj), Writers: by}, &store.Author{Principal: "user:budi", FieldManager: render.FieldManagerRootFiles})
		if err != nil {
			return err
		}
		return e.rerender(ctx, tx, &rec)
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return rec
}

// rerender writes the rendering of rec as the store sees it now.
func (e *execEnv) rerender(ctx context.Context, tx *store.Tx, rec *store.Record) error {
	return e.write(ctx, tx, rec, nil)
}

// write writes rec, rendered as the store sees it now, by author.
func (e *execEnv) write(ctx context.Context, tx *store.Tx, rec *store.Record, author *store.Author) error {
	r, err := apply.NewRenderer(ctx, tx, e.ws.Catalog, render.Project{})
	if err != nil {
		return err
	}
	res, err := r.Render(ctx, *rec)
	if err != nil {
		return err
	}
	if err := res.Write(rec, time.Now()); err != nil {
		return err
	}
	if author != nil {
		rec.Writers = map[string]store.Writer{author.FieldManager: {Principal: author.Principal}}
	}
	*rec, err = tx.Update(ctx, *rec, author)
	return err
}

// resize changes the spec of the Machine named name.
func (e *execEnv) resize(name string, size int) {
	e.t.Helper()
	ctx := e.t.Context()
	err := e.store.Tx(ctx, func(tx *store.Tx) error {
		obj := kerneltest.Object(e.t, e.ws.Catalog, "machines.example.com/Machine", name, "")
		rec, err := tx.Get(ctx, obj.Key())
		if err != nil {
			return err
		}
		rec.Object.Spec = map[string]any{"size": json.Number(strconv.Itoa(size))}
		return e.write(ctx, tx, &rec, &store.Author{Principal: "user:budi", FieldManager: render.FieldManagerRootFiles})
	})
	if err != nil {
		e.t.Fatal(err)
	}
}

type runOptions struct {
	inputs map[string]any
	dryRun bool
	// agent makes the Run one of an agent of the owner.
	agent bool
	// user is who asks for the Run, budi when empty.
	user        string
	noSudoCache bool
	timeoutMs   int64
}

// submit creates a Run of action on target and hands it to the Executor.
func (e *execEnv) submit(target store.Record, action string, o runOptions) string {
	e.t.Helper()
	ctx := e.t.Context()
	var name string
	err := e.store.Tx(ctx, func(tx *store.Tx) error {
		r, err := apply.NewRenderer(ctx, tx, e.ws.Catalog, render.Project{})
		if err != nil {
			return err
		}
		// A Run takes the files as the latest apply read them.
		r = r.AsApplied()
		cur, err := tx.Get(ctx, target.Object.Key())
		if err != nil {
			return err
		}
		res, err := r.Render(ctx, cur)
		if err != nil {
			return err
		}
		p := principal.User(cmp.Or(o.user, "budi"))
		if o.agent {
			p = p.AsAgent()
		}
		c, err := run.Create(ctx, tx, run.Request{
			Target: cur, Render: res, Action: action, Inputs: o.inputs, DryRun: o.dryRun, NoSudoCache: o.noSudoCache, TimeoutMs: o.timeoutMs,
			Principal: p, CreatedBy: p.String(), Surface: principal.CLI,
			Direct: true, PolicyDigest: e.set.Digest(),
		})
		name = c.Record.Object.Metadata.Name
		return err
	})
	if err != nil {
		e.t.Fatal(err)
	}
	e.executor.Submit(name)
	return name
}

func (e *execEnv) get(name string) run.Created {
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

// patience is how long a test waits for what must happen. Only a test that
// fails waits that long, so it leaves room for a busy machine.
const patience = time.Minute

// await waits until the Run named name stands where ok says, and returns
// it.
func (e *execEnv) await(name, what string, ok func(run.State) bool) run.Created {
	e.t.Helper()
	deadline := time.Now().Add(patience)
	for {
		c := e.get(name)
		if ok(run.StateOf(c.Status)) {
			return c
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("run %s is %+v at attempt %d, not %s (error %+v)", name, run.StateOf(c.Status), c.Status.Attempt, what, c.Status.Error)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// awaitIdle waits until no Run keeps the kernel alive.
func (e *execEnv) awaitIdle() {
	e.t.Helper()
	deadline := time.Now().Add(patience)
	for e.executor.Busy() {
		if time.Now().After(deadline) {
			e.t.Fatal("still Busy")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (e *execEnv) awaitPhase(name string, p kinds.Phase) run.Created {
	e.t.Helper()
	return e.await(name, string(p), func(s run.State) bool { return s.Phase == p })
}

func (e *execEnv) awaitLock(name string) {
	e.t.Helper()
	e.await(name, "waiting for its lock", func(s run.State) bool {
		return s.Phase == kinds.PhasePending && s.Condition == run.WaitingForLock
	})
}

// phases returns the phases the audit log records for the Run named name,
// with the reason of each.
func (e *execEnv) phases(name string) []string {
	e.t.Helper()
	var b strings.Builder
	if err := e.store.ExportAudit(e.t.Context(), &b, store.AuditFilter{}); err != nil {
		e.t.Fatal(err)
	}
	var out []string
	for line := range strings.Lines(b.String()) {
		var entry store.AuditEntry
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			e.t.Fatal(err)
		}
		if entry.Run != name {
			continue
		}
		s := entry.Phase
		if entry.Reason != "" {
			s += "/" + entry.Reason
		}
		out = append(out, s)
	}
	return out
}

func (e *execEnv) ran(name string) bool {
	e.t.Helper()
	for _, p := range e.phases(name) {
		if strings.HasPrefix(p, string(kinds.PhaseRunning)) {
			return true
		}
	}
	return false
}

func hang() runOptions { return runOptions{inputs: map[string]any{"do": "hang"}} }

func TestARunGoesFromPendingToSucceeded(t *testing.T) {
	e := newExecEnv(t)
	e.start()
	m := e.machine("m1", "")
	name := e.submit(m, "run", runOptions{})
	c := e.awaitPhase(name, kinds.PhaseSucceeded)
	if c.Status.Outputs["ok"] != true {
		t.Errorf("outputs = %v", c.Status.Outputs)
	}
	if want := []string{"Pending", "Pending/WaitingForLock", "Running", "Succeeded"}; strings.Join(e.phases(name), " ") != strings.Join(want, " ") {
		t.Errorf("audit = %v, want %v", e.phases(name), want)
	}
	if _, held, err := e.store.Lease(t.Context(), store.ObjectKey(m.Object.Metadata.UID)); err != nil || held {
		t.Errorf("the lease is still held: %v", err)
	}
	e.awaitIdle()
}

func TestARunGoesOnWithoutATick(t *testing.T) {
	t.Parallel()
	e := newExecEnvWith(t, execSetup{tick: time.Hour})
	e.start()
	m := e.machine("m1", "")
	// The second waits for the lease of the first.
	a, b := e.submit(m, "run", runOptions{}), e.submit(m, "run", runOptions{})
	e.awaitPhase(a, kinds.PhaseSucceeded)
	e.awaitPhase(b, kinds.PhaseSucceeded)
}

// The action has ended by then, so not even an idempotent one runs again.
func TestARunWhoseOutputsDoNotFitAMessageFailsAndIsNotRetried(t *testing.T) {
	e := newExecEnv(t)
	e.start()
	for action, idempotent := range map[string]bool{"run": false, "apply": true} {
		name := e.submit(e.machine("m-"+action, ""), action, runOptions{inputs: map[string]any{"do": "bigmessage"}})
		e.awaitPhase(name, kinds.PhaseFailed)
		e.awaitIdle()
		c := e.get(name)
		if got := c.Status.Traits.Complete().Idempotent; got == nil || *got != idempotent {
			t.Fatalf("%s: idempotent = %v, want %t", action, got, idempotent)
		}
		if err := c.Status.Error; err == nil || err.Code != int(jsonrpc.CodeInternalError) || err.Reason != "MessageTooLarge" || err.Retryable || !strings.Contains(err.Message, "may have taken effect") {
			t.Errorf("%s: error = %+v, want MessageTooLarge, not retryable, that says it may have taken effect", action, err)
		}
		if got, want := e.phases(name), []string{"Pending", "Pending/WaitingForLock", "Running", "Failed/MessageTooLarge"}; c.Status.Attempt != 1 || !slices.Equal(got, want) {
			t.Errorf("%s: attempt %d, audit = %v, want one attempt and %v", action, c.Status.Attempt, got, want)
		}
	}
}

func TestARunWaitsWhileTheWorkspaceIsNotLoaded(t *testing.T) {
	e := newExecEnv(t)
	e.unloaded.Store(true)
	e.start()
	m := e.machine("m1", "")
	name := e.submit(m, "run", runOptions{})
	deadline := time.Now().Add(patience)
	for !slices.ContainsFunc(e.get(name).Status.Conditions, func(c any) bool {
		return c.(map[string]any)["type"] == run.ConditionWorkspaceNotLoaded
	}) {
		if time.Now().After(deadline) {
			t.Fatalf("run %s has no %s condition: %+v", name, run.ConditionWorkspaceNotLoaded, e.get(name).Status)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if c := e.get(name); c.Status.Phase != kinds.PhasePending {
		t.Fatalf("phase = %s, want Pending", c.Status.Phase)
	}
	// The Run waits for the user, so it does not keep the kernel alive.
	e.awaitIdle()

	e.unloaded.Store(false)
	c := e.awaitPhase(name, kinds.PhaseSucceeded)
	if slices.ContainsFunc(c.Status.Conditions, func(c any) bool {
		return c.(map[string]any)["type"] == run.ConditionWorkspaceNotLoaded
	}) {
		t.Errorf("conditions = %v, want %s gone", c.Status.Conditions, run.ConditionWorkspaceNotLoaded)
	}
}

func TestARunWhoseDigestChangesWhileWaitingForItsLockGoesStale(t *testing.T) {
	e := newExecEnv(t)
	m := e.machine("m1", `{"size": 1}`)
	ctx := t.Context()
	if err := e.store.Tx(ctx, func(tx *store.Tx) error {
		_, err := tx.Acquire(ctx, store.ObjectKey(m.Object.Metadata.UID), "someone", 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	e.start()
	name := e.submit(m, "run", runOptions{})
	e.awaitLock(name)
	if !e.executor.Busy() {
		t.Error("not Busy with a Run waiting for its lock")
	}
	e.resize("m1", 2)
	if err := e.store.Tx(ctx, func(tx *store.Tx) error {
		return tx.Release(ctx, store.ObjectKey(m.Object.Metadata.UID), "someone")
	}); err != nil {
		t.Fatal(err)
	}
	c := e.awaitPhase(name, kinds.PhaseStale)
	if c.Status.Error.Reason != run.ReasonDigestChanged {
		t.Errorf("reason = %s", c.Status.Error.Reason)
	}
	if e.ran(name) {
		t.Error("a stale Run was invoked")
	}
}

func TestRecheckMakesAWaitingRunStale(t *testing.T) {
	e := newExecEnv(t)
	e.start()
	m := e.machine("m1", `{"size": 1}`)
	name := e.submit(m, "risky", runOptions{})
	e.awaitPhase(name, kinds.PhaseAwaitingInput)
	e.resize("m1", 2)
	if err := e.executor.Recheck(t.Context()); err != nil {
		t.Fatal(err)
	}
	if c := e.get(name); c.Status.Phase != kinds.PhaseStale {
		t.Fatalf("phase = %s", c.Status.Phase)
	}
	assertNotAnswerable(t, e, name+"-0")
}

func assertNotAnswerable(t *testing.T, e *execEnv, input string) {
	t.Helper()
	ctx := t.Context()
	err := e.store.Tx(ctx, func(tx *store.Tx) error {
		_, err := run.Answer(ctx, tx, run.AnswerRequest{
			Input: input, By: principal.User("budi"), Surface: principal.CLI, Value: kinds.AnswerApprove, Owner: "budi", Now: time.Now(),
		})
		return err
	})
	if re, ok := errors.AsType[*run.Error](err); !ok || re.Code != run.CodeConflict {
		t.Errorf("answer = %v, want a conflict", err)
	}
}

func TestRunsWithoutConcurrencyRunTogetherOnOneObject(t *testing.T) {
	e := newExecEnv(t)
	e.start()
	m := e.machine("m1", "")
	a := e.submit(m, "free", hang())
	b := e.submit(m, "free", hang())
	e.awaitPhase(a, kinds.PhaseRunning)
	e.awaitPhase(b, kinds.PhaseRunning)
	for _, name := range []string{a, b} {
		if c := e.get(name); c.Status.Lease != nil {
			t.Errorf("run %s holds a lease", name)
		}
		if _, err := e.executor.Cancel(t.Context(), name); err != nil {
			t.Fatal(err)
		}
		e.awaitPhase(name, kinds.PhaseCancelled)
	}
}

func TestRunsWithKindConcurrencyRunOneAfterAnother(t *testing.T) {
	e := newExecEnv(t)
	e.start()
	m1, m2 := e.machine("m1", ""), e.machine("m2", "")
	a := e.submit(m1, "batch", hang())
	e.awaitPhase(a, kinds.PhaseRunning)
	b := e.submit(m2, "batch", runOptions{})
	e.awaitLock(b)
	time.Sleep(50 * time.Millisecond)
	if c := e.get(b); c.Status.Phase != kinds.PhasePending {
		t.Fatalf("second Run is %s while the first holds the kind", c.Status.Phase)
	}
	if _, err := e.executor.Cancel(t.Context(), a); err != nil {
		t.Fatal(err)
	}
	e.awaitPhase(a, kinds.PhaseCancelled)
	e.awaitPhase(b, kinds.PhaseSucceeded)
}

func TestARunWithoutConcurrencyIsLockedOutByTheLifecycle(t *testing.T) {
	e := newExecEnv(t)
	e.start()
	m := e.machine("m1", "")
	converge := e.submit(m, "apply", hang())
	e.awaitPhase(converge, kinds.PhaseRunning)
	name := e.submit(m, "free", runOptions{})
	c := e.awaitPhase(name, kinds.PhaseFailed)
	if c.Status.Error.Code != run.CodeLocked || !c.Status.Error.Retryable {
		t.Errorf("error = %+v, want a retryable Locked", c.Status.Error)
	}
	if _, err := e.executor.Cancel(t.Context(), converge); err != nil {
		t.Fatal(err)
	}
	e.awaitPhase(converge, kinds.PhaseCancelled)
}

func TestARunThatWaitsTooLongForItsLockFails(t *testing.T) {
	e := newExecEnv(t)
	m := e.machine("m1", "")
	ctx := t.Context()
	if err := e.store.Tx(ctx, func(tx *store.Tx) error {
		_, err := tx.Acquire(ctx, store.ObjectKey(m.Object.Metadata.UID), "someone", 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	e.start()
	name := e.submit(m, "run", runOptions{})
	e.awaitLock(name)
	e.clock.add(4 * time.Minute)
	time.Sleep(50 * time.Millisecond)
	if c := e.get(name); c.Status.Phase != kinds.PhasePending {
		t.Fatalf("phase = %s before the wait is over", c.Status.Phase)
	}
	e.clock.add(2 * time.Minute)
	c := e.awaitPhase(name, kinds.PhaseFailed)
	if c.Status.Error.Code != run.CodeLocked || !c.Status.Error.Retryable || c.Status.Error.Reason != run.ReasonLocked {
		t.Errorf("error = %+v, want a retryable Locked", c.Status.Error)
	}
}

func TestARunThatWaitsForItsLockNamesWhoHoldsIt(t *testing.T) {
	e := newExecEnv(t)
	e.start()
	m := e.machine("m1", "")
	says := func(name, want string) {
		t.Helper()
		var got string
		for end := time.Now().Add(patience); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
			if got = run.WaitsFor(e.get(name).Status); got == want {
				return
			}
		}
		t.Fatalf("the Run says that it %q, want %q", got, want)
	}
	cancel := func(name string) {
		t.Helper()
		if _, err := e.executor.Cancel(t.Context(), name); err != nil {
			t.Fatal(err)
		}
		e.awaitPhase(name, kinds.PhaseCancelled)
	}
	first := e.submit(m, "apply", hang())
	e.awaitPhase(first, kinds.PhaseRunning)
	both := []string{e.submit(m, "run", hang()), e.submit(m, "run", hang())}
	for _, name := range both {
		says(name, "waits for run/"+first+", which runs on the same object")
	}
	// Whichever gets the lease next, the other one names it.
	cancel(first)
	var running, waiting string
	for end := time.Now().Add(patience); running == ""; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("neither Run started")
		}
		for i, name := range both {
			if e.get(name).Status.Phase == kinds.PhaseRunning {
				running, waiting = name, both[1-i]
			}
		}
	}
	since := func() any { return e.get(waiting).Status.Conditions[0].(map[string]any)["lastTransitionTime"] }
	before := since()
	says(waiting, "waits for run/"+running+", which runs on the same object")
	if got := run.WaitsForRun(e.get(waiting).Status); got != running {
		t.Errorf("it waits for the Run %q, want %s", got, running)
	}
	if after := since(); after != before {
		t.Errorf("it waits since %v, want still %v", after, before)
	}
	cancel(running)
	if c := e.awaitPhase(waiting, kinds.PhaseRunning); run.WaitsFor(c.Status) != "" {
		t.Errorf("a Run that started says that it %q", run.WaitsFor(c.Status))
	}
	cancel(waiting)

	batch := e.submit(m, "batch", hang())
	e.awaitPhase(batch, kinds.PhaseRunning)
	other := e.submit(e.machine("m2", ""), "batch", runOptions{})
	says(other, "waits for run/"+batch+", which runs on Machine/m1, and this action runs on one Machine at a time")
	// It says so once, not at each look.
	version := e.get(other).Record.Object.Metadata.ResourceVersion
	time.Sleep(200 * time.Millisecond)
	if now := e.get(other).Record.Object.Metadata.ResourceVersion; now != version {
		t.Errorf("the Run that waits was written again: resourceVersion %s, then %s", version, now)
	}
	cancel(batch)
	e.awaitPhase(other, kinds.PhaseSucceeded)
}

func TestCancellingARunThatAwaitsInput(t *testing.T) {
	e := newExecEnv(t)
	e.start()
	m := e.machine("m1", "")
	name := e.submit(m, "risky", runOptions{})
	e.awaitPhase(name, kinds.PhaseAwaitingInput)
	e.awaitIdle()
	c, err := e.executor.Cancel(t.Context(), name)
	if err != nil {
		t.Fatal(err)
	}
	if c.Status.Phase != kinds.PhaseCancelled {
		t.Fatalf("phase = %s", c.Status.Phase)
	}
	assertNotAnswerable(t, e, name+"-0")
	if _, err := e.executor.Cancel(t.Context(), name); err == nil {
		t.Error("cancelling a cancelled Run again succeeded")
	} else if re, ok := errors.AsType[*run.Error](err); !ok || re.Code != run.CodeConflict {
		t.Errorf("cancel again = %v, want a conflict", err)
	}
	if e.ran(name) {
		t.Error("a cancelled Run was invoked")
	}
}

func TestAnApprovalWithoutADryRunIsAboutTheSummaryOfIntent(t *testing.T) {
	e := newExecEnv(t)
	e.start()
	m := e.machine("m1", "")
	name := e.submit(m, "risky", runOptions{})
	e.awaitPhase(name, kinds.PhaseAwaitingInput)
	in := e.input(name + "-0")
	if in.Spec.Plan["note"] != run.NoPreview {
		t.Errorf("plan = %v, want the summary of intent", in.Spec.Plan)
	}
}

func (e *execEnv) input(name string) run.Input {
	e.t.Helper()
	var in run.Input
	err := e.store.Tx(e.t.Context(), func(tx *store.Tx) error {
		var err error
		in, err = run.GetInput(e.t.Context(), tx, name)
		return err
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return in
}

func TestAnApprovedRunRunsWithItsDiff(t *testing.T) {
	e := newExecEnv(t)
	e.start()
	m := e.machine("m1", "")
	name := e.submit(m, "diffed", runOptions{})
	e.awaitPhase(name, kinds.PhaseAwaitingInput)
	in := e.input(name + "-0")
	changes, _ := in.Spec.Plan["changes"].([]any)
	if len(changes) != 1 {
		t.Fatalf("plan = %v, want the plan of the plugin", in.Spec.Plan)
	}
	ctx := t.Context()
	if err := e.store.Tx(ctx, func(tx *store.Tx) error {
		_, err := run.Answer(ctx, tx, run.AnswerRequest{
			Input: in.Record.Object.Metadata.Name, By: principal.User("budi"), Surface: principal.CLI,
			Value: kinds.AnswerApprove, Owner: "budi", Now: time.Now(),
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	e.executor.Submit(name)
	e.awaitPhase(name, kinds.PhaseSucceeded)
}

func TestADryRunKeepsThePlanAndTakesNoLease(t *testing.T) {
	e := newExecEnv(t)
	e.start()
	m := e.machine("m1", "")
	ctx := t.Context()
	if err := e.store.Tx(ctx, func(tx *store.Tx) error {
		_, err := tx.Acquire(ctx, store.ObjectKey(m.Object.Metadata.UID), "someone", 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	name := e.submit(m, "run", runOptions{dryRun: true})
	c := e.awaitPhase(name, kinds.PhaseSucceeded)
	if changes, _ := c.Status.Plan["changes"].([]any); len(changes) != 1 {
		t.Errorf("plan = %v", c.Status.Plan)
	}
	if c.Status.Lease != nil {
		t.Errorf("lease = %+v", c.Status.Lease)
	}
}

func TestStartingAgainTakesUpTheRunsOfThePreviousKernel(t *testing.T) {
	e := newExecEnv(t)
	m := e.machine("m1", "")
	ctx := t.Context()
	// Two Runs the previous kernel had started: one that writes and one
	// that reads.
	started := map[string]string{}
	for _, action := range []string{"risky", "read"} {
		var name string
		if err := e.store.Tx(ctx, func(tx *store.Tx) error {
			r, err := apply.NewRenderer(ctx, tx, e.ws.Catalog, render.Project{})
			if err != nil {
				return err
			}
			cur, err := tx.Get(ctx, m.Object.Key())
			if err != nil {
				return err
			}
			res, err := r.Render(ctx, cur)
			if err != nil {
				return err
			}
			c, err := run.Create(ctx, tx, run.Request{
				Target: cur, Render: res, Action: action,
				Principal: principal.User("budi"), CreatedBy: "user:budi", Surface: principal.CLI,
				Direct: true, PolicyDigest: e.set.Digest(),
			})
			if err != nil {
				return err
			}
			name = c.Record.Object.Metadata.Name
			if _, err := run.Judge(ctx, tx, &c, policy.Decision{}, nil, time.Now()); err != nil {
				return err
			}
			var lease *store.Lease
			if action == "risky" {
				l, err := tx.Acquire(ctx, store.ObjectKey(m.Object.Metadata.UID), run.HolderPrefix+name, 0)
				if err != nil {
					return err
				}
				lease = &l
			}
			return run.Begin(ctx, tx, &c, lease, time.Now())
		}); err != nil {
			t.Fatal(err)
		}
		started[action] = name
	}
	e.start()
	c := e.awaitPhase(started["risky"], kinds.PhaseAwaitingInput)
	if s := run.StateOf(c.Status); s.Awaiting != run.AwaitingUnknown {
		t.Errorf("the Run that writes awaits %s", s.Awaiting)
	}
	// The Run that reads is retried by itself, after a backoff.
	e.clock.add(time.Minute)
	c = e.awaitPhase(started["read"], kinds.PhaseSucceeded)
	if c.Status.Attempt != 2 {
		t.Errorf("attempt = %d, want 2", c.Status.Attempt)
	}
}

func TestCancellingRunsWhileOthersEndStopsNothing(t *testing.T) {
	t.Parallel()
	e := newExecEnv(t)
	waiting, ending := e.machine("waiting", ""), e.machine("ending", "")
	ctx := t.Context()
	if err := e.store.Tx(ctx, func(tx *store.Tx) error {
		rec, err := tx.Get(ctx, ending.Object.Key())
		if err != nil {
			return err
		}
		rec.Object.Metadata.Labels = map[string]string{"size": "big"}
		return e.write(ctx, tx, &rec, &store.Author{Principal: "user:budi", FieldManager: render.FieldManagerRootFiles})
	}); err != nil {
		t.Fatal(err)
	}
	e.start()
	const n = 40
	var cancelled, denied []string
	for range n {
		cancelled = append(cancelled, e.submit(waiting, "risky", runOptions{}))
	}
	for _, name := range cancelled {
		e.awaitPhase(name, kinds.PhaseAwaitingInput)
	}
	// A Policy denies each of these, so it ends as soon as it is judged, which it is
	// only once the workspace is loaded again.
	e.unloaded.Store(true)
	for range n {
		denied = append(denied, e.submit(ending, "batch", runOptions{}))
	}
	e.unloaded.Store(false)
	e.awaitPhase(denied[0], kinds.PhaseDenied)
	done := make(chan struct{})
	go func() {
		defer close(done)
		var cancels sync.WaitGroup
		for _, name := range cancelled {
			cancels.Go(func() {
				if _, err := e.executor.Cancel(context.WithoutCancel(ctx), name); err != nil {
					t.Error(err)
				}
			})
		}
		cancels.Wait()
	}()
	select {
	case <-done:
	case <-time.After(patience):
		t.Fatal("a cancel and a Run that ends wait for each other")
	}
	for i := range n {
		e.awaitPhase(cancelled[i], kinds.PhaseCancelled)
		e.awaitPhase(denied[i], kinds.PhaseDenied)
	}
	e.awaitPhase(e.submit(waiting, "run", runOptions{}), kinds.PhaseSucceeded)
}

func TestAnInstanceIsHeldWhileARunGetsReadyToBeInvoked(t *testing.T) {
	t.Parallel()
	for action, end := range map[string]kinds.Phase{"run": kinds.PhaseSucceeded, "diffed": kinds.PhaseAwaitingInput} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			e := newExecEnvWith(t, execSetup{idle: 100 * time.Millisecond})
			e.start()
			m := e.machine("m1", "")
			if _, err := e.plugins.Get(t.Context(), "machines"); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.WithoutCancel(t.Context()))
			var checks sync.WaitGroup
			defer checks.Wait()
			defer cancel()
			var once sync.Once
			e.routes.mu.Lock()
			e.routes.before = func() {
				once.Do(func() {
					// The Run gets the instance, and then waits for the store for longer
					// than an instance may be idle.
					held := make(chan struct{})
					checks.Go(func() {
						if err := e.store.Tx(ctx, func(*store.Tx) error {
							close(held)
							time.Sleep(500 * time.Millisecond)
							return nil
						}); err != nil {
							t.Error(err)
						}
					})
					<-held
					checks.Go(func() {
						for ctx.Err() == nil {
							e.plugins.Check(ctx)
							time.Sleep(5 * time.Millisecond)
						}
					})
				})
			}
			e.routes.mu.Unlock()
			name := e.submit(m, action, runOptions{})
			c := e.await(name, string(end), func(s run.State) bool { return s.Phase == end })
			if c.Status.Attempt > 1 {
				t.Errorf("attempt = %d, want 1", c.Status.Attempt)
			}
		})
	}
}

func TestADeniedRunIsAuditedWithThePolicyThatDeniedIt(t *testing.T) {
	e := newExecEnv(t)
	e.start()
	m := e.machine("m1", "")
	ctx := t.Context()
	if err := e.store.Tx(ctx, func(tx *store.Tx) error {
		rec, err := tx.Get(ctx, m.Object.Key())
		if err != nil {
			return err
		}
		rec.Object.Metadata.Labels = map[string]string{"size": "big"}
		return e.write(ctx, tx, &rec, &store.Author{Principal: "user:budi", FieldManager: render.FieldManagerRootFiles})
	}); err != nil {
		t.Fatal(err)
	}
	name := e.submit(m, "batch", runOptions{})
	c := e.awaitPhase(name, kinds.PhaseDenied)
	if !strings.Contains(c.Status.Error.Message, "no-big") {
		t.Errorf("error = %+v", c.Status.Error)
	}
	var b strings.Builder
	if err := e.store.ExportAudit(ctx, &b, store.AuditFilter{}); err != nil {
		t.Fatal(err)
	}
	var judged []store.PolicyDecision
	for line := range strings.Lines(b.String()) {
		var entry store.AuditEntry
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatal(err)
		}
		if entry.Run == name && entry.Phase == string(kinds.PhaseDenied) {
			judged = entry.Policies
		}
	}
	if len(judged) != 1 || judged[0].Policy != "no-big" || judged[0].Decision != kinds.DecisionDeny {
		t.Errorf("audited Policies = %+v", judged)
	}
	if e.ran(name) {
		t.Error("a denied Run was invoked")
	}
}

// routes is the Manager of the plugins, counting how often the Invoker
// asks for the instance that serves Runs with privilege root.
type routes struct {
	*plugin.Manager
	mu   sync.Mutex
	root int
	// gets counts the instances asked for that are not for root.
	gets int
	// refuse, when set, is why no instance but the one that keeps root
	// starts.
	refuse error
	// before, when set, is called before an instance is given out.
	before func()
	// unchecked, when set, is what Unchecked reports: else whether refuse is
	// plugin.ErrReplaced.
	unchecked *bool
	// broken, when set, is a plugin that does not start.
	broken string
	// last is the instance that was given out last.
	last *plugin.Instance
}

// given returns the instance that was given out last, or nil.
func (r *routes) given() *plugin.Instance {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.last
}

// give notes that i was given out.
func (r *routes) give(i *plugin.Instance, err error) (*plugin.Instance, error) {
	if err == nil {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.last = i
	}
	return i, err
}

func (r *routes) Get(ctx context.Context, name string) (*plugin.Instance, error) {
	r.mu.Lock()
	err, before := r.refuse, r.before
	if name == r.broken {
		err = errors.New("plugin " + name + " does not start")
	}
	r.gets++
	r.mu.Unlock()
	if before != nil {
		before()
	}
	if err != nil {
		return nil, err
	}
	return r.give(r.Manager.Get(ctx, name))
}

func (r *routes) GetRoot(ctx context.Context, name string) (*plugin.Instance, error) {
	r.mu.Lock()
	r.root++
	err := r.refuse
	r.mu.Unlock()
	if errors.Is(err, plugin.ErrReplaced) {
		return nil, err
	}
	return r.give(r.Manager.GetRoot(ctx, name))
}

func (r *routes) Unchecked(string, bool) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.unchecked != nil {
		return *r.unchecked
	}
	return errors.Is(r.refuse, plugin.ErrReplaced)
}

// roots returns how often the instance for Runs with privilege root was
// asked for.
func (r *routes) roots() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.root
}

func TestWhatStartedAfterTheRecoveryIsNotKilledAsALeftover(t *testing.T) {
	e := newExecEnv(t)
	if err := e.executor.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	// A controller or a source starts its plugin before the Executor runs.
	inst, err := e.plugins.Get(t.Context(), "machines")
	if err != nil {
		t.Fatal(err)
	}
	e.run()
	m := e.machine("m1", "")
	e.awaitPhase(e.submit(m, "run", runOptions{}), kinds.PhaseSucceeded)
	select {
	case <-inst.Gone():
		t.Error("the instance was killed")
	default:
	}
}
