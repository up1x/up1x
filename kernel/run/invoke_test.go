package run_test

import (
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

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

// widgetInputs are the inputs every action of a Widget takes: those of the
// test plugin.
const widgetInputs = "{ type: object, properties: { do: { type: string }, ended: { type: boolean }, holdAnswer: { type: string }, outputs: { type: object }, object: { type: object }, status: { type: object }, lines: { type: array, items: { type: string } }, untilAttempt: { type: integer }, code: { type: integer }, reason: { type: string }, retryable: { type: boolean }, bigOutput: { type: boolean }, file: { type: string }, blob: { type: string }, digest: { type: string }, wait: { type: string }, mask: { type: string }, plain: { type: string }, tell: { type: string }, create: { type: object }, event: { type: object }, outside: { type: boolean }, source: { type: string }, cursor: { type: string }, limit: { type: integer }, count: { type: integer }, background: { type: boolean }, noWait: { type: boolean }, input: { type: object }, list: { type: boolean }, watch: { type: boolean }, from: { type: string } } }"

var widgetActions = `
  actions:
    - name: run
      inputs: ` + widgetInputs + `
      traits: { privilege: user }
    - name: read
      inputs: ` + widgetInputs + `
      traits: { effect: read, reversibility: reversible, idempotent: true, privilege: user }
    - name: keep
      inputs: ` + widgetInputs + `
      outputs: { type: object, properties: { "n": { type: integer } } }
      keepResult: true
      traits: { effect: read, reversibility: reversible, idempotent: true, privilege: user }
    - name: quiet
      inputs: ` + widgetInputs + `
      logs: ephemeral
      traits: { effect: read, reversibility: reversible, idempotent: true, privilege: user }
    - name: slow
      inputs: ` + widgetInputs + `
      timeout: 1s
      traits: { privilege: user }
`

func invokeFiles() map[string]string {
	def := func(group, kind, plural, owner, actions string) string {
		return "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: " + plural + "." + group + " }\nspec:\n" +
			"  group: " + group + "\n  names: { kind: " + kind + ", plural: " + plural + ", singular: " + strings.ToLower(kind) + " }\n" +
			"  owner: { plugin: " + owner + " }\n" +
			"  versions:\n    - name: v1\n      served: true\n      storage: true\n" +
			"      schema:\n        spec: { type: object }\n        status: { type: object }\n" + actions
	}
	pkg := func(name, kind string) string {
		return "package: { name: " + name + ", version: 1.0.0 }\n" +
			"plugin: { type: exec, entry: bin/plugin, protocol: \"1\", roles: { kinds: [" + kind + "], actions: true } }\n" +
			"definitions: [\"defs/*.yaml\"]\n"
	}
	return map[string]string{
		"up1x.yaml":                      "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/widgets, ./pkgs/gadgets]\n",
		"pkgs/widgets/up1x-package.yaml": pkg("widgets", "Widget"),
		"pkgs/widgets/bin/plugin":        "#!/bin/sh\n",
		"pkgs/widgets/defs/widget.yaml":  def("widgets.example.com", "Widget", "widgets", "widgets", widgetActions),
		"pkgs/gadgets/up1x-package.yaml": pkg("gadgets", "Gadget"),
		"pkgs/gadgets/bin/plugin":        "#!/bin/sh\n",
		"pkgs/gadgets/defs/gadget.yaml":  def("gadgets.example.com", "Gadget", "gadgets", "gadgets", "  actions:\n    - name: run\n      traits: { privilege: user }\n"),
	}
}

// invokeEnv runs Runs on the test plugin.
type invokeEnv struct {
	set      *policy.Set
	t        *testing.T
	ws       *kerneltest.Workspace
	store    *store.Store
	renderer *render.Renderer
	objects  *kerneltest.Objects
	plugins  *plugin.Manager
	invoker  *run.Invoker
	program  string

	mu       sync.Mutex
	followed []string
}

type invokeOptions struct {
	config      map[string]any
	permissions []string
	cancelGrace time.Duration
	// files replace invokeFiles, and actions the actions of the Widget the
	// test plugin serves.
	files   map[string]string
	actions []string
	// secrets, when set, gives what opens the values of Secrets in the
	// store of the env.
	secrets func(*store.Store) run.SecretValues
	// mayNotResolve leaves the plugins without secret:resolve.
	mayNotResolve bool
	// now, when set, is the clock of the Invoker.
	now func() time.Time
	// gadgetKinds are the kinds of the plugin gadgets, Gadget by default;
	// it serves the actions run and resolve.
	gadgetKinds []string
}

func newInvokeEnv(t *testing.T, o invokeOptions) *invokeEnv {
	t.Helper()
	files := o.files
	if files == nil {
		files = invokeFiles()
	}
	ws := kerneltest.Install(t, files)
	set, err := policy.Load(ws.Catalog, policy.Sources{Project: ws.Project, Manifests: ws.Files.Manifests, Packages: ws.Packages}, expr.Options{})
	if err != nil {
		t.Fatal(err)
	}
	objs := kerneltest.NewObjects(ws.Catalog)
	e := &invokeEnv{
		t: t, ws: ws, set: set, objects: objs,
		store:    kerneltest.Store(t, store.Options{}),
		renderer: &render.Renderer{Catalog: ws.Catalog, Objects: objs},
	}
	cfg := o.config
	if cfg == nil {
		cfg = map[string]any{}
	}
	cfg["kinds"] = []string{"Widget"}
	cfg["actions"] = []string{"run", "read", "keep", "quiet", "slow"}
	if o.actions != nil {
		cfg["actions"] = o.actions
	}
	e.program = kerneltest.TestPlugin(t, testPlugin, cfg)
	gadgetKinds := o.gadgetKinds
	if gadgetKinds == nil {
		gadgetKinds = []string{"Gadget"}
	}
	gadgets := kerneltest.TestPlugin(t, testPlugin, map[string]any{"kinds": gadgetKinds, "actions": []string{"run", "resolve"}})
	resolves := []string{"secret:resolve"}
	if o.mayNotResolve {
		resolves = nil
	}
	var secrets run.SecretValues
	if o.secrets != nil {
		secrets = o.secrets(e.store)
	}
	var iv *run.Invoker
	e.plugins = plugin.NewManager(plugin.ManagerOptions{
		Launcher: plugin.NewLauncher(plugin.LauncherOptions{
			Wrapper: kerneltest.Self(), StateDir: t.TempDir(),
			Host: plugin.HostEnv{Home: "/home/real", User: "real", Path: "/usr/bin:/bin", Allowed: map[string]string{"FOO": "bar"}},
		}),
		Store: e.store, Kernel: "0.1.0", Project: "shop",
		Lookup: func(name string) (plugin.Spec, bool) {
			switch name {
			case "widgets":
				return plugin.Spec{Name: name, Program: e.program, Roles: kinds.Roles{Kinds: []string{"Widget"}, Actions: true}, Permissions: slices.Concat(o.permissions, resolves)}, true
			case "gadgets":
				return plugin.Spec{Name: name, Program: gadgets, Roles: kinds.Roles{Kinds: gadgetKinds, Actions: true}, Permissions: resolves}, true
			}
			return plugin.Spec{}, false
		},
		Handler: jsonrpc.HandlerFunc(func(ctx context.Context, method string, params jsontext.Value) (any, error) {
			return iv.Handle(ctx, method, params)
		}),
		Backoff: 10 * time.Millisecond,
	})
	t.Cleanup(func() { e.plugins.Stop(context.Background()) })
	iv = run.NewInvoker(run.InvokerOptions{
		Store: e.store, Catalog: ws.Catalog, Plugins: e.plugins, Workspace: ws.Dir,
		Follow: func(_, stream, data string) {
			e.mu.Lock()
			e.followed = append(e.followed, stream+": "+data)
			e.mu.Unlock()
		},
		CancelGrace: o.cancelGrace, Now: o.now,
		Secrets: secrets,
		Env: func(context.Context, *store.Tx) (run.Env, error) {
			renderRecord := func(ctx context.Context, rec store.Record) (*render.Result, error) {
				p, err := e.renderer.Prepare(ctx, render.Input{Object: rec.Object, Owners: kerneltest.RootOwned(rec.Object)})
				if err != nil {
					return nil, err
				}
				return p.Render(ctx)
			}
			return run.Env{Policies: set, Render: renderRecord, Owner: "budi", Catalog: ws.Catalog}, nil
		},
	})
	e.invoker = iv
	return e
}

// object stores an object of kind with an empty spec and returns its
// record.
func (e *invokeEnv) object(kind, name string) store.Record {
	e.t.Helper()
	return e.objectSpec(kind, name, map[string]any{})
}

// objectSpec stores an object of kind with spec and returns its record.
func (e *invokeEnv) objectSpec(kind, name string, spec map[string]any) store.Record {
	e.t.Helper()
	b, err := json.Marshal(spec)
	if err != nil {
		e.t.Fatal(err)
	}
	obj := kerneltest.Object(e.t, e.ws.Catalog, kind, name, string(b))
	res, err := kerneltest.Render(e.t, e.renderer, render.Input{Object: obj, Owners: kerneltest.RootOwned(obj)})
	if err != nil {
		e.t.Fatal(err)
	}
	rec := store.Record{Object: obj}
	if err := res.Write(&rec, time.Now()); err != nil {
		e.t.Fatal(err)
	}
	ctx := e.t.Context()
	err = e.store.Tx(ctx, func(tx *store.Tx) error {
		var err error
		rec, err = tx.Create(ctx, rec, &store.Author{Principal: "user:budi", FieldManager: "test"})
		return err
	})
	if err != nil {
		e.t.Fatal(err)
	}
	e.objects.Put(rec.Object, "")
	return rec
}

// start creates a Run of action on target with inputs and moves it to
// Running.
func (e *invokeEnv) start(target store.Record, action string, inputs map[string]any) string {
	e.t.Helper()
	res, err := kerneltest.Render(e.t, e.renderer, render.Input{Object: target.Object, Owners: kerneltest.RootOwned(target.Object)})
	if err != nil {
		e.t.Fatal(err)
	}
	ctx := e.t.Context()
	var name string
	err = e.store.Tx(ctx, func(tx *store.Tx) error {
		c, err := run.Create(ctx, tx, run.Request{
			Target: target, Render: res, Action: action, Inputs: inputs,
			Principal: principal.User("budi"), CreatedBy: "user:budi", Surface: principal.CLI,
			Direct: true, PolicyDigest: e.set.Digest(),
		})
		if err != nil {
			return err
		}
		if _, err := run.Judge(ctx, tx, &c, policy.Decision{}, nil, time.Now()); err != nil {
			return err
		}
		name = c.Record.Object.Metadata.Name
		lease, err := tx.Acquire(ctx, store.ObjectKey(target.Object.Metadata.UID), "run/"+name, 0)
		if err != nil {
			return err
		}
		return run.Begin(ctx, tx, &c, &lease, time.Now())
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return name
}

// invoke invokes the Run named name, waiting out the backoff of a plugin
// that crashed before.
func (e *invokeEnv) invoke(name string) run.Created {
	e.t.Helper()
	deadline := time.Now().Add(patience)
	for {
		c, err := e.invoker.Invoke(e.t.Context(), name)
		if _, ok := errors.AsType[*plugin.BackoffError](err); ok && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
			continue
		}
		if err != nil {
			e.t.Fatalf("invoke %s: %v", name, err)
		}
		return c
	}
}

func (e *invokeEnv) get(name string) run.Created {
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

func (e *invokeEnv) record(key object.Key) store.Record {
	e.t.Helper()
	rec, err := e.store.Get(e.t.Context(), key)
	if err != nil {
		e.t.Fatal(err)
	}
	return rec
}

func wantPhase(t *testing.T, c run.Created, phase kinds.Phase, reason string) {
	t.Helper()
	if c.Status.Phase != phase {
		t.Fatalf("phase = %s (%+v), want %s", c.Status.Phase, c.Status.Error, phase)
	}
	if reason != "" && (c.Status.Error == nil || c.Status.Error.Reason != reason) {
		t.Fatalf("error = %+v, want reason %s", c.Status.Error, reason)
	}
}

func TestSucceededRunKeepsItsOutputs(t *testing.T) {
	t.Parallel()
	e := newInvokeEnv(t, invokeOptions{})
	w := e.object("Widget", "w")
	c := e.invoke(e.start(w, "run", map[string]any{"do": "succeed", "outputs": map[string]any{"a": "b", "n": json.Number("2")}}))
	wantPhase(t, c, kinds.PhaseSucceeded, "")
	if c.Status.Outputs["a"] != "b" || c.Status.Outputs["n"] != json.Number("2") || c.Status.FinishedAt == "" {
		t.Errorf("status = %+v", c.Status)
	}
}

func TestOutputBeyondSafeIntegersFailsWithoutRetry(t *testing.T) {
	t.Parallel()
	e := newInvokeEnv(t, invokeOptions{})
	w := e.object("Widget", "w")
	// The action only reads, so an unknown outcome would be retried; an
	// invalid output is not.
	c := e.invoke(e.start(w, "read", map[string]any{"do": "bignumber"}))
	wantPhase(t, c, kinds.PhaseFailed, run.ReasonInvalidOutput)
	if c.Status.Attempt != 1 || !strings.Contains(c.Status.Error.Message, "write it as a string") ||
		!strings.Contains(c.Status.Error.Message, "may already have taken effect") {
		t.Errorf("status = %+v %+v", c.Status, c.Status.Error)
	}
}

func TestOutputsThatBreakTheSchemaFail(t *testing.T) {
	t.Parallel()
	e := newInvokeEnv(t, invokeOptions{})
	w := e.object("Widget", "w")
	c := e.invoke(e.start(w, "keep", map[string]any{"do": "succeed", "outputs": map[string]any{"n": "one"}}))
	wantPhase(t, c, kinds.PhaseFailed, run.ReasonInvalidOutput)
}

func TestPluginErrorFailsTheRun(t *testing.T) {
	t.Parallel()
	e := newInvokeEnv(t, invokeOptions{})
	w := e.object("Widget", "w")
	c := e.invoke(e.start(w, "run", map[string]any{"do": "fail", "code": json.Number("-32018"), "reason": "Taken", "retryable": true}))
	wantPhase(t, c, kinds.PhaseFailed, "Taken")
	if c.Status.Error.Code != -32018 || !c.Status.Error.Retryable || c.Status.Error.Message != "failed on purpose" {
		t.Errorf("error = %+v", c.Status.Error)
	}
}

func TestCrashDuringReadIsRetriedWithTheNextAttempt(t *testing.T) {
	t.Parallel()
	e := newInvokeEnv(t, invokeOptions{})
	w := e.object("Widget", "w")
	name := e.start(w, "read", map[string]any{"do": "crash", "untilAttempt": json.Number("2")})
	c := e.invoke(name)
	wantPhase(t, c, kinds.PhaseRunning, "")
	if c.Status.Attempt != 2 {
		t.Fatalf("attempt = %d", c.Status.Attempt)
	}
	c = e.invoke(name)
	wantPhase(t, c, kinds.PhaseSucceeded, "")
	if c.Status.Outputs["attempt"] != json.Number("2") {
		t.Errorf("outputs = %v", c.Status.Outputs)
	}
}

func TestReadThatStaysUnknownFailsAfterThreeAttempts(t *testing.T) {
	t.Parallel()
	e := newInvokeEnv(t, invokeOptions{})
	w := e.object("Widget", "w")
	name := e.start(w, "read", map[string]any{"do": "crash"})
	var c run.Created
	for c.Status.Phase != kinds.PhaseFailed {
		c = e.invoke(name)
	}
	wantPhase(t, c, kinds.PhaseFailed, run.ReasonUnknownRetriesExhausted)
	if c.Status.Attempt != run.MaxAutomaticAttempts {
		t.Errorf("attempt = %d", c.Status.Attempt)
	}
}

// unknownInput returns the Input of the Unknown Run c.
func (e *invokeEnv) unknownInput(c run.Created) run.Input {
	e.t.Helper()
	if c.Status.Phase != kinds.PhaseAwaitingInput || len(c.Status.Obligations) != 1 {
		e.t.Fatalf("run = %+v, want awaiting the unknown input", c.Status)
	}
	var in run.Input
	err := e.store.Tx(e.t.Context(), func(tx *store.Tx) error {
		var err error
		in, err = run.GetInput(e.t.Context(), tx, c.Status.Obligations[0].Input)
		return err
	})
	if err != nil {
		e.t.Fatal(err)
	}
	if in.Spec.Type != kinds.InputChoice || in.Status.Phase != kinds.InputPending {
		e.t.Fatalf("input = %+v", in)
	}
	return in
}

func (e *invokeEnv) answer(in run.Input, v string) error {
	return e.store.Tx(e.t.Context(), func(tx *store.Tx) error {
		_, err := run.Answer(e.t.Context(), tx, run.AnswerRequest{
			Input: in.Record.Object.Metadata.Name, By: principal.User("budi"), Surface: principal.CLI,
			Value: v, Owner: "budi", Now: time.Now(),
		})
		return err
	})
}

func TestCrashDuringIrreversibleActionAsksWhatHappened(t *testing.T) {
	t.Parallel()
	e := newInvokeEnv(t, invokeOptions{})
	w := e.object("Widget", "w")
	name := e.start(w, "run", map[string]any{"do": "crash"})
	c := e.invoke(name)
	in := e.unknownInput(c)
	exp, err := time.Parse(time.RFC3339Nano, in.Spec.ExpiresAt)
	if err != nil || time.Until(exp) < run.UnknownExpiry-time.Minute {
		t.Errorf("expiresAt = %s", in.Spec.ExpiresAt)
	}
	if c.Status.Lease == nil {
		t.Error("the lease was let go of an unknown outcome")
	}
	if err := e.answer(in, "approve"); err == nil {
		t.Error("an approval answer to an unknown outcome was taken")
	}
	if err := e.answer(in, kinds.AnswerAssumeFailed); err != nil {
		t.Fatal(err)
	}
	wantPhase(t, e.get(name), kinds.PhaseFailed, "")
}

func TestUnknownAnsweredRetryRunsAgain(t *testing.T) {
	t.Parallel()
	e := newInvokeEnv(t, invokeOptions{})
	w := e.object("Widget", "w")
	name := e.start(w, "run", map[string]any{"do": "crash"})
	in := e.unknownInput(e.invoke(name))
	if err := e.answer(in, kinds.AnswerRetry); err != nil {
		t.Fatal(err)
	}
	c := e.get(name)
	wantPhase(t, c, kinds.PhaseRunning, "")
	if c.Status.Attempt != 2 {
		t.Errorf("attempt = %d", c.Status.Attempt)
	}
	in2 := e.unknownInput(e.invoke(name))
	if err := e.answer(in2, kinds.AnswerAssumeSucceeded); err != nil {
		t.Fatal(err)
	}
	wantPhase(t, e.get(name), kinds.PhaseSucceeded, "")
}

func TestActionPastItsTimeoutIsCancelledAndUnknown(t *testing.T) {
	t.Parallel()
	e := newInvokeEnv(t, invokeOptions{})
	w := e.object("Widget", "w")
	start := time.Now()
	c := e.invoke(e.start(w, "slow", map[string]any{"do": "hang"}))
	if d := time.Since(start); d < time.Second || d > 8*time.Second {
		t.Errorf("invoke took %s for a timeout of 1s", d)
	}
	// The question says why nobody knows.
	const why = "it ran longer than its timeout of 1s"
	if in := e.unknownInput(c); !strings.Contains(in.Spec.Prompt, " is unknown: "+why+". It may ") {
		t.Errorf("prompt = %q, want %q", in.Spec.Prompt, why)
	}
	if m, _ := c.Status.Conditions[0].(map[string]any); len(c.Status.Conditions) != 1 || m["type"] != run.ConditionAwaitingInput || m["message"] != why {
		t.Errorf("conditions = %v, want the message %q", c.Status.Conditions, why)
	}
}

func TestActionThatSurelyEndedAtItsTimeoutFailsTheRun(t *testing.T) {
	t.Parallel()
	e := newInvokeEnv(t, invokeOptions{})
	w := e.object("Widget", "w")
	c := e.invoke(e.start(w, "slow", map[string]any{"do": "hang", "ended": true}))
	wantPhase(t, c, kinds.PhaseFailed, run.ReasonTimeout)
	if err := c.Status.Error; err.Code != int(jsonrpc.CodeTimeout) || err.Retryable || err.Message != "the action ran longer than its timeout of 1s and was stopped" || c.Status.Attempt != 1 {
		t.Errorf("error = %+v at attempt %d, want what stopped it, at the first", err, c.Status.Attempt)
	}
	// The lease is free: another Run takes it.
	wantPhase(t, e.invoke(e.start(w, "run", map[string]any{"do": "succeed"})), kinds.PhaseSucceeded, "")
}

func TestActionThatSucceedsPastItsTimeoutIsUnknown(t *testing.T) {
	t.Parallel()
	e := newInvokeEnv(t, invokeOptions{})
	// The plugin has the outputs at once, and answers with them once the timeout passed.
	file := filepath.Join(t.TempDir(), "answer")
	name := e.start(e.object("Widget", "w"), "slow", map[string]any{"do": "succeed", "holdAnswer": file})
	done := make(chan run.Created)
	go func() { done <- e.invoke(name) }()
	awaitFile(t, file+".started")
	time.Sleep(1500 * time.Millisecond)
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if in := e.unknownInput(<-done); !strings.Contains(in.Spec.Prompt, "it ran longer than its timeout of 1s") {
		t.Errorf("prompt = %q, want its timeout", in.Spec.Prompt)
	}
}

func TestCancelStopsTheAction(t *testing.T) {
	t.Parallel()
	e := newInvokeEnv(t, invokeOptions{})
	w := e.object("Widget", "w")
	file := filepath.Join(t.TempDir(), "never")
	name := e.start(w, "run", map[string]any{"do": "wait", "file": file})
	done := make(chan run.Created)
	go func() { done <- e.invoke(name) }()
	awaitFile(t, file+".started")
	e.invoker.Cancel(t.Context(), name)
	wantPhase(t, <-done, kinds.PhaseCancelled, "")
}

func TestActionThatIgnoresCancelIsKilledAndUnknown(t *testing.T) {
	t.Parallel()
	e := newInvokeEnv(t, invokeOptions{config: map[string]any{"ignoreCancel": true}, cancelGrace: 300 * time.Millisecond})
	w := e.object("Widget", "w")
	file := filepath.Join(t.TempDir(), "never")
	name := e.start(w, "run", map[string]any{"do": "wait", "file": file})
	done := make(chan run.Created)
	go func() { done <- e.invoke(name) }()
	awaitFile(t, file+".started")
	e.invoker.Cancel(t.Context(), name)
	in := e.unknownInput(<-done)
	if strings.Contains(in.Spec.Prompt, "as root") {
		t.Errorf("prompt = %q, want nothing said of root for a Run without it", in.Spec.Prompt)
	}
}

func TestAPluginWhoseActionDoesNotStopAtItsTimeoutIsKilled(t *testing.T) {
	for range 8 {
		t.Run("", func(t *testing.T) {
			t.Parallel()
			e := newInvokeEnv(t, invokeOptions{cancelGrace: 300 * time.Millisecond})
			name := e.start(e.object("Widget", "w"), "slow", map[string]any{"do": "stuck"})
			inst, err := e.plugins.Get(t.Context(), "widgets")
			if err != nil {
				t.Fatal(err)
			}
			if in := e.unknownInput(e.invoke(name)); !strings.Contains(in.Spec.Prompt, "longer than its timeout of 1s") {
				t.Errorf("prompt = %q, want its timeout", in.Spec.Prompt)
			}
			select {
			case <-inst.Process().Done():
			case <-time.After(5 * time.Second):
				t.Error("the plugin still runs the action that timed out")
			}
		})
	}
}

func TestKeepResultCopiesOutputsToTheTarget(t *testing.T) {
	t.Parallel()
	e := newInvokeEnv(t, invokeOptions{})
	w := e.object("Widget", "w")
	name := e.start(w, "keep", map[string]any{"do": "succeed", "outputs": map[string]any{"n": json.Number("7")}})
	wantPhase(t, e.invoke(name), kinds.PhaseSucceeded, "")
	got := e.record(w.Object.Key()).Object.Status["results"].(map[string]any)["keep"].(map[string]any)
	if got["run"] != name || got["at"] == nil || got["value"].(map[string]any)["n"] != json.Number("7") {
		t.Errorf("results.keep = %v", got)
	}
}

func TestLogsAreStoredUnlessEphemeral(t *testing.T) {
	t.Parallel()
	e := newInvokeEnv(t, invokeOptions{})
	w := e.object("Widget", "w")
	lines := []any{"one", "two"}
	stored := e.start(w, "read", map[string]any{"do": "log", "lines": lines})
	wantPhase(t, e.invoke(stored), kinds.PhaseSucceeded, "")
	if entries, _, err := e.store.ReadLog(t.Context(), e.get(stored).Record.Object.Metadata.UID, 0, 100, 0); err != nil || len(entries) != 4 {
		t.Errorf("stored log = %v, %v", entries, err)
	}
	quiet := e.start(e.object("Widget", "w2"), "quiet", map[string]any{"do": "log", "lines": lines})
	c := e.invoke(quiet)
	wantPhase(t, c, kinds.PhaseSucceeded, "")
	if entries, _, err := e.store.ReadLog(t.Context(), c.Record.Object.Metadata.UID, 0, 100, 0); err != nil || len(entries) != 0 {
		t.Errorf("ephemeral log in the store = %v, %v", entries, err)
	}
	if _, ok := c.Status.Outputs["text"]; ok {
		t.Errorf("text output of an ephemeral run stored: %v", c.Status.Outputs)
	}
	e.mu.Lock()
	followed := strings.Join(e.followed, "|")
	e.mu.Unlock()
	if !strings.Contains(followed, "stdout: one\n") || !strings.Contains(followed, "stderr: err two\n") || !strings.Contains(followed, "outputs: text: one\ntwo") {
		t.Errorf("followed = %q", followed)
	}
}

func TestObjectStatusWritesOnlyWhatThePluginOwns(t *testing.T) {
	t.Parallel()
	e := newInvokeEnv(t, invokeOptions{})
	w := e.object("Widget", "w")
	g := e.object("Gadget", "g")
	// The kernel's own part of the status stays through the plugin's write.
	ctx := t.Context()
	err := e.store.Tx(ctx, func(tx *store.Tx) error {
		rec, err := tx.Get(ctx, w.Object.Key())
		if err != nil {
			return err
		}
		rec.Object.Status = map[string]any{
			"results": map[string]any{"x": "y"}, "convergedGeneration": json.Number("1"),
			"outputs": map[string]any{"old": true},
		}
		_, err = tx.Update(ctx, rec, nil)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	ok := e.invoke(e.start(w, "run", map[string]any{"do": "status", "status": map[string]any{
		"outputs":    map[string]any{"host": "h"},
		"conditions": []any{map[string]any{"type": "Ready", "status": "True"}},
	}}))
	wantPhase(t, ok, kinds.PhaseSucceeded, "")
	st := e.record(w.Object.Key()).Object.Status
	if st["results"] == nil || st["outputs"].(map[string]any)["host"] != "h" || st["outputs"].(map[string]any)["old"] != nil {
		t.Errorf("status = %v", st)
	}
	// A status without outputs removes them; what the kernel owns stays.
	wantPhase(t, e.invoke(e.start(w, "run", map[string]any{"do": "status", "status": map[string]any{}})), kinds.PhaseSucceeded, "")
	st = e.record(w.Object.Key()).Object.Status
	if _, ok := st["outputs"]; ok || st["convergedGeneration"] != json.Number("1") || st["results"] == nil {
		t.Errorf("status after a write without outputs = %v", st)
	}
	for name, tc := range map[string]struct {
		inputs map[string]any
		code   int
	}{
		"convergedGeneration": {map[string]any{"status": map[string]any{"convergedGeneration": json.Number("1")}}, -32010},
		"results":             {map[string]any{"status": map[string]any{"results": map[string]any{}}}, -32010},
		"DeletionBlocked": {map[string]any{"status": map[string]any{"conditions": []any{
			map[string]any{"type": "DeletionBlocked", "status": "True"},
		}}}, -32010},
		"kind of another plugin": {map[string]any{"status": map[string]any{}, "object": map[string]any{
			"apiVersion": g.Object.APIVersion, "kind": "Gadget", "name": "g",
		}}, -32010},
		"big number":     {map[string]any{"status": map[string]any{}, "bigOutput": true}, -32016},
		"unknown marker": {map[string]any{"status": map[string]any{"outputs": map[string]any{"a": map[string]any{"up1x.dev/unknown": []any{}}}}}, -32016},
	} {
		t.Run(name, func(t *testing.T) {
			tc.inputs["do"] = "status"
			c := e.invoke(e.start(e.object("Widget", "w-"+strings.ReplaceAll(strings.ToLower(name), " ", "-")), "run", tc.inputs))
			wantPhase(t, c, kinds.PhaseFailed, "")
			if c.Status.Error.Code != tc.code {
				t.Errorf("error = %+v, want code %d", c.Status.Error, tc.code)
			}
		})
	}
}

func TestRunTokenOfAFinalRunIsRefused(t *testing.T) {
	t.Parallel()
	e := newInvokeEnv(t, invokeOptions{})
	w := e.object("Widget", "w")
	wantPhase(t, e.invoke(e.start(w, "run", map[string]any{"do": "succeed"})), kinds.PhaseSucceeded, "")
	// The final Run let go of its lease, so the next Run of w gets it.
	c := e.invoke(e.start(w, "run", map[string]any{"do": "stale"}))
	wantPhase(t, c, kinds.PhaseFailed, "InvalidRunToken")
	if c.Status.Error.Code != -32010 {
		t.Errorf("error = %+v", c.Status.Error)
	}
}

func TestHostEnvRunGetsTheWorkspaceAndRecordsForwardedNames(t *testing.T) {
	t.Parallel()
	e := newInvokeEnv(t, invokeOptions{permissions: []string{plugin.PermissionHostEnv}})
	w := e.object("Widget", "w")
	c := e.invoke(e.start(w, "run", map[string]any{"do": "env"}))
	wantPhase(t, c, kinds.PhaseSucceeded, "")
	if c.Status.Outputs["workspace"] != e.ws.Dir {
		t.Errorf("workspace = %v, want %s", c.Status.Outputs["workspace"], e.ws.Dir)
	}
	if got := strings.Join(c.Status.ForwardedEnv, ","); got != "FOO,HOME,PATH,USER" {
		t.Errorf("forwardedEnv = %s", got)
	}
	if strings.Contains(strings.Join(c.Status.ForwardedEnv, ","), "bar") {
		t.Error("a value was recorded")
	}
}

func TestPluginWithoutHostEnvGetsNoWorkspace(t *testing.T) {
	t.Parallel()
	e := newInvokeEnv(t, invokeOptions{})
	w := e.object("Widget", "w")
	c := e.invoke(e.start(w, "run", map[string]any{"do": "env"}))
	if c.Status.Outputs["workspace"] != "" || c.Status.ForwardedEnv != nil {
		t.Errorf("outputs = %v, forwardedEnv = %v", c.Status.Outputs["workspace"], c.Status.ForwardedEnv)
	}
}

func TestRetryBackoffDoubles(t *testing.T) {
	t.Parallel()
	for attempt, want := range map[int]time.Duration{1: 0, 2: 10 * time.Second, 3: 20 * time.Second} {
		if got := run.RetryBackoff(attempt); got != want {
			t.Errorf("RetryBackoff(%d) = %s, want %s", attempt, got, want)
		}
		if got := run.NewExecutor(run.ExecutorOptions{}).Backoff(attempt); got != want {
			t.Errorf("an Executor waits %s before attempt %d, want %s", got, attempt, want)
		}
	}
}
