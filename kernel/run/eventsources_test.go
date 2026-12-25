package run_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/store"
)

// eventSourceFiles are machineFiles whose plugin serves Machines as event
// sources.
func eventSourceFiles() map[string]string {
	files := machineFiles()
	files["pkgs/machines/up1x-package.yaml"] = strings.Replace(files["pkgs/machines/up1x-package.yaml"], "roles: { kinds: [Machine], actions: true }", "roles: { kinds: [Machine], actions: true, sources: [Machine] }", 1)
	return files
}

// sourceNote is a line of the source log of the test plugin.
type sourceNote struct {
	Op         string         `json:"op"`
	Name       string         `json:"name"`
	Generation json.Number    `json:"generation"`
	Status     map[string]any `json:"status"`
	PID        int            `json:"pid"`
}

// newEventSourceEnv is an execEnv whose plugin serves Machines as sources, with
// KeepSources running every few milliseconds, and the file the plugin notes
// each source/start and source/stop in.
// syncLog is a log that tests read while KeepSources writes it.
type syncLog struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *syncLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *syncLog) has(s string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Contains(l.b.String(), s)
}

// count returns how often the log holds s.
func (l *syncLog) count(s string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Count(l.b.String(), s)
}

// keepLogs holds what KeepSources logs in each newEventSourceEnv, by test.
var keepLogs sync.Map

func newEventSourceEnv(t *testing.T, idle time.Duration, failStarts ...int) (*execEnv, string) {
	t.Helper()
	return newEventSourceEnvWith(t, idle, map[string]any{"failSourceStarts": failStarts})
}

// newEventSourceEnvWith is newEventSourceEnv whose plugin has config too.
func newEventSourceEnvWith(t *testing.T, idle time.Duration, config map[string]any) (*execEnv, string) {
	t.Helper()
	log := filepath.Join(t.TempDir(), "sources.jsonl")
	config["sources"], config["sourceLog"] = []string{"Machine"}, log
	e := newExecEnvWith(t, execSetup{
		files: eventSourceFiles(), kinds: []string{"Machine"}, actions: execActionNames, sources: []string{"Machine"},
		config: config, idle: idle,
		sourceRetry: time.Minute,
	})
	e.start()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	kl := &syncLog{}
	keepLogs.Store(t.Name(), kl)
	go func() {
		defer close(done)
		e.invoker.KeepSources(ctx, 5*time.Millisecond, slog.New(slog.NewTextHandler(kl, nil)))
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return e, log
}

// sourceNotes waits until the source log holds n lines, and returns them.
func sourceNotes(t *testing.T, log string, n int) []sourceNote {
	t.Helper()
	deadline := time.Now().Add(patience)
	for {
		data, _ := os.ReadFile(log)
		var notes []sourceNote
		for line := range strings.Lines(string(data)) {
			var sn sourceNote
			if err := json.Unmarshal([]byte(line), &sn); err != nil {
				t.Fatal(err)
			}
			notes = append(notes, sn)
		}
		if len(notes) >= n {
			return notes
		}
		if time.Now().After(deadline) {
			t.Fatalf("source log = %+v, want %d lines", notes, n)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestASourceStartsForItsObjectAgainOnASpecChangeAndStopsOnceItIsGone(t *testing.T) {
	t.Parallel()
	e, log := newEventSourceEnv(t, 0)
	rec := e.machine("ticks", "")
	if n := sourceNotes(t, log, 1)[0]; n.Op != "start" || n.Name != "ticks" || n.Generation != "1" {
		t.Fatalf("first note = %+v, want the start of ticks at generation 1", n)
	}
	// The cursor the source writes is a status write, not a new generation.
	eventually(t, "the source writes its cursor", func() bool {
		cur, err := e.store.Get(t.Context(), rec.Object.Key())
		return err == nil && cur.Object.Status["cursor"] != nil
	})
	time.Sleep(50 * time.Millisecond)
	if notes := sourceNotes(t, log, 1); len(notes) != 1 {
		t.Fatalf("source log = %+v, want one start", notes)
	}

	e.resize("ticks", 2)
	notes := sourceNotes(t, log, 3)
	if notes[1].Op != "stop" || notes[2].Op != "start" || notes[2].Generation != "2" {
		t.Fatalf("source log = %+v, want the source replaced at generation 2", notes)
	}
	if notes[2].Status["cursor"] == nil {
		t.Errorf("the second start got status %v, want the cursor the source wrote", notes[2].Status)
	}

	err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		cur, err := tx.Get(t.Context(), rec.Object.Key())
		if err != nil {
			return err
		}
		return tx.Delete(t.Context(), cur.Object.Key(), cur.Object.Metadata.ResourceVersion)
	})
	if err != nil {
		t.Fatal(err)
	}
	if n := sourceNotes(t, log, 4)[3]; n.Op != "stop" || n.Name != "ticks" {
		t.Fatalf("last note = %+v, want ticks stopped", n)
	}
}

func TestASourceStartsAgainWithItsCursorOnTheInstanceAfterACrash(t *testing.T) {
	t.Parallel()
	e, log := newEventSourceEnv(t, 0)
	rec := e.machine("ticks", "")
	first := sourceNotes(t, log, 1)[0]
	inst, err := e.plugins.Get(t.Context(), "machines")
	if err != nil {
		t.Fatal(err)
	}
	// Once the cursor is stored, the instance dies.
	deadline := time.Now().Add(patience)
	for {
		cur, err := e.store.Get(t.Context(), rec.Object.Key())
		if err != nil {
			t.Fatal(err)
		}
		if cur.Object.Status["cursor"] != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the source wrote no cursor")
		}
		time.Sleep(5 * time.Millisecond)
	}
	inst.Kill("test")
	<-inst.Gone()
	notes := sourceNotes(t, log, 2)
	again := notes[len(notes)-1]
	if again.Op != "start" || again.PID == first.PID {
		t.Fatalf("source log = %+v, want a start on a new instance", notes)
	}
	if want := strconv.Itoa(first.PID); again.Status["cursor"] != want {
		t.Errorf("the new start got status %v, want the cursor %s of the first instance", again.Status, want)
	}
}

func TestASourceStartsWithTheCursorWrittenSinceItWasListed(t *testing.T) {
	t.Parallel()
	e, log := newEventSourceEnv(t, 0)
	obj := kerneltest.Object(t, e.ws.Catalog, "machines.example.com/Machine", "ticks", "")
	// KeepSources asks for the plugin only once it listed the source.
	var once sync.Once
	e.routes.mu.Lock()
	e.routes.before = func() {
		once.Do(func() {
			err := e.store.Tx(context.Background(), func(tx *store.Tx) error {
				rec, err := tx.Get(context.Background(), obj.Key())
				if err != nil {
					return err
				}
				rec.Object.Status = map[string]any{"cursor": "late"}
				_, err = tx.Update(context.Background(), rec, nil)
				return err
			})
			if err != nil {
				t.Error(err)
			}
		})
	}
	e.routes.mu.Unlock()
	e.machine("ticks", "")
	if n := sourceNotes(t, log, 1)[0]; n.Status["cursor"] != "late" {
		t.Errorf("the start got status %v, want the cursor late", n.Status)
	}
}

func TestASourceMovesToTheInstanceOfAnUpgradedPlugin(t *testing.T) {
	t.Parallel()
	e, log := newEventSourceEnv(t, 0)
	e.machine("ticks", "")
	first := sourceNotes(t, log, 1)[0]
	inst, err := e.plugins.Get(t.Context(), "machines")
	if err != nil {
		t.Fatal(err)
	}
	e.plugins.Retire("machines")
	notes := sourceNotes(t, log, 3)
	if notes[1].Op != "stop" || notes[1].PID != first.PID || notes[2].Op != "start" || notes[2].PID == first.PID {
		t.Errorf("source log = %+v, want it stopped, then started on a new instance", notes)
	}
	select {
	case <-inst.Gone():
	case <-time.After(20 * time.Second):
		t.Error("the old instance still runs")
	}
}

func TestSourcesNeverStartOnThePrivilegedInstance(t *testing.T) {
	t.Parallel()
	e, log := newEventSourceEnv(t, 0)
	e.machine("ticks", "")
	sourceNotes(t, log, 1)
	inst, err := e.plugins.Get(t.Context(), "machines")
	if err != nil {
		t.Fatal(err)
	}
	if e.routes.roots() != 0 || inst.Root() {
		t.Errorf("the instance for Runs with privilege root was asked for %d times, want none", e.routes.roots())
	}
}

func TestAnInstanceWithAnActiveSourceIsNotStoppedAsIdle(t *testing.T) {
	t.Parallel()
	e, log := newEventSourceEnv(t, 50*time.Millisecond)
	e.machine("ticks", "")
	sourceNotes(t, log, 1)
	inst, err := e.plugins.Get(t.Context(), "machines")
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	e.plugins.Check(t.Context())
	again, err := e.plugins.Get(t.Context(), "machines")
	if err != nil || again != inst {
		t.Errorf("the instance of the source was stopped as idle (%v)", err)
	}
}

func TestAFailedSourceStartIsSentAgainAfterItsRetry(t *testing.T) {
	t.Parallel()
	e, log := newEventSourceEnv(t, 0, 1)
	e.machine("ticks", "")
	kl, _ := keepLogs.Load(t.Name())
	deadline := time.Now().Add(patience)
	for !kl.(*syncLog).has("event source did not start") {
		if time.Now().After(deadline) {
			t.Fatal("no start was refused")
		}
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	if notes := sourceNotes(t, log, 0); len(notes) != 0 {
		t.Fatalf("source log = %+v, want the first start refused and not sent again yet", notes)
	}
	deadline = time.Now().Add(patience)
	for {
		e.clock.add(time.Minute)
		if notes := sourceNotes(t, log, 0); len(notes) > 0 {
			if n := notes[0]; n.Op != "start" || n.Name != "ticks" {
				t.Fatalf("note = %+v, want the start sent again", n)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the start was not sent again after its retry")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestADeletedSourceIsStoppedAfterItsUpdateFailedToStart(t *testing.T) {
	t.Parallel()
	e, log := newEventSourceEnv(t, 0, 2)
	rec := e.machine("ticks", "")
	sourceNotes(t, log, 1)
	e.resize("ticks", 3)
	time.Sleep(100 * time.Millisecond)
	err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		cur, err := tx.Get(t.Context(), rec.Object.Key())
		if err != nil {
			return err
		}
		return tx.Delete(t.Context(), cur.Object.Key(), cur.Object.Metadata.ResourceVersion)
	})
	if err != nil {
		t.Fatal(err)
	}
	notes := sourceNotes(t, log, 2)
	if len(notes) != 2 || notes[1].Op != "stop" || notes[1].Generation != "1" {
		t.Fatalf("source log = %+v, want the source of generation 1 stopped", notes)
	}
}

func TestSourcesThatChangeTogetherAllStopBeforeOneStarts(t *testing.T) {
	t.Parallel()
	e, log := newEventSourceEnv(t, 0)
	names := []string{"a", "b", "c"}
	for i, name := range names {
		e.machine(name, "")
		sourceNotes(t, log, i+1)
	}
	err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		for _, name := range names {
			obj := kerneltest.Object(t, e.ws.Catalog, "machines.example.com/Machine", name, "")
			rec, err := tx.Get(t.Context(), obj.Key())
			if err != nil {
				return err
			}
			rec.Object.Spec = map[string]any{"size": json.Number("2")}
			if err := e.write(t.Context(), tx, &rec, &store.Author{Principal: "user:budi", FieldManager: render.FieldManagerRootFiles}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	notes := sourceNotes(t, log, 9)[3:]
	for i, n := range notes {
		if want := map[bool]string{true: "stop", false: "start"}[i < 3]; n.Op != want {
			t.Fatalf("source log = %+v, want three stops, then three starts", notes)
		}
	}
}

func TestAStopThatFailedIsStillOwedOnceTheObjectIsGone(t *testing.T) {
	t.Parallel()
	e, log := newEventSourceEnvWith(t, 0, map[string]any{"failSourceStarts": []int{2}, "unknown": []string{"source/stop"}})
	rec := e.machine("ticks", "")
	sourceNotes(t, log, 1)
	kl, _ := keepLogs.Load(t.Name())
	failed := func(n int, what string) {
		t.Helper()
		eventually(t, what, func() bool { return kl.(*syncLog).count("event source did not stop") >= n })
	}
	// The stop for the new spec fails, and so does the start after it.
	e.resize("ticks", 3)
	failed(1, "the stop fails")
	eventually(t, "the start fails", func() bool { return kl.(*syncLog).has("event source did not start") })
	n := kl.(*syncLog).count("event source did not stop")
	err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		cur, err := tx.Get(t.Context(), rec.Object.Key())
		if err != nil {
			return err
		}
		return tx.Delete(t.Context(), cur.Object.Key(), cur.Object.Metadata.ResourceVersion)
	})
	if err != nil {
		t.Fatal(err)
	}
	failed(n+1, "the source that runs on is asked to stop once its object is gone")
}

func TestASourceThatChangedSinceItWasListedWaitsForTheOthersToStop(t *testing.T) {
	t.Parallel()
	e, log := newEventSourceEnv(t, 0)
	e.machine("trigger", "")
	sourceNotes(t, log, 1)
	// Both change once the new one is listed and before it starts: KeepSources asks
	// for the plugin in between.
	changed := false
	e.routes.mu.Lock()
	e.routes.before = func() {
		if changed {
			return
		}
		err := e.store.Tx(context.Background(), func(tx *store.Tx) error {
			for _, name := range []string{"cron", "trigger"} {
				obj := kerneltest.Object(t, e.ws.Catalog, "machines.example.com/Machine", name, "")
				rec, err := tx.Get(context.Background(), obj.Key())
				if err != nil {
					return err
				}
				rec.Object.Spec = map[string]any{"size": json.Number("2")}
				if err := e.write(context.Background(), tx, &rec, &store.Author{Principal: "user:budi", FieldManager: render.FieldManagerRootFiles}); err != nil {
					return err
				}
			}
			changed = true
			return nil
		})
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			t.Error(err)
		}
	}
	e.routes.mu.Unlock()
	e.machine("cron", "")
	// The one that ran stops before the new one starts as it is now.
	for _, n := range sourceNotes(t, log, 4)[1:] {
		if n.Op == "stop" && n.Name == "trigger" {
			return
		}
		if n.Name == "cron" && n.Generation == "2" {
			t.Fatalf("source log = %+v, want trigger stopped before cron starts at generation 2", sourceNotes(t, log, 4))
		}
	}
	t.Fatalf("source log = %+v, want trigger stopped", sourceNotes(t, log, 4))
}
