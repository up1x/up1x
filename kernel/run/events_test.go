package run_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/events"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/store"
)

// mayUseEvents grants the plugin machines run/create on Machines and both
// event methods.
var mayUseEvents = append([]string{"events:emit", "events:watch"}, mayCreate...)

// newEventEnv is newCreateEnv with the Machine ticks, the source of the
// events the plugin emits.
func newEventEnv(t *testing.T, permissions []string, files map[string]string) *execEnv {
	t.Helper()
	e := newCreateEnv(t, permissions, files)
	e.machine("ticks", "")
	return e
}

// recordEvents makes the system events of the store until the test ends.
func (e *execEnv) recordEvents() {
	e.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		events.Record(ctx, e.store, time.Now, slog.New(slog.DiscardHandler))
	}()
	e.t.Cleanup(func() {
		cancel()
		<-done
	})
}

// awaitEvent waits until the event log holds the event with source and id,
// and returns it.
func awaitEvent(t *testing.T, st *store.Store, source, id string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(patience)
	for {
		ev, err := st.Event(t.Context(), source, id)
		if err == nil {
			var m map[string]any
			if err := json.Unmarshal(ev.JSON, &m); err != nil {
				t.Fatal(err)
			}
			return m
		}
		if !errors.Is(err, store.ErrNotFound) {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatalf("no event %s/%s", source, id)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// do runs action read on host, whose plugin does what inputs say, and
// returns its outputs.
func (e *execEnv) do(host store.Record, inputs map[string]any) map[string]any {
	e.t.Helper()
	name := e.submit(host, "read", runOptions{inputs: inputs})
	return e.awaitPhase(name, kinds.PhaseSucceeded).Status.Outputs
}

// tick is a CloudEvent of the source ticks with id.
func tick(id string, data map[string]any) map[string]any {
	return map[string]any{"specversion": "1.0", "source": "ticks", "id": id, "type": "example.tick", "data": data}
}

// watched returns the events that the outputs of a watch hold.
func watched(t *testing.T, out map[string]any) []map[string]any {
	t.Helper()
	list, ok := out["events"].([]any)
	if !ok {
		t.Fatalf("the watch gave %v", out)
	}
	var evs []map[string]any
	for _, v := range list {
		m, _ := v.(map[string]any)
		evs = append(evs, m)
	}
	return evs
}

func TestASucceededRunMakesARunPhaseEventThatAPluginWatches(t *testing.T) {
	t.Parallel()
	e := newEventEnv(t, mayUseEvents, nil)
	e.recordEvents()
	host := e.machine("ctl", "")
	name := e.submit(host, "read", runOptions{})
	e.awaitPhase(name, kinds.PhaseSucceeded)

	out := e.do(host, map[string]any{"do": "watch", "source": "system", "cursor": "0", "limit": json.Number("1000")})
	i := slices.IndexFunc(watched(t, out), func(ev map[string]any) bool {
		data, _ := ev["data"].(map[string]any)
		return ev["type"] == events.TypeRunPhase && data["run"] == name && data["phase"] == "Succeeded"
	})
	if i < 0 {
		t.Fatalf("the plugin saw no run.phase Succeeded of %s in %v", name, out["events"])
	}
	if ev := watched(t, out)[i]; ev[events.ExtensionRun] != name || ev["source"] != "system" {
		t.Errorf("event = %v, want up1xrun %s and source system", ev, name)
	}
}

func TestAPluginWatchesTheEventsOfAnotherPlugin(t *testing.T) {
	t.Parallel()
	e := newEventEnv(t, mayUseEvents, nil)
	host := e.machine("ctl", "")
	emitter := e.submit(host, "read", runOptions{inputs: map[string]any{"do": "emit", "event": tick("1", map[string]any{"n": json.Number("1")})}})
	e.awaitPhase(emitter, kinds.PhaseSucceeded)

	out := e.do(host, map[string]any{"do": "watch", "source": "ticks", "cursor": "0"})
	evs := watched(t, out)
	if len(evs) != 1 || evs[0]["id"] != "1" || evs[0][events.ExtensionRun] != emitter {
		t.Fatalf("events = %v, want tick 1 with up1xrun %s", evs, emitter)
	}
}

func TestAWatchThatDoesNotWaitTellsWhereTheLogEnds(t *testing.T) {
	t.Parallel()
	e := newEventEnv(t, mayUseEvents, nil)
	host := e.machine("ctl", "")
	for _, id := range []string{"1", "2"} {
		e.do(host, map[string]any{"do": "emit", "event": tick(id, nil)})
	}
	begun := time.Now()
	end := e.do(host, map[string]any{"do": "watch", "source": "ticks", "noWait": true})
	if evs, _ := end["events"].([]any); len(evs) != 0 || time.Since(begun) > 15*time.Second {
		t.Errorf("a watch without a cursor or a wait = %v after %s, want no events at once", end, time.Since(begun))
	}
	// What comes after is what the cursor leaves to read.
	e.do(host, map[string]any{"do": "emit", "event": tick("3", nil)})
	evs := watched(t, e.do(host, map[string]any{"do": "watch", "source": "ticks", "cursor": end["cursor"], "noWait": true}))
	if len(evs) != 1 || evs[0]["id"] != "3" {
		t.Errorf("events after the end = %v, want tick 3 alone", evs)
	}
}

func TestEventMethodsWithoutTheirPermissionAreDenied(t *testing.T) {
	t.Parallel()
	e := newEventEnv(t, mayCreate, nil)
	host := e.machine("ctl", "")
	wantCreateRefused(t, e.do(host, map[string]any{"do": "emit", "event": tick("1", nil)}), "-32010", run.ReasonMissingPermission)
	wantCreateRefused(t, e.do(host, map[string]any{"do": "watch", "cursor": "0"}), "-32010", run.ReasonMissingPermission)
}

func TestAnEmittedEventMustBeACloudEventOfAPlugin(t *testing.T) {
	t.Parallel()
	e := newEventEnv(t, mayUseEvents, nil)
	host := e.machine("ctl", "")
	noID := tick("", nil)
	delete(noID, "id")
	system := tick("1", nil)
	system["source"] = "system"
	upper := tick("1", nil)
	upper["Ext"] = "x"
	base64 := tick("1", nil)
	delete(base64, "data")
	base64["data_base64"] = "eA=="
	for name, tc := range map[string]struct {
		ev   map[string]any
		code string
	}{
		"no id":           {noID, "-32602"},
		"source system":   {system, "-32010"},
		"uppercase name":  {upper, "-32602"},
		"data in base64":  {base64, "-32602"},
		"wrong version":   {map[string]any{"specversion": "0.3", "source": "ticks", "id": "1", "type": "t"}, "-32602"},
		"slash in source": {map[string]any{"specversion": "1.0", "source": "a/b", "id": "1", "type": "t"}, "-32010"},
	} {
		t.Run(name, func(t *testing.T) {
			reason := run.ReasonInvalidEvent
			if tc.code == "-32010" {
				reason = run.ReasonNotOwner
			}
			wantCreateRefused(t, e.do(host, map[string]any{"do": "emit", "event": tc.ev}), tc.code, reason)
		})
	}
}

func TestAFieldMarkedSensitiveInTheEventSchemaIsMasked(t *testing.T) {
	t.Parallel()
	files := machineFiles()
	files["pkgs/machines/defs/machine.yaml"] += "  events:\n    - type: example.login\n" +
		"      schema: { type: object, properties: { user: { type: string }, password: { type: string, x-up1x-sensitive: true } } }\n"
	e := newEventEnv(t, mayUseEvents, files)
	host := e.machine("ctl", "")
	ev := tick("1", map[string]any{"user": "budi", "password": "hunter2-long"})
	ev["type"] = "example.login"
	e.do(host, map[string]any{"do": "emit", "event": ev, "outside": true})
	got := awaitEvent(t, e.store, "ticks", "1")
	data, _ := got["data"].(map[string]any)
	if data["password"] != secret.Marker || data["user"] != "budi" {
		t.Errorf("data = %v, want the password masked and the user kept", data)
	}
}

func TestASecretTheRunResolvedIsMaskedInItsEvent(t *testing.T) {
	t.Parallel()
	e := newSecretEnv(t, "events:emit")
	w := e.world()
	e.object("Widget", "ticks")
	ev := tick("s1-{v}", map[string]any{"said": "token {v} as {b64}"})
	ev["note"] = "noted {v}"
	c := e.invoke(e.start(w, "run", map[string]any{
		"do": "secret", "refs": []any{ref("api-token", "value")}, "event": ev,
	}))
	wantPhase(t, c, kinds.PhaseSucceeded, "")
	got, _, err := e.store.EventsAfter(t.Context(), 0, "ticks", 10)
	if err != nil || len(got) != 1 {
		t.Fatalf("events = %v, %v; want one", got, err)
	}
	logged := got[0]
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(logged.JSON), "tok-0123456789") || strings.Contains(string(logged.JSON), "dG9rLTAxMjM0NTY3ODk=") ||
		strings.Contains(logged.ID, "tok-") || strings.Count(string(logged.JSON), secret.Marker) < 4 {
		t.Errorf("event %s = %s, want the secret masked in id, note and data", logged.ID, logged.JSON)
	}
}

func TestARunCausedByAnEventIsOnTheSurfaceEventOneDeeperThanItsCause(t *testing.T) {
	t.Parallel()
	e := newEventEnv(t, mayUseEvents, nil)
	host := e.machine("ctl", "")
	e.machine("web", "")
	emitter := e.submit(host, "read", runOptions{inputs: map[string]any{"do": "emit", "event": tick("1", nil)}})
	e.awaitPhase(emitter, kinds.PhaseSucceeded)
	e.do(host, map[string]any{"do": "emit", "event": tick("2", nil), "outside": true})

	req := map[string]any{"target": webRef(), "action": "read", "onBehalfOf": "machine/ctl", "event": "ticks/1", "key": "ctl/ticks/1/0", "outside": true}
	c := e.made(e.create(host, req, runOptions{}))
	s := c.Spec
	if s.Surface != "event" || s.Principal != "user:budi" || s.CreatedBy != "plugin:machines" || s.Depth != 1 || s.OnBehalfOf != "machine/ctl" {
		t.Errorf("spec = %+v, want surface event, user:budi, plugin:machines, depth 1 and machine/ctl", s)
	}
	if s.CausedBy == nil || s.CausedBy.Run != emitter || s.CausedBy.Event != "ticks/1" {
		t.Errorf("causedBy = %+v, want run %s and event ticks/1", s.CausedBy, emitter)
	}

	req["event"], req["key"] = "ticks/2", "ctl/ticks/2/0"
	c2 := e.made(e.create(host, req, runOptions{}))
	if c2.Spec.Depth != 0 || c2.Spec.CausedBy.Run != "" {
		t.Errorf("spec = %+v, want depth 0 and no Run for an event emitted outside a Run", c2.Spec)
	}
}

func TestARunCausedByAnEventStaysDeeperAfterItsCauseIsGone(t *testing.T) {
	t.Parallel()
	e := newEventEnv(t, mayUseEvents, nil)
	host := e.machine("ctl", "")
	e.machine("web", "")
	emitter := e.submit(host, "read", runOptions{inputs: map[string]any{"do": "emit", "event": tick("1", nil)}})
	gone := e.awaitPhase(emitter, kinds.PhaseSucceeded)
	err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		return tx.Delete(t.Context(), gone.Record.Object.Key(), gone.Record.Object.Metadata.ResourceVersion)
	})
	if err != nil {
		t.Fatal(err)
	}
	c := e.made(e.create(host, map[string]any{"target": webRef(), "action": "read", "onBehalfOf": "machine/ctl", "event": "ticks/1", "outside": true}, runOptions{}))
	if c.Spec.Depth != 1 || c.Spec.CausedBy.Run != emitter {
		t.Errorf("spec = %+v, want depth 1 caused by %s", c.Spec, emitter)
	}
}

func TestTheKeyOfARunCausedByAnEventIsScopedToItsObject(t *testing.T) {
	t.Parallel()
	files := machineFiles()
	files["pkgs/machines/up1x-package.yaml"] = strings.Replace(files["pkgs/machines/up1x-package.yaml"], "kinds: [Machine]", "kinds: [Machine, Robot]", 1)
	files["pkgs/machines/defs/robot.yaml"] = strings.NewReplacer("machines.machines", "robots.machines", "kind: Machine, plural: machines, singular: machine", "kind: Robot, plural: robots, singular: robot").
		Replace(files["pkgs/machines/defs/machine.yaml"])
	e := newExecEnvWith(t, execSetup{files: files, kinds: []string{"Machine", "Robot"}, actions: execActionNames, permissions: mayUseEvents})
	e.start()
	host := e.machine("ticks", "")
	e.machine("web", "")
	e.machine("twin", "")
	e.objectOf("machines.example.com/Robot", "twin", "")
	e.do(host, map[string]any{"do": "emit", "event": tick("1", nil), "outside": true})
	req := map[string]any{"target": webRef(), "action": "read", "onBehalfOf": "machine/twin", "event": "ticks/1", "key": "twin/ticks/1/0", "outside": true}
	a := e.made(e.create(host, req, runOptions{}))
	req["onBehalfOf"] = "robot/twin"
	b := e.made(e.create(host, req, runOptions{}))
	if a.Record.Object.Metadata.Name == b.Record.Object.Metadata.Name {
		t.Errorf("the same key on behalf of two objects named twin gave one Run %s", a.Record.Object.Metadata.Name)
	}
}

func TestAnEventFromASourceThePluginDoesNotOwnIsDenied(t *testing.T) {
	t.Parallel()
	e := newCreateEnv(t, mayUseEvents, gadgetFiles())
	host := e.machine("ctl", "")
	e.objectOf("gadgets.example.com/Gadget", "g", "")
	for _, source := range []string{"g", "nothing"} {
		ev := tick("1", nil)
		ev["source"] = source
		wantCreateRefused(t, e.do(host, map[string]any{"do": "emit", "event": ev}), "-32010", run.ReasonNotOwner)
	}
}

func TestAnEventFromANameAnotherPluginAlsoOwnsIsDenied(t *testing.T) {
	t.Parallel()
	e := newCreateEnv(t, mayUseEvents, gadgetFiles())
	host := e.machine("ctl", "")
	// The plugin machines owns the Machine nightly, but the Gadget nightly
	// of another plugin bears the name: an event of the source nightly
	// could pass for one of the Gadget.
	e.machine("nightly", "")
	e.objectOf("gadgets.example.com/Gadget", "nightly", "")
	ev := tick("1", nil)
	ev["source"] = "nightly"
	wantCreateRefused(t, e.do(host, map[string]any{"do": "emit", "event": ev}), "-32010", run.ReasonNotOwner)
}

func TestAnEventWhileTheWorkspaceIsNotLoadedWaits(t *testing.T) {
	t.Parallel()
	e := newEventEnv(t, mayUseEvents, nil)
	host := e.machine("ctl", "")
	file := filepath.Join(t.TempDir(), "go")
	name := e.submit(host, "read", runOptions{inputs: map[string]any{"do": "emit", "event": tick("1", nil), "wait": file}})
	awaitFile(t, file+".started")
	e.invoker.SetCatalog(nil)
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// The Run itself ends only with the workspace loaded again.
	awaitFile(t, file+".done")
	e.invoker.SetCatalog(e.ws.Catalog)
	out := e.awaitPhase(name, kinds.PhaseSucceeded).Status.Outputs
	wantCreateRefused(t, out, "-32020", run.ConditionWorkspaceNotLoaded)
}

func TestAPluginThatWatchesEventsIsNotStoppedAsIdle(t *testing.T) {
	t.Parallel()
	e := newExecEnvWith(t, execSetup{files: machineFiles(), kinds: []string{"Machine"}, actions: execActionNames, permissions: mayUseEvents, idle: 50 * time.Millisecond})
	e.start()
	host := e.machine("ctl", "")
	e.do(host, map[string]any{"do": "watch", "background": true})
	inst, err := e.plugins.Get(t.Context(), "machines")
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	e.plugins.Check(t.Context())
	again, err := e.plugins.Get(t.Context(), "machines")
	if err != nil || again != inst {
		t.Errorf("the watching instance was stopped as idle (%v)", err)
	}
}

func TestRunCreateRefusesAnEventNotInTheLog(t *testing.T) {
	t.Parallel()
	e := newEventEnv(t, mayUseEvents, nil)
	host := e.machine("ctl", "")
	e.machine("web", "")
	out := e.create(host, map[string]any{"target": webRef(), "action": "read", "onBehalfOf": "machine/ctl", "event": "ticks/none", "outside": true}, runOptions{})
	wantCreateRefused(t, out, "-32019", run.ReasonEventNotFound)
	e.do(host, map[string]any{"do": "emit", "event": tick("1", nil), "outside": true})
	for _, key := range []string{"other/ticks/1/0", "ctl/ticks/2/0"} {
		out = e.create(host, map[string]any{"target": webRef(), "action": "read", "onBehalfOf": "machine/ctl", "event": "ticks/1", "key": key, "outside": true}, runOptions{})
		wantCreateRefused(t, out, "-32016", run.ReasonInvalidKey)
	}
	out = e.create(host, map[string]any{"target": webRef(), "action": "read", "event": "ticks/1"}, runOptions{})
	wantCreateRefused(t, out, "-32602", "InvalidParams")
}

func TestAWatcherThatRestartsFromItsCursorMissesNoEventAndMakesNoRunTwice(t *testing.T) {
	t.Parallel()
	e := newEventEnv(t, mayUseEvents, nil)
	host := e.machine("ctl", "")
	e.machine("web", "")
	emit := func(id string) { e.do(host, map[string]any{"do": "emit", "event": tick(id, nil), "outside": true}) }
	emit("1")
	first := e.do(host, map[string]any{"do": "watch", "source": "ticks", "cursor": "0"})
	if evs := watched(t, first); len(evs) != 1 || evs[0]["id"] != "1" {
		t.Fatalf("first watch = %v", evs)
	}
	cursor, _ := first["cursor"].(string)

	inst, err := e.plugins.Get(t.Context(), "machines")
	if err != nil {
		t.Fatal(err)
	}
	inst.Kill("stopped by the test")
	<-inst.Gone()
	// The next instance starts once its backoff is over, by the clock of
	// the plugins, which is not that of the Executor.
	deadline := time.Now().Add(patience)
	for {
		if _, err := e.plugins.Get(t.Context(), "machines"); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the plugin did not start again")
		}
		time.Sleep(5 * time.Millisecond)
	}
	emit("2")
	emit("3")
	emit("2") // the source sends the same event again
	rest := e.do(host, map[string]any{"do": "watch", "source": "ticks", "cursor": cursor, "count": json.Number("2")})
	var got []any
	for _, ev := range watched(t, rest) {
		got = append(got, ev["id"])
	}
	if len(got) != 2 || got[0] != "2" || got[1] != "3" {
		t.Fatalf("after the restart the watch gave %v, want 2 and 3", got)
	}

	req := map[string]any{"target": webRef(), "action": "run", "onBehalfOf": "machine/ctl", "event": "ticks/2", "key": "ctl/ticks/2/0", "outside": true}
	a := e.made(e.create(host, req, runOptions{}))
	again := e.create(host, req, runOptions{})
	if again["run"] != a.Record.Object.Metadata.Name || again["existing"] != true {
		t.Errorf("the event handled again gave %v, want the Run %s", again, a.Record.Object.Metadata.Name)
	}
}

func TestACursorOlderThanTheRetentionReportsLostEvents(t *testing.T) {
	t.Parallel()
	e := newExecEnvWith(t, execSetup{files: machineFiles(), kinds: []string{"Machine"}, actions: execActionNames, permissions: mayUseEvents, storeClock: true})
	e.start()
	host := e.machine("ctl", "")
	e.machine("ticks", "")
	e.do(host, map[string]any{"do": "emit", "event": tick("old", nil), "outside": true})
	e.clock.add(store.EventAge + time.Minute)
	e.do(host, map[string]any{"do": "emit", "event": tick("new", nil), "outside": true})
	out := e.do(host, map[string]any{"do": "watch", "source": "ticks", "cursor": "0"})
	evs := watched(t, out)
	if out["lost"] != true || len(evs) != 1 || evs[0]["id"] != "new" {
		t.Errorf("watch = %v, want only the new event and lost", out)
	}
}

// phaseEvents returns the phases of the run.phase events of the Run name
// in the log of st, oldest first.
func phaseEvents(t *testing.T, st *store.Store, name string) []string {
	t.Helper()
	got, _, err := st.EventsAfter(t.Context(), 0, events.SourceSystem, 1000)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range got {
		var ev struct {
			Type string `json:"type"`
			Run  string `json:"up1xrun"`
			Data struct {
				Phase string `json:"phase"`
			} `json:"data"`
		}
		if err := json.Unmarshal(e.JSON, &ev); err != nil {
			t.Fatal(err)
		}
		if ev.Type == events.TypeRunPhase && ev.Run == name {
			out = append(out, ev.Data.Phase)
		}
	}
	return out
}

func TestThePhaseEventsOfAChildRunNameItsParent(t *testing.T) {
	t.Parallel()
	e := newCreateEnv(t, mayCreate, nil)
	host := e.machine("ctl", "")
	e.machine("web", "")
	child := e.made(e.create(host, map[string]any{"target": webRef(), "action": "read"}, runOptions{}))
	parents := map[string]map[any]bool{}
	got, _, err := e.store.EventsAfter(t.Context(), 0, events.SourceSystem, 1000)
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range got {
		var ev struct {
			Type string         `json:"type"`
			Run  string         `json:"up1xrun"`
			Data map[string]any `json:"data"`
		}
		if err := json.Unmarshal(g.JSON, &ev); err != nil {
			t.Fatal(err)
		}
		if ev.Type != events.TypeRunPhase {
			continue
		}
		if parents[ev.Run] == nil {
			parents[ev.Run] = map[any]bool{}
		}
		parent, has := ev.Data["parentRun"]
		if !has {
			parent = "none"
		}
		parents[ev.Run][parent] = true
	}
	want := map[string]map[any]bool{
		child.Spec.ParentRun:              {"none": true},
		child.Record.Object.Metadata.Name: {child.Spec.ParentRun: true},
	}
	if diff := cmp.Diff(want, parents); diff != "" {
		t.Errorf("parentRun in the events of each Run (-want +got):\n%s", diff)
	}
}

func TestARunThatEntersAPhaseTwiceMakesTwoEvents(t *testing.T) {
	t.Parallel()
	e := newInvokeEnv(t, invokeOptions{})
	w := e.object("Widget", "w")
	name := e.start(w, "run", map[string]any{"do": "crash"})
	if err := e.answer(e.unknownInput(e.invoke(name)), kinds.AnswerRetry); err != nil {
		t.Fatal(err)
	}
	if err := e.answer(e.unknownInput(e.invoke(name)), kinds.AnswerAssumeSucceeded); err != nil {
		t.Fatal(err)
	}
	got := phaseEvents(t, e.store, name)
	count := func(p string) int {
		n := 0
		for _, g := range got {
			if g == p {
				n++
			}
		}
		return n
	}
	if count("AwaitingInput") != 2 || count("Running") != 2 || got[len(got)-1] != "Succeeded" {
		t.Errorf("phases = %v, want AwaitingInput and Running twice each, then Succeeded", got)
	}
}

func TestAnInputAPluginAsksForNamesItsRun(t *testing.T) {
	t.Parallel()
	e := newInvokeEnv(t, invokeOptions{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		events.Record(ctx, e.store, time.Now, slog.New(slog.DiscardHandler))
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	w := e.object("Widget", "w")
	name := e.start(w, "read", map[string]any{"do": "ask", "input": map[string]any{"type": "text", "prompt": "which?"}})
	c := e.invoke(name)
	if len(c.Status.Obligations) != 1 {
		t.Fatalf("run = %+v, want it awaiting its Input", c.Status)
	}
	input := c.Status.Obligations[0].Input
	var uid string
	err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		in, err := run.GetInput(t.Context(), tx, input)
		uid = in.Record.Object.Metadata.UID
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	requested := awaitEvent(t, e.store, events.SourceSystem, uid)
	if requested["type"] != events.TypeInputRequested || requested[events.ExtensionRun] != name {
		t.Errorf("event = %v, want input.requested with up1xrun %s", requested, name)
	}
	got, _, err := e.store.EventsAfter(t.Context(), 0, events.SourceSystem, 1000)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, ev := range got {
		var m map[string]any
		if err := json.Unmarshal(ev.JSON, &m); err != nil {
			t.Fatal(err)
		}
		data, _ := m["data"].(map[string]any)
		obj, _ := data["object"].(map[string]any)
		if m["type"] == events.TypeObjectChanged && obj["uid"] == uid {
			found = true
			if m[events.ExtensionRun] != name {
				t.Errorf("object.changed of the Input = %v, want up1xrun %s", m, name)
			}
		}
	}
	if !found {
		t.Error("no object.changed of the Input")
	}
}

// awaitFile waits until the file exists.
func awaitFile(t *testing.T, file string) {
	t.Helper()
	deadline := time.Now().Add(patience)
	for {
		if _, err := os.Stat(file); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("no file %s", file)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
