package plugin_test

import (
	"bufio"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/files"
	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/value"
)

// clock is a clock the test moves.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *clock { return &clock{t: time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)} }

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// env is a Manager for one test plugin named "widgets", with a Store that
// holds its Package and Plugin.
type env struct {
	t     *testing.T
	clock *clock
	store *store.Store
	m     *plugin.Manager
	spec  plugin.Spec

	mu   sync.Mutex
	lost []*plugin.Instance
}

type envOptions struct {
	config  map[string]any
	roles   kinds.Roles
	perms   []string
	host    plugin.HostEnv
	runAs   string
	manager func(*plugin.ManagerOptions)
}

func newEnv(t *testing.T, o envOptions) *env {
	t.Helper()
	if o.roles.Kinds == nil {
		o.roles = kinds.Roles{Kinds: []string{"Widget"}, Actions: true}
	}
	e := &env{t: t, clock: newClock(), store: kerneltest.Store(t, store.Options{})}
	e.spec = plugin.Spec{
		Name:        "widgets",
		Program:     kerneltest.TestPlugin(t, testPlugin, o.config),
		Roles:       o.roles,
		Permissions: o.perms,
	}
	e.putPlugin()
	opts := plugin.ManagerOptions{
		Launcher: plugin.NewLauncher(plugin.LauncherOptions{
			Wrapper: kerneltest.Self(), StateDir: t.TempDir(), Host: o.host, RunAs: o.runAs,
		}),
		Store:   e.store,
		Kernel:  "0.1.0",
		Project: "p",
		Lookup: func(name string) (plugin.Spec, bool) {
			return e.spec, name == e.spec.Name
		},
		Lost: func(i *plugin.Instance) {
			e.mu.Lock()
			e.lost = append(e.lost, i)
			e.mu.Unlock()
		},
		Now:           e.clock.Now,
		ShutdownGrace: 2 * time.Second,
		HealthTimeout: 200 * time.Millisecond,
	}
	if o.manager != nil {
		o.manager(&opts)
	}
	e.m = plugin.NewManager(opts)
	t.Cleanup(func() { e.m.Stop(context.Background()) })
	return e
}

func (e *env) putPlugin() {
	ctx := e.t.Context()
	by := &store.Author{Principal: "user:test", FieldManager: "test"}
	err := e.store.Tx(ctx, func(tx *store.Tx) error {
		pkg, err := tx.Create(ctx, store.Record{Object: object.Object{
			APIVersion: kinds.APIVersion, Kind: kinds.Package,
			Metadata: object.Meta{Name: "widgets"},
			Spec:     map[string]any{"version": "0.1.0"},
		}}, by)
		if err != nil {
			return err
		}
		_, err = plugin.Put(ctx, tx, pkg.Object, kinds.PluginSpec{Package: "widgets", Version: "0.1.0", Entry: "testplugin"}, by, e.clock.Now())
		return err
	})
	if err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) status() kinds.PluginStatus {
	e.t.Helper()
	rec, err := e.store.Get(e.t.Context(), plugin.Key("widgets"))
	if err != nil {
		e.t.Fatal(err)
	}
	var st kinds.PluginStatus
	if err := value.UnmarshalValue(value.Clone(rec.Object.Status), &st); err != nil {
		e.t.Fatal(err)
	}
	return st
}

func (e *env) get() *plugin.Instance {
	e.t.Helper()
	i, err := e.m.Get(e.t.Context(), "widgets")
	if err != nil {
		e.t.Fatal(err)
	}
	return i
}

func (e *env) lostCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.lost)
}

// awaitLost waits until the Manager told of n lost instances, which it does right
// after they are gone.
func (e *env) awaitLost(n int) {
	e.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); e.lostCount() != n; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			e.t.Fatalf("lost = %d, want %d", e.lostCount(), n)
		}
	}
}

func condition(st kinds.PluginStatus, typ string) object.ConditionStatus {
	for _, c := range st.Conditions {
		if c.Type == typ {
			return c.Status
		}
	}
	return ""
}

// invoke runs the action "run" of the test plugin with inputs.
func invoke(ctx context.Context, i *plugin.Instance, inputs map[string]any) (plugin.InvokeResult, error) {
	var res plugin.InvokeResult
	err := i.Call(ctx, plugin.MethodInvoke, plugin.InvokeParams{
		RunToken: "token-of-the-run-under-test", Run: "r1", Action: "run", Attempt: 1,
		IdempotencyKey: "run/r1", FencingToken: 1, FencingScope: "scope",
		Deadline: time.Now().Add(time.Minute).UTC().Format(time.RFC3339),
		Object:   object.Object{APIVersion: "test.up1x.dev/v1alpha1", Kind: "Widget", Metadata: object.Meta{Name: "w"}},
		Traits:   kinds.Traits{Effect: kinds.EffectWrite},
		Inputs:   inputs,
	}, &res)
	return res, err
}

func waitGone(t *testing.T, i *plugin.Instance) {
	t.Helper()
	select {
	case <-i.Gone():
	case <-time.After(10 * time.Second):
		t.Fatal("instance did not stop")
	}
}

func TestInstanceStartsAndIsReady(t *testing.T) {
	t.Parallel()
	e := newEnv(t, envOptions{})
	i := e.get()
	if again := e.get(); again != i {
		t.Error("a second Get started another instance")
	}
	st := e.status()
	if condition(st, kinds.ConditionReady) != object.ConditionTrue || condition(st, kinds.ConditionInstalled) != object.ConditionTrue {
		t.Errorf("conditions = %+v", st.Conditions)
	}
	if st.ProtocolVersion != "1" || st.Roles == nil || st.Roles.Kinds[0] != "Widget" {
		t.Errorf("status = %+v", st)
	}
	ps, err := e.store.Processes(t.Context())
	if err != nil || len(ps) != 1 || ps[0].PID != i.Process().PID || ps[0].Plugin != "widgets" {
		t.Errorf("processes = %v, %v", ps, err)
	}
}

func TestInstanceServesConcurrentCalls(t *testing.T) {
	t.Parallel()
	e := newEnv(t, envOptions{})
	i := e.get()
	var wg sync.WaitGroup
	for n := range 8 {
		wg.Go(func() {
			res, err := invoke(t.Context(), i, map[string]any{"do": "succeed", "outputs": map[string]any{"n": n}})
			if err != nil || res.Outputs["n"] == nil {
				t.Errorf("invoke %d = %v, %v", n, res, err)
			}
		})
	}
	wg.Wait()
}

func TestRolesBeyondTheManifestStopThePlugin(t *testing.T) {
	t.Parallel()
	e := newEnv(t, envOptions{config: map[string]any{"kinds": []string{"Widget", "Gadget"}}})
	_, err := e.m.Get(t.Context(), "widgets")
	if err == nil || !strings.Contains(err.Error(), "kind Gadget") {
		t.Fatalf("Get = %v, want roles refused", err)
	}
	st := e.status()
	if condition(st, kinds.ConditionReady) != object.ConditionFalse || st.RestartCount != 1 || !strings.Contains(st.LastError, "Gadget") {
		t.Errorf("status = %+v", st)
	}
	if ps, _ := e.store.Processes(t.Context()); len(ps) != 0 {
		t.Errorf("processes = %v", ps)
	}
}

func TestAPluginThatEndsBeforeItAnswersSaysHow(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ script, want string }{
		"a code and its last words": {"echo starting >&2; echo 'no config at /etc/x' >&2; exit 3", `exit status 3, and last wrote "no config at /etc/x"`},
		"a signal":                  {"kill -9 $$", "signal: killed"},
		"no fault of its own":       {"exit 0", "exit status 0"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, envOptions{})
			e.spec.Program = filepath.Join(t.TempDir(), "plugin")
			if err := os.WriteFile(e.spec.Program, []byte("#!/bin/sh\n"+c.script+"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			_, err := e.m.Get(t.Context(), "widgets")
			if err == nil || !strings.Contains(err.Error(), "start plugin widgets: initialize: ") || !strings.HasSuffix(err.Error(), c.want) {
				t.Errorf("Get = %v, want it to end with %q", err, c.want)
			}
		})
	}
}

func TestHandshakeWithoutOrWithUnknownCapabilities(t *testing.T) {
	t.Parallel()
	for name, cfg := range map[string]map[string]any{
		"without capabilities": nil,
		"unknown capability":   {"kinds": []string{"Widget"}, "capabilities": map[string]any{"teleport": map[string]any{"v": 2}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, envOptions{config: cfg})
			i := e.get()
			if _, err := invoke(t.Context(), i, map[string]any{"do": "succeed"}); err != nil {
				t.Errorf("invoke: %v", err)
			}
		})
	}
}

func TestIdleInstanceIsShutDown(t *testing.T) {
	t.Parallel()
	e := newEnv(t, envOptions{})
	i := e.get()
	e.clock.Add(plugin.DefaultIdleTimeout - time.Second)
	e.m.Check(t.Context())
	select {
	case <-i.Gone():
		t.Fatal("instance stopped before the idle timeout")
	default:
	}
	e.clock.Add(time.Second)
	e.m.Check(t.Context())
	waitGone(t, i)
	if st := e.status(); st.RestartCount != 0 || e.lostCount() != 0 {
		t.Errorf("an idle shutdown counted as a fault: %+v, lost %d", st, e.lostCount())
	}
	again := e.get()
	if again == i {
		t.Error("Get returned the instance that was shut down")
	}
	// One that was just given out, for a Run that does not hold it yet, stays.
	e.clock.Add(plugin.DefaultIdleTimeout)
	e.get()
	e.m.Check(t.Context())
	if e.get() != again {
		t.Error("an instance was shut down as idle right after it was given out")
	}
}

func TestHeldInstanceIsNotIdle(t *testing.T) {
	t.Parallel()
	e := newEnv(t, envOptions{})
	i := e.get()
	release := i.Hold()
	e.clock.Add(time.Hour)
	e.m.Check(t.Context())
	select {
	case <-i.Gone():
		t.Fatal("a held instance was shut down")
	default:
	}
	release()
	e.clock.Add(plugin.DefaultIdleTimeout)
	e.m.Check(t.Context())
	waitGone(t, i)
}

func TestPluginThatIgnoresShutdownIsKilled(t *testing.T) {
	t.Parallel()
	e := newEnv(t, envOptions{
		config:  map[string]any{"kinds": []string{"Widget"}, "ignoreShutdown": true},
		manager: func(o *plugin.ManagerOptions) { o.ShutdownGrace = 300 * time.Millisecond },
	})
	i := e.get()
	e.clock.Add(plugin.DefaultIdleTimeout)
	e.m.Check(t.Context())
	waitGone(t, i)
	if err := syscall.Kill(i.Process().PID, 0); !errors.Is(err, syscall.ESRCH) {
		t.Errorf("process %d still there: %v", i.Process().PID, err)
	}
}

func TestFailedHealthChecksStopThePlugin(t *testing.T) {
	t.Parallel()
	e := newEnv(t, envOptions{config: map[string]any{"kinds": []string{"Widget"}, "ignoreHealth": true}})
	i := e.get()
	for n := range 3 {
		e.clock.Add(plugin.DefaultHealthInterval)
		e.m.Check(t.Context())
		if n < 2 {
			select {
			case <-i.Gone():
				t.Fatalf("instance stopped after %d failed checks", n+1)
			default:
			}
		}
	}
	waitGone(t, i)
	st := e.status()
	if st.RestartCount != 1 || condition(st, kinds.ConditionReady) != object.ConditionFalse || !strings.Contains(st.LastError, "health") {
		t.Errorf("status = %+v", st)
	}
	e.awaitLost(1)
	e.clock.Add(plugin.DefaultBackoff)
	if again := e.get(); again == i {
		t.Error("Get returned the instance that was killed")
	}
}

func TestAPluginThatDoesNotAnswerHoldsUpTheChecksOfNoOther(t *testing.T) {
	t.Parallel()
	other := kerneltest.TestPlugin(t, testPlugin, map[string]any{"kinds": []string{"Widget"}})
	seen := filepath.Join(t.TempDir(), "seen")
	var e *env
	e = newEnv(t, envOptions{
		config: map[string]any{"kinds": []string{"Widget"}, "ignoreHealth": true, "healthSeen": seen},
		manager: func(o *plugin.ManagerOptions) {
			o.HealthTimeout = time.Hour
			o.Lookup = func(name string) (plugin.Spec, bool) {
				spec := e.spec
				if name == "other" {
					spec.Name, spec.Program = name, other
				}
				return spec, true
			}
		},
	})
	stuck := e.get()
	defer stuck.Hold()()
	i, err := e.m.Get(t.Context(), "other")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.m.Run(ctx, 5*time.Millisecond)
	}()
	e.clock.Add(plugin.DefaultHealthInterval)
	// stuck is asked, and never answers.
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		if _, err := os.Stat(seen); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the plugin was not asked for its health")
		}
	}
	e.clock.Add(plugin.DefaultIdleTimeout)
	waitGone(t, i)
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Run waits for the plugin that does not answer")
	}
	if st := e.status(); st.RestartCount != 0 {
		t.Errorf("status = %+v, want no fault for a check that was given up", st)
	}
}

func TestCrashedPluginRestartsWithBackoff(t *testing.T) {
	t.Parallel()
	e := newEnv(t, envOptions{})
	for n, want := range []time.Duration{10 * time.Second, 20 * time.Second, 40 * time.Second} {
		i := e.get()
		if _, err := invoke(t.Context(), i, map[string]any{"do": "crash"}); err == nil {
			t.Fatal("invoke of a crash succeeded")
		}
		waitGone(t, i)
		_, err := e.m.Get(t.Context(), "widgets")
		be, ok := errors.AsType[*plugin.BackoffError](err)
		if !ok {
			t.Fatalf("Get after crash %d = %v, want BackoffError", n+1, err)
		}
		if got := be.Until.Sub(e.clock.Now()); got != want {
			t.Errorf("backoff after crash %d = %s, want %s", n+1, got, want)
		}
		e.clock.Add(want)
	}
	if st := e.status(); st.RestartCount != 3 {
		t.Errorf("restartCount = %d", st.RestartCount)
	}
	e.awaitLost(3)
	// After 10 minutes of a stable instance the backoff starts again at 10s.
	i := e.get()
	e.clock.Add(plugin.DefaultStableAfter)
	_, _ = invoke(t.Context(), i, map[string]any{"do": "crash"})
	waitGone(t, i)
	_, err := e.m.Get(t.Context(), "widgets")
	if be, ok := errors.AsType[*plugin.BackoffError](err); !ok || be.Until.Sub(e.clock.Now()) != 10*time.Second {
		t.Errorf("backoff after a stable instance = %v", err)
	}
}

func TestACrashedInstanceWhoseChildHoldsItsStderrIsNotGivenOut(t *testing.T) {
	t.Parallel()
	e := newEnv(t, envOptions{})
	i := e.get()
	if _, err := invoke(t.Context(), i, map[string]any{"do": "crash", "orphan": true}); err == nil {
		t.Fatal("invoke of a crash succeeded")
	}
	<-i.Process().Done()
	again, err := e.m.Get(t.Context(), "widgets")
	if _, ok := errors.AsType[*plugin.BackoffError](err); !ok {
		t.Fatalf("Get after the crash = %p, %v, want a BackoffError, not the instance %p that exited", again, err, i)
	}
	e.clock.Add(plugin.DefaultBackoff)
	if _, err := invoke(t.Context(), e.get(), map[string]any{"do": "succeed"}); err != nil {
		t.Errorf("new instance: %v", err)
	}
}

func TestAnInstanceThatClosedItsConnectionIsNotGivenOut(t *testing.T) {
	t.Parallel()
	for name, lingers := range map[string]time.Duration{"and exits soon": 300 * time.Millisecond, "and stays": time.Minute} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, envOptions{})
			i := e.get()
			if _, err := invoke(t.Context(), i, map[string]any{"do": "crash", "lingerMs": lingers.Milliseconds()}); err == nil {
				t.Fatal("invoke of a crash succeeded")
			}
			again, err := e.m.Get(t.Context(), "widgets")
			if _, ok := errors.AsType[*plugin.BackoffError](err); !ok {
				t.Fatalf("Get after the crash = %p, %v, want a BackoffError, not the instance %p that answers no more", again, err, i)
			}
			waitGone(t, i)
			e.clock.Add(plugin.DefaultBackoff)
			if _, err := invoke(t.Context(), e.get(), map[string]any{"do": "succeed"}); err != nil {
				t.Errorf("new instance: %v", err)
			}
		})
	}
}

// Not parallel: it counts the open files of the whole process.
func TestAnInstanceThatCannotBeRecordedLeavesNoOpenFile(t *testing.T) {
	// The garbage collector closes files that nothing refers to.
	defer debug.SetGCPercent(debug.SetGCPercent(-1))
	e := newEnv(t, envOptions{})
	if err := e.store.Close(); err != nil {
		t.Fatal(err)
	}
	before := openFiles(t)
	const tries = 10
	for range tries {
		if _, err := e.m.Get(t.Context(), "widgets"); err == nil {
			t.Fatal("an instance started that the store does not record")
		}
	}
	if after := openFiles(t); after-before >= tries {
		t.Errorf("%d files open, %d before %d failed starts", after, before, tries)
	}
}

// openFiles returns how many files this process has open.
func openFiles(t *testing.T) int {
	t.Helper()
	fds, err := os.ReadDir("/dev/fd")
	if err != nil {
		t.Fatal(err)
	}
	return len(fds)
}

func TestRetiredInstanceIsShutDownOnceReleased(t *testing.T) {
	t.Parallel()
	e := newEnv(t, envOptions{})
	old := e.get()
	release := old.Hold()
	e.m.Retire("widgets")
	fresh := e.get()
	if fresh == old {
		t.Fatal("Get after Retire returned the old instance")
	}
	select {
	case <-old.Gone():
		t.Fatal("retired instance stopped while held")
	default:
	}
	release()
	waitGone(t, old)
	if _, err := invoke(t.Context(), fresh, map[string]any{"do": "succeed"}); err != nil {
		t.Errorf("new instance: %v", err)
	}
}

func TestAnInstanceThatWasStartingWhenItsPluginWasRetiredIsNotKept(t *testing.T) {
	t.Parallel()
	looked, upgraded := make(chan struct{}), make(chan struct{})
	e := newEnv(t, envOptions{})
	old := e.spec
	starts := 0
	m := plugin.NewManager(plugin.ManagerOptions{
		Launcher: plugin.NewLauncher(plugin.LauncherOptions{Wrapper: kerneltest.Self(), StateDir: t.TempDir()}),
		Store:    e.store, Kernel: "0.1.0",
		Lookup: func(string) (plugin.Spec, bool) {
			// The first start reads the version before the upgrade.
			if starts++; starts == 1 {
				close(looked)
				<-upgraded
			}
			return old, true
		},
	})
	t.Cleanup(func() { m.Stop(context.Background()) })
	got := make(chan error, 1)
	go func() {
		_, err := m.Get(t.Context(), "widgets")
		got <- err
	}()
	<-looked
	m.Retire("widgets")
	close(upgraded)
	if err := <-got; err != nil || starts != 2 {
		t.Errorf("Get = %v after %d starts, want the second", err, starts)
	}
}

// scripted makes the program of the plugin a shell script.
func (e *env) scripted(body string) {
	e.t.Helper()
	e.spec.Program = filepath.Join(e.t.TempDir(), "plugin")
	script(e.t, e.spec.Program, body)
}

// starting asks for the instance of the plugin with ctx, and returns the PID of
// its program once that runs, and what Get then returns.
func (e *env) starting(ctx context.Context) (pid int, got <-chan error) {
	e.t.Helper()
	errs := make(chan error, 1)
	go func() {
		_, err := e.m.Get(ctx, "widgets")
		errs <- err
	}()
	for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if ps, err := e.store.Processes(e.t.Context()); err == nil && len(ps) == 1 {
			return ps[0].PID, errs
		}
	}
	e.t.Fatal("the program does not start")
	return 0, nil
}

// stopWithin fails the test unless Stop returns in time.
func stopWithin(t *testing.T, m *plugin.Manager, limit time.Duration) {
	t.Helper()
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		m.Stop(context.Background())
	}()
	select {
	case <-stopped:
	case <-time.After(limit):
		t.Fatalf("Stop has not returned after %s", limit)
	}
}

func gone(pid int) bool { return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) }

func TestStopEndsAPluginThatHasNotAnsweredTheHandshake(t *testing.T) {
	t.Parallel()
	e := newEnv(t, envOptions{manager: func(o *plugin.ManagerOptions) { o.StartTimeout = time.Hour }})
	e.scripted("sleep 600")
	pid, got := e.starting(t.Context())
	stopWithin(t, e.m, time.Minute)
	if !gone(pid) {
		t.Errorf("process %d is still there after Stop", pid)
	}
	if err := <-got; !errors.Is(err, plugin.ErrStopped) {
		t.Errorf("Get of the plugin that was starting = %v, want ErrStopped", err)
	}
	if _, err := e.m.Get(t.Context(), "widgets"); !errors.Is(err, plugin.ErrStopped) {
		t.Errorf("Get after Stop = %v, want ErrStopped", err)
	}
	if st := e.status(); st.RestartCount != 0 || e.lostCount() != 0 {
		t.Errorf("the stop counted as a fault of the plugin: %+v, lost %d", st, e.lostCount())
	}
}

func TestStopWaitsForAStartWhoseProgramDoesNotRunYet(t *testing.T) {
	t.Parallel()
	e := newEnv(t, envOptions{})
	looked, goOn := make(chan struct{}), make(chan struct{})
	m := plugin.NewManager(plugin.ManagerOptions{
		Launcher: plugin.NewLauncher(plugin.LauncherOptions{Wrapper: kerneltest.Self(), StateDir: t.TempDir()}),
		Store:    e.store, Kernel: "0.1.0",
		Lookup: func(string) (plugin.Spec, bool) {
			close(looked)
			<-goOn
			return e.spec, true
		},
	})
	got := make(chan error, 1)
	go func() {
		_, err := m.Get(t.Context(), "widgets")
		got <- err
	}()
	<-looked
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		m.Stop(context.Background())
	}()
	select {
	case <-stopped:
		t.Error("Stop returned while the plugin was starting")
	case <-time.After(100 * time.Millisecond):
	}
	close(goOn)
	<-stopped
	if err := <-got; !errors.Is(err, plugin.ErrStopped) {
		t.Errorf("Get of the plugin that was starting = %v, want ErrStopped", err)
	}
	if ps, err := e.store.Processes(t.Context()); err != nil || len(ps) != 0 {
		t.Errorf("processes after Stop = %v, %v", ps, err)
	}
}

func TestAPluginThatDoesNotReadHoldsUpNeitherACallNorStop(t *testing.T) {
	t.Parallel()
	e := newEnv(t, envOptions{manager: func(o *plugin.ManagerOptions) { o.ShutdownGrace = 300 * time.Millisecond }})
	e.scripted(`read -r _
echo '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"1","roles":{"kinds":["Widget"],"actions":true},"plugin":{"name":"widgets","version":"0.1.0"}}}'
sleep 600`)
	i := e.get()
	// The first is more than a pipe holds, and the second waits behind it.
	for _, text := range []string{strings.Repeat("x", 1<<20), ""} {
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		got := make(chan error, 1)
		go func() {
			_, err := invoke(ctx, i, map[string]any{"text": text})
			got <- err
		}()
		select {
		case err := <-got:
			if jsonrpc.CodeOf(err) != jsonrpc.CodeTimeout {
				t.Errorf("invoke with %d bytes = %v, want Timeout", len(text), err)
			}
		case <-time.After(time.Minute):
			t.Errorf("invoke with %d bytes has not returned a minute after its deadline", len(text))
			i.Kill("the test failed")
		}
		cancel()
	}
	stopWithin(t, e.m, 30*time.Second)
	if pid := i.Process().PID; !gone(pid) {
		t.Errorf("process %d is still there after Stop", pid)
	}
}

func TestAStartThatItsCallerGivesUpIsNoFaultOfThePlugin(t *testing.T) {
	t.Parallel()
	e := newEnv(t, envOptions{})
	good := e.spec.Program
	e.scripted("sleep 600")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	pid, got := e.starting(ctx)
	cancel()
	if err := <-got; !errors.Is(err, context.Canceled) {
		t.Errorf("Get = %v, want the end of its context", err)
	}
	if !gone(pid) {
		t.Errorf("process %d is still there", pid)
	}
	e.spec.Program = good
	// No backoff: the next one may start it at once.
	e.get()
	if st := e.status(); st.RestartCount != 0 {
		t.Errorf("status = %+v, want no fault", st)
	}
}

func TestKillLeftoversSkipsReusedPIDs(t *testing.T) {
	t.Parallel()
	e := newEnv(t, envOptions{})
	l := plugin.NewLauncher(plugin.LauncherOptions{Wrapper: kerneltest.Self(), StateDir: t.TempDir()})
	proc, err := l.Start(t.Context(), plugin.Program{Plugin: "widgets", Path: e.spec.Program})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	err = e.store.Tx(ctx, func(tx *store.Tx) error {
		if err := tx.RecordProcess(ctx, store.Process{PID: proc.PID, Start: proc.Start, Plugin: "widgets", Started: time.Now()}); err != nil {
			return err
		}
		// The PID of this test now names another process than the one
		// recorded.
		return tx.RecordProcess(ctx, store.Process{PID: os.Getpid(), Start: 1, Plugin: "old", Started: time.Now()})
	})
	if err != nil {
		t.Fatal(err)
	}
	killed, err := plugin.KillLeftovers(ctx, e.store, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if len(killed) != 1 || killed[0].PID != proc.PID {
		t.Errorf("killed = %v", killed)
	}
	select {
	case <-proc.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("leftover still runs")
	}
	if ps, _ := e.store.Processes(ctx); len(ps) != 0 {
		t.Errorf("processes after = %v", ps)
	}
}

func TestWrapperSaysOnADescriptorOfItsOwnThatItCannotDropRoot(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root can drop root")
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	cmd := exec.CommandContext(t.Context(), kerneltest.Self(), plugin.WrapperCommand, "-run-as", "65534:65534", "--", "/bin/sh")
	cmd.ExtraFiles = []*os.File{w}
	out, err := cmd.CombinedOutput()
	_ = w.Close()
	if err == nil {
		t.Error("the wrapper exited with 0")
	}
	said, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(said), "drop root: ") || string(out) != string(said)+"\n" {
		t.Errorf("the wrapper reported %q and wrote %q to stderr, want the same reason on both", said, out)
	}
}

func TestProgramsInheritNoDescriptorOfTheWrapper(t *testing.T) {
	t.Parallel()
	l := plugin.NewLauncher(plugin.LauncherOptions{Wrapper: kerneltest.Self(), StateDir: t.TempDir()})
	wantNoExtraDescriptor(t, l, filepath.Join(t.TempDir(), "program"))
}

// wantNoExtraDescriptor makes a script of the program at path, starts it
// with l, and checks that it has no descriptor 3.
func wantNoExtraDescriptor(t *testing.T, l *plugin.Launcher, path string) {
	t.Helper()
	script(t, path, "if [ -e /dev/fd/3 ]; then echo open; else echo closed; fi; read -r _")
	proc, err := l.Start(t.Context(), plugin.Program{Plugin: "widgets", Path: path})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = proc.Stderr.Close() }()
	if line, err := bufio.NewReader(proc.Stdout).ReadString('\n'); line != "closed\n" {
		t.Errorf("descriptor 3 of the program is %q (%v), want it closed", line, err)
	}
	_ = proc.Stdin.Close()
	<-proc.Done()
}

// script makes the program at path, which keeps its mode, a shell script.
func script(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
}

func TestEnvironmentOfPlugins(t *testing.T) {
	t.Parallel()
	t.Run("minimal", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, envOptions{host: plugin.HostEnv{Home: "/home/real", User: "real", Path: "/opt/bin:/usr/bin", Allowed: map[string]string{"FOO": "bar"}}})
		got := envOf(t, e.get())
		if got["HOME"] == "/home/real" || got["HOME"] == os.Getenv("HOME") || got["FOO"] != nil || got["USER"] != nil {
			t.Errorf("env = %v", got)
		}
		for k, v := range got {
			if s, _ := v.(string); strings.Contains(s, e.store.Workspace()) && k != "PWD" {
				t.Errorf("env %s holds the workspace path: %s", k, s)
			}
		}
		for _, k := range []string{"PATH", "HOME", "TMPDIR", "LANG"} {
			if got[k] == nil {
				t.Errorf("env has no %s: %v", k, got)
			}
		}
	})
	t.Run("host-env", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, envOptions{
			perms: []string{plugin.PermissionHostEnv},
			host:  plugin.HostEnv{Home: "/home/real", User: "real", Path: "/opt/bin:/usr/bin", Allowed: map[string]string{"FOO": "bar"}},
		})
		i := e.get()
		got := envOf(t, i)
		if got["HOME"] != "/home/real" || got["USER"] != "real" || got["PATH"] != "/opt/bin:/usr/bin" || got["FOO"] != "bar" {
			t.Errorf("env = %v", got)
		}
		if f := i.Process().Forwarded; strings.Join(f, ",") != "FOO,HOME,PATH,USER" {
			t.Errorf("forwarded = %v", f)
		}
	})
}

func envOf(t *testing.T, i *plugin.Instance) map[string]any {
	t.Helper()
	res, err := invoke(t.Context(), i, map[string]any{"do": "env"})
	if err != nil {
		t.Fatal(err)
	}
	m, _ := res.Outputs["env"].(map[string]any)
	return m
}

func TestPluginWithoutPrivilegedHasNoNewPrivs(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("no_new_privs exists only on Linux")
	}
	e := newEnv(t, envOptions{})
	res, err := invoke(t.Context(), e.get(), map[string]any{"do": "procstatus"})
	if err != nil {
		t.Fatal(err)
	}
	if s, _ := res.Outputs["status"].(string); !strings.Contains(s, "NoNewPrivs:\t1") {
		t.Errorf("/proc/self/status = %s", s)
	}
}

func TestOneInstanceServesRootRunsOutsideARootKernel(t *testing.T) {
	t.Parallel()
	e := newEnv(t, envOptions{perms: []string{plugin.PermissionPrivileged}})
	i := e.get()
	root, err := e.m.GetRoot(t.Context(), "widgets")
	if err != nil {
		t.Fatal(err)
	}
	if root != i || i.Root() {
		t.Errorf("GetRoot = %p (root %t), want the one instance %p", root, root.Root(), i)
	}
}

func TestStartingAPluginSweepsTheCopiesOfAKernelThatStoppedButNotThoseInUse(t *testing.T) {
	t.Parallel()
	state := t.TempDir()
	launcher := func(o *plugin.ManagerOptions) {
		o.Launcher = plugin.NewLauncher(plugin.LauncherOptions{Wrapper: kerneltest.Self(), StateDir: state})
	}
	tmp := filepath.Join(state, "widgets", "tmp")
	orphan, used := filepath.Join(tmp, files.CopyPrefix+"orphan"), filepath.Join(tmp, files.CopyPrefix+"used")
	if err := os.MkdirAll(orphan, 0o700); err != nil {
		t.Fatal(err)
	}
	e := newEnv(t, envOptions{manager: launcher})
	old := e.get()
	if _, err := os.Stat(orphan); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the copy of the kernel that stopped: %v, want it gone", err)
	}
	release := old.Hold()
	defer release()
	if err := os.Mkdir(used, 0o700); err != nil {
		t.Fatal(err)
	}
	e.m.Retire("widgets")
	if e.get() == old {
		t.Fatal("Get after Retire returned the old instance")
	}
	if _, err := os.Stat(used); err != nil {
		t.Errorf("the copy that the old instance uses: %v, want it kept", err)
	}
}
