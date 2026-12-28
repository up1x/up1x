package events

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/up1x/up1x/sdk"
)

// The conditions a Trigger writes.
const (
	// conditionEventsLost: events left the event log before the Trigger
	// read them.
	conditionEventsLost = "EventsLost"
	// conditionDegraded: the Trigger dropped events from a full queue, or
	// could not make a Run.
	conditionDegraded = "Degraded"
)

// queueLimit is how many events a Trigger holds before it drops the
// oldest.
const queueLimit = 1000

// queueMemory is how many bytes of events, by weight, a Trigger holds before it
// waits to read more: the event log keeps those, and a restart holds no more.
const queueMemory = 32 << 20

// ownRunsKept is how many of the Runs it made a Trigger remembers, to
// leave out the events they cause.
const ownRunsKept = 1000

// forbidLook bounds how long a Trigger reads the events of the kernel to
// learn whether the Run it made for the previous time still runs.
const forbidLook = time.Second

// quietSave is how often at most a Trigger writes a cursor that only
// events it left out moved, so that the status it writes, which makes an
// event of its own, does not loop.
const quietSave = 30 * time.Second

// The bounds of the backoff of a run/create that may succeed later.
const (
	retryFirst = time.Second
	retryMax   = 30 * time.Second
)

// group is the group of the kinds of the plugin, and triggerKind the kind
// Trigger as run/create names it, with its group, so that no kind Trigger
// of another Package is taken for it.
const (
	group       = "events.up1x.dev"
	triggerKind = "trigger." + group
)

// codeInvalidParams is the JSON-RPC code of params the kernel cannot use.
const codeInvalidParams = -32602

// finalPhases are the phases a Run never leaves.
var finalPhases = []string{"Succeeded", "Failed", "Cancelled", "Denied", "Expired", "Stale", "Compensated"}

// triggerKernel is what a Trigger asks of the kernel.
type triggerKernel interface {
	WatchEvents(ctx context.Context, w sdk.EventWatch) (sdk.Events, error)
	CreateRun(ctx context.Context, n sdk.NewRun) (sdk.CreatedRun, error)
	SetStatus(ctx context.Context, ref sdk.ObjectRef, status map[string]any) (string, error)
}

// queued is an event waiting to be handled, with the cursor to keep once
// it is: the cursor of the answer whose last event it is, or "".
type queued struct {
	ev     map[string]any
	cursor string
	weight int
}

// held is the event that debounce holds, and the cursor to keep while it
// does: the one before the event, so that a restart reads it again.
type held struct {
	ev     map[string]any
	before string
	until  time.Time
}

// trigger is a Trigger that runs.
type trigger struct {
	k       triggerKernel
	ref     sdk.ObjectRef
	name    string
	c       *compiled
	limit   int
	sources *liveSources

	mu      sync.Mutex
	queue   []queued
	weight  int           // of the queue
	room    chan struct{} // told when the queue has room again
	wake    chan struct{}
	conds   []map[string]any
	cursor  string // the cursor after the last answer handled
	readAt  string // the cursor of the last answer read
	savedAt time.Time
	// saving is held from the snapshot of the status until it is written,
	// so that an older snapshot never overwrites a newer one. It is a
	// channel so that a wait for it ends with ctx.
	saving chan struct{}

	own     []string // the Runs it made, oldest first
	hits    map[string][]time.Time
	swept   time.Time
	held    *held
	changed bool // an event the Trigger did not leave out came since the last write
	// active is the Run made for the last event of a schedule with
	// concurrency forbid, and since the cursor to read its phases after.
	active, since string
}

// runTrigger runs the Trigger o until ctx is done.
func runTrigger(ctx context.Context, k triggerKernel, sources *liveSources, o sdk.Object) error {
	t, err := newTrigger(k, sources, o)
	if err != nil {
		return err
	}
	t.run(ctx)
	return nil
}

// newTrigger returns the Trigger o, to run on k, which reads the events of
// the Sources that run in sources.
func newTrigger(k triggerKernel, sources *liveSources, o sdk.Object) (*trigger, error) {
	c, problems := compileTrigger(o.Spec, nil)
	if len(problems) > 0 {
		return nil, fmt.Errorf("%s: %s", problems[0].Field, problems[0].Message)
	}
	t := &trigger{
		k: k, ref: sdk.ObjectRef{APIVersion: o.APIVersion, Kind: o.Kind, Name: o.Name()}, name: o.Name(),
		c: c, limit: queueLimit, sources: sources, wake: make(chan struct{}, 1), room: make(chan struct{}, 1), saving: make(chan struct{}, 1), hits: map[string][]time.Time{},
	}
	t.cursor, _ = o.Status["cursor"].(string)
	// Only the conditions of the Trigger are kept: those of the kernel are
	// not the plugin's to write.
	if conds, ok := o.Status["conditions"].([]any); ok {
		for _, c := range conds {
			if m, ok := c.(map[string]any); ok && (m["type"] == conditionEventsLost || m["type"] == conditionDegraded) {
				t.conds = append(t.conds, m)
			}
		}
	}
	return t, nil
}

// run reads and handles the events of the Trigger until ctx is done.
func (t *trigger) run(ctx context.Context) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	wg.Go(func() { t.read(ctx) })
	t.work(ctx)
	cancel()
	wg.Wait()
	if t.c.suspend {
		t.passOver()
	}
}

// passOverTimeout bounds how long a Trigger that is stopped takes for passOver,
// within the 10s that the kernel gives the plugin to shut down, and passOverRetry is
// how long it waits before it tries again.
const (
	passOverTimeout = 5 * time.Second
	passOverRetry   = 200 * time.Millisecond
)

// passOver keeps the end of the event log as the cursor of a suspended Trigger that
// is stopped: what it did not read or handle yet came while it was suspended too, and
// is not to run once it goes on. What the kernel refuses is tried again until
// passOverTimeout, but for a Trigger that is gone.
func (t *trigger) passOver() {
	ctx, cancel := context.WithTimeout(context.Background(), passOverTimeout)
	defer cancel()
	for {
		err := t.toEnd(ctx)
		if err == nil {
			return
		}
		t.warn(fmt.Errorf("keep where the events end: %w", err))
		// Any other error is of a connection that is closed.
		e, refused := errors.AsType[*sdk.Error](err)
		if !refused || e.Code == sdk.CodeNotFound || !sleep(ctx, passOverRetry) {
			return
		}
	}
}

// toEnd moves the cursor to the end of the event log, and writes it.
func (t *trigger) toEnd(ctx context.Context) error {
	res, err := t.k.WatchEvents(ctx, sdk.EventWatch{Source: t.c.source, NoWait: true})
	if err != nil {
		return err
	}
	t.mu.Lock()
	t.cursor = res.Cursor
	t.mu.Unlock()
	return t.write(ctx)
}

// read reads the events of the source into the queue until ctx is done.
func (t *trigger) read(ctx context.Context) {
	t.mu.Lock()
	cursor := t.cursor
	t.mu.Unlock()
	for t.waitForRoom(ctx) {
		res, err := t.k.WatchEvents(ctx, sdk.EventWatch{Source: t.c.source, Cursor: cursor})
		if err != nil {
			if ctx.Err() == nil {
				t.warn(fmt.Errorf("read events: %w", err))
				sleep(ctx, time.Second)
			}
			continue
		}
		t.mu.Lock()
		t.readAt = res.Cursor
		t.mu.Unlock()
		if res.Lost {
			t.setCondition(ctx, conditionEventsLost, true, "EventsLost", "events left the event log before the Trigger read them")
		} else {
			t.setCondition(ctx, conditionEventsLost, false, "EventsRead", "the Trigger read every event after its cursor")
		}
		if cursor == "" && len(res.Events) == 0 {
			// Where it began is kept, so that what comes while it does not
			// run is not missed before its first event.
			t.mu.Lock()
			t.cursor = res.Cursor
			t.mu.Unlock()
			t.save(ctx)
		}
		t.push(ctx, res.Events, res.Cursor)
		cursor = res.Cursor
	}
}

// waitForRoom waits until the queue has room, and reports false once ctx is done.
func (t *trigger) waitForRoom(ctx context.Context) bool {
	for ctx.Err() == nil {
		t.mu.Lock()
		full := t.weight >= queueMemory
		t.mu.Unlock()
		if !full {
			return true
		}
		select {
		case <-ctx.Done():
		case <-t.room:
		}
	}
	return false
}

// weigh returns about how many bytes of memory v, a value of JSON, takes.
func weigh(v any) int {
	n := 16
	switch x := v.(type) {
	case string:
		n += len(x)
	case json.Number:
		n += 16 + len(x)
	case map[string]any:
		for k, e := range x {
			n += 48 + len(k) + weigh(e)
		}
	case []any:
		for _, e := range x {
			n += weigh(e)
		}
	}
	return n
}

// push adds evs to the queue, the last with cursor, and drops the oldest
// events beyond the limit.
func (t *trigger) push(ctx context.Context, evs []map[string]any, cursor string) {
	if len(evs) == 0 {
		return
	}
	t.mu.Lock()
	for i, ev := range evs {
		q := queued{ev: ev, weight: weigh(ev)}
		t.weight += q.weight
		if i == len(evs)-1 {
			q.cursor = cursor
		}
		t.queue = append(t.queue, q)
	}
	dropped := len(t.queue) - t.limit
	if dropped > 0 {
		for _, q := range t.queue[:dropped] {
			t.weight -= q.weight
		}
		t.queue = slices.Delete(t.queue, 0, dropped)
	}
	t.mu.Unlock()
	select {
	case t.wake <- struct{}{}:
	default:
	}
	if dropped > 0 {
		t.setCondition(ctx, conditionDegraded, true, "QueueFull", fmt.Sprintf("the queue of %d events was full; the oldest %d were dropped", t.limit, dropped))
	}
}

// work handles the queued events until ctx is done.
func (t *trigger) work(ctx context.Context) {
	for {
		q, ok := t.pop()
		if ok {
			t.handle(ctx, q)
			continue
		}
		if !t.wait(ctx) {
			return
		}
	}
}

// wait waits for an event to be queued, or for debounce to end, and then
// makes the Runs of the event held. It reports false once ctx is done.
func (t *trigger) wait(ctx context.Context) bool {
	var timer <-chan time.Time
	if t.held != nil {
		tm := time.NewTimer(time.Until(t.held.until))
		defer tm.Stop()
		timer = tm.C
	}
	select {
	case <-ctx.Done():
		return false
	case <-t.wake:
	case <-timer:
		t.fire(ctx, t.held.ev)
		t.setHeld(nil)
		t.save(ctx)
	}
	return true
}

func (t *trigger) pop() (queued, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.queue) == 0 {
		return queued{}, false
	}
	q := t.queue[0]
	t.queue[0] = queued{} // what is handled is not kept
	t.queue = t.queue[1:]
	t.weight -= q.weight
	select {
	case t.room <- struct{}{}:
	default:
	}
	return q, true
}

// handle handles one event, and then keeps the cursor it carries. A cursor
// that only events left out moved is written at most every quietSave.
func (t *trigger) handle(ctx context.Context, q queued) {
	if !t.ignored(ctx, q.ev) {
		t.mu.Lock()
		t.changed = true
		t.mu.Unlock()
		t.consider(ctx, q.ev)
	}
	if q.cursor == "" || ctx.Err() != nil {
		return
	}
	t.mu.Lock()
	t.cursor = q.cursor
	due := t.changed || time.Since(t.savedAt) >= quietSave
	t.mu.Unlock()
	if due {
		t.save(ctx)
		t.mu.Lock()
		t.changed = false
		t.mu.Unlock()
	}
}

// ignored reports whether ev is an event the Trigger never acts on: one
// that a Run it made caused, a change of a Trigger, whose status the
// Triggers themselves write, or one that no Source of this plugin by its
// source emitted.
func (t *trigger) ignored(ctx context.Context, ev map[string]any) bool {
	if run, _ := ev["up1xrun"].(string); run != "" && slices.Contains(t.own, run) {
		return true
	}
	if ev["source"] == "system" {
		data, _ := ev["data"].(map[string]any)
		obj, _ := data["object"].(map[string]any)
		api, _ := obj["apiVersion"].(string)
		return obj["kind"] == kindTrigger && strings.HasPrefix(api, group+"/")
	}
	if t.sources == nil {
		return false
	}
	source, _ := ev["source"].(string)
	id, _ := ev["id"].(string)
	if !t.sources.emitted(ctx, source, id) {
		t.warn(fmt.Errorf("event %s/%s is not of the Source %s that runs here; left out", source, id, source))
		return true
	}
	return false
}

// consider runs the Trigger for ev when it matches, after debounce.
func (t *trigger) consider(ctx context.Context, ev map[string]any) {
	if t.c.suspend {
		return
	}
	ok, err := t.c.matches(ev)
	if err != nil {
		t.warn(fmt.Errorf("when, for event %v: %w", ev["id"], err))
	}
	if !ok {
		return
	}
	if t.c.debounce > 0 {
		before := t.cursor
		if t.held != nil {
			before = t.held.before
		}
		t.setHeld(&held{ev: ev, before: before, until: time.Now().Add(t.c.debounce)})
		return
	}
	t.fire(ctx, ev)
}

func (t *trigger) setHeld(h *held) {
	t.mu.Lock()
	t.held = h
	t.mu.Unlock()
}

// allow reports whether throttle lets ev make Runs, and counts it if so.
func (t *trigger) allow(ev map[string]any) bool {
	if t.c.per == nil {
		return true
	}
	key, err := t.c.key(ev)
	if err != nil {
		t.warn(fmt.Errorf("throttle per, for event %v: %w", ev["id"], err))
		return false
	}
	now := time.Now()
	if now.Sub(t.swept) >= t.c.window {
		for k, hits := range t.hits {
			if len(hits) == 0 || now.Sub(hits[len(hits)-1]) >= t.c.window {
				delete(t.hits, k)
			}
		}
		t.swept = now
	}
	hits := slices.DeleteFunc(t.hits[key], func(at time.Time) bool { return now.Sub(at) >= t.c.window })
	if len(hits) >= t.c.max {
		t.hits[key] = hits
		return false
	}
	t.hits[key] = append(hits, now)
	return true
}

// fire makes the Runs of the Trigger for ev, as concurrency forbid and
// throttle allow.
func (t *trigger) fire(ctx context.Context, ev map[string]any) {
	data, _ := ev["data"].(map[string]any)
	forbid := data["concurrency"] == "forbid"
	if forbid && t.stillRuns(ctx) {
		return
	}
	if !t.allow(ev) {
		return
	}
	source, _ := ev["source"].(string)
	id, _ := ev["id"].(string)
	for i, r := range t.c.runs {
		in, err := inputs(r, ev)
		if err != nil {
			t.failed(ctx, "RunFailed", fmt.Errorf("the inputs of run %d for event %s: %w", i, id, err))
			continue
		}
		n := sdk.NewRun{
			TargetRef: r.target, Action: r.action, Inputs: in,
			OnBehalfOf: triggerKind + "/" + t.name, Event: source + "/" + id,
			IdempotencyKey: t.name + "/" + source + "/" + id + "/" + strconv.Itoa(i),
		}
		made, ok := t.create(ctx, n)
		if !ok {
			continue
		}
		t.remember(made.Run.Name())
		t.setCondition(ctx, conditionDegraded, false, "RunMade", "the last Run the Trigger asked for was made")
		if phase, _ := made.Run.Status["phase"].(string); forbid && !slices.Contains(finalPhases, phase) {
			// The phases of the Run come after the events of the last
			// answer read, as it was made after that answer.
			t.mu.Lock()
			t.active, t.since = made.Run.Name(), t.readAt
			t.mu.Unlock()
		}
	}
}

// create asks for the Run n. A refusal that asking again cannot change
// is given up; any other error is asked again with a backoff until ctx is
// done, so that the event is not passed over. The idempotency key makes
// asking again safe.
func (t *trigger) create(ctx context.Context, n sdk.NewRun) (sdk.CreatedRun, bool) {
	wait := retryFirst
	for {
		made, err := t.k.CreateRun(ctx, n)
		if err == nil {
			return made, true
		}
		if ctx.Err() != nil {
			return sdk.CreatedRun{}, false
		}
		e, isRefusal := errors.AsType[*sdk.Error](err)
		final := isRefusal && !e.Retryable && slices.Contains([]int{sdk.CodeNotFound, codeInvalidParams, sdk.CodeDenied, sdk.CodeInvalidInput}, e.Code)
		reason := "RunFailed"
		if final && e.Code == sdk.CodeNotFound {
			reason = "TargetNotFound"
		}
		t.failed(ctx, reason, fmt.Errorf("run %s %s for event %s: %w", n.Action, n.TargetRef, n.Event, err))
		if final || !sleep(ctx, wait) {
			return sdk.CreatedRun{}, false
		}
		wait = min(2*wait, retryMax)
	}
}

// stillRuns reports whether the Run made for the previous event of a
// schedule with concurrency forbid has not ended, as the phases of Runs
// in the events of the kernel tell. When those events left the log before
// they were read, the Run is taken as ended.
func (t *trigger) stillRuns(ctx context.Context) bool {
	for t.active != "" {
		lctx, cancel := context.WithTimeout(ctx, forbidLook)
		res, err := t.k.WatchEvents(lctx, sdk.EventWatch{Source: "system", Cursor: t.since, Limit: 1000})
		cancel()
		if err != nil {
			break
		}
		if res.Lost {
			t.warn(fmt.Errorf("the phases of Run %s left the event log; it is taken as ended", t.active))
			t.active = ""
			break
		}
		if len(res.Events) == 0 {
			break
		}
		t.since = res.Cursor
		for _, ev := range res.Events {
			data, _ := ev["data"].(map[string]any)
			if ev["type"] == "dev.up1x.run.phase" && data["run"] == t.active && slices.Contains(finalPhases, fmt.Sprint(data["phase"])) {
				t.active = ""
			}
		}
	}
	return t.active != ""
}

// remember adds run to the Runs the Trigger made.
func (t *trigger) remember(run string) {
	t.own = append(t.own, run)
	if len(t.own) > ownRunsKept {
		t.own = t.own[1:]
	}
}

// failed tells the log and the status of the Trigger about err.
func (t *trigger) failed(ctx context.Context, reason string, err error) {
	t.warn(err)
	t.setCondition(ctx, conditionDegraded, true, reason, err.Error())
}

// setCondition sets the condition typ to True, or to False, with reason
// and message. A condition the Trigger never had is not added as False.
func (t *trigger) setCondition(ctx context.Context, typ string, on bool, reason, message string) {
	status := "False"
	if on {
		status = "True"
	}
	c := map[string]any{"type": typ, "status": status, "reason": reason, "message": message}
	now := time.Now().UTC().Format(time.RFC3339)
	t.mu.Lock()
	i := slices.IndexFunc(t.conds, func(m map[string]any) bool { return m["type"] == typ })
	switch {
	case i < 0 && !on:
		t.mu.Unlock()
		return
	case i < 0:
		c["lastTransitionTime"] = now
		t.conds = append(t.conds, c)
	case t.conds[i]["status"] == status && (!on || t.conds[i]["reason"] == reason && t.conds[i]["message"] == message):
		t.mu.Unlock()
		return
	default:
		c["lastTransitionTime"] = t.conds[i]["lastTransitionTime"]
		if t.conds[i]["status"] != status {
			c["lastTransitionTime"] = now
		}
		t.conds[i] = c
	}
	t.mu.Unlock()
	t.save(ctx)
}

// save writes the cursor and the conditions of the Trigger. While debounce
// holds an event, the cursor written is the one before it.
func (t *trigger) save(ctx context.Context) {
	if err := t.write(ctx); err != nil && ctx.Err() == nil {
		t.warn(fmt.Errorf("write the status: %w", err))
	}
}

// write is save that returns the error.
func (t *trigger) write(ctx context.Context) error {
	select {
	case t.saving <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-t.saving }()
	t.mu.Lock()
	cursor := t.cursor
	if t.held != nil {
		cursor = t.held.before
	}
	st := map[string]any{}
	if cursor != "" {
		st["cursor"] = cursor
	}
	if len(t.conds) > 0 {
		conds := make([]any, len(t.conds))
		for i, c := range t.conds {
			conds[i] = c
		}
		st["conditions"] = conds
	}
	t.mu.Unlock()
	if _, err := t.k.SetStatus(ctx, t.ref, st); err != nil {
		return err
	}
	t.mu.Lock()
	t.savedAt = time.Now()
	t.mu.Unlock()
	return nil
}

func (t *trigger) warn(err error) {
	fmt.Fprintf(os.Stderr, "trigger %s: %v\n", t.name, err)
}

// liveSources are the Sources that run in this plugin, by name and uid.
// The id of every event of a Source starts with its uid, so a Trigger
// tells the events of its Source from those that another plugin emits
// under the same name.
type liveSources struct {
	mu   sync.Mutex
	runs map[string]map[string]int // name to uid to how many run
}

// start notes that the Source name with uid runs, until the returned stop.
func (l *liveSources) start(name, uid string) (stop func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.runs == nil {
		l.runs = map[string]map[string]int{}
	}
	if l.runs[name] == nil {
		l.runs[name] = map[string]int{}
	}
	l.runs[name][uid]++
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		if l.runs[name][uid]--; l.runs[name][uid] <= 0 {
			delete(l.runs[name], uid)
		}
	}
}

// emitted reports whether the event with source and id is one that a
// Source of this plugin named source emitted. While no Source by that
// name runs, as before the plugin started it, it waits, until ctx is done.
func (l *liveSources) emitted(ctx context.Context, source, id string) bool {
	for {
		l.mu.Lock()
		uids := l.runs[source]
		found := len(uids) > 0
		ok := false
		for uid := range uids {
			ok = ok || strings.HasPrefix(id, uid+"/")
		}
		l.mu.Unlock()
		if found {
			return ok
		}
		if !sleep(ctx, 200*time.Millisecond) {
			return false
		}
	}
}
