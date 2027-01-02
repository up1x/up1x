package events

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/up1x/up1x/sdk"
)

// cronEvents are the events that a Source declares, as object/validate
// carries them for the field source.
func cronRefs(t *testing.T) []sdk.ValidateRef {
	t.Helper()
	return []sdk.ValidateRef{{
		Path:   "/source",
		Object: sdk.ObjectRef{APIVersion: "events.up1x.dev/v1alpha1", Kind: kindSource, Name: "nightly"},
		Events: []sdk.EventType{{Type: typeCron, Schema: map[string]any{
			"type": "object", "properties": map[string]any{"scheduledTime": map[string]any{"type": "string"}, "concurrency": map[string]any{"type": "string"}},
		}}},
	}}
}

func triggerObject(spec map[string]any) sdk.Object {
	return sdk.Object{APIVersion: "events.up1x.dev/v1alpha1", Kind: kindTrigger, Metadata: map[string]any{"name": "react", "uid": "t1"}, Spec: spec}
}

func wantProblems(t *testing.T, got []sdk.Problem, field, msg string) {
	t.Helper()
	if field == "" {
		if len(got) > 0 {
			t.Errorf("problems = %v, want none", got)
		}
		return
	}
	if !slices.ContainsFunc(got, func(p sdk.Problem) bool { return p.Field == field && strings.Contains(p.Message, msg) }) {
		t.Errorf("problems = %v, want one at %s saying %q", got, field, msg)
	}
}

func runOne() []any {
	return []any{map[string]any{"target": "command/backup", "action": "run"}}
}

func TestAWhenOnAFieldTheEventsOfTheSourceLackIsRefusedAtItsField(t *testing.T) {
	t.Parallel()
	for when, want := range map[string]string{
		"event.data.tidakAda == 1":             "no event of the source has data.tidakAda",
		"event.data.scheduledTime != ''":       "",
		"has(event.data.tidakAda)":             "",
		"event.type == 'dev.up1x.events.cron'": "",
		"event.nope == 1":                      "an event has no attribute nope",
		"event.data.scheduledTime ==":          "Syntax error",
	} {
		spec := map[string]any{"source": "source/nightly", "when": when, "run": runOne()}
		field := ""
		if want != "" {
			field = "/spec/when"
		}
		wantProblems(t, validateTrigger(triggerObject(spec), cronRefs(t)), field, want)
	}
}

func TestATriggerMayReadTheParentOfARun(t *testing.T) {
	t.Parallel()
	for when, field := range map[string]string{
		"has(event.data.parentRun)":  "",
		"event.data.parentRun != ''": "",
		"event.data.parent != ''":    "/spec/when",
	} {
		spec := map[string]any{"system": true, "when": when, "run": runOne()}
		wantProblems(t, validateTrigger(triggerObject(spec), nil), field, "no event of the source has data.parent")
	}
}

func TestATemplateOfWithIsCheckedAtApplyAtItsField(t *testing.T) {
	t.Parallel()
	run := func(with map[string]any) []any {
		return []any{map[string]any{"target": "command/backup", "action": "run", "with": with}}
	}
	spec := map[string]any{"source": "source/nightly", "run": run(map[string]any{"text": "${event.tidakAda}"})}
	wantProblems(t, validateTrigger(triggerObject(spec), cronRefs(t)), "/spec/run/0/with/text", "no attribute tidakAda")
	spec = map[string]any{"source": "source/nightly", "run": run(map[string]any{"text": "at ${event.data.scheduledTime}", "n": []any{"${event.data.nope}"}})}
	wantProblems(t, validateTrigger(triggerObject(spec), cronRefs(t)), "/spec/run/0/with/n/0", "data.nope")
	spec = map[string]any{"source": "source/nightly", "run": run(map[string]any{"text": "${event.data.scheduledTime"})}
	wantProblems(t, validateTrigger(triggerObject(spec), cronRefs(t)), "/spec/run/0/with/text", "never closed")
}

func TestATriggerReadsExactlyOneOfASourceAndTheSystem(t *testing.T) {
	t.Parallel()
	both := map[string]any{"source": "source/nightly", "system": true, "run": runOne()}
	wantProblems(t, validateTrigger(triggerObject(both), cronRefs(t)), "/spec/source", "not both")
	wantProblems(t, validateTrigger(triggerObject(map[string]any{"run": runOne()}), nil), "/spec/source", "set source")
	sys := map[string]any{"system": true, "when": "event.data.prompt != ''", "run": runOne()}
	wantProblems(t, validateTrigger(triggerObject(sys), nil), "", "")
	sys["when"] = "event.data.nope != ''"
	wantProblems(t, validateTrigger(triggerObject(sys), nil), "/spec/when", "data.nope")
}

func TestBatchAndReplaceAreNotSupportedYet(t *testing.T) {
	t.Parallel()
	spec := map[string]any{"source": "source/nightly", "batch": map[string]any{"max": 10}, "run": runOne()}
	wantProblems(t, validateTrigger(triggerObject(spec), cronRefs(t)), "/spec/batch", "not supported yet")
	wantProblems(t, check(map[string]any{"type": "cron", "schedule": "* * * * *", "concurrency": "replace"}, false), "/spec/concurrency", "not supported yet")
	wantProblems(t, check(map[string]any{"type": "cron", "schedule": "* * * * *", "concurrency": "forbid"}, false), "", "")
}

// triggerKernelFake reads events from the answers queued for each source,
// keeps one Run per idempotency key, as the kernel does, and the status
// written last.
type triggerKernelFake struct {
	mu       sync.Mutex
	answers  map[string]chan sdk.Events
	runs     []sdk.NewRun // one per key
	asked    int          // every run/create, repeats included
	phase    string       // of the Runs it makes; Pending by default
	missing  string       // a target that does not exist
	block    chan struct{}
	fail     []error // returned by the next calls of run/create, in turn
	status   map[string]any
	statuses int
	cursors  []string // the cursors event/watch was asked for, but system's
	system   []string // the cursors event/watch was asked for system
	refuse   []error  // returned by the next such event/watch, in turn
	unsaved  []error  // returned by the next calls of object/status, in turn
	end      string   // where the event log ends, for an event/watch that does not wait
	// holdFirst makes the first object/status wait until another one is
	// written, or a second passes.
	holdFirst bool
	second    chan struct{}
}

func newTriggerKernel() *triggerKernelFake {
	return &triggerKernelFake{answers: map[string]chan sdk.Events{}}
}

func (k *triggerKernelFake) feed(source string) chan sdk.Events {
	k.mu.Lock()
	defer k.mu.Unlock()
	c, ok := k.answers[source]
	if !ok {
		c = make(chan sdk.Events, 100)
		k.answers[source] = c
	}
	return c
}

func (k *triggerKernelFake) WatchEvents(ctx context.Context, w sdk.EventWatch) (sdk.Events, error) {
	k.mu.Lock()
	if w.NoWait {
		defer k.mu.Unlock()
		if len(k.refuse) > 0 {
			err := k.refuse[0]
			k.refuse = k.refuse[1:]
			return sdk.Events{}, err
		}
		return sdk.Events{Cursor: k.end}, ctx.Err()
	}
	if w.Source != "system" {
		k.cursors = append(k.cursors, w.Cursor)
	} else {
		k.system = append(k.system, w.Cursor)
	}
	k.mu.Unlock()
	select {
	case <-ctx.Done():
		return sdk.Events{}, ctx.Err()
	case res := <-k.feed(w.Source):
		return res, nil
	}
}

func (k *triggerKernelFake) CreateRun(ctx context.Context, n sdk.NewRun) (sdk.CreatedRun, error) {
	k.mu.Lock()
	block := k.block
	k.mu.Unlock()
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			return sdk.CreatedRun{}, ctx.Err()
		}
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.asked++
	if len(k.fail) > 0 {
		err := k.fail[0]
		k.fail = k.fail[1:]
		return sdk.CreatedRun{}, err
	}
	if n.TargetRef == k.missing {
		return sdk.CreatedRun{}, &sdk.Error{Code: -32019, Reason: "NotFound", Message: "target " + n.TargetRef + " not found"}
	}
	i := slices.IndexFunc(k.runs, func(r sdk.NewRun) bool { return r.IdempotencyKey == n.IdempotencyKey })
	existing := i >= 0
	if !existing {
		k.runs = append(k.runs, n)
		i = len(k.runs) - 1
	}
	phase := k.phase
	if phase == "" {
		phase = "Pending"
	}
	return sdk.CreatedRun{Run: sdk.Object{Metadata: map[string]any{"name": fmt.Sprintf("run-%d", i)}, Status: map[string]any{"phase": phase}}, Existing: existing}, nil
}

func (k *triggerKernelFake) SetStatus(_ context.Context, _ sdk.ObjectRef, status map[string]any) (string, error) {
	k.mu.Lock()
	first := k.holdFirst && k.second == nil
	if first {
		k.second = make(chan struct{})
	}
	second := k.second
	k.mu.Unlock()
	if first {
		select {
		case <-second:
		case <-time.After(time.Second):
		}
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if len(k.unsaved) > 0 {
		err := k.unsaved[0]
		k.unsaved = k.unsaved[1:]
		return "", err
	}
	k.status = status
	k.statuses++
	if !first && second != nil {
		select {
		case <-second:
		default:
			close(second)
		}
	}
	return "1", nil
}

func (k *triggerKernelFake) made() []sdk.NewRun {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.Clone(k.runs)
}

func (k *triggerKernelFake) condition(typ string) map[string]any {
	k.mu.Lock()
	defer k.mu.Unlock()
	conds, _ := k.status["conditions"].([]any)
	for _, c := range conds {
		if m := c.(map[string]any); m["type"] == typ {
			return m
		}
	}
	return nil
}

// startTrigger runs the Trigger with spec on k until the test ends.
func startTrigger(t *testing.T, k *triggerKernelFake, spec map[string]any, setup ...func(*trigger)) {
	t.Helper()
	startObject(t, k, nil, triggerObject(spec), setup...)
}

// startObject runs the Trigger o on k, reading the Sources of sources,
// until the test ends or stop.
func startObject(t *testing.T, k *triggerKernelFake, sources *liveSources, o sdk.Object, setup ...func(*trigger)) (stop func()) {
	t.Helper()
	tr, err := newTrigger(k, sources, o)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range setup {
		f(tr)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { tr.run(ctx); close(done) }()
	var once sync.Once
	stop = func() { once.Do(func() { cancel(); <-done }) }
	t.Cleanup(stop)
	return stop
}

func ev(id string, data map[string]any) map[string]any {
	return map[string]any{"specversion": "1.0", "source": "hosts", "id": id, "type": typeFile, "data": data}
}

func TestEachMatchingEventMakesItsRunsOnBehalfOfTheTrigger(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		k := newTriggerKernel()
		startTrigger(t, k, map[string]any{
			"source": "source/hosts", "when": "event.data.op != 'deleted'",
			"run": []any{
				map[string]any{"target": "command/notify", "action": "run", "with": map[string]any{
					"text": "${event.data.path} was ${event.data.op}", "size": "${event.data.size}", "plain": "$${kept}",
				}},
				map[string]any{"target": "command/backup", "action": "run"},
			},
		})
		k.feed("hosts") <- sdk.Events{Events: []map[string]any{
			ev("u/1", map[string]any{"path": "/etc/hosts", "op": "modified", "size": json.Number("12")}),
			ev("u/2", map[string]any{"path": "/etc/hosts", "op": "deleted"}),
		}, Cursor: "7"}
		synctest.Wait()
		runs := k.made()
		if len(runs) != 2 {
			t.Fatalf("runs = %+v, want the two of the event that matches", runs)
		}
		r := runs[0]
		if r.TargetRef != "command/notify" || r.Action != "run" || r.OnBehalfOf != "trigger.events.up1x.dev/react" || r.Event != "hosts/u/1" || r.IdempotencyKey != "react/hosts/u/1/0" {
			t.Errorf("run = %+v, want command/notify on behalf of trigger.events.up1x.dev/react for hosts/u/1 with key react/hosts/u/1/0", r)
		}
		if r.Inputs["text"] != "/etc/hosts was modified" || r.Inputs["size"] != json.Number("12") || r.Inputs["plain"] != "${kept}" {
			t.Errorf("inputs = %v, want the text, the number 12 and ${kept}", r.Inputs)
		}
		if runs[1].IdempotencyKey != "react/hosts/u/1/1" {
			t.Errorf("second run key = %s, want index 1", runs[1].IdempotencyKey)
		}
		if k.status["cursor"] != "7" {
			t.Errorf("status = %v, want the cursor 7 kept", k.status)
		}
	})
}

func TestTheSameEventDeliveredAgainMakesOneRun(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		k := newTriggerKernel()
		startTrigger(t, k, map[string]any{"source": "source/hosts", "run": runOne()})
		e := ev("u/1", map[string]any{"path": "/etc/hosts", "op": "modified"})
		k.feed("hosts") <- sdk.Events{Events: []map[string]any{e}, Cursor: "1"}
		k.feed("hosts") <- sdk.Events{Events: []map[string]any{e}, Cursor: "1"}
		synctest.Wait()
		if got := k.made(); len(got) != 1 || k.asked != 2 {
			t.Errorf("runs = %v after %d asks, want the same key asked twice and one Run", got, k.asked)
		}
	})
}

func TestThrottleMakesOneRunPerKeyWithinItsWindow(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		k := newTriggerKernel()
		startTrigger(t, k, map[string]any{
			"source": "source/hosts", "throttle": map[string]any{"per": "event.data.k", "max": json.Number("1"), "window": "10m"}, "run": runOne(),
		})
		send := func(id, key string) {
			k.feed("hosts") <- sdk.Events{Events: []map[string]any{ev(id, map[string]any{"k": key})}, Cursor: id}
			synctest.Wait()
		}
		send("1", "a")
		time.Sleep(5 * time.Minute)
		send("2", "a")
		send("3", "b")
		if got := len(k.made()); got != 2 {
			t.Fatalf("runs = %d, want one for a and one for b", got)
		}
		time.Sleep(6 * time.Minute)
		send("4", "a")
		if got := len(k.made()); got != 3 {
			t.Errorf("runs = %d once the window of a passed, want 3", got)
		}
	})
}

func TestARunThatWritesTheWatchedFileLoopsOnlyAsThrottleAllows(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		k := newTriggerKernel()
		startTrigger(t, k, map[string]any{
			"source": "source/hosts", "throttle": map[string]any{"per": "event.data.path", "window": "10m"}, "run": runOne(),
		})
		// Each Run writes the file again, so the Source emits one change
		// after another, with no up1xrun: only throttle stops the loop.
		for i := range 20 {
			k.feed("hosts") <- sdk.Events{Events: []map[string]any{ev(fmt.Sprint(i), map[string]any{"path": "/srv/out", "op": "modified"})}, Cursor: fmt.Sprint(i)}
			synctest.Wait()
			time.Sleep(time.Second)
		}
		if got := len(k.made()); got != 1 {
			t.Errorf("runs = %d, want 1 within the window", got)
		}
	})
}

// changed is an event of the kernel about a change of the object kind of
// apiVersion, as a Run named run made it when run is set.
func changed(id, apiVersion, kind, run string) map[string]any {
	e := map[string]any{
		"specversion": "1.0", "source": "system", "id": id, "type": "dev.up1x.object.changed", "subject": strings.ToLower(kind) + "/x",
		"data": map[string]any{"type": "MODIFIED", "object": map[string]any{"apiVersion": apiVersion, "kind": kind, "name": "x"}},
	}
	if run != "" {
		e["up1xrun"] = run
	}
	return e
}

func TestTheEventsOfItsOwnRunsAndOfTriggersAreLeftOut(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		k := newTriggerKernel()
		startTrigger(t, k, map[string]any{"system": true, "run": runOne()})
		k.feed("system") <- sdk.Events{Events: []map[string]any{changed("1", "exec.up1x.dev/v1alpha1", "Command", "")}, Cursor: "1"}
		synctest.Wait()
		// The Run just made is run-0: what it changes, and the status a
		// Trigger writes, make no Run; the cursor still moves past them.
		k.feed("system") <- sdk.Events{Events: []map[string]any{
			changed("2", "exec.up1x.dev/v1alpha1", "Command", "run-0"),
			changed("3", "events.up1x.dev/v1alpha1", "Trigger", ""),
		}, Cursor: "3"}
		synctest.Wait()
		if got := k.made(); len(got) != 1 {
			t.Errorf("runs = %v, want only the one of the first event", got)
		}
		// A kind Trigger of another Package is no Trigger of this plugin.
		k.feed("system") <- sdk.Events{Events: []map[string]any{changed("4", "other.example.com/v1", "Trigger", "")}, Cursor: "4"}
		synctest.Wait()
		if got := len(k.made()); got != 2 || k.status["cursor"] != "4" {
			t.Errorf("runs = %d and cursor %v, want 2 and 4", got, k.status["cursor"])
		}
	})
}

func TestTheCursorMovesPastTheEventsLeftOutWithoutLooping(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		k := newTriggerKernel()
		startTrigger(t, k, map[string]any{"system": true, "run": runOne()})
		k.feed("system") <- sdk.Events{Events: []map[string]any{
			changed("1", "exec.up1x.dev/v1alpha1", "Command", ""),
			changed("2", "events.up1x.dev/v1alpha1", "Trigger", ""),
		}, Cursor: "2"}
		synctest.Wait()
		if k.status["cursor"] != "2" {
			t.Fatalf("cursor = %v, want 2, the cursor of the last event of the answer", k.status["cursor"])
		}
		// The status it wrote is a change of itself: the answer of only that
		// change writes nothing at once, so the write does not loop.
		writes := k.statuses
		k.feed("system") <- sdk.Events{Events: []map[string]any{changed("3", "events.up1x.dev/v1alpha1", "Trigger", "")}, Cursor: "3"}
		synctest.Wait()
		if k.statuses != writes {
			t.Errorf("status written %d times for a change of itself, want none at once", k.statuses-writes)
		}
		time.Sleep(quietSave)
		k.feed("system") <- sdk.Events{Events: []map[string]any{changed("4", "events.up1x.dev/v1alpha1", "Trigger", "")}, Cursor: "4"}
		synctest.Wait()
		if k.status["cursor"] != "4" {
			t.Errorf("cursor = %v after a quiet while, want 4", k.status["cursor"])
		}
	})
}

func TestAnEventOfAnotherPluginUnderTheNameOfTheSourceMakesNoRun(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		k := newTriggerKernel()
		sources := &liveSources{}
		stopSource := sources.start("hosts", "u")
		defer stopSource()
		startObject(t, k, sources, triggerObject(map[string]any{"source": "source/hosts", "run": runOne()}))
		// The ids of the Source hosts start with its uid u; an event of
		// another plugin under the name hosts does not.
		k.feed("hosts") <- sdk.Events{Events: []map[string]any{ev("u/1", nil), ev("forged/2", nil)}, Cursor: "2"}
		synctest.Wait()
		if got := k.made(); len(got) != 1 || got[0].Event != "hosts/u/1" {
			t.Errorf("runs = %+v, want only the one of the Source", got)
		}
	})
}

func TestATriggerWaitsForItsSourceToRunBeforeItJudgesItsEvents(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		k := newTriggerKernel()
		sources := &liveSources{}
		startObject(t, k, sources, triggerObject(map[string]any{"source": "source/hosts", "run": runOne()}))
		k.feed("hosts") <- sdk.Events{Events: []map[string]any{ev("u/1", nil)}, Cursor: "1"}
		time.Sleep(time.Second)
		synctest.Wait()
		if got := k.made(); len(got) != 0 {
			t.Fatalf("runs = %v before the Source runs, want none yet", got)
		}
		defer sources.start("hosts", "u")()
		time.Sleep(time.Second)
		synctest.Wait()
		if got := k.made(); len(got) != 1 {
			t.Errorf("runs = %v once the Source runs, want 1", got)
		}
	})
}

func TestAFullQueueDropsTheOldestEventsAndIsDegraded(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		k := newTriggerKernel()
		k.block = make(chan struct{})
		startTrigger(t, k, map[string]any{"source": "source/hosts", "run": runOne()}, func(tr *trigger) { tr.limit = 2 })
		k.feed("hosts") <- sdk.Events{Events: []map[string]any{ev("0", nil)}, Cursor: "0"}
		synctest.Wait() // event 0 waits in run/create
		var evs []map[string]any
		for i := 1; i <= 5; i++ {
			evs = append(evs, ev(fmt.Sprint(i), nil))
		}
		k.feed("hosts") <- sdk.Events{Events: evs, Cursor: "5"}
		synctest.Wait()
		if c := k.condition(conditionDegraded); c == nil || c["status"] != "True" || c["reason"] != "QueueFull" {
			t.Errorf("Degraded = %v, want True QueueFull", c)
		}
		close(k.block)
		synctest.Wait()
		var events []string
		for _, r := range k.made() {
			events = append(events, r.Event)
		}
		if want := []string{"hosts/0", "hosts/4", "hosts/5"}; !slices.Equal(events, want) {
			t.Errorf("runs for %v, want %v: the oldest dropped", events, want)
		}
	})
}

func TestATriggerThatIsBehindLeavesLargeEventsInTheLog(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		k := newTriggerKernel()
		k.block = make(chan struct{})
		startTrigger(t, k, map[string]any{"source": "source/hosts", "run": runOne()})
		large := strings.Repeat("a", queueMemory/3)
		const all = 12
		for i := range all {
			id := fmt.Sprint(i)
			k.feed("hosts") <- sdk.Events{Events: []map[string]any{ev(id, map[string]any{"text": large})}, Cursor: id}
		}
		synctest.Wait()
		// One waits in run/create, and three fill the queue.
		if left := len(k.feed("hosts")); left != all-4 {
			t.Errorf("%d of %d events are still in the log, want %d", left, all, all-4)
		}
		close(k.block)
		synctest.Wait()
		if got := len(k.made()); got != all {
			t.Errorf("%d Runs, want %d", got, all)
		}
		if c := k.condition(conditionDegraded); c != nil && c["status"] == "True" {
			t.Errorf("Degraded = %v, want no event dropped", c)
		}
	})
}

func TestTheWeightOfAnEventCountsWhatItTakesInMemory(t *testing.T) {
	t.Parallel()
	zeros := make([]any, 1000)
	for i := range zeros {
		zeros[i] = json.Number("0")
	}
	if got := weigh(map[string]any{"list": zeros}); got < 32*1000 {
		t.Errorf("a list of 1000 numbers weighs %d, want what they take, not their text", got)
	}
}

func TestACursorOlderThanTheLogMakesTheConditionEventsLost(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		k := newTriggerKernel()
		startTrigger(t, k, map[string]any{"source": "source/hosts", "run": runOne()})
		k.feed("hosts") <- sdk.Events{Events: []map[string]any{ev("9", nil)}, Cursor: "9", Lost: true}
		synctest.Wait()
		if c := k.condition(conditionEventsLost); c == nil || c["status"] != "True" {
			t.Errorf("EventsLost = %v, want True", c)
		}
	})
}

func TestATargetThatDoesNotExistMakesTheTriggerDegraded(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		k := newTriggerKernel()
		k.missing = "command/backup"
		startTrigger(t, k, map[string]any{"source": "source/hosts", "run": runOne()})
		k.feed("hosts") <- sdk.Events{Events: []map[string]any{ev("1", nil)}, Cursor: "1"}
		synctest.Wait()
		if c := k.condition(conditionDegraded); c == nil || c["reason"] != "TargetNotFound" || !strings.Contains(fmt.Sprint(c["message"]), "command/backup") {
			t.Errorf("Degraded = %v, want TargetNotFound naming command/backup", c)
		}
	})
}

func TestDebounceMakesTheRunsOfTheLastEventOnceItIsQuiet(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		k := newTriggerKernel()
		startTrigger(t, k, map[string]any{"source": "source/hosts", "debounce": "30s", "run": runOne()})
		for i := range 3 {
			k.feed("hosts") <- sdk.Events{Events: []map[string]any{ev(fmt.Sprint(i), nil)}, Cursor: fmt.Sprint(i)}
			synctest.Wait()
			time.Sleep(10 * time.Second)
		}
		if got := k.made(); len(got) != 0 {
			t.Fatalf("runs = %v before it is quiet, want none", got)
		}
		time.Sleep(25 * time.Second)
		synctest.Wait()
		if got := k.made(); len(got) != 1 || got[0].Event != "hosts/2" {
			t.Errorf("runs = %v, want one for the last event hosts/2", got)
		}
	})
}

func TestACronEventWithForbidMakesNoRunWhileThePreviousStillRuns(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		k := newTriggerKernel()
		startTrigger(t, k, map[string]any{"source": "source/nightly", "run": runOne()})
		tick := func(id string) {
			e := map[string]any{"specversion": "1.0", "source": "nightly", "id": id, "type": typeCron, "data": map[string]any{"scheduledTime": id, "concurrency": "forbid"}}
			k.feed("nightly") <- sdk.Events{Events: []map[string]any{e}, Cursor: id}
			synctest.Wait()
			time.Sleep(2 * forbidLook)
		}
		tick("1")
		tick("2") // run-0 is still Pending
		if got := len(k.made()); got != 1 {
			t.Fatalf("runs = %d while the first still runs, want 1", got)
		}
		k.feed("system") <- sdk.Events{Events: []map[string]any{{
			"specversion": "1.0", "source": "system", "id": "p", "type": "dev.up1x.run.phase", "data": map[string]any{"run": "run-0", "phase": "Succeeded"},
		}}, Cursor: "10"}
		tick("3")
		if got := len(k.made()); got != 2 {
			t.Errorf("runs = %d once the first ended, want 2", got)
		}
	})
}

func TestATriggerOnRequestedInputsPassesTheirDataToItsRun(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		k := newTriggerKernel()
		startTrigger(t, k, map[string]any{
			"system": true, "when": "event.type == 'dev.up1x.input.requested'",
			"run": []any{map[string]any{"target": "command/notify", "action": "run", "with": map[string]any{"text": "${event.data.prompt} (${event.data.input})"}}},
		})
		// The kernel puts no answer and no secret in the data of the event.
		k.feed("system") <- sdk.Events{Events: []map[string]any{{
			"specversion": "1.0", "source": "system", "id": "i1", "type": "dev.up1x.input.requested",
			"data": map[string]any{"input": "in-1", "run": "r", "type": "approval", "prompt": "Deploy?"},
		}}, Cursor: "1"}
		synctest.Wait()
		if got := k.made(); len(got) != 1 || got[0].Inputs["text"] != "Deploy? (in-1)" || got[0].Event != "system/i1" {
			t.Errorf("runs = %+v, want one with the prompt and the Input", got)
		}
	})
}

func TestARestartWhileDebounceHoldsAnEventReadsItAgain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		k := newTriggerKernel()
		spec := map[string]any{"source": "source/hosts", "debounce": "30s", "run": runOne()}
		o := triggerObject(spec)
		o.Status = map[string]any{"cursor": "3"}
		stop := startObject(t, k, nil, o)
		k.feed("hosts") <- sdk.Events{Events: []map[string]any{ev("u/4", nil)}, Cursor: "4"}
		synctest.Wait()
		// The event is held; the cursor written is still the one before it.
		if c := k.status["cursor"]; c != nil && c != "3" {
			t.Fatalf("cursor = %v while debounce holds the event, want 3", c)
		}
		stop()
		k.mu.Lock()
		k.cursors = nil
		k.mu.Unlock()
		o.Status = map[string]any{"cursor": "3"}
		if c, ok := k.status["cursor"].(string); ok {
			o.Status["cursor"] = c
		}
		startObject(t, k, nil, o)
		synctest.Wait()
		if len(k.cursors) == 0 || k.cursors[0] != "3" {
			t.Fatalf("the Trigger started again reads from %v, want 3", k.cursors)
		}
		k.feed("hosts") <- sdk.Events{Events: []map[string]any{ev("u/4", nil)}, Cursor: "4"}
		synctest.Wait()
		time.Sleep(31 * time.Second)
		synctest.Wait()
		if got := k.made(); len(got) != 1 || got[0].Event != "hosts/u/4" || k.status["cursor"] != "4" {
			t.Errorf("runs = %v, cursor %v; want the held event made once and the cursor 4", got, k.status["cursor"])
		}
	})
}

func TestARunCreateThatFailsForAWhileIsAskedAgain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		k := newTriggerKernel()
		k.fail = []error{
			errors.New("connection closed"),
			&sdk.Error{Code: sdk.CodeLocked, Reason: "ConvergePending", Retryable: true},
		}
		startTrigger(t, k, map[string]any{"source": "source/hosts", "run": runOne()})
		k.feed("hosts") <- sdk.Events{Events: []map[string]any{ev("u/1", nil)}, Cursor: "1"}
		synctest.Wait()
		if c := k.status["cursor"]; c == "1" {
			t.Fatal("the cursor moved past an event whose Run is not made yet")
		}
		if c := k.condition(conditionDegraded); c == nil || c["status"] != "True" {
			t.Errorf("Degraded = %v while run/create fails, want True", c)
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if got := k.made(); len(got) != 1 || k.asked != 3 || k.status["cursor"] != "1" {
			t.Errorf("runs = %v after %d asks, cursor %v; want one Run on the third ask and the cursor 1", got, k.asked, k.status["cursor"])
		}
		if c := k.condition(conditionDegraded); c == nil || c["status"] != "False" {
			t.Errorf("Degraded = %v once the Run is made, want False", c)
		}
	})
}

func TestAPhaseLeftOutOfTheLogEndsTheWaitOfForbid(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		k := newTriggerKernel()
		startTrigger(t, k, map[string]any{"source": "source/nightly", "run": runOne()})
		tick := func(id string) {
			e := map[string]any{"specversion": "1.0", "source": "nightly", "id": id, "type": typeCron, "data": map[string]any{"scheduledTime": id, "concurrency": "forbid"}}
			k.feed("nightly") <- sdk.Events{Events: []map[string]any{e}, Cursor: id}
			synctest.Wait()
			time.Sleep(2 * forbidLook)
		}
		tick("1")
		k.feed("system") <- sdk.Events{Cursor: "50", Lost: true}
		tick("2")
		if got := len(k.made()); got != 2 {
			t.Errorf("runs = %d, want 2: the Run whose phases left the log counts as ended", got)
		}
	})
}

func TestAnEventReadCleanAfterALossClearsEventsLost(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		k := newTriggerKernel()
		startTrigger(t, k, map[string]any{"source": "source/hosts", "run": runOne()})
		k.feed("hosts") <- sdk.Events{Events: []map[string]any{ev("u/1", nil)}, Cursor: "9", Lost: true}
		synctest.Wait()
		k.feed("hosts") <- sdk.Events{Events: []map[string]any{ev("u/2", nil)}, Cursor: "10"}
		synctest.Wait()
		if c := k.condition(conditionEventsLost); c == nil || c["status"] != "False" {
			t.Errorf("EventsLost = %v, want False after a clean read", c)
		}
	})
}

func TestExpressionsCompareNumbersAcrossTypesAndKeepBigIntegers(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		k := newTriggerKernel()
		startTrigger(t, k, map[string]any{
			"source": "source/hosts", "when": "event.data.size > 1.5",
			"run": []any{map[string]any{"target": "command/notify", "action": "run", "with": map[string]any{
				"n": "${event.data.n}", "text": "n=${event.data.n}", "list": "${[event.data.n]}",
			}}},
		})
		big := json.Number("9007199254740993")
		k.feed("hosts") <- sdk.Events{Events: []map[string]any{
			ev("u/1", map[string]any{"size": json.Number("1"), "n": big}),
			ev("u/2", map[string]any{"size": json.Number("2"), "n": big}),
		}, Cursor: "2"}
		synctest.Wait()
		got := k.made()
		if len(got) != 1 || got[0].Event != "hosts/u/2" {
			t.Fatalf("runs = %+v, want one for the size 2 > 1.5", got)
		}
		in := got[0].Inputs
		if in["n"] != big || in["text"] != "n=9007199254740993" || fmt.Sprint(in["list"]) != "[9007199254740993]" {
			t.Errorf("inputs = %v, want 9007199254740993 exact", in)
		}
	})
}

func TestExpressionsOfATriggerHaveTheFunctionsOnText(t *testing.T) {
	t.Parallel()
	c, ps := compileTrigger(map[string]any{
		"source": "source/hosts", "when": "event.data.path.split('/')[0].upperAscii() == 'SITE'",
		"run": []any{map[string]any{"target": "command/notify", "action": "run", "with": map[string]any{"name": "${event.data.path.replace('/', '-')}"}}},
	}, nil)
	if len(ps) > 0 {
		t.Fatal(ps)
	}
	e := ev("u/1", map[string]any{"path": "site/a"})
	if ok, err := c.matches(e); !ok || err != nil {
		t.Errorf("matches = %t, %v, want true", ok, err)
	}
	if in, err := inputs(c.runs[0], e); err != nil || in["name"] != "site-a" {
		t.Errorf("inputs = %v, %v, want the name site-a", in, err)
	}

	c, ps = compileTrigger(map[string]any{"source": "source/hosts", "when": "event.data.path.replace('a', event.data.path) != ''", "run": runOne()}, nil)
	if len(ps) > 0 {
		t.Fatal(ps)
	}
	if _, err := c.matches(ev("u/2", map[string]any{"path": strings.Repeat("a", 200_000)})); err == nil || !strings.Contains(err.Error(), "cost limit exceeded") {
		t.Errorf("matches = %v, want the cost limit", err)
	}
}

func TestAnEventPassedOverByForbidTakesNoSlotOfThrottle(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		k := newTriggerKernel()
		startTrigger(t, k, map[string]any{
			"source": "source/nightly", "throttle": map[string]any{"per": "event.source", "max": json.Number("2"), "window": "1h"}, "run": runOne(),
		})
		tick := func(id string) {
			e := map[string]any{"specversion": "1.0", "source": "nightly", "id": id, "type": typeCron, "data": map[string]any{"scheduledTime": id, "concurrency": "forbid"}}
			k.feed("nightly") <- sdk.Events{Events: []map[string]any{e}, Cursor: id}
			synctest.Wait()
			time.Sleep(2 * forbidLook)
		}
		tick("1")
		tick("2") // passed over: run-0 still runs
		k.feed("system") <- sdk.Events{Events: []map[string]any{{
			"specversion": "1.0", "source": "system", "id": "p", "type": "dev.up1x.run.phase", "data": map[string]any{"run": "run-0", "phase": "Succeeded"},
		}}, Cursor: "10"}
		tick("3")
		if got := len(k.made()); got != 2 {
			t.Errorf("runs = %d, want 2: the event passed over used no slot", got)
		}
	})
}

func TestDebounceWithThrottleMakesTheRunsOfTheLastEvent(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		k := newTriggerKernel()
		startTrigger(t, k, map[string]any{
			"source": "source/hosts", "debounce": "30s", "throttle": map[string]any{"per": "event.source", "window": "1h"}, "run": runOne(),
		})
		for i := range 3 {
			k.feed("hosts") <- sdk.Events{Events: []map[string]any{ev(fmt.Sprintf("u/%d", i), nil)}, Cursor: fmt.Sprint(i)}
			synctest.Wait()
			time.Sleep(time.Second)
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if got := k.made(); len(got) != 1 || got[0].Event != "hosts/u/2" {
			t.Errorf("runs = %v, want one for the last event hosts/u/2", got)
		}
	})
}

func TestThrottleForgetsKeysWhoseWindowPassed(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		k := newTriggerKernel()
		var tr *trigger
		startTrigger(t, k, map[string]any{
			"source": "source/hosts", "throttle": map[string]any{"per": "event.data.k", "window": "1m"}, "run": runOne(),
		}, func(x *trigger) { tr = x })
		for i := range 50 {
			k.feed("hosts") <- sdk.Events{Events: []map[string]any{ev(fmt.Sprint(i), map[string]any{"k": fmt.Sprint(i)})}, Cursor: fmt.Sprint(i)}
			synctest.Wait()
		}
		time.Sleep(2 * time.Minute)
		k.feed("hosts") <- sdk.Events{Events: []map[string]any{ev("last", map[string]any{"k": "last"})}, Cursor: "51"}
		synctest.Wait()
		if n := len(tr.hits); n != 1 {
			t.Errorf("throttle keeps %d keys, want only the key of the last event", n)
		}
	})
}

func TestForbidReadsThePhasesOfItsRunFromTheAnswerOfTheEvent(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		k := newTriggerKernel()
		startTrigger(t, k, map[string]any{"source": "source/nightly", "run": runOne()})
		tick := func(id, cursor string) {
			e := map[string]any{"specversion": "1.0", "source": "nightly", "id": id, "type": typeCron, "data": map[string]any{"scheduledTime": id, "concurrency": "forbid"}}
			k.feed("nightly") <- sdk.Events{Events: []map[string]any{e}, Cursor: cursor}
			synctest.Wait()
			time.Sleep(2 * forbidLook)
		}
		tick("1", "70")
		tick("2", "71")
		k.mu.Lock()
		system := slices.Clone(k.system)
		k.mu.Unlock()
		// From the oldest event, a log that lost old events would end the
		// wait at once, and every check would read the whole log.
		if len(system) == 0 || system[0] != "70" {
			t.Errorf("phases read after %q, want after 70, the cursor of the answer of the event", system)
		}
	})
}

func TestAnOlderStatusNeverOverwritesANewerCursor(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		k := newTriggerKernel()
		k.holdFirst = true
		block := make(chan struct{})
		k.block = block
		startTrigger(t, k, map[string]any{"source": "source/hosts", "run": runOne()})
		k.feed("hosts") <- sdk.Events{Events: []map[string]any{ev("u/1", nil)}, Cursor: "9"}
		synctest.Wait() // the Run of u/1 is being asked for
		k.feed("hosts") <- sdk.Events{Cursor: "12", Lost: true}
		synctest.Wait() // EventsLost, without the cursor 9, is being written
		close(block)
		synctest.Wait()
		time.Sleep(2 * time.Second)
		k.mu.Lock()
		defer k.mu.Unlock()
		if k.status["cursor"] != "9" {
			t.Errorf("status = %v, want the cursor 9 kept", k.status)
		}
	})
}

func TestATriggerWritesOnlyItsOwnConditions(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		k := newTriggerKernel()
		o := triggerObject(map[string]any{"source": "source/hosts", "run": runOne()})
		o.Status = map[string]any{"conditions": []any{
			map[string]any{"type": "PruneDenied", "status": "True", "reason": "Denied"},
			map[string]any{"type": "Ready", "status": "True", "reason": "Ready"},
			map[string]any{"type": conditionDegraded, "status": "True", "reason": "RunFailed"},
		}}
		startObject(t, k, nil, o)
		k.feed("hosts") <- sdk.Events{Events: []map[string]any{ev("u/1", nil)}, Cursor: "9"}
		synctest.Wait()
		k.mu.Lock()
		defer k.mu.Unlock()
		conds, _ := k.status["conditions"].([]any)
		if len(conds) != 1 || conds[0].(map[string]any)["type"] != conditionDegraded {
			t.Errorf("conditions written = %v, want only Degraded", conds)
		}
	})
}
