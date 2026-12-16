package main

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/up1x/up1x/sdk"
)

// fakeKernel keeps the events a source emits once per id, as the event log
// does, and the status it writes.
type fakeKernel struct {
	mu     sync.Mutex
	ids    []string // in the order first emitted
	events map[string]map[string]any
	sent   int // every emit, repeats included
	status map[string]any
}

func (k *fakeKernel) EmitEvent(_ context.Context, ev map[string]any) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.events == nil {
		k.events = map[string]map[string]any{}
	}
	k.sent++
	id, _ := ev["id"].(string)
	if _, ok := k.events[id]; !ok {
		k.ids = append(k.ids, id)
		k.events[id] = ev
	}
	return nil
}

func (k *fakeKernel) SetStatus(_ context.Context, _ sdk.ObjectRef, status map[string]any) (string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.status = status
	return "1", nil
}

func (k *fakeKernel) logged() []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.Clone(k.ids)
}

func (k *fakeKernel) event(id string) map[string]any {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.events[id]
}

func (k *fakeKernel) sentCount() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.sent
}

func (k *fakeKernel) cursor() string {
	k.mu.Lock()
	defer k.mu.Unlock()
	c, _ := k.status["cursor"].(string)
	return c
}

func sourceObject(spec map[string]any, cursor string) sdk.Object {
	o := sdk.Object{APIVersion: "events.up1x.dev/v1alpha1", Kind: kindSource, Metadata: map[string]any{"name": "tick", "uid": "u1"}, Spec: spec}
	if cursor != "" {
		o.Status = map[string]any{"cursor": cursor, "cursorOf": cursorOf(spec)}
	}
	return o
}

// start runs the source of o on k until the test stops it.
func start(t *testing.T, k kernel, o sdk.Object) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, k, o) }()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			cancel()
			if err := <-done; err != nil {
				t.Errorf("run: %v", err)
			}
		})
	}
	t.Cleanup(stop)
	return stop
}

func TestScheduleNextFollowsTheFieldsOfCron(t *testing.T) {
	t.Parallel()
	at := func(s string) time.Time {
		v, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, c := range []struct{ schedule, after, want string }{
		{"0 2 * * *", "2026-12-15T01:30:00Z", "2026-12-15T02:00:00Z"},
		{"0 2 * * *", "2026-12-15T02:00:00Z", "2026-12-16T02:00:00Z"},
		{"*/15 * * * *", "2026-12-15T10:07:00Z", "2026-12-15T10:15:00Z"},
		{"30 9 1 * 1", "2026-12-15T10:00:00Z", "2026-12-21T09:30:00Z"}, // a Monday comes before the 1st
		{"0 0 29 2 *", "2026-03-01T00:00:00Z", "2028-02-29T00:00:00Z"},
		{"0 12 * * 7", "2026-12-15T00:00:00Z", "2026-12-20T12:00:00Z"}, // 7 is Sunday
		{"*/10 * * * * *", "2026-12-15T10:00:05Z", "2026-12-15T10:00:10Z"},
		{"0-10/5,30 8 * * *", "2026-12-15T08:06:00Z", "2026-12-15T08:10:00Z"},
	} {
		sc, err := parseSchedule(c.schedule)
		if err != nil {
			t.Fatalf("%s: %v", c.schedule, err)
		}
		if got := sc.next(at(c.after), time.UTC); !got.Equal(at(c.want)) {
			t.Errorf("next of %q after %s = %s, want %s", c.schedule, c.after, got, c.want)
		}
	}
	for _, bad := range []string{"", "* * * *", "60 * * * *", "* * 0 * *", "*/0 * * * *", "a * * * *", "5-2 * * * *"} {
		if _, err := parseSchedule(bad); err == nil {
			t.Errorf("parseSchedule(%q) took it", bad)
		}
	}
}

func TestTheScheduleFollowsItsTimezone(t *testing.T) {
	t.Parallel()
	loc, err := time.LoadLocation("Asia/Jakarta")
	if err != nil {
		t.Skip("no time zone database")
	}
	sc, _ := parseSchedule("0 2 * * *")
	got := sc.next(time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC), loc)
	if want := time.Date(2026, 12, 15, 19, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("next = %s, want 02:00 in Jakarta, %s", got.UTC(), want)
	}
}

func TestCronEmitsOnItsScheduleWithTheTimeAsID(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		k := &fakeKernel{}
		stop := start(t, k, sourceObject(map[string]any{"type": "cron", "schedule": "*/10 * * * * *", "timezone": "UTC", "concurrency": "allow"}, ""))
		time.Sleep(35 * time.Second)
		synctest.Wait()
		stop()
		got := k.logged()
		want := []string{"u1/2000-01-01T00:00:10Z", "u1/2000-01-01T00:00:20Z", "u1/2000-01-01T00:00:30Z"}
		if !slices.Equal(got, want) {
			t.Fatalf("events = %v, want %v", got, want)
		}
		ev := k.event(want[0])
		data, _ := ev["data"].(map[string]any)
		if ev["type"] != typeCron || ev["source"] != "tick" || data["scheduledTime"] != "2000-01-01T00:00:10Z" || data["concurrency"] != "allow" {
			t.Errorf("event = %v", ev)
		}
		if k.cursor() != "2000-01-01T00:00:30Z" {
			t.Errorf("cursor = %q, want the last time %s", k.cursor(), want[2])
		}
	})
}

func TestCronAfterTheKernelMissedThreeTimesFollowsMissed(t *testing.T) {
	t.Parallel()
	for missed, want := range map[string][]string{
		"skip":    nil,
		"runOnce": {"u1/2000-01-01T00:00:00Z"},
		"runAll":  {"u1/1999-12-31T22:00:00Z", "u1/1999-12-31T23:00:00Z", "u1/2000-01-01T00:00:00Z"},
	} {
		t.Run(missed, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				// The kernel stopped at 21:15 and starts again at 00:30:
				// 22:00, 23:00 and 00:00 passed while it did not run.
				time.Sleep(30 * time.Minute)
				k := &fakeKernel{}
				stop := start(t, k, sourceObject(map[string]any{"type": "cron", "schedule": "0 * * * *", "timezone": "UTC", "missed": missed}, "1999-12-31T21:15:00Z"))
				synctest.Wait()
				stop()
				if got := k.logged(); !slices.Equal(got, want) {
					t.Errorf("events = %v, want %v", got, want)
				}
				if k.cursor() != "2000-01-01T00:00:00Z" {
					t.Errorf("cursor = %q, want the missed times handled", k.cursor())
				}
			})
		})
	}
}

func TestARestartedSourceEmitsNoEventTwice(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		spec := map[string]any{"type": "cron", "schedule": "* * * * *", "timezone": "UTC", "missed": "runAll"}
		k := &fakeKernel{}
		stop := start(t, k, sourceObject(spec, ""))
		time.Sleep(3*time.Minute + time.Second)
		synctest.Wait()
		stop()
		before := k.logged()
		cursor := k.cursor()

		// It starts again from the cursor it kept, and from an older one,
		// as when the kernel stopped between an event and its cursor: the
		// same times get the same ids, which the log keeps once.
		stop = start(t, k, sourceObject(spec, cursor))
		synctest.Wait()
		stop()
		stop = start(t, k, sourceObject(spec, strings.TrimPrefix(before[0], "u1/")))
		synctest.Wait()
		stop()
		if got := k.logged(); !slices.Equal(got, before) || len(before) != 3 {
			t.Errorf("events = %v, want the three of before %v once each", got, before)
		}
		if k.sentCount() != 5 {
			t.Errorf("%d events sent, want the two after the older cursor sent again", k.sentCount())
		}
	})
}

// awaitEvents waits until k logged n events.
func awaitEvents(t *testing.T, k *fakeKernel, n int) []string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if got := k.logged(); len(got) >= n {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("events = %v, want %d", k.logged(), n)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// awaitCursor waits until the source wrote a cursor other than old.
func awaitCursor(t *testing.T, k *fakeKernel, old string) string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for k.cursor() == old {
		if time.Now().After(deadline) {
			t.Fatal("the source wrote no cursor")
		}
		time.Sleep(5 * time.Millisecond)
	}
	return k.cursor()
}

func TestAWrittenFileMakesOneEventPerChangeWithADeterministicID(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "watched")
	spec := map[string]any{"type": "file", "path": path, "interval": "100ms"}
	k := &fakeKernel{}
	start(t, k, sourceObject(spec, ""))
	if base := awaitCursor(t, k, ""); base != "0/absent" {
		t.Fatalf("cursor of a missing file = %q, want 0/absent", base)
	}
	write := func(text string, at time.Time) {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	t0 := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	write("one", t0)
	awaitEvents(t, k, 1)
	write("two!", t0.Add(time.Second))
	awaitEvents(t, k, 2)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	awaitEvents(t, k, 3)
	// The file comes back as it first was: a change of its own.
	write("one", t0)
	got := awaitEvents(t, k, 4)
	want := []string{"u1/1/2026-12-15T10:00:00Z/3", "u1/2/2026-12-15T10:00:01Z/4", "u1/3/absent", "u1/4/2026-12-15T10:00:00Z/3"}
	if !slices.Equal(got, want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
	for i, op := range []string{"created", "modified", "deleted", "created"} {
		data, _ := k.event(want[i])["data"].(map[string]any)
		if data["op"] != op || data["path"] != path {
			t.Errorf("event %s = %v, want op %s", want[i], data, op)
		}
	}
	time.Sleep(300 * time.Millisecond)
	if k.sentCount() != 4 {
		t.Errorf("%d events sent, want one per change", k.sentCount())
	}

	// The same change seen again from the cursor before it, as after a
	// restart that lost the cursor, has the same id.
	write("two!", t0.Add(time.Second))
	k2 := &fakeKernel{}
	start(t, k2, sourceObject(spec, strings.TrimPrefix(want[0], "u1/")))
	if got := awaitEvents(t, k2, 1); got[0] != want[1] {
		t.Errorf("the change seen again has id %s, want %s", got[0], want[1])
	}
}

func TestPollEmitsWhenTheAnswerChanges(t *testing.T) {
	t.Parallel()
	var body atomic.Value
	body.Store("v1")
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, body.Load())
	}))
	t.Cleanup(s.Close)
	k := &fakeKernel{}
	spec := map[string]any{"type": "poll", "url": s.URL, "interval": "1s"}
	start(t, k, sourceObject(spec, ""))
	base := awaitCursor(t, k, "")
	if !strings.HasPrefix(base, "0/") {
		t.Fatalf("first cursor = %q", base)
	}
	body.Store("v2")
	got := awaitEvents(t, k, 1)
	if !strings.HasPrefix(got[0], "u1/1/") {
		t.Errorf("id = %q, want the first change", got[0])
	}
	data, _ := k.event(got[0])["data"].(map[string]any)
	if data["body"] != "v2" || data["status"] != http.StatusOK || data["url"] != s.URL {
		t.Errorf("data = %v", data)
	}
	time.Sleep(1500 * time.Millisecond)
	if k.sentCount() != 1 {
		t.Errorf("%d events sent, want none while the answer stays", k.sentCount())
	}
}

func TestTypesUp1xDoesNotRunAreRefusedWithTheirReason(t *testing.T) {
	t.Parallel()
	for spec, want := range map[string]string{
		"webhook":  "needs up1x serve",
		"logtail":  "logtail is not supported yet",
		"mqtt":     "mqtt is not supported yet",
		"chat":     "chat is not supported yet",
		"email":    "email is not supported yet",
		"cronbad":  "has 1 fields",
		"cronpath": "path is not a field of a Source of type cron",
		"filerel":  "absolute path",
		"pollfast": "shorter than 1s",
	} {
		specs := map[string]map[string]any{
			"cronbad":  {"type": "cron", "schedule": "daily"},
			"cronpath": {"type": "cron", "schedule": "* * * * *", "path": "/x"},
			"filerel":  {"type": "file", "path": "x"},
			"pollfast": {"type": "poll", "url": "https://example.com", "interval": "10ms"},
		}
		s, ok := specs[spec]
		if !ok {
			s = map[string]any{"type": spec}
		}
		problems, err := validate(t.Context(), sourceObject(s, ""), nil)
		if err != nil || len(problems) == 0 || !strings.Contains(problems[0].Message, want) {
			t.Errorf("validate %s = %v, %v, want a problem saying %q", spec, problems, err, want)
		}
	}
	for _, s := range []map[string]any{
		{"type": "cron", "schedule": "0 2 * * *", "timezone": "UTC", "missed": "runOnce", "concurrency": "forbid"},
		{"type": "file", "path": "/etc/hosts"},
		{"type": "poll", "url": "https://example.com/x", "interval": "5m"},
	} {
		if problems, _ := validate(t.Context(), sourceObject(s, ""), nil); len(problems) > 0 {
			t.Errorf("validate %v = %v, want none", s, problems)
		}
	}
}

func TestTheScheduleRunsOnceAcrossTheChangesOfSummerTime(t *testing.T) {
	t.Parallel()
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skip("no time zone database")
	}
	utc := func(s string) time.Time {
		v, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, c := range []struct{ schedule, after, want string }{
		// 02:30 does not exist on 8 March 2026: the first instant after
		// the gap, 03:00 EDT, then 02:30 the next day.
		{"30 2 * * *", "2026-03-08T06:00:00Z", "2026-03-08T07:00:00Z"},
		{"30 2 * * *", "2026-03-08T07:00:00Z", "2026-03-09T06:30:00Z"},
		{"*/15 2 * * *", "2026-03-08T06:59:00Z", "2026-03-08T07:00:00Z"},
		{"*/15 2 * * *", "2026-03-08T07:00:00Z", "2026-03-09T06:00:00Z"},
		// 01:30 comes twice on 1 November 2026: only the first time, EDT.
		{"30 1 * * *", "2026-11-01T04:00:00Z", "2026-11-01T05:30:00Z"},
		{"30 1 * * *", "2026-11-01T05:30:00Z", "2026-11-02T06:30:00Z"},
		{"30 1 * * *", "2026-11-01T06:10:00Z", "2026-11-02T06:30:00Z"},
	} {
		sc, err := parseSchedule(c.schedule)
		if err != nil {
			t.Fatal(err)
		}
		if got := sc.next(utc(c.after), ny); !got.Equal(utc(c.want)) {
			t.Errorf("next of %q after %s = %s, want %s", c.schedule, c.after, got.UTC().Format(time.RFC3339), c.want)
		}
	}
}

func TestACursorYearsOldCostsNoWalkOverEveryTime(t *testing.T) {
	t.Parallel()
	sc, _ := parseSchedule("* * * * * *")
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	last := now.AddDate(-3, 0, 0)
	began := time.Now()
	all, latest := sc.due(last, now, time.UTC, "runAll")
	if len(all) != maxMissed || !latest.Equal(now) || !all[0].Equal(now.Add(-(maxMissed-1)*time.Second)) {
		t.Errorf("runAll = %d times up to %s, want the last %d", len(all), latest, maxMissed)
	}
	for _, missed := range []string{"skip", "runOnce"} {
		got, latest := sc.due(last, now, time.UTC, missed)
		if len(got) != 1 || !latest.Equal(now) {
			t.Errorf("%s = %v, %s, want the time of now", missed, got, latest)
		}
	}
	if d := time.Since(began); d > 2*time.Second {
		t.Errorf("due took %s", d)
	}
}

func TestASourceMadeAgainUnderItsNameGivesOtherIDs(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "watched")
	k := &fakeKernel{}
	ref := sdk.ObjectRef{Name: "tick"}
	first := &source{k: k, ref: ref, uid: "u1", cursor: "0/absent"}
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := fileStep(t.Context(), first, path); err != nil {
		t.Fatal(err)
	}
	again := &source{k: k, ref: ref, uid: "u2", cursor: "0/absent"}
	if err := fileStep(t.Context(), again, path); err != nil {
		t.Fatal(err)
	}
	if got := k.logged(); len(got) != 2 || got[0] == got[1] {
		t.Errorf("events = %v, want one for each Source", got)
	}
}

func TestAFileThatCannotBeReadKeepsTheCursor(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root reads any folder")
	}
	dir := filepath.Join(t.TempDir(), "closed")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	k := &fakeKernel{}
	for _, cursor := range []string{"", "1/2026-12-15T10:00:00Z/3"} {
		s := &source{k: k, ref: sdk.ObjectRef{Name: "tick"}, uid: "u1", cursor: cursor}
		if err := fileStep(t.Context(), s, filepath.Join(dir, "f")); err == nil {
			t.Errorf("from cursor %q: no error", cursor)
		}
		if s.cursor != cursor || k.cursor() != "" || k.sentCount() != 0 {
			t.Errorf("from cursor %q: cursor %q, written %q, %d events", cursor, s.cursor, k.cursor(), k.sentCount())
		}
	}
}

func TestPollKeepsItsCursorWhenTheAnswerCannotBeUsed(t *testing.T) {
	t.Parallel()
	var body atomic.Value
	body.Store(strings.Repeat("a", maxEventBody+1))
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("the redirect was followed") }))
	t.Cleanup(other.Close)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/moved" {
			http.Redirect(w, r, other.URL, http.StatusFound)
			return
		}
		_, _ = fmt.Fprint(w, body.Load())
	}))
	t.Cleanup(s.Close)
	k := &fakeKernel{}
	src := &source{k: k, ref: sdk.ObjectRef{Name: "tick"}, uid: "u1", cursor: "0/x"}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

	// More than 64 KiB: the event carries the status, not the body.
	if err := pollStep(t.Context(), src, client, s.URL); err != nil {
		t.Fatal(err)
	}
	got := awaitEvents(t, k, 1)
	data, _ := k.event(got[0])["data"].(map[string]any)
	if _, ok := data["body"]; ok || data["status"] != http.StatusOK {
		t.Errorf("data = %v, want the status alone", data)
	}

	// More than 1 MiB, or no answer: no event, and the cursor stays.
	cursor := src.cursor
	body.Store(strings.Repeat("b", maxPollBody+1))
	if err := pollStep(t.Context(), src, client, s.URL); err == nil {
		t.Error("a body of more than 1 MiB was taken")
	}
	if err := pollStep(t.Context(), src, client, "http://127.0.0.1:1/"); err == nil {
		t.Error("a poll without an answer was taken")
	}
	if src.cursor != cursor || k.sentCount() != 1 {
		t.Errorf("cursor %q, %d events; want %q and 1", src.cursor, k.sentCount(), cursor)
	}

	// A redirect is the answer itself.
	if err := pollStep(t.Context(), src, client, s.URL+"/moved"); err != nil {
		t.Fatal(err)
	}
	got = awaitEvents(t, k, 2)
	if data, _ := k.event(got[1])["data"].(map[string]any); data["status"] != http.StatusFound {
		t.Errorf("data = %v, want the redirect", data)
	}
}

func TestASourceWhoseSpecPointsElsewhereStartsAfreshFromItsOldCursor(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	if err := os.WriteFile(a, []byte("a"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(b, []byte("bb"), 0o600); err != nil {
		t.Fatal(err)
	}
	k := &fakeKernel{}
	stop := start(t, k, sourceObject(map[string]any{"type": "file", "path": a, "interval": "100ms"}, ""))
	old := awaitCursor(t, k, "")
	stop()
	o := sourceObject(map[string]any{"type": "file", "path": b, "interval": "100ms"}, "")
	k.mu.Lock()
	o.Status = maps.Clone(k.status)
	k.mu.Unlock()
	start(t, k, o)
	awaitCursor(t, k, old)
	time.Sleep(300 * time.Millisecond)
	if got := k.logged(); len(got) != 0 {
		t.Errorf("events = %v after the path changed, want none: the cursor of a is not of b", got)
	}
	if c := k.cursor(); !strings.HasPrefix(c, "0/") {
		t.Errorf("cursor = %q, want a fresh one", c)
	}
}
