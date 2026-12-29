package apply_test

import (
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/run"
)

// withoutTicks starts another Executor for e, which no tick wakes, and returns how
// often it looked at the time, as it does at each look at the Runs.
func (e *lcEnv) withoutTicks() *atomic.Int64 {
	e.t.Helper()
	e.stop()
	var looks atomic.Int64
	e.restart(func(o *run.ExecutorOptions) {
		o.Tick = time.Hour
		o.Logger = slog.New(slog.NewTextHandler(e.t.Output(), nil))
		o.Backoff = func(int) time.Duration { return time.Hour }
		o.Now = func() time.Time {
			looks.Add(1)
			return time.Now()
		}
	})
	return &looks
}

func TestACompositionWhoseChildrenReferToEachOtherConvergesWithoutATick(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, pairFiles(byName))
	e.withoutTicks()
	main, pair := e.object("Db", "main", `{"size": 1}`), e.object("Pair", "shop", `{"size": 1, "email": "a@example.com"}`)
	for _, name := range e.apply(main, pair).Runs {
		if c := e.settled(name); c.Status.Phase != kinds.PhaseSucceeded {
			t.Errorf("run %s of %s = %s %+v, want Succeeded", name, c.Spec.Target.Name, c.Status.Phase, c.Status.Error)
		}
	}
	if net, app := e.childInvokes("Db", "net"), e.childInvokes("Node", "app"); net != 1 || app != 1 {
		t.Errorf("invokes: net %d, app %d; want one each", net, app)
	}
}

func TestRunsThatWaitDoNotKeepTheExecutorBusy(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnv(t)
	looks := e.withoutTicks()
	// The plugin holds the Executor that stops until this file is there.
	held := filepath.Join(t.TempDir(), "go")
	t.Cleanup(func() { _ = os.WriteFile(held, nil, 0o600) })
	wait := `"test": {"do": "wait", "file": "` + held + `"}`
	ask := e.object("Db", "ask", `{"size": 1}`)
	ask.Metadata.Labels = map[string]string{"ask": "yes"}
	runs := map[string]string{}
	defer func() {
		if !t.Failed() {
			return
		}
		for of, name := range runs {
			status, err := json.Marshal(e.run(name).Status)
			t.Logf("the Run of %s: %s %v", of, status, err)
		}
		t.Logf("the Executor is busy: %t, and looked at the time %d times", e.executor.Busy(), looks.Load())
	}()
	apply := func(objs ...object.Object) {
		t.Helper()
		for _, name := range e.apply(objs...).Runs {
			runs[e.run(name).Spec.Target.Name] = name
		}
	}
	reaches := func(name, what string, ok func(run.Created) bool) {
		t.Helper()
		e.eventually("the Run of "+what, func() bool { return ok(e.run(name)) })
	}
	// It takes the plugin with it, so it comes first.
	apply(e.object("Db", "gone", `{"test": {"do": "crash"}}`))
	reaches(runs["gone"], "gone to wait for its backoff", func(c run.Created) bool { return c.Status.Phase == kinds.PhaseRunning && c.Status.Attempt == 2 })
	apply(ask, e.object("Db", "main", "{"+wait+"}"), e.object("App", "web", `{"db": "db/main"}`))
	// It is Running a moment before the plugin is asked, and a change until then makes it
	// Stale. The plugin starts again only after a backoff, which a tick ends otherwise.
	e.eventually("the plugin to be asked for main", func() bool {
		e.executor.Submit(runs["main"])
		_, err := os.Stat(held + ".started")
		return err == nil
	})
	next := e.apply(e.object("Db", "main", `{"size": 2, `+wait+"}")).Runs[0]
	runs["main, the second time"] = next
	reaches(next, "main to wait for the lease, and to say who has it", func(c run.Created) bool {
		return run.StateOf(c.Status).Condition == run.WaitingForLock && strings.Contains(run.WaitsFor(c.Status), runs["main"])
	})
	reaches(runs["web"], "web to wait for main", func(c run.Created) bool { return run.StateOf(c.Status).Condition == run.WaitingForRefs })
	reaches(runs["ask"], "ask to wait for its approval", func(c run.Created) bool { return run.StateOf(c.Status).Awaiting == run.AwaitingObligations })
	// What was still under way as the last one came to wait ends first, on a busy machine
	// only after a while.
	seen := looks.Load()
	for range 10 {
		time.Sleep(time.Second)
		now := looks.Load()
		if now == seen {
			return
		}
		seen = now
	}
	t.Error("the Executor looks at the time every second while every Run waits, want it to rest")
}
