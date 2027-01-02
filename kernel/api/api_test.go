package api_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/expr"
	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/rbac"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/userconfig"
	"github.com/up1x/up1x/kernel/value"
)

const machineGroup = "machines.example.com"

const machineAPI = machineGroup + "/v1"

var actionNames = []string{"apply", "remove", "run", "risky", "adopt", "quiet"}

func files() map[string]string {
	inputs := "{ type: object, properties: { do: { type: string }, mask: { type: array }, chunks: { type: array }, input: { type: object, properties: { type: { type: string }, prompt: { type: string } } } } }"
	return map[string]string{
		"up1x.yaml": "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/machines]\n",
		"pkgs/machines/up1x-package.yaml": "package: { name: machines, version: 1.0.0 }\n" +
			"plugin: { type: exec, entry: bin/plugin, protocol: \"1\", roles: { kinds: [Machine, Disk], actions: true } }\n" +
			"definitions: [\"defs/*.yaml\"]\n",
		"pkgs/machines/bin/plugin": "#!/bin/sh\n",
		"pkgs/machines/defs/machine.yaml": "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: machines.machines.example.com }\nspec:\n" +
			"  group: machines.example.com\n  names: { kind: Machine, plural: machines, singular: machine }\n" +
			"  owner: { plugin: machines }\n" +
			"  versions:\n    - name: v1\n      served: true\n      storage: true\n" +
			"      schema:\n        spec: { type: object, $defs: { part: { type: object, description: theirs, required: [name], properties: { name: { type: string } } } }, properties: { " +
			"part: { $ref: \"#/$defs/part\", description: ours, allOf: [{ required: [size], properties: { size: { type: integer } } }, " +
			"{ properties: { inner: { type: object, additionalProperties: false, properties: { id: { type: string } } } } }] }, " +
			"parts: { type: array, items: { $ref: \"#/$defs/part\" } }, " +
			"pair: { type: array, prefixItems: [{ type: object, properties: { left: { type: string } } }, { type: object, properties: { right: { type: boolean } } }] }, " +
			"size: { type: integer }, test: { type: object, additionalProperties: true }, " +
			"steps: { type: array, items: { oneOf: [" +
			"{ type: object, additionalProperties: false, properties: { id: { type: string }, target: { type: string } } }, " +
			"{ type: object, additionalProperties: false, properties: { id: { type: integer }, all: { type: array } } }] } } } }\n        status: { type: object }\n" +
			"  lifecycle: { converge: apply, delete: remove, adopt: adopt }\n" +
			"  actions:\n" +
			"    - { name: apply, inputs: " + inputs + ", traits: { effect: write, reversibility: reversible, idempotent: true, privilege: user, runsPrograms: false } }\n" +
			"    - { name: remove, inputs: " + inputs + ", traits: { effect: write, reversibility: reversible, idempotent: true, privilege: user, runsPrograms: false } }\n" +
			"    - { name: run, inputs: " + inputs + ", traits: { effect: write, reversibility: reversible, dryRun: true, privilege: user, runsPrograms: false } }\n" +
			"    - { name: risky, inputs: " + inputs + ", traits: { effect: write, reversibility: irreversible, privilege: user, runsPrograms: false } }\n" +
			"    - { name: quiet, logs: ephemeral, inputs: { type: object, additionalProperties: true }, traits: { effect: read, reversibility: reversible, idempotent: true, privilege: user, runsPrograms: false } }\n" +
			"    - { name: adopt, traits: { effect: write, reversibility: reversible, idempotent: true, privilege: user, runsPrograms: false } }\n",
		"pkgs/machines/defs/disk.yaml": "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: disks.machines.example.com }\nspec:\n" +
			"  group: machines.example.com\n  names: { kind: Disk, plural: disks, singular: disk }\n" +
			"  owner: { plugin: machines }\n" +
			"  versions:\n    - name: v1\n      served: true\n      storage: true\n" +
			"      schema:\n        spec: { type: object, properties: { size: { type: integer } } }\n        status: { type: object }\n" +
			"  lifecycle: { converge: apply }\n" +
			"  actions:\n" +
			"    - { name: apply, traits: { effect: write, reversibility: reversible, idempotent: true, privilege: user, runsPrograms: false } }\n",
	}
}

// env is the API of one workspace, served on in-memory connections.
type env struct {
	t        *testing.T
	store    *store.Store
	server   *api.Server
	executor *run.Executor
	owner    string
	// dir is the workspace folder.
	dir string

	// serve makes the Executor judge rights, as the kernel of a server.
	serve atomic.Bool

	mu        sync.Mutex
	installed *apply.Installed
}

func newEnv(t *testing.T) *env {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range files() {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		mode := os.FileMode(0o600)
		if strings.HasPrefix(name, "pkgs/machines/bin/") {
			mode = 0o700
		}
		if err := os.WriteFile(p, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	cfg, err := userconfig.Open(filepath.Join(t.TempDir(), "up1x"))
	if err != nil {
		t.Fatal(err)
	}
	u, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, store: kerneltest.Store(t, store.Options{}), owner: u.Username, dir: dir}
	ws := &apply.Workspace{Store: e.store, Config: cfg, Dir: dir}
	if _, err := ws.Trust(t.Context(), apply.TrustRequest{Principal: principal.User(e.owner)}); err != nil {
		t.Fatal(err)
	}

	program := kerneltest.TestPlugin(t, testPlugin, map[string]any{"kinds": []string{"Machine", "Disk"}, "actions": actionNames})
	var iv *run.Invoker
	plugins := plugin.NewManager(plugin.ManagerOptions{
		Launcher: plugin.NewLauncher(plugin.LauncherOptions{Wrapper: kerneltest.Self(), StateDir: t.TempDir()}),
		Store:    e.store, Kernel: "0.1.0", Project: "shop",
		Lookup: func(name string) (plugin.Spec, bool) {
			return plugin.Spec{Name: name, Program: program, Roles: kinds.Roles{Kinds: []string{"Machine", "Disk"}, Actions: true}}, name == "machines"
		},
		Handler: jsonrpc.HandlerFunc(func(ctx context.Context, method string, params jsontext.Value) (any, error) {
			return iv.Handle(ctx, method, params)
		}),
	})
	t.Cleanup(func() { plugins.Stop(context.Background()) })
	followed := run.NewFollowed(nil)
	iv = run.NewInvoker(run.InvokerOptions{Store: e.store, Plugins: plugins, Follow: followed.Add})
	e.executor = run.NewExecutor(run.ExecutorOptions{
		Store: e.store, Invoker: iv, Tick: 5 * time.Millisecond, Followed: followed,
		Env: func(ctx context.Context, tx *store.Tx) (run.Env, error) {
			in, err := e.current()
			if err != nil {
				return run.Env{}, err
			}
			r, err := apply.NewRenderer(ctx, tx, in.Catalog, in.Project)
			if err != nil {
				return run.Env{}, err
			}
			env := r.Env(run.Env{Policies: in.Policies, Owner: e.owner, Catalog: in.Catalog})
			if e.serve.Load() {
				env.Rights, err = rbac.Load(ctx, tx, in.Catalog, e.owner, expr.Options{})
			}
			return env, err
		},
		Settle: func(ctx context.Context, tx *store.Tx, c run.Created) ([]string, error) {
			in, err := e.current()
			if err != nil {
				return nil, err
			}
			s := &apply.Settler{Catalog: in.Catalog, Project: in.Project, Policies: in.Policies, Serve: e.serve.Load()}
			return s.Settle(ctx, tx, c)
		},
	})
	ctx, cancel := context.WithCancel(context.WithoutCancel(t.Context()))
	// Before the test starts a plugin, which this would kill.
	if err := e.executor.Recover(ctx); err != nil {
		cancel()
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- e.executor.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	e.server = &api.Server{
		Store: e.store, Workspace: ws, Executor: e.executor, Owner: e.owner, Followed: followed,
		Installed: e.current,
		Secrets:   secret.New(secret.Options{Store: e.store, Dir: t.TempDir(), Keyring: secret.NoKeyring{}}),
		Install: func(ctx context.Context, in *apply.Installed) error {
			e.mu.Lock()
			e.installed = in
			e.mu.Unlock()
			ws.Current = in
			iv.SetCatalog(in.Catalog)
			return e.executor.Recheck(ctx)
		},
	}
	defer api.SetPeer(os.Getuid())()
	return e
}

func (e *env) current() (*apply.Installed, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.installed == nil {
		return nil, fmt.Errorf("%w: run up1x apply", run.ErrWorkspaceNotLoaded)
	}
	return e.installed, nil
}

// client is a connection to the API.
type client struct {
	t      *testing.T
	conn   *jsonrpc.Conn
	events chan api.WatchEvent
	hello  api.Hello
}

// connect opens a connection that says hello with surface and markers.
func (e *env) connect(surface string, markers ...string) *client {
	e.t.Helper()
	c := e.dial()
	if err := c.conn.Call(e.t.Context(), api.MethodHello, api.HelloParams{Surface: surface, Markers: markers}, &c.hello); err != nil {
		e.t.Fatalf("hello: %v", err)
	}
	return c
}

func (e *env) dial() *client {
	e.t.Helper()
	server, near := net.Pipe()
	restore := api.SetPeer(os.Getuid())
	conn, err := e.server.Accept(server, e.owner, nil, jsonrpc.Options{})
	restore()
	if err != nil {
		e.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.WithoutCancel(e.t.Context()))
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = conn.Serve(ctx)
	}()
	c := &client{t: e.t, events: make(chan api.WatchEvent, 100)}
	c.conn = jsonrpc.New(near, near, jsonrpc.Options{
		// Only for a server that hangs: a large message takes long with the race detector.
		Closer: near, Timeout: 2 * time.Minute,
		Handler: jsonrpc.HandlerFunc(func(_ context.Context, method string, params jsontext.Value) (any, error) {
			if method == api.MethodWatchEvent {
				var ev api.WatchEvent
				if err := value.Unmarshal(params, &ev); err != nil {
					return nil, err
				}
				c.events <- ev
			}
			return nil, nil
		}),
	})
	clientDone := make(chan struct{})
	go func() {
		defer close(clientDone)
		_ = c.conn.Serve(context.WithoutCancel(e.t.Context()))
	}()
	e.t.Cleanup(func() {
		_ = near.Close()
		cancel()
		<-served
		<-clientDone
	})
	return c
}

func (c *client) call(method string, params, result any) error {
	return c.conn.Call(c.t.Context(), method, params, result)
}

func (c *client) must(method string, params, result any) {
	c.t.Helper()
	if err := c.call(method, params, result); err != nil {
		c.t.Fatalf("%s: %v", method, err)
	}
}

// applyWorkspace applies the workspace as the owner.
func (e *env) applyWorkspace() {
	e.t.Helper()
	var res apply.WorkspaceResult
	e.connect("cli").must(api.MethodApplyWorkspace, api.ApplyWorkspaceParams{}, &res)
}

func machine(name string) object.Object {
	return object.Object{
		APIVersion: machineAPI, Kind: "Machine",
		Metadata: object.Meta{Name: name},
		Spec:     map[string]any{"size": int64(1)},
	}
}

// saveMachines stores Machines through api/apply, without a converge.
func (c *client) saveMachines(names ...string) {
	c.t.Helper()
	var objs []object.Object
	for _, n := range names {
		objs = append(objs, machine(n))
	}
	var res apply.Result
	c.must(api.MethodApply, api.ApplyParams{Objects: objs, SaveOnly: true}, &res)
}

func (e *env) runOf(name string) run.Created {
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

func (e *env) await(name string, phase kinds.Phase) run.Created {
	e.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		c := e.runOf(name)
		if c.Status.Phase == phase {
			return c
		}
		if c.Status.Phase.Final() || time.Now().After(deadline) {
			if c.Status.Error != nil {
				e.t.Logf("error of run %s: %+v", name, *c.Status.Error)
			}
			e.t.Fatalf("run %s is %s, want %s: %+v", name, c.Status.Phase, phase, c.Status)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func code(err error) jsonrpc.Code { return jsonrpc.CodeOf(err) }

func reason(err error) string {
	if je, ok := errors.AsType[*jsonrpc.Error](err); ok && je.Data != nil {
		return je.Data.Reason
	}
	return ""
}

func TestAConnectionOfAnotherUserIsRefusedBeforeAnyMethod(t *testing.T) {
	e := newEnv(t)
	defer api.SetPeer(os.Getuid() + 1)()
	server, near := net.Pipe()
	defer func() { _ = near.Close(); _ = server.Close() }()
	got := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(near).ReadString('\n')
		got <- line
	}()
	_, err := e.server.Accept(server, e.owner, nil, jsonrpc.Options{})
	if code(err) != jsonrpc.CodeDenied || reason(err) != api.ReasonPeerNotOwner {
		t.Errorf("Accept of another user = %v, want Denied %s", err, api.ReasonPeerNotOwner)
	}
	// The other user is told why, with the code of the refusal.
	if line := <-got; !strings.Contains(line, `"code":-32010`) || !strings.Contains(line, api.ReasonPeerNotOwner) {
		t.Errorf("the other user read %q, want the refusal", line)
	}
}

func TestAnotherUserIsRefusedAtTheSocket(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("another user is tried on Linux only")
	}
	if err := exec.CommandContext(t.Context(), "sudo", "-n", "-u", "nobody", "true").Run(); err != nil {
		t.Skipf("sudo -u nobody is not available: %v", err)
	}
	e := newEnv(t)
	// The folder lets other users reach the socket, so that only the peer
	// check stands in their way.
	dir, err := os.MkdirTemp("/tmp", "up1x-api-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "k.sock")
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	if err := os.Chmod(sock, 0o777); err != nil {
		t.Fatal(err)
	}
	// nobody runs a copy of the test binary from the open folder, since
	// the folder of the build is closed to other users.
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "dial")
	if err := os.WriteFile(bin, data, 0o755); err != nil {
		t.Fatal(err)
	}
	refused := make(chan error, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			refused <- err
			return
		}
		_, err = e.server.Accept(c, e.owner, nil, jsonrpc.Options{})
		_ = c.Close()
		refused <- err
	}()
	out, runErr := exec.CommandContext(t.Context(), "sudo", "-n", "-u", "nobody", bin, "dial", sock).CombinedOutput()
	// A dial that never came must not keep the test waiting.
	_ = ln.Close()
	err = <-refused
	if runErr != nil {
		t.Fatalf("nobody could not reach the socket: %v: %s", runErr, out)
	}
	if code(err) != jsonrpc.CodeDenied || reason(err) != api.ReasonPeerNotOwner {
		t.Errorf("Accept of nobody = %v, want Denied %s", err, api.ReasonPeerNotOwner)
	}
	if strings.Contains(string(out), `"result"`) || !strings.Contains(string(out), api.ReasonPeerNotOwner) {
		t.Errorf("nobody read %s, want only the refusal", out)
	}
}

func TestTheAPIWaitsForHelloAndChecksTheSurface(t *testing.T) {
	e := newEnv(t)
	c := e.dial()
	var l api.List
	if err := c.call(api.MethodList, api.ListParams{APIVersion: kinds.APIVersion, Kind: kinds.Run}, &l); err == nil {
		t.Error("api/list before hello succeeded")
	}
	for _, s := range []string{"controller", "event", "nonsense", ""} {
		var h api.Hello
		if err := c.call(api.MethodHello, api.HelloParams{Surface: s}, &h); code(err) != jsonrpc.CodeInvalidParams {
			t.Errorf("hello with surface %q = %v, want InvalidParams", s, err)
		}
	}
	cli := e.connect("cli")
	if want := "user:" + e.owner; cli.hello.Principal != want {
		t.Errorf("principal = %s, want %s", cli.hello.Principal, want)
	}
	if again := cli.call(api.MethodHello, api.HelloParams{Surface: "cli"}, &api.Hello{}); again == nil {
		t.Error("a second hello succeeded")
	}
}

func TestAClientWithAnAgentMarkerIsAnAgent(t *testing.T) {
	e := newEnv(t)
	want := "agent:" + e.owner
	if c := e.connect("cli", "CLAUDECODE"); c.hello.Principal != want {
		t.Errorf("principal with a marker = %s, want %s", c.hello.Principal, want)
	}
	if c := e.connect("mcp"); c.hello.Principal != want {
		t.Errorf("principal through mcp = %s, want %s", c.hello.Principal, want)
	}
}

func TestCallsThatNeedTheWorkspaceWaitForAnApply(t *testing.T) {
	e := newEnv(t)
	c := e.connect("cli")
	err := c.call(api.MethodSchema, api.SchemaParams{APIVersion: machineAPI, Kind: "Machine"}, &api.Schema{})
	if code(err) != jsonrpc.CodeWaiting || reason(err) != api.ReasonNotLoaded {
		t.Errorf("api/schema before an apply = %v, want Waiting %s", err, api.ReasonNotLoaded)
	}
	var d api.Discovery
	c.must(api.MethodDiscover, nil, &d)
	if d.Source != api.SourceFiles || d.NotLoaded == "" || reason(d.Installed()) != api.ReasonNotLoaded {
		t.Errorf("api/discover before an apply has the source %q and says %q, want files and why nothing is installed", d.Source, d.NotLoaded)
	}
	e.applyWorkspace()
	d = api.Discovery{}
	c.must(api.MethodDiscover, nil, &d)
	if d.Source != api.SourceInstalled || d.NotLoaded != "" || d.Installed() != nil {
		t.Errorf("api/discover after an apply has the source %q and says %q, want installed alone", d.Source, d.NotLoaded)
	}
	found := false
	for _, k := range d.Kinds {
		if k.Names.Kind == "Machine" && len(k.Actions) == len(actionNames) {
			found = true
		}
	}
	if !found {
		t.Errorf("discovery = %+v, want Machine with its actions", d)
	}
	var sc api.Schema
	c.must(api.MethodSchema, api.SchemaParams{APIVersion: machineAPI, Kind: "Machine"}, &sc)
	if sc.Spec["type"] != "object" {
		t.Errorf("schema of Machine = %+v, want its spec schema", sc)
	}
	c.must(api.MethodSchema, api.SchemaParams{APIVersion: kinds.APIVersion, Kind: kinds.Run}, &sc)
	if len(sc.Object) == 0 {
		t.Error("schema of Run is empty")
	}
}

func TestApplyRefusesTheFieldManagersOfTheKernel(t *testing.T) {
	e := newEnv(t)
	e.applyWorkspace()
	c := e.connect("cli")
	for _, fm := range []string{"up1x.yaml", "package/machines", "composition"} {
		err := c.call(api.MethodApply, api.ApplyParams{Objects: []object.Object{machine("m1")}, FieldManager: fm}, &apply.Result{})
		if code(err) != jsonrpc.CodeDenied || reason(err) != api.ReasonFieldManager {
			t.Errorf("api/apply as %s = %v, want Denied %s", fm, err, api.ReasonFieldManager)
		}
	}
	// A kind of the root files is refused too.
	policy := object.Object{APIVersion: kinds.APIVersion, Kind: kinds.Policy, Metadata: object.Meta{Name: "p"}, Spec: map[string]any{"decision": "allow"}}
	if err := c.call(api.MethodApply, api.ApplyParams{Objects: []object.Object{policy}}, &apply.Result{}); code(err) != jsonrpc.CodeDenied {
		t.Errorf("api/apply of a Policy = %v, want Denied", err)
	}
}

func TestApplyConvergesThroughTheExecutor(t *testing.T) {
	e := newEnv(t)
	e.applyWorkspace()
	var res apply.Result
	e.connect("cli").must(api.MethodApply, api.ApplyParams{Objects: []object.Object{machine("m1")}}, &res)
	if len(res.Runs) != 1 {
		t.Fatalf("runs = %v, want one converge", res.Runs)
	}
	c := e.await(res.Runs[0], kinds.PhaseSucceeded)
	if c.Spec.Surface != string(principal.CLI) || c.Spec.Principal != "user:"+e.owner {
		t.Errorf("converge by %s through %s, want the caller through cli", c.Spec.Principal, c.Spec.Surface)
	}
}

func TestRunTakesThePrincipalAndSurfaceOfTheConnection(t *testing.T) {
	e := newEnv(t)
	e.applyWorkspace()
	c := e.connect("tui")
	c.saveMachines("m1")
	target := api.Ref{APIVersion: machineAPI, Kind: "Machine", Name: "m1"}
	var first, again api.RunResult
	c.must(api.MethodRun, api.RunParams{Target: target, Action: "run", IdempotencyKey: "k1"}, &first)
	c.must(api.MethodRun, api.RunParams{Target: target, Action: "run", IdempotencyKey: "k1"}, &again)
	if again.Run.Metadata.Name != first.Run.Metadata.Name || !again.Existing {
		t.Errorf("the same idempotency key gave %s, want %s again", again.Run.Metadata.Name, first.Run.Metadata.Name)
	}
	r := e.await(first.Run.Metadata.Name, kinds.PhaseSucceeded)
	if r.Spec.Surface != string(principal.TUI) || r.Spec.Principal != "user:"+e.owner || r.Spec.CreatedBy != "user:"+e.owner {
		t.Errorf("run spec = %+v, want the principal and surface of the connection", r.Spec)
	}

	// Another principal with the same key gets a Run of its own.
	var other api.RunResult
	e.connect("tui", "CLAUDECODE").must(api.MethodRun, api.RunParams{Target: target, Action: "run", IdempotencyKey: "k1"}, &other)
	if other.Run.Metadata.Name == first.Run.Metadata.Name {
		t.Error("an agent with the same key got the Run of the user")
	}
}

func TestRunRefusesDeleteWithAHintToUp1xDelete(t *testing.T) {
	e := newEnv(t)
	e.applyWorkspace()
	c := e.connect("cli")
	c.saveMachines("m1")
	err := c.call(api.MethodRun, api.RunParams{Target: api.Ref{APIVersion: machineAPI, Kind: "Machine", Name: "m1"}, Action: "remove"}, &api.RunResult{})
	if err == nil || !strings.Contains(err.Error(), "up1x delete") {
		t.Errorf("api/run of the delete action = %v, want a refusal naming up1x delete", err)
	}
}

func TestAnAgentCannotAnswerAnApproval(t *testing.T) {
	e := newEnv(t)
	e.applyWorkspace()
	agent := e.connect("cli", "CLAUDECODE")
	agent.saveMachines("m1")
	var res api.RunResult
	agent.must(api.MethodRun, api.RunParams{Target: api.Ref{APIVersion: machineAPI, Kind: "Machine", Name: "m1"}, Action: "risky"}, &res)
	name := res.Run.Metadata.Name
	e.await(name, kinds.PhaseAwaitingInput)
	var inputs []object.Object
	agent.must(api.MethodGet, api.GetParams{APIVersion: kinds.APIVersion, Kind: kinds.Run, Name: name, Subresource: api.SubInput}, &inputs)
	if len(inputs) != 1 {
		t.Fatalf("inputs = %d, want one approval", len(inputs))
	}
	input := inputs[0].Metadata.Name
	err := agent.call(api.MethodAnswer, api.AnswerParams{Input: input, Value: kinds.AnswerApprove}, &object.Object{})
	if code(err) != jsonrpc.CodeDenied {
		t.Errorf("an agent's answer = %v, want Denied", err)
	}
	if c := e.runOf(name); c.Status.Phase != kinds.PhaseAwaitingInput {
		t.Errorf("phase after the agent's answer = %s, want AwaitingInput", c.Status.Phase)
	}
	// The owner may, and the Run goes on.
	e.connect("cli").must(api.MethodAnswer, api.AnswerParams{Input: input, Value: kinds.AnswerApprove}, &object.Object{})
	e.await(name, kinds.PhaseSucceeded)
}

func TestCancel(t *testing.T) {
	e := newEnv(t)
	e.applyWorkspace()
	c := e.connect("cli")
	c.saveMachines("m1")
	var res api.RunResult
	c.must(api.MethodRun, api.RunParams{Target: api.Ref{APIVersion: machineAPI, Kind: "Machine", Name: "m1"}, Action: "risky"}, &res)
	name := res.Run.Metadata.Name
	e.await(name, kinds.PhaseAwaitingInput)
	var out api.RunResult
	c.must(api.MethodCancel, api.CancelParams{Run: name}, &out)
	if phase := out.Run.Status["phase"]; phase != string(kinds.PhaseCancelled) {
		t.Errorf("phase after cancel = %v, want Cancelled", phase)
	}
	// A Run that has ended is not changed.
	before := e.runOf(name).Record.Object.Metadata.ResourceVersion
	if err := c.call(api.MethodCancel, api.CancelParams{Run: name}, &out); err == nil {
		t.Error("cancel of a Cancelled Run succeeded")
	}
	if after := e.runOf(name).Record.Object.Metadata.ResourceVersion; after != before {
		t.Errorf("resource version %s after a refused cancel, want %s", after, before)
	}
}

func TestCancelOfAPendingRun(t *testing.T) {
	e := newEnv(t)
	e.applyWorkspace()
	c := e.connect("cli")
	c.saveMachines("m1")
	// While nothing is installed the Run stays Pending.
	e.mu.Lock()
	saved := e.installed
	e.installed = nil
	e.mu.Unlock()
	in := saved
	var res api.RunResult
	err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		target, err := tx.Get(t.Context(), object.Key{APIVersion: machineAPI, Kind: "Machine", Namespace: object.DefaultNamespace, Name: "m1"})
		if err != nil {
			return err
		}
		r, err := apply.NewRenderer(t.Context(), tx, in.Catalog, in.Project)
		if err != nil {
			return err
		}
		rendered, err := r.Render(t.Context(), target)
		if err != nil {
			return err
		}
		created, err := run.Create(t.Context(), tx, run.Request{
			Target: target, Render: rendered, Action: "run", Principal: principal.User(e.owner), CreatedBy: "user:" + e.owner,
			Surface: principal.CLI, Direct: true, PolicyDigest: in.Policies.Digest(),
		})
		res.Run = created.Record.Object
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	e.executor.Submit(res.Run.Metadata.Name)
	var out api.RunResult
	c.must(api.MethodCancel, api.CancelParams{Run: res.Run.Metadata.Name}, &out)
	if phase := out.Run.Status["phase"]; phase != string(kinds.PhaseCancelled) {
		t.Errorf("phase after cancelling a Pending Run = %v, want Cancelled", phase)
	}
}

func TestListPagesGiveEveryObjectOnce(t *testing.T) {
	e := newEnv(t)
	e.applyWorkspace()
	c := e.connect("cli")
	var names []string
	for i := range 7 {
		names = append(names, fmt.Sprintf("m%d", i))
	}
	c.saveMachines(names...)
	seen := map[string]int{}
	p := api.ListParams{APIVersion: machineAPI, Kind: "Machine", Limit: 3}
	for pages := 0; ; pages++ {
		if pages > 10 {
			t.Fatal("too many pages")
		}
		var l api.List
		c.must(api.MethodList, p, &l)
		for _, o := range l.Items {
			seen[o.Metadata.Name]++
		}
		if l.Continue == "" {
			break
		}
		p.Continue = l.Continue
	}
	if len(seen) != len(names) {
		t.Errorf("listed %v, want each of %v", seen, names)
	}
	for n, k := range seen {
		if k != 1 {
			t.Errorf("%s listed %d times", n, k)
		}
	}

	var l api.List
	c.must(api.MethodList, api.ListParams{APIVersion: machineAPI, Kind: "Machine", FieldSelector: "metadata.name!=m0,metadata.name!=m1"}, &l)
	if len(l.Items) != 5 {
		t.Errorf("fieldSelector gave %d objects, want 5", len(l.Items))
	}
	if err := c.call(api.MethodList, api.ListParams{APIVersion: machineAPI, Kind: "Machine", FieldSelector: "spec.size=1"}, &l); code(err) != jsonrpc.CodeInvalidParams {
		t.Errorf("a field that cannot be selected = %v, want InvalidParams", err)
	}
}

func TestAListLeavesOutTheObjectsWithALabelAndStartsFromTheLast(t *testing.T) {
	e := newEnv(t)
	e.applyWorkspace()
	c := e.connect("cli")
	var all []object.Object
	for name, labels := range map[string]map[string]string{"m0": nil, "m1": {"part": "a"}, "m2": {"env": "dev"}, "m3": {"env": "dev", "part": "b"}} {
		m := machine(name)
		m.Metadata.Labels = labels
		all = append(all, m)
	}
	c.must(api.MethodApply, api.ApplyParams{Objects: all, SaveOnly: true}, nil)
	for selector, want := range map[string]string{"": "m3 m2 m1 m0", "!part": "m2 m0", "env=dev, !part": "m2", "!part,!env": "m0", "part=a,!part": ""} {
		var l api.List
		c.must(api.MethodList, api.ListParams{APIVersion: machineAPI, Kind: "Machine", LabelSelector: selector, Reverse: true}, &l)
		var got []string
		for _, o := range l.Items {
			got = append(got, o.Metadata.Name)
		}
		if s := strings.Join(got, " "); s != want {
			t.Errorf("the objects that %q selects from the last one = %q, want %q", selector, s, want)
		}
	}
	for _, selector := range []string{"part", "!", "!part=a", "part!=a", "=a", "!=a"} {
		if err := c.call(api.MethodList, api.ListParams{APIVersion: machineAPI, Kind: "Machine", LabelSelector: selector}, nil); code(err) != jsonrpc.CodeInvalidParams {
			t.Errorf("the labelSelector %q = %v, want InvalidParams", selector, err)
		}
	}
}

// A page ends before it outgrows a message, also when no limit is asked for.
func TestAPageOfAListEndsBeforeItOutgrowsAMessage(t *testing.T) {
	e := newEnv(t)
	e.applyWorkspace()
	c := e.connect("cli")
	c.saveMachines("m0", "m1", "m2", "m3")
	// m2 takes more than a page alone.
	for name, size := range map[string]int{"m0": 3 << 20, "m1": 3 << 20, "m2": 9 << 20, "m3": 1} {
		if err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
			m := machine(name)
			rec, err := tx.Get(t.Context(), m.Key())
			if err != nil {
				return err
			}
			rec.Object.Status = map[string]any{"text": strings.Repeat("x", size)}
			_, err = tx.Update(t.Context(), rec, nil)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	var got []string
	p := api.ListParams{APIVersion: machineAPI, Kind: "Machine"}
	for {
		var l api.List
		c.must(api.MethodList, p, &l)
		var names []string
		for _, o := range l.Items {
			names = append(names, o.Metadata.Name)
		}
		got = append(got, strings.Join(names, " "))
		if p.Continue = l.Continue; p.Continue == "" || len(got) > 4 {
			break
		}
	}
	if want := []string{"m0 m1", "m2", "m3"}; !slices.Equal(got, want) {
		t.Errorf("pages = %q, want %q", got, want)
	}
}

func TestWatchFromAnOldResourceVersionReplaysWhatWasMissed(t *testing.T) {
	e := newEnv(t)
	e.applyWorkspace()
	c := e.connect("cli")
	var l api.List
	c.must(api.MethodList, api.ListParams{APIVersion: machineAPI, Kind: "Machine"}, &l)
	from := l.ResourceVersion
	c.saveMachines("m1", "m2")

	w := e.connect("cli")
	go func() {
		_ = w.conn.Call(context.WithoutCancel(t.Context()), api.MethodWatch, api.WatchParams{APIVersion: machineAPI, Kind: "Machine", ResourceVersion: from}, nil)
	}()
	got := map[string]string{}
	deadline := time.After(10 * time.Second)
	for len(got) < 2 {
		select {
		case ev := <-w.events:
			got[ev.Key.Name] = ev.Type
			if ev.Object == nil || ev.Object.Metadata.Name != ev.Key.Name {
				t.Errorf("event %+v lacks its object", ev)
			}
		case <-deadline:
			t.Fatalf("events = %v, want m1 and m2 ADDED", got)
		}
	}
	if got["m1"] != "ADDED" || got["m2"] != "ADDED" {
		t.Errorf("events = %v, want m1 and m2 ADDED", got)
	}

	// A change made now follows.
	var res apply.Result
	c.must(api.MethodDelete, api.DeleteParams{DryRun: true}, &res)
	c.saveMachines("m3")
	select {
	case ev := <-w.events:
		if ev.Key.Name != "m3" || ev.Type != "ADDED" {
			t.Errorf("event = %+v, want m3 ADDED", ev)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no event for m3")
	}
}

func TestTheLogOfALongLineIsReadWhole(t *testing.T) {
	e := newEnv(t)
	e.applyWorkspace()
	c := e.connect("cli")
	c.saveMachines("m1")
	// The kernel writes a line this long before its end, less what a secret may
	// still be cut in: at any byte of a character.
	for _, start := range []string{"", "a", "ab"} {
		line := start + strings.Repeat("€", 30_000)
		var res api.RunResult
		c.must(api.MethodRun, api.RunParams{
			Target: api.Ref{APIVersion: machineAPI, Kind: "Machine", Name: "m1"}, Action: "run",
			Inputs: map[string]any{"do": "secret", "mask": []any{"tok-0123456789"}, "chunks": []any{line, "tok-0123456789 end"}},
		}, &res)
		e.await(res.Run.Metadata.Name, kinds.PhaseSucceeded)
		var logs api.Logs
		c.must(api.MethodGet, api.GetParams{APIVersion: kinds.APIVersion, Kind: kinds.Run, Name: res.Run.Metadata.Name, Subresource: api.SubLogs}, &logs)
		var got strings.Builder
		for _, en := range logs.Entries {
			got.WriteString(en.Data)
		}
		if want := line + "*** end"; got.String() != want || len(logs.Entries) < 2 {
			t.Errorf("log after %q = %d bytes in %d entries, want %d in 2", start, got.Len(), len(logs.Entries), len(want))
		}
	}
}

func TestALogOfManyPagesIsReadWhole(t *testing.T) {
	e := newEnv(t)
	e.applyWorkspace()
	c := e.connect("cli")
	c.saveMachines("m1")
	var res api.RunResult
	c.must(api.MethodRun, api.RunParams{Target: api.Ref{APIVersion: machineAPI, Kind: "Machine", Name: "m1"}, Action: "run"}, &res)
	name := res.Run.Metadata.Name
	uid := e.await(name, kinds.PhaseSucceeded).Record.Object.Metadata.UID
	read := func(after int64) api.Logs {
		t.Helper()
		var logs api.Logs
		c.must(api.MethodGet, api.GetParams{APIVersion: kinds.APIVersion, Kind: kinds.Run, Name: name, Subresource: api.SubLogs, After: after}, &logs)
		return logs
	}

	last := read(0).Next
	// A chunk of the largest escapes, one larger than a page between small
	// ones, and then more than one message can hold.
	chunks := []string{strings.Repeat("\x01", 900<<10), "small\n", strings.Repeat("b", 3<<20), "small again\n"}
	for i := range jsonrpc.MaxMessageSize/(32<<10) + 1 {
		chunks = append(chunks, strings.Repeat(string(rune('a'+i%26)), 32<<10))
	}
	var want strings.Builder
	err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		for _, chunk := range chunks {
			want.WriteString(chunk)
			if _, err := tx.AppendLog(t.Context(), uid, "stdout", []byte(chunk)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var got strings.Builder
	from := last
	last += int64(len(chunks))
	for ended := false; !ended; {
		logs := read(from)
		for _, en := range logs.Entries {
			got.WriteString(en.Data)
		}
		if ended = logs.Ended; ended != (logs.Next == last) || logs.Next <= from {
			t.Fatalf("the page after %d goes to %d of %d, ended %t", from, logs.Next, last, ended)
		}
		from = logs.Next
	}
	if got.String() != want.String() {
		t.Errorf("the pages hold %d bytes, want the %d written", got.Len(), want.Len())
	}
}

func TestGetReadsSubresources(t *testing.T) {
	e := newEnv(t)
	e.applyWorkspace()
	c := e.connect("cli")
	c.saveMachines("m1")
	ref := api.Ref{APIVersion: machineAPI, Kind: "Machine", Name: "m1"}
	var o object.Object
	c.must(api.MethodGet, api.GetParams{Ref: ref}, &o)
	if o.Metadata.Name != "m1" {
		t.Errorf("get = %+v, want m1", o)
	}
	var r api.Rendered
	c.must(api.MethodGet, api.GetParams{Ref: ref, Subresource: api.SubRendered}, &r)
	var res api.RunResult
	c.must(api.MethodRun, api.RunParams{Target: ref, Action: "run"}, &res)
	e.await(res.Run.Metadata.Name, kinds.PhaseSucceeded)
	var runs []object.Object
	c.must(api.MethodGet, api.GetParams{Ref: ref, Subresource: api.SubRuns}, &runs)
	if len(runs) != 1 || runs[0].Metadata.Name != res.Run.Metadata.Name {
		t.Errorf("runs of m1 = %d, want the one Run", len(runs))
	}
	var logs api.Logs
	c.must(api.MethodGet, api.GetParams{APIVersion: kinds.APIVersion, Kind: kinds.Run, Name: res.Run.Metadata.Name, Subresource: api.SubLogs}, &logs)
	if !logs.Ended {
		t.Errorf("logs of a Run that succeeded = %+v, want ended", logs)
	}
	err := c.call(api.MethodGet, api.GetParams{APIVersion: machineAPI, Kind: "Machine", Name: "none"}, &o)
	if code(err) != jsonrpc.CodeNotFound {
		t.Errorf("get of a missing object = %v, want NotFound", err)
	}
}

func TestATraceparentReachesTheRunAndItsAudit(t *testing.T) {
	e := newEnv(t)
	e.applyWorkspace()
	c := e.connect("cli")
	c.saveMachines("m1")
	tp := "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	var res api.RunResult
	ctx := jsonrpc.WithTraceparent(t.Context(), tp)
	if err := c.conn.Call(ctx, api.MethodRun, api.RunParams{Target: api.Ref{APIVersion: machineAPI, Kind: "Machine", Name: "m1"}, Action: "run"}, &res); err != nil {
		t.Fatal(err)
	}
	r := e.await(res.Run.Metadata.Name, kinds.PhaseSucceeded)
	if r.Status.Error != nil {
		t.Logf("error: %+v", *r.Status.Error)
	}
	if r.Spec.Traceparent != tp {
		t.Errorf("traceparent of the Run = %q, want %q", r.Spec.Traceparent, tp)
	}
	var buf strings.Builder
	if err := e.store.ExportAudit(t.Context(), &buf, store.AuditFilter{}); err != nil {
		t.Fatal(err)
	}
	found := strings.Contains(buf.String(), `"traceparent":"`+tp+`"`)
	if !found {
		t.Error("no audit entry of the Run carries the traceparent")
	}
}

// saveSecret stores a Secret named name with keys through api/apply.
func (c *client) saveSecret(name string, keys ...string) {
	c.t.Helper()
	spec := map[string]any{}
	if len(keys) > 0 {
		ks := make([]any, len(keys))
		for i, k := range keys {
			ks[i] = k
		}
		spec["keys"] = ks
	}
	obj := object.Object{APIVersion: kinds.APIVersion, Kind: kinds.Secret, Metadata: object.Meta{Name: name}, Spec: spec}
	c.must(api.MethodApply, api.ApplyParams{Objects: []object.Object{obj}}, &apply.Result{})
}

func TestASecretValueIsWrittenButNeverReadBack(t *testing.T) {
	e := newEnv(t)
	e.applyWorkspace()
	owner := e.connect("cli")
	owner.saveSecret("tg")
	owner.saveSecret("api", "token")
	agent := e.connect("cli", "CLAUDECODE")
	const plain = "hunter2-plain-value"

	var res api.SetSecretValueResult
	agent.must(api.MethodSetSecretValue, api.SetSecretValueParams{Name: "tg", Value: plain}, &res)
	if res.Key != kinds.DefaultSecretKey || res.Secret.Name != "tg" {
		t.Errorf("result %+v, want the key value of Secret tg", res)
	}
	err := owner.call(api.MethodSetSecretValue, api.SetSecretValueParams{Name: "api", Value: plain}, &res)
	if code(err) != jsonrpc.CodeInvalidParams || !strings.Contains(err.Error(), "token") {
		t.Errorf("a value without a key for a Secret with keys: %v, want invalid params naming token", err)
	}
	owner.must(api.MethodSetSecretValue, api.SetSecretValueParams{Name: "api", Key: "token", Value: plain}, &res)

	ref := api.Ref{APIVersion: kinds.APIVersion, Kind: kinds.Secret, Name: "tg"}
	var raw jsontext.Value
	owner.must(api.MethodGet, api.GetParams{Ref: ref}, &raw)
	if strings.Contains(string(raw), plain) {
		t.Errorf("api/get gives the value: %s", raw)
	}
	err = owner.call(api.MethodGet, api.GetParams{Ref: ref, Subresource: api.SubValue}, &raw)
	if code(err) != jsonrpc.CodeInvalidParams {
		t.Errorf("api/get of the value: %v, want invalid params", err)
	}
	owner.must(api.MethodList, api.ListParams{APIVersion: kinds.APIVersion, Kind: kinds.Secret}, &raw)
	if strings.Contains(string(raw), plain) {
		t.Errorf("api/list gives the value: %s", raw)
	}

	var audit bytes.Buffer
	if err := e.store.ExportAudit(t.Context(), &audit, store.AuditFilter{}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(audit.String(), plain) {
		t.Errorf("the audit log holds the value: %s", audit.String())
	}
	var entries []store.AuditEntry
	for line := range strings.Lines(audit.String()) {
		var en store.AuditEntry
		if err := value.Unmarshal([]byte(line), &en); err != nil {
			t.Fatal(err)
		}
		if en.SecretValue != nil {
			entries = append(entries, en)
		}
	}
	if len(entries) != 2 {
		t.Fatalf("audit entries of values %+v, want 2", entries)
	}
	if en := entries[0]; en.Principal != agent.hello.Principal || en.Target.Name != "tg" || en.SecretValue.Key != kinds.DefaultSecretKey || en.Surface != "cli" {
		t.Errorf("audit entry %+v, want the agent writing key value of tg through cli", en)
	}
}

func TestNoOneWritesTheValueOfASecretTheKernelKeeps(t *testing.T) {
	e := newEnv(t)
	e.applyWorkspace()
	owner := e.connect("cli")
	err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Create(t.Context(), store.Record{
			Object: object.Object{
				APIVersion: kinds.APIVersion, Kind: kinds.Secret, Metadata: object.Meta{Name: "widget-w-token"},
				Spec: map[string]any{},
			},
			Owners:     store.Owners{Object: render.FieldManagerKernel},
			DeleteWith: "0193a6f0-7c1e-7a4b-9d2e-5f6a7b8c9d0e",
		}, &store.Author{Principal: "kernel", FieldManager: render.FieldManagerKernel})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	var res api.SetSecretValueResult
	err = owner.call(api.MethodSetSecretValue, api.SetSecretValueParams{Name: "widget-w-token", Value: "forged-value-1"}, &res)
	if code(err) != jsonrpc.CodeDenied || !strings.Contains(err.Error(), "only the kernel writes") {
		t.Errorf("api/setSecretValue of a Secret the kernel keeps: %v, want denied", err)
	}
	if r := reason(err); r != api.ReasonSecretKeptByKernel {
		t.Errorf("reason = %s, want %s", r, api.ReasonSecretKeptByKernel)
	}
}

func TestARetryOfARunThatFailedIsANewRunAndAskingAgainReturnsIt(t *testing.T) {
	e := newEnv(t)
	e.applyWorkspace()
	c := e.connect("cli")
	c.saveMachines("m1")
	var res api.RunResult
	c.must(api.MethodRun, api.RunParams{Target: api.Ref{APIVersion: machineAPI, Kind: "Machine", Name: "m1"}, Action: "risky", Inputs: map[string]any{"do": "fail"}}, &res)
	old := res.Run.Metadata.Name
	e.await(old, kinds.PhaseAwaitingInput)
	err := c.call(api.MethodRun, api.RunParams{RetryOf: old}, &api.RunResult{})
	if je, ok := errors.AsType[*jsonrpc.Error](err); !ok || je.Code != jsonrpc.CodeConflict || je.Reason() != run.ReasonNotRetryable {
		t.Errorf("retry of a Run that has not ended = %v, want -32018 %s", err, run.ReasonNotRetryable)
	}
	var inputs []object.Object
	c.must(api.MethodGet, api.GetParams{APIVersion: kinds.APIVersion, Kind: kinds.Run, Name: old, Subresource: api.SubInput}, &inputs)
	c.must(api.MethodAnswer, api.AnswerParams{Input: inputs[0].Metadata.Name, Value: kinds.AnswerApprove}, &object.Object{})
	e.await(old, kinds.PhaseFailed)

	var first, again api.RunResult
	c.must(api.MethodRun, api.RunParams{RetryOf: old}, &first)
	c.must(api.MethodRun, api.RunParams{RetryOf: old}, &again)
	retry := e.await(first.Run.Metadata.Name, kinds.PhaseAwaitingInput)
	if retry.Spec.RetryOf != old || retry.Spec.Action != "risky" || retry.Spec.Inputs["do"] != "fail" {
		t.Errorf("retry spec = %+v, want the action and inputs of %s with retryOf", retry.Spec, old)
	}
	if again.Run.Metadata.Name != first.Run.Metadata.Name || !again.Existing {
		t.Errorf("the second retry gave %s, want %s again", again.Run.Metadata.Name, first.Run.Metadata.Name)
	}
	target := api.Ref{APIVersion: machineAPI, Kind: "Machine", Name: "m1"}
	for name, p := range map[string]api.RunParams{
		"an action":           {RetryOf: old, Action: "run"},
		"a target":            {RetryOf: old, Target: target},
		"an idempotency key":  {RetryOf: old, IdempotencyKey: "k1"},
		"a dry run":           {RetryOf: old, DryRun: true},
		"inputs":              {RetryOf: old, Inputs: map[string]any{"do": "x"}},
		"fromStart, no retry": {Target: target, Action: "run", FromStart: true},
	} {
		if err := c.call(api.MethodRun, p, &api.RunResult{}); code(err) != jsonrpc.CodeInvalidParams {
			t.Errorf("a retry with %s = %v, want invalid params", name, err)
		}
	}
}

func TestTheRunsThatDeleteTheBuiltInsOfAPackageEndWithoutARestart(t *testing.T) {
	for method, params := range map[string]any{
		api.MethodApplyWorkspace: api.ApplyWorkspaceParams{}, api.MethodUpdateLock: api.UpdateLockParams{},
	} {
		t.Run(method, func(t *testing.T) {
			e := newEnv(t)
			c := e.connect("cli")
			write := func(name, content string) {
				t.Helper()
				p := filepath.Join(e.dir, name)
				if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			write("pkgs/machines/up1x-package.yaml", files()["pkgs/machines/up1x-package.yaml"]+"objects: [{ path: objects/*.yaml, profiles: [local] }]\n")
			write("pkgs/machines/objects/m.yaml", "apiVersion: machines.example.com/v1\nkind: Machine\nmetadata: { name: builtin }\nspec: { size: 1 }\n")
			var res apply.WorkspaceResult
			c.must(api.MethodApplyWorkspace, api.ApplyWorkspaceParams{}, &res)
			if res.NeedsConfirmation != nil {
				digest := res.NeedsConfirmation.Digest
				res = apply.WorkspaceResult{}
				c.must(api.MethodApplyWorkspace, api.ApplyWorkspaceParams{Confirm: digest}, &res)
			}
			if len(res.Runs) != 1 {
				t.Fatalf("runs = %v, want the converge of Machine/builtin", res.Runs)
			}
			e.await(res.Runs[0], kinds.PhaseSucceeded)

			write("up1x.yaml", "up1x: 1\nproject: { name: shop }\n")
			err := c.call(method, params, nil)
			je, ok := errors.AsType[*jsonrpc.Error](err)
			if !ok || je.Reason() != apply.ReasonPackageInUse {
				t.Fatalf("%s = %v, want %s", method, err, apply.ReasonPackageInUse)
			}
			var d apply.InUseDetails
			b, err := jsonv2.Marshal(je.Data.Details)
			if err != nil {
				t.Fatal(err)
			}
			if err := jsonv2.Unmarshal(b, &d); err != nil || len(d.Runs) != 1 {
				t.Fatalf("details = %s, %v; want one Run", b, err)
			}
			e.await(d.Runs[0], kinds.PhaseSucceeded)
			key := object.Key{APIVersion: machineAPI, Kind: "Machine", Namespace: object.DefaultNamespace, Name: "builtin"}
			for deadline := time.Now().Add(time.Minute); ; time.Sleep(5 * time.Millisecond) {
				if _, err := e.store.Get(t.Context(), key); errors.Is(err, store.ErrNotFound) {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("Machine/builtin is still there after the Run that deletes it")
				}
			}
			c.must(method, params, &apply.WorkspaceResult{})
			if _, err := e.store.Get(t.Context(), object.Key{APIVersion: kinds.APIVersion, Kind: kinds.Package, Namespace: object.DefaultNamespace, Name: "machines"}); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("Package machines after the second call: %v, want it gone", err)
			}
		})
	}
}

func TestAKernelThatIsStoppingTakesNoCallThatAsksForRuns(t *testing.T) {
	e := newEnv(t)
	c := e.connect("cli")
	e.executor.Drain()
	asks := []string{
		api.MethodApply, api.MethodApplyWorkspace, api.MethodRevert, api.MethodUpdateLock, api.MethodDelete, api.MethodAdopt, api.MethodRun,
	}
	for method := range api.Rights() {
		if method == api.MethodWatch {
			continue // It is answered, until the client leaves.
		}
		err := c.call(method, map[string]any{}, nil)
		je, _ := errors.AsType[*jsonrpc.Error](err)
		refused := je != nil && je.Reason() == api.ReasonStopping
		if refused != slices.Contains(asks, method) || (refused && !je.Data.Retryable) {
			t.Errorf("%s = %v, refused as the kernel is stopping: %t, want %t", method, err, refused, !refused)
		}
	}
}

func TestAnAnswerIsLeftToTheNextKernelOnceNothingWouldRunItsRun(t *testing.T) {
	e := newEnv(t)
	e.applyWorkspace()
	c := e.connect("cli")
	runs := make([]string, 5)
	for i := range runs {
		m := fmt.Sprintf("m%d", i)
		c.saveMachines(m)
		var res api.RunResult
		c.must(api.MethodRun, api.RunParams{
			Target: api.Ref{APIVersion: machineAPI, Kind: "Machine", Name: m}, Action: "apply",
			Inputs: map[string]any{"do": "ask", "input": map[string]any{"type": "text", "prompt": "which?"}},
		}, &res)
		runs[i] = res.Run.Metadata.Name
		e.await(runs[i], kinds.PhaseAwaitingInput)
	}
	// The answers come one after the other as the Executor ends, the last one for
	// sure after that.
	e.executor.Drain()
	for i, name := range runs {
		var in []object.Object
		c.must(api.MethodGet, api.GetParams{APIVersion: kinds.APIVersion, Kind: kinds.Run, Name: name, Subresource: api.SubInput}, &in)
		last := i == len(runs)-1
		if last {
			time.Sleep(300 * time.Millisecond)
		}
		err := c.call(api.MethodAnswer, api.AnswerParams{Input: in[0].Metadata.Name, Value: "this"}, nil)
		je, _ := errors.AsType[*jsonrpc.Error](err)
		switch {
		case je != nil && je.Reason() == api.ReasonStopping && je.Data.Retryable:
			e.await(name, kinds.PhaseAwaitingInput)
		case err != nil || last:
			t.Fatalf("answer %d = %v, want it taken, or refused as the kernel stops", i, err)
		default:
			e.await(name, kinds.PhaseSucceeded)
		}
	}
}
