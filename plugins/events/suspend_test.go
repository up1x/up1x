package events

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/up1x/up1x/sdk"
)

func TestASuspendedCronEmitsNothingAndFollowsMissedOnceItGoesOn(t *testing.T) {
	t.Parallel()
	for missed, want := range map[string][]string{
		"skip":    nil,
		"runOnce": {"u1/2000-01-01T03:00:00Z"},
	} {
		t.Run(missed, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				// It ran until 23:15 and is suspended until 03:30.
				const cursor = "1999-12-31T23:15:00Z"
				spec := map[string]any{"type": "cron", "schedule": "0 * * * *", "timezone": "UTC", "missed": missed, "suspend": true}
				k := &fakeKernel{}
				stop := start(t, k, sourceObject(spec, cursor))
				time.Sleep(3*time.Hour + 30*time.Minute)
				synctest.Wait()
				stop()
				if k.sentCount() != 0 || k.status != nil {
					t.Fatalf("while suspended: events %v, status %v; want none", k.logged(), k.status)
				}
				spec["suspend"] = false
				stop = start(t, k, sourceObject(spec, cursor))
				synctest.Wait()
				if got := k.logged(); !slices.Equal(got, want) {
					t.Errorf("events once resumed = %v, want %v", got, want)
				}
				// The next time is on time again.
				time.Sleep(time.Hour)
				synctest.Wait()
				stop()
				if got := k.logged(); len(got) != len(want)+1 || got[len(got)-1] != "u1/2000-01-01T04:00:00Z" {
					t.Errorf("events an hour later = %v, want that of 04:00 too", got)
				}
			})
		})
	}
}

func TestASuspendedFileIsComparedWithWhatWasSeenLast(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "hosts")
	if err := os.WriteFile(path, []byte("a"), 0o600); err != nil {
		t.Fatal(err)
	}
	state, _, err := fileState(path)
	if err != nil {
		t.Fatal(err)
	}
	spec := map[string]any{"type": "file", "path": path, "interval": "100ms", "suspend": true}
	k := &fakeKernel{}
	stop := start(t, k, sourceObject(spec, "0/"+state))
	if err := os.WriteFile(path, []byte("two"), 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	stop()
	if k.sentCount() != 0 {
		t.Fatalf("events while suspended = %v, want none", k.logged())
	}
	spec["suspend"] = false
	start(t, k, sourceObject(spec, "0/"+state))
	if ids := awaitEvents(t, k, 1); len(ids) != 1 {
		t.Errorf("events once resumed = %v, want one for the change", ids)
	}
}

func TestASuspendedWebhookTakesNoRequests(t *testing.T) {
	t.Parallel()
	spec := map[string]any{"type": "webhook", "path": "github", "insecure": true}
	if h := hookOf(sourceObject(spec, "")); h == nil || h.Path != "github" {
		t.Errorf("webhook = %+v, want that of github", h)
	}
	spec["suspend"] = true
	if h := hookOf(sourceObject(spec, "")); h != nil || len(check(spec, true)) != 0 {
		t.Errorf("webhook of a suspended Source = %+v (%v), want none and no problem", h, check(spec, true))
	}
}

func TestASuspendedTriggerPassesOverItsEventsForGood(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		k := newTriggerKernel()
		spec := map[string]any{"source": "source/hosts", "run": runOne(), "suspend": true}
		o := triggerObject(spec)
		o.Status = map[string]any{"cursor": "3"}
		stop := startObject(t, k, nil, o)
		k.feed("hosts") <- sdk.Events{Events: []map[string]any{ev("u/1", nil), ev("u/2", nil)}, Cursor: "7"}
		synctest.Wait()
		if len(k.made()) != 0 || k.status["cursor"] != "7" {
			t.Fatalf("while suspended: runs %v, status %v; want none, and the cursor past the events", k.made(), k.status)
		}
		// What it did not read by the time it is stopped came while it was
		// suspended too.
		k.end = "9"
		stop()
		if k.status["cursor"] != "9" {
			t.Fatalf("status once stopped = %v, want the cursor at the end of the log", k.status)
		}
		// Resumed, it goes on after them.
		spec["suspend"] = false
		o.Status = k.status
		startObject(t, k, nil, o)
		k.feed("hosts") <- sdk.Events{Events: []map[string]any{ev("u/3", nil)}, Cursor: "10"}
		synctest.Wait()
		if runs := k.made(); len(runs) != 1 || runs[0].Event != "hosts/u/3" || k.cursors[len(k.cursors)-2] != "9" {
			t.Errorf("once resumed: runs %v after the cursors %q, want one for u/3", runs, k.cursors)
		}
	})
}

func TestOnlyASuspendedTriggerPassesOverWhatItDidNotReadWhenItStops(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		k := newTriggerKernel()
		k.end = "9"
		stop := startObject(t, k, nil, triggerObject(map[string]any{"source": "source/hosts", "run": runOne()}))
		k.feed("hosts") <- sdk.Events{Events: []map[string]any{ev("u/1", nil)}, Cursor: "7"}
		synctest.Wait()
		stop()
		if len(k.made()) != 1 || k.status["cursor"] != "7" {
			t.Errorf("runs %v, status %v; want one Run, and the cursor after its event", k.made(), k.status)
		}
	})
}

func TestASuspendedTriggerTriesAgainToKeepWhereTheLogEnds(t *testing.T) {
	t.Parallel()
	busy := &sdk.Error{Code: -32603, Message: "database is locked"}
	gone := &sdk.Error{Code: sdk.CodeNotFound, Reason: "NotFound", Message: "not found"}
	for name, c := range map[string]struct {
		refuse, unsaved []error
		cursor          string
		// within is how long the stop may take.
		within time.Duration
	}{
		"both fail at first":       {[]error{busy, busy}, []error{busy}, "9", 5 * time.Second},
		"they fail on and on":      {slices.Repeat([]error{busy}, 1000), nil, "7", 6 * time.Second},
		"the Trigger is gone":      {nil, slices.Repeat([]error{gone}, 1000), "7", time.Second},
		"the connection is closed": {slices.Repeat([]error{errors.New("connection closed")}, 1000), nil, "7", time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				k := newTriggerKernel()
				stop := startObject(t, k, nil, triggerObject(map[string]any{"source": "source/hosts", "run": runOne(), "suspend": true}))
				k.feed("hosts") <- sdk.Events{Events: []map[string]any{ev("u/1", nil)}, Cursor: "7"}
				synctest.Wait()
				k.end, k.refuse, k.unsaved = "9", c.refuse, c.unsaved
				begun := time.Now()
				stop()
				if took := time.Since(begun); k.status["cursor"] != c.cursor || took > c.within {
					t.Errorf("status = %v after %s, want the cursor %s within %s", k.status, took, c.cursor, c.within)
				}
			})
		})
	}
}

func TestATriggerThatSawNoEventYetKeepsWhereItBegan(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		k := newTriggerKernel()
		o := triggerObject(map[string]any{"source": "source/hosts", "run": runOne(), "suspend": true})
		startObject(t, k, nil, o)
		for range 3 {
			k.feed("hosts") <- sdk.Events{Cursor: "5"}
		}
		synctest.Wait()
		// A Source that emits as it goes on, together with the Trigger, is not
		// missed then.
		if k.status["cursor"] != "5" || k.statuses != 1 {
			t.Errorf("status = %v after %d writes, want the cursor 5 written once", k.status, k.statuses)
		}
	})
}
