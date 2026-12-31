package apply_test

import (
	"context"
	"encoding/json/jsontext"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/expr"
	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/rbac"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/store"
)

// mayRun are the permissions of the test plugin, for the steps of a Flow and the values
// of Secrets.
var mayRun = []string{"secret:resolve", "runs:create:svc.example.com/Db", "runs:create:svc.example.com/App", "runs:create:svc.example.com/Site", "runs:create:svc.example.com/Flow", "runs:create:svc.example.com/Job"}

// startExecutor runs, until the test ends, an Executor of the Runs in s
// for what current returns as installed, whose plugin pluginName, and steps when it
// has one, is the test plugin and owns the kinds kindNames with the actions actions. It writes the outcome of
// each Run of a lifecycle as the kernel does.
func startExecutor(t *testing.T, s *store.Store, current func() *apply.Installed, pluginName string, kindNames, actions []string, change ...func(*run.ExecutorOptions)) *run.Executor {
	t.Helper()
	x, _ := runExecutor(t, s, current, pluginName, kindNames, actions, nil, change...)
	return x
}

// runExecutor is startExecutor that also returns how to stop the Executor
// before the test ends, as a kernel that stops does. Each Run whose outcome
// it is about to write goes to settling first, unless settling is nil, with
// halt, which stops the Executor at once, before it writes that outcome. Each
// change is made to the options of the Executor.
func runExecutor(t *testing.T, s *store.Store, current func() *apply.Installed, pluginName string, kindNames, actions []string, settling func(c run.Created, halt func()), change ...func(*run.ExecutorOptions)) (*run.Executor, func()) {
	t.Helper()
	in := current()
	config := map[string]any{"kinds": kindNames, "actions": actions}
	if slices.Contains(kindNames, "Flow") {
		config["calls"] = []any{"Flow"}
	}
	program := kerneltest.TestPlugin(t, testPlugin, config)
	ctx, halt := context.WithCancel(context.Background())
	var iv *run.Invoker
	plugins := plugin.NewManager(plugin.ManagerOptions{
		Launcher: plugin.NewLauncher(plugin.LauncherOptions{Wrapper: kerneltest.Self(), StateDir: t.TempDir()}),
		Store:    s, Kernel: "0.1.0", Project: in.Project.Name,
		Lookup: func(name string) (plugin.Spec, bool) {
			return plugin.Spec{Name: name, Program: program, Roles: kinds.Roles{Kinds: kindNames, Actions: true}, Permissions: mayRun}, name == pluginName || name == "steps"
		},
		Handler: jsonrpc.HandlerFunc(func(ctx context.Context, method string, params jsontext.Value) (any, error) {
			return iv.Handle(ctx, method, params)
		}),
		Backoff: 10 * time.Millisecond,
	})
	t.Cleanup(func() { plugins.Stop(context.Background()) })
	env := func(ctx context.Context, tx *store.Tx) (run.Env, error) {
		in := current()
		r, err := apply.NewRenderer(ctx, tx, in.Catalog, in.Project)
		if err != nil {
			return run.Env{}, err
		}
		env := r.Env(run.Env{Policies: in.Policies, Owner: "upik", Catalog: in.Catalog})
		// A test that grants a right runs on a server, from the start of the
		// Executor on.
		roles, err := tx.List(ctx, store.ListOptions{APIVersion: kinds.APIVersion, Kind: kinds.Role, Limit: 1})
		if err == nil && len(roles.Items) > 0 {
			env.Rights, err = rbac.Load(ctx, tx, in.Catalog, "", expr.Options{})
		}
		return env, err
	}
	var serve bool
	if err := s.Tx(t.Context(), func(tx *store.Tx) error {
		e, err := env(t.Context(), tx)
		serve = e.Rights != nil
		return err
	}); err != nil {
		t.Fatal(err)
	}
	secrets := secret.New(secret.Options{Store: s, Dir: s.Workspace(), Keyring: secret.NoKeyring{}})
	var x *run.Executor
	iv = run.NewInvoker(run.InvokerOptions{
		Store: s, Catalog: in.Catalog, Plugins: plugins, Env: env, Serve: serve, Secrets: secrets, Submit: func(name string) { x.Submit(name) },
	})
	opts := run.ExecutorOptions{
		Store: s, Invoker: iv, Tick: 5 * time.Millisecond, Settle: func(ctx context.Context, tx *store.Tx, c run.Created) ([]string, error) {
			if settling != nil {
				settling(c, halt)
				if err := ctx.Err(); err != nil {
					return nil, err
				}
			}
			in := current()
			env, err := env(ctx, tx)
			if err != nil {
				return nil, err
			}
			s := &apply.Settler{Catalog: in.Catalog, Project: in.Project, Policies: in.Policies, Serve: env.Rights != nil}
			return s.Settle(ctx, tx, c)
		},
		Env: env,
	}
	for _, c := range change {
		c(&opts)
	}
	x = run.NewExecutor(opts)
	// Before the test starts a plugin, which this would kill.
	if err := x.Recover(ctx); err != nil {
		halt()
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- x.Run(ctx) }()
	var once sync.Once
	stop := func() {
		once.Do(func() {
			halt()
			if err := <-done; err != nil {
				t.Errorf("Run: %v", err)
			}
		})
	}
	t.Cleanup(stop)
	return x, stop
}

// runner watches and answers the Runs that an Executor moves on.
type runner struct {
	t        *testing.T
	store    *store.Store
	executor *run.Executor
}

// eventually waits until ok holds. Only a test that fails waits a minute, which
// leaves room for a busy machine.
func (e *runner) eventually(what string, ok func() bool) {
	e.t.Helper()
	e.within(time.Minute, what, ok)
}

// within waits, for at most d, until ok holds.
func (e *runner) within(d time.Duration, what string, ok func() bool) {
	e.t.Helper()
	deadline := time.Now().Add(d)
	for !ok() {
		if time.Now().After(deadline) {
			e.t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (e *runner) run(name string) run.Created {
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
func (e *runner) settled(name string) run.Created {
	e.t.Helper()
	var c run.Created
	defer func() {
		if e.t.Failed() {
			e.t.Logf("run %s: %+v labels %v", name, c.Status, c.Record.Object.Metadata.Labels)
		}
	}()
	e.eventually("run "+name+" to settle", func() bool {
		c = e.run(name)
		return c.Status.Phase.Final() && !c.Unsettled()
	})
	return c
}

// awaiting waits until the Run named name waits for its approvals.
func (e *runner) awaiting(name string) {
	e.t.Helper()
	e.eventually("run "+name+" to wait for its approvals", func() bool {
		c := e.run(name)
		if c.Status.Phase.Final() {
			e.t.Fatalf("run %s ended %s %+v, want it to wait for its approvals", name, c.Status.Phase, c.Status.Error)
		}
		return run.StateOf(c.Status).Awaiting == run.AwaitingObligations
	})
}

// answer answers every approval of the Run named name with value, as the
// owner, and returns the first error.
func (e *runner) answer(name, value string) error {
	e.t.Helper()
	c := e.run(name)
	for _, ob := range c.Status.Obligations {
		err := e.store.Tx(e.t.Context(), func(tx *store.Tx) error {
			_, err := run.Answer(e.t.Context(), tx, run.AnswerRequest{
				Input: ob.Input, By: upik, Surface: principal.CLI, Value: value, Owner: "upik", Now: time.Now(),
			})
			return err
		})
		if err != nil {
			return err
		}
	}
	e.executor.Submit(name)
	return nil
}

// approve approves every approval of the Run named name.
func (e *runner) approve(name string) {
	e.t.Helper()
	e.awaiting(name)
	if err := e.answer(name, kinds.AnswerApprove); err != nil {
		e.t.Fatalf("approve run %s: %v", name, err)
	}
}
