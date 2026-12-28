package daemon_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/storeloc"
	"github.com/up1x/up1x/kernel/userconfig"
)

const entry = "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/dev]\n"

// files are a workspace with a Package dev whose plugin owns Host, and
// which creates the built-in Host local, so an apply makes a converge Run.
var files = map[string]string{
	"up1x.yaml": entry,
	"pkgs/dev/up1x-package.yaml": "package: { name: dev, version: 1.0.0 }\n" +
		"plugin: { type: exec, entry: bin/plugin, protocol: \"1\", roles: { kinds: [Host], actions: true } }\n" +
		"definitions: [\"defs/*.yaml\"]\n" +
		"objects: [{ path: objects/*.yaml, profiles: [local] }]\n",
	"pkgs/dev/objects/local.yaml": "apiVersion: dev.example.com/v1\nkind: Host\nmetadata: { name: local }\nspec: { image: local }\n",
	"pkgs/dev/defs/host.yaml": `apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: hosts.dev.example.com }
spec:
  group: dev.example.com
  names: { kind: Host, plural: hosts, singular: host }
  owner: { plugin: dev }
  lifecycle: { converge: deploy, delete: remove }
  versions:
    - name: v1
      served: true
      storage: true
      schema:
        spec: { type: object, properties: { image: { type: string } } }
  actions:
    - name: deploy
      traits: { effect: write, reversibility: reversible, idempotent: true, dryRun: true, privilege: user }
    - name: remove
      traits: { effect: write, reversibility: irreversible, idempotent: true, privilege: user }
`,
}

// ws is a workspace in a temporary home folder, with its own state,
// configuration and runtime folders.
type ws struct {
	t   *testing.T
	dir string
	loc *storeloc.Location
}

func newWS(t *testing.T) *ws {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("UP1X_HOME", filepath.Join(home, "up1x"))
	t.Setenv("XDG_RUNTIME_DIR", "")
	t.Setenv("SHELL", "")
	w := &ws{t: t, dir: filepath.Join(home, "shop")}
	for name, content := range files {
		w.write(name, content)
	}
	program := kerneltest.TestPlugin(t, testPlugin, map[string]any{"kinds": []string{"Host"}, "actions": []string{"deploy", "remove"}})
	w.copy(program, "pkgs/dev/bin/plugin")
	w.copy(program+".json", "pkgs/dev/bin/plugin.json")
	if w.loc, err = storeloc.Find(w.dir); err != nil {
		t.Fatal(err)
	}
	return w
}

func (w *ws) write(name, content string) {
	w.t.Helper()
	p := filepath.Join(w.dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		w.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o700); err != nil {
		w.t.Fatal(err)
	}
}

func (w *ws) copy(from, to string) {
	w.t.Helper()
	data, err := os.ReadFile(from)
	if err != nil {
		w.t.Fatal(err)
	}
	w.write(to, string(data))
}

// withStore opens the store while no kernel runs.
func (w *ws) withStore(fn func(s *store.Store)) {
	w.t.Helper()
	s, err := store.Open(w.t.Context(), w.loc.Database(), store.Options{Workspace: w.loc.Workspace})
	if err != nil {
		w.t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	fn(s)
}

// apply trusts and applies the workspace while no kernel runs, as a
// previous kernel would have, and returns the Runs the apply made.
func (w *ws) apply() []string {
	w.t.Helper()
	cfg, err := userconfig.Dir()
	if err != nil {
		w.t.Fatal(err)
	}
	folder, err := userconfig.Open(cfg)
	if err != nil {
		w.t.Fatal(err)
	}
	name, err := principal.Owner(false)
	if err != nil {
		w.t.Fatal(err)
	}
	owner := principal.User(name)
	var runs []string
	w.withStore(func(s *store.Store) {
		aw := &apply.Workspace{Store: s, Config: folder, Dir: w.loc.Workspace}
		if _, err := aw.Trust(w.t.Context(), apply.TrustRequest{Principal: owner}); err != nil {
			w.t.Fatal(err)
		}
		res, err := aw.Apply(w.t.Context(), apply.WorkspaceRequest{Principal: owner, Owner: owner, Surface: principal.CLI})
		if err != nil {
			w.t.Fatal(err)
		}
		runs = res.Runs
	})
	if len(runs) == 0 {
		w.t.Fatal("the apply made no Run")
	}
	return runs
}

// kernel is a kernel running in the test process.
type kernel struct {
	done chan error
}

func (w *ws) start(opts daemon.Options) *kernel {
	w.t.Helper()
	return w.startIn(context.Background(), opts)
}

// startIn is start of a kernel that the end of ctx asks to stop.
func (w *ws) startIn(ctx context.Context, opts daemon.Options) *kernel {
	w.t.Helper()
	opts.Dir, opts.Entry = w.dir, "up1x.yaml"
	if opts.Version == "" {
		opts.Version = "1.0.0"
	}
	opts.Program = kerneltest.Self()
	if opts.Tick == 0 {
		opts.Tick = 10 * time.Millisecond
	}
	k := &kernel{done: make(chan error, 1)}
	ctx, cancel := context.WithCancel(ctx)
	go func() { k.done <- daemon.Run(ctx, opts) }()
	w.t.Cleanup(func() {
		cancel()
		select {
		case err := <-k.done:
			if err != nil && !errors.Is(err, daemon.ErrReplaced) {
				w.t.Errorf("kernel: %v", err)
			}
		case <-time.After(30 * time.Second):
			w.t.Error("the kernel did not stop")
		}
	})
	w.await("the kernel to listen", func() bool {
		c, err := w.connect(opts.Version)
		if err != nil {
			return false
		}
		_ = c.Close()
		return true
	})
	return k
}

// connect connects to the running kernel as a client of version, which
// never starts one: its program does not exist. It looks for the discovery
// file, as daemon.Held takes the lock for a moment, and a kernel that starts
// just then finds the store held.
func (w *ws) connect(version string) (*daemon.Client, error) {
	_, runs, err := daemon.ReadInfo(w.loc.Dir)
	if err != nil || !runs {
		return nil, errors.New("no kernel runs")
	}
	return daemon.Connect(w.t.Context(), w.loc, daemon.ConnectOptions{Version: version, Program: "/nonexistent"})
}

func (w *ws) await(what string, ok func() bool) {
	w.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			w.t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (k *kernel) stopped(t *testing.T) error {
	t.Helper()
	select {
	case err := <-k.done:
		k.done <- err
		return err
	case <-time.After(30 * time.Second):
		t.Fatal("the kernel did not stop")
		return nil
	}
}

// runOf reads the Run named name from the store, which a running kernel
// may share.
func (w *ws) runOf(name string) run.Created {
	w.t.Helper()
	var c run.Created
	w.withStore(func(s *store.Store) {
		if err := s.Tx(w.t.Context(), func(tx *store.Tx) error {
			var err error
			c, err = run.Get(w.t.Context(), tx, name)
			return err
		}); err != nil {
			w.t.Fatal(err)
		}
	})
	return c
}

func hasCondition(c run.Created, typ string) bool {
	return slices.ContainsFunc(c.Status.Conditions, func(m any) bool { return m.(map[string]any)["type"] == typ })
}

func TestASecondKernelLeavesTheStoreAlone(t *testing.T) {
	w := newWS(t)
	w.start(daemon.Options{})
	before, _, err := daemon.ReadInfo(w.loc.Dir)
	if err != nil {
		t.Fatal(err)
	}
	err = daemon.Run(t.Context(), daemon.Options{Dir: w.dir, Entry: "up1x.yaml", Version: "1.0.0", Program: kerneltest.Self()})
	if !errors.Is(err, daemon.ErrRunning) {
		t.Fatalf("second kernel = %v, want ErrRunning", err)
	}
	after, _, err := daemon.ReadInfo(w.loc.Dir)
	if err != nil || after != before {
		t.Errorf("discovery file after the second kernel = %+v, %v; want %+v", after, err, before)
	}
	if c, err := w.connect("1.0.0"); err != nil {
		t.Errorf("the first kernel no longer answers: %v", err)
	} else {
		_ = c.Close()
	}
}

func TestAClientFindsTheKernelThroughTheStore(t *testing.T) {
	w := newWS(t)
	runtime := t.TempDir()
	if len(runtime) > 60 {
		runtime = shortDir(t)
	}
	t.Setenv("XDG_RUNTIME_DIR", runtime)
	w.start(daemon.Options{Version: "1.2.3"})
	in, ok, err := daemon.ReadInfo(w.loc.Dir)
	if err != nil || !ok {
		t.Fatalf("ReadInfo = %v, %v", ok, err)
	}
	if in.PID != os.Getpid() || in.Version != "1.2.3" || !strings.HasPrefix(in.Socket, filepath.Join(runtime, "up1x")+"/") {
		t.Errorf("kernel.json = %+v, want this PID, version 1.2.3 and a socket under %s", in, runtime)
	}
	// A client with another runtime folder finds the same kernel.
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	c, err := w.connect("1.2.3")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if c.Status.Workspace != w.loc.Workspace || c.Status.Version != "1.2.3" {
		t.Errorf("status = %+v, want the kernel of %s", c.Status, w.loc.Workspace)
	}
}

// shortDir returns a new folder with a short path, for a socket.
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "u")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func TestAClientNeverDialsASocketOthersCouldPlace(t *testing.T) {
	w := newWS(t)
	open := shortDir(t)
	if err := os.Chmod(open, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, sock := range []string{filepath.Join(open, "k.sock"), "relative.sock", filepath.Join(shortDir(t), "missing.sock")} {
		if err := daemon.WriteInfo(w.loc.Dir, daemon.Info{Socket: sock, PID: 1, Version: "1.0.0"}); err != nil {
			t.Fatal(err)
		}
		_, err := daemon.Connect(t.Context(), w.loc, daemon.ConnectOptions{Version: "1.0.0", Program: "/nonexistent"})
		if err == nil {
			t.Errorf("Connect with the socket %s succeeded, want a refusal", sock)
		}
	}
}

func TestASocketFolderOthersCanReachIsRefused(t *testing.T) {
	runtime := shortDir(t)
	t.Setenv("XDG_RUNTIME_DIR", runtime)
	dir := filepath.Join(runtime, "up1x")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := daemon.SocketPath("0190a5b2-7c3e-7d4f-8a1b-2c3d4e5f6a7b"); err == nil || !strings.Contains(err.Error(), "open to other users") {
		t.Errorf("SocketPath with a folder of mode 0755 = %v, want a refusal", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	defer daemon.SetOwner(func(p string) int64 {
		if p == dir {
			return int64(os.Getuid()) + 1
		}
		return int64(os.Getuid())
	})()
	if _, err := daemon.SocketPath("0190a5b2-7c3e-7d4f-8a1b-2c3d4e5f6a7b"); err == nil || !strings.Contains(err.Error(), "another user") {
		t.Errorf("SocketPath with a folder of another user = %v, want a refusal", err)
	}
}

func TestTheSocketPathStaysShort(t *testing.T) {
	t.Run("long runtime folders", func(t *testing.T) {
		t.Setenv("XDG_RUNTIME_DIR", "/"+strings.Repeat("r", 150))
		t.Setenv("TMPDIR", "/"+strings.Repeat("t", 150))
		p, err := daemon.SocketPath("0190a5b2-7c3e-7d4f-8a1b-2c3d4e5f6a7b")
		if err != nil {
			t.Fatal(err)
		}
		if len(p) >= 104 || !strings.HasPrefix(p, "/tmp/up1x-") {
			t.Errorf("SocketPath = %s (%d bytes), want a path under /tmp shorter than 104 bytes", p, len(p))
		}
	})
	t.Run("long workspace path", testLongWorkspacePath)
}

// testLongWorkspacePath shows that the path of the workspace plays no part
// in the path of the socket.
func testLongWorkspacePath(t *testing.T) {
	w := newWS(t)
	long := filepath.Join(w.dir, strings.Repeat("a", 100), strings.Repeat("b", 100))
	if err := os.MkdirAll(long, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(long, "up1x.yaml"), []byte("up1x: 1\nproject: { name: deep }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	w.dir = long
	var err2 error
	if w.loc, err2 = storeloc.Find(long); err2 != nil {
		t.Fatal(err2)
	}
	w.start(daemon.Options{})
	in, _, err := daemon.ReadInfo(w.loc.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(in.Socket) >= 104 {
		t.Errorf("socket %s is %d bytes, want fewer than 104", in.Socket, len(in.Socket))
	}
}

func TestAnIdleKernelStops(t *testing.T) {
	w := newWS(t)
	k := w.start(daemon.Options{Idle: 500 * time.Millisecond})
	// A connected client keeps the kernel alive.
	c, err := w.connect("1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	select {
	case err := <-k.done:
		t.Fatalf("the kernel stopped while a client was connected: %v", err)
	default:
	}
	_ = c.Close()
	if err := k.stopped(t); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := daemon.ReadInfo(w.loc.Dir); ok {
		t.Error("kernel.json is left after the kernel stopped")
	}
}

func TestAKernelAskedToStopDoesNotWaitForItsNextLook(t *testing.T) {
	w := newWS(t)
	k := w.start(daemon.Options{Tick: time.Hour})
	c, err := w.connect("1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Call(t.Context(), daemon.MethodShutdown, nil, nil); err != nil {
		t.Fatalf("shutdown = %v, want an answer before the kernel stops", err)
	}
	_ = c.Close()
	if err := k.stopped(t); err != nil {
		t.Fatal(err)
	}
}

func TestARestartedKernelRunsWhatThePreviousOneLeft(t *testing.T) {
	w := newWS(t)
	runs := w.apply()
	w.start(daemon.Options{})
	for _, name := range runs {
		w.await("run "+name+" to succeed", func() bool { return w.runOf(name).Status.Phase == kinds.PhaseSucceeded })
	}
}

func TestARestartedKernelNeverUsesFilesNotApplied(t *testing.T) {
	for name, change := range map[string]func(w *ws){
		"a new Policy": func(w *ws) {
			w.write("up1x.yaml", entry+"policies:\n  - { name: allow-all, kind: Host, approve: none }\n")
		},
		"a new plugin program": func(w *ws) { w.write("pkgs/dev/bin/plugin", "#!/bin/sh\nexit 1\n") },
	} {
		t.Run(name, func(t *testing.T) {
			w := newWS(t)
			runs := w.apply()
			change(w)
			k := w.start(daemon.Options{Idle: 300 * time.Millisecond})
			c, err := w.connect("1.0.0")
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(c.Status.NotLoaded, "up1x apply") {
				t.Errorf("status = %+v, want why nothing is installed", c.Status)
			}
			_ = c.Close()
			for _, name := range runs {
				w.await("run "+name+" to wait for an apply", func() bool {
					return hasCondition(w.runOf(name), run.ConditionWorkspaceNotLoaded)
				})
				if c := w.runOf(name); c.Status.Phase != kinds.PhasePending {
					t.Errorf("run %s is %s, want Pending", name, c.Status.Phase)
				}
			}
			// The Runs wait for the user, so the kernel stops when idle.
			if err := k.stopped(t); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestAClientOfAnotherVersionReplacesTheKernel(t *testing.T) {
	w := newWS(t)
	old := w.start(daemon.Options{Version: "1.0.0"})
	t.Setenv(versionEnv, "2.0.0")
	c, err := daemon.Connect(t.Context(), w.loc, daemon.ConnectOptions{
		Version: "2.0.0", Program: kerneltest.Self(), Entry: "up1x.yaml", Allow: []string{versionEnv},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = c.Call(context.Background(), daemon.MethodShutdown, nil, nil)
		_ = c.Close()
		w.await("the new kernel to stop", func() bool {
			held, _ := daemon.Held(w.loc.Dir)
			return !held
		})
	})
	if err := old.stopped(t); !errors.Is(err, daemon.ErrReplaced) {
		t.Fatalf("the old kernel = %v, want that it stopped for another version", err)
	}
	if c.Status.Version != "2.0.0" || c.Status.PID == os.Getpid() {
		t.Errorf("status = %+v, want a new kernel of version 2.0.0", c.Status)
	}
}

func TestAClientThatTakesAnyVersionLeavesTheKernelToOthers(t *testing.T) {
	w := newWS(t)
	w.start(daemon.Options{Version: "2.0.0"})
	other, err := w.connect("2.0.0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close() }()
	c, err := daemon.Connect(t.Context(), w.loc, daemon.ConnectOptions{Version: "1.0.0", Program: "/nonexistent", AnyVersion: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if c.Status.Version != "2.0.0" {
		t.Errorf("the kernel is of version %s, want that which runs, 2.0.0", c.Status.Version)
	}
	if err := other.Call(t.Context(), daemon.MethodStatus, nil, nil); err != nil {
		t.Errorf("a call of the client that started it = %v", err)
	}
}

func TestTheKernelEnvironmentKeepsOnlyWhatIsAllowed(t *testing.T) {
	env := daemon.KernelEnv([]string{
		"HOME=/home/u", "PATH=/bin", "UP1X_HOME=/u", "XDG_CONFIG_HOME=/c", "AWS_SECRET_ACCESS_KEY=x", "EDITOR=vi", "GOPATH=/go",
	}, []string{"GOPATH"})
	want := []string{"HOME=/home/u", "PATH=/bin", "UP1X_HOME=/u", "XDG_CONFIG_HOME=/c", "GOPATH=/go"}
	if !slices.Equal(env, want) {
		t.Errorf("KernelEnv = %v, want %v", env, want)
	}
}

func TestTheLoginShellGivesThePath(t *testing.T) {
	dir := t.TempDir()
	shell := kerneltest.Script(t, dir, "sh", "#!/bin/sh\necho 'message of the day'\nprintf %s /login/bin:/usr/bin\n")
	t.Setenv("SHELL", shell)
	if p, ok := daemon.LoginPath(t.Context()); !ok || p != "/login/bin:/usr/bin" {
		t.Errorf("LoginPath = %q, %v; want /login/bin:/usr/bin", p, ok)
	}
	kerneltest.Script(t, dir, "sh", "#!/bin/sh\nexit 1\n")
	if _, ok := daemon.LoginPath(t.Context()); ok {
		t.Error("LoginPath of a failing shell is ok")
	}
}

func TestAKernelReconcilesTheObjectsOfAControllerOnceAtStartAndStillStopsWhenIdle(t *testing.T) {
	w := newWS(t)
	log := filepath.Join(t.TempDir(), "reconciles.jsonl")
	w.write("pkgs/dev/up1x-package.yaml", strings.Replace(files["pkgs/dev/up1x-package.yaml"],
		"roles: { kinds: [Host], actions: true }", "roles: { kinds: [Host], actions: true, controllers: [Host] }", 1))
	cfg, err := json.Marshal(map[string]any{"kinds": []string{"Host"}, "actions": []string{"deploy", "remove"}, "controllers": []string{"Host"}, "reconcileLog": log})
	if err != nil {
		t.Fatal(err)
	}
	w.write("pkgs/dev/bin/plugin.json", string(cfg))
	reconciles := func() int {
		data, _ := os.ReadFile(log)
		return strings.Count(string(data), `"name":"local"`)
	}
	runs := w.apply()
	k := w.start(daemon.Options{Idle: 300 * time.Millisecond})
	w.await("the first reconcile", func() bool { return reconciles() > 0 })
	// The controller holds its instance, but not the kernel.
	if err := k.stopped(t); err != nil {
		t.Fatal(err)
	}
	for _, name := range runs {
		if c := w.runOf(name); c.Status.Phase != kinds.PhaseSucceeded {
			t.Fatalf("run %s is %s, want Succeeded", name, c.Status.Phase)
		}
	}
	before := reconciles()
	k = w.start(daemon.Options{Idle: time.Second})
	if err := k.stopped(t); err != nil {
		t.Fatal(err)
	}
	if got := reconciles() - before; got != 1 {
		t.Errorf("the kernel that started again reconciled local %d times, want once", got)
	}
}

func TestAPluginOfThePreviousKernelIsGoneBeforeAClientIsServed(t *testing.T) {
	w := newWS(t)
	w.apply()
	w.write("bin/left", "#!/bin/sh\nsleep 600\n")
	l := plugin.NewLauncher(plugin.LauncherOptions{Wrapper: kerneltest.Self(), StateDir: t.TempDir()})
	proc, err := l.Start(t.Context(), plugin.Program{Plugin: "dev", Path: filepath.Join(w.dir, "bin/left")})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = proc.Stderr.Close() }()
	w.withStore(func(s *store.Store) {
		if err := s.Tx(t.Context(), func(tx *store.Tx) error {
			return tx.RecordProcess(t.Context(), store.Process{PID: proc.PID, Start: proc.Start, Plugin: "dev", Started: time.Now()})
		}); err != nil {
			t.Fatal(err)
		}
	})
	w.start(daemon.Options{})
	select {
	case <-proc.Done():
	default:
		t.Error("the plugin of the previous kernel still runs once a client connects")
	}
}

func TestAKernelStopsThoughItsPluginDoesNotRead(t *testing.T) {
	for name, signal := range map[string]bool{"asked to": false, "by a signal, during an invoke": true} {
		t.Run(name, func(t *testing.T) {
			w := newWS(t)
			// The object alone is more than a pipe holds.
			w.write("up1x.yaml", entry+"---\napiVersion: dev.example.com/v1\nkind: Host\nmetadata: { name: web }\nspec: { image: "+strings.Repeat("x", 200<<10)+" }\n")
			w.write("pkgs/dev/up1x-package.yaml", strings.Replace(files["pkgs/dev/up1x-package.yaml"],
				"roles: { kinds: [Host], actions: true }", "roles: { kinds: [Host], actions: true, controllers: [Host] }", 1))
			// It ends the handshake, and stops within the message after it.
			stuck := filepath.Join(t.TempDir(), "stuck")
			w.write("pkgs/dev/bin/plugin", "#!/bin/sh\nread -r _\n"+
				`echo '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"1","roles":{"kinds":["Host"],"actions":true,"controllers":["Host"]},"plugin":{"name":"dev","version":"1.0.0"}}}'`+
				"\nread -r _\nhead -c 1 > /dev/null\necho $$ > "+stuck+"\nsleep 600\n")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			k := w.startIn(ctx, daemon.Options{ShutdownGrace: 300 * time.Millisecond})
			if err := w.call(api.MethodTrust, api.TrustParams{}, nil); err != nil {
				t.Fatal(err)
			}
			if err := w.call(api.MethodApplyWorkspace, api.ApplyWorkspaceParams{SaveOnly: true}, nil); err != nil {
				t.Fatal(err)
			}
			pid := 0
			w.await("the plugin to stop reading", func() bool {
				data, _ := os.ReadFile(stuck)
				pid, _ = strconv.Atoi(strings.TrimSpace(string(data)))
				return pid != 0
			})
			if signal {
				var res api.RunResult
				if err := w.call(api.MethodRun, api.RunParams{Target: api.Ref{APIVersion: "dev.example.com/v1", Kind: "Host", Name: "web"}, Action: "deploy"}, &res); err != nil {
					t.Fatal(err)
				}
				w.await("the Run to start", func() bool { return w.runOf(res.Run.Metadata.Name).Status.StartedAt != "" })
				cancel()
			} else if err := w.call(daemon.MethodShutdown, nil, nil); err != nil {
				t.Fatal(err)
			}
			if err := k.stopped(t); err != nil {
				t.Fatal(err)
			}
			if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
				t.Errorf("the plugin %d is still there: %v", pid, err)
			}
		})
	}
}

func TestTheKernelReportsAnInstalledToolWhoseVersionDoesNotMatch(t *testing.T) {
	w := newWS(t)
	bin := t.TempDir()
	kerneltest.Script(t, bin, "oldtool", "#!/bin/sh\necho 'oldtool 1.0.0'\n")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	w.write("pkgs/dev/up1x-package.yaml", files["pkgs/dev/up1x-package.yaml"]+"tools: [oldtool@>=2]\n")
	w.apply()
	w.start(daemon.Options{})
	c, err := w.connect("1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	var got daemon.ToolProblems
	if err := c.Call(t.Context(), daemon.MethodToolProblems, nil, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Problems) != 1 || !strings.Contains(got.Problems[0], "Package dev: tool oldtool@>=2") || !strings.Contains(got.Problems[0], "version 1.0.0, which does not match") {
		t.Errorf("problems = %q, want the version of oldtool", got.Problems)
	}
}

func TestAKernelTakesAFileThatIsFixedOnceItIsAskedForWork(t *testing.T) {
	w := newWS(t)
	// The kind is known without served and storage too.
	w.write("pkgs/dev/defs/host.yaml", strings.Replace(files["pkgs/dev/defs/host.yaml"], "      served: true\n      storage: true\n", "", 1))
	w.apply()
	w.write("up1x.yaml", entry+"  : [\n")
	w.start(daemon.Options{})
	var d api.Discovery
	if err := w.call(api.MethodDiscover, nil, &d); err != nil || !strings.Contains(d.NotLoaded, "up1x.yaml:4") {
		t.Fatalf("discover = %q, %v; want why the file does not load", d.NotLoaded, err)
	}
	i := slices.IndexFunc(d.Kinds, func(k api.KindInfo) bool { return k.Names.Kind == "Host" })
	if i < 0 {
		t.Fatalf("kinds = %+v, want those of the latest apply too", d.Kinds)
	}
	stored := d.Kinds[i]
	w.write("up1x.yaml", entry)
	d = api.Discovery{}
	if err := w.call(api.MethodDiscover, nil, &d); err != nil || d.NotLoaded != "" {
		t.Fatalf("discover once the file is fixed = %q, %v; want it loaded", d.NotLoaded, err)
	}
	if i = slices.IndexFunc(d.Kinds, func(k api.KindInfo) bool { return k.Names.Kind == "Host" }); i < 0 || !reflect.DeepEqual(d.Kinds[i], stored) {
		t.Errorf("Host as installed = %+v, as stored %+v; want them the same", d.Kinds, stored)
	}
}
