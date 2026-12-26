package apply_test

import (
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/kinds"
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
	res := e.apply(ask, e.object("Db", "main", "{"+wait+"}"), e.object("App", "web", `{"db": "db/main"}`), e.object("Db", "gone", `{"test": {"do": "crash"}}`))
	runs := map[string]string{}
	for _, name := range res.Runs {
		runs[e.run(name).Spec.Target.Name] = name
	}
	reaches := func(name, what string, ok func(run.Created) bool) {
		t.Helper()
		e.eventually("the Run of "+what, func() bool { return ok(e.run(name)) })
	}
	reaches(runs["main"], "main to be invoked", func(c run.Created) bool { return c.Status.Phase == kinds.PhaseRunning })
	next := e.apply(e.object("Db", "main", `{"size": 2, `+wait+"}")).Runs[0]
	reaches(next, "main to wait for the lease", func(c run.Created) bool { return run.StateOf(c.Status).Condition == run.WaitingForLock })
	reaches(runs["web"], "web to wait for main", func(c run.Created) bool { return run.StateOf(c.Status).Condition == run.WaitingForRefs })
	reaches(runs["ask"], "ask to wait for its approval", func(c run.Created) bool { return run.StateOf(c.Status).Awaiting == run.AwaitingObligations })
	reaches(runs["gone"], "gone to wait for its backoff", func(c run.Created) bool { return c.Status.Phase == kinds.PhaseRunning && c.Status.Attempt == 2 })
	// What was still under way as the last one came to wait ends first.
	time.Sleep(100 * time.Millisecond)
	before := looks.Load()
	time.Sleep(time.Second)
	if n := looks.Load() - before; n > 0 {
		t.Errorf("the Executor looked at the time %d times in a second while every Run waits, want none", n)
	}
}
