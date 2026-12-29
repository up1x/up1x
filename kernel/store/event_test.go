package store_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/store"
)

func appendEvent(t *testing.T, s *store.Store, source, id string) bool {
	t.Helper()
	var added bool
	err := s.Tx(t.Context(), func(tx *store.Tx) error {
		var err error
		added, err = tx.AppendEvent(t.Context(), source, id, 0, []byte(`{"id":"`+id+`"}`))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return added
}

func eventNames(events []store.Event) []string {
	var out []string
	for _, e := range events {
		out = append(out, e.Source+"/"+e.ID)
	}
	return out
}

func TestAnEventWithTheSameSourceAndIDIsLoggedOnce(t *testing.T) {
	t.Parallel()
	s := newStore(t, newClock())
	if !appendEvent(t, s, "cron", "a") || appendEvent(t, s, "cron", "a") {
		t.Fatal("the second event with the same source and id was added")
	}
	if !appendEvent(t, s, "file", "a") {
		t.Fatal("an event of another source with the same id was not added")
	}
	events, _, err := s.EventsAfter(t.Context(), 0, "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if got := eventNames(events); len(got) != 2 || got[0] != "cron/a" || got[1] != "file/a" {
		t.Errorf("log = %v, want cron/a and file/a", got)
	}
}

func TestAnEventSentAgainTakesNoPlaceInTheLog(t *testing.T) {
	t.Parallel()
	s := newStore(t, newClock())
	appendEvent(t, s, "a", "1")
	first, err := s.LastEvent(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for range 5 {
		if appendEvent(t, s, "a", "1") {
			t.Fatal("the same event is logged again")
		}
	}
	appendEvent(t, s, "b", "1")
	// The log keeps the events of the latest numbers.
	if last, err := s.LastEvent(t.Context()); err != nil || last != first+1 {
		t.Errorf("number of the next event = %d (%v), want %d", last, err, first+1)
	}
}

func TestAnEventOlderThanTheRetentionLeavesTheLog(t *testing.T) {
	t.Parallel()
	c := newClock()
	s := newStore(t, c)
	appendEvent(t, s, "cron", "old")
	c.Advance(store.EventAge + time.Second)
	if err := s.Prune(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Event(t.Context(), "cron", "old"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("Event = %v, want ErrNotFound", err)
	}
	appendEvent(t, s, "cron", "new")
	events, lost, err := s.EventsAfter(t.Context(), 0, "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if got := eventNames(events); !lost || len(got) != 1 || got[0] != "cron/new" {
		t.Errorf("events after 0 = %v, lost %v; want cron/new and lost", got, lost)
	}
	last, err := s.LastEvent(t.Context())
	if err != nil || last != events[0].Seq {
		t.Errorf("LastEvent = %d, %v; want %d", last, err, events[0].Seq)
	}
}

func TestReadingEventsAfterACursorFiltersBySource(t *testing.T) {
	t.Parallel()
	s := newStore(t, newClock())
	appendEvent(t, s, "cron", "1")
	appendEvent(t, s, "file", "2")
	appendEvent(t, s, "cron", "3")
	first, _, err := s.EventsAfter(t.Context(), 0, "cron", 1)
	if err != nil || len(first) != 1 || first[0].ID != "1" {
		t.Fatalf("first = %v, %v", eventNames(first), err)
	}
	rest, lost, err := s.EventsAfter(t.Context(), first[0].Seq, "cron", 10)
	if err != nil || lost || len(rest) != 1 || rest[0].ID != "3" {
		t.Fatalf("rest = %v, lost %v, %v; want cron/3", eventNames(rest), lost, err)
	}
}

func TestWaitingForEventsWakesAtTheNextOne(t *testing.T) {
	t.Parallel()
	s := newStore(t, newClock())
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	got := make(chan []store.Event, 1)
	go func() {
		events, _, _ := s.WaitEvents(ctx, 0, "", 10)
		got <- events
	}()
	appendEvent(t, s, "cron", "1")
	if events := <-got; len(events) != 1 {
		t.Fatalf("WaitEvents = %v, want cron/1", eventNames(events))
	}
}

func TestReadingEventsStopsBeforeTheyFillAMessage(t *testing.T) {
	t.Parallel()
	s := newStore(t, newClock())
	large := []byte(`"` + strings.Repeat("a", 5<<20) + `"`)
	if err := s.Tx(t.Context(), func(tx *store.Tx) error {
		for _, id := range []string{"a", "b", "c"} {
			if _, err := tx.AppendEvent(t.Context(), "hook", id, 0, large); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var after int64
	for _, id := range []string{"a", "b", "c"} {
		events, lost, err := s.EventsAfter(t.Context(), after, "", 10)
		if err != nil || lost || len(events) != 1 || events[0].ID != id {
			t.Fatalf("events after %d = %v, %v, %v, want %s alone", after, eventNames(events), lost, err, id)
		}
		after = events[0].Seq
	}
}

func TestTheLogDropsTheOldestEventsBeyondItsBytes(t *testing.T) {
	t.Parallel()
	c := newClock()
	path := filepath.Join(t.TempDir(), "state.db")
	open := func(limit int64) *store.Store {
		t.Helper()
		s, err := store.Open(t.Context(), path, store.Options{Workspace: "/srv/shop", Now: c.Now, MaxEventBytes: limit})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	add := func(s *store.Store, id string, size int) {
		t.Helper()
		if err := s.Tx(t.Context(), func(tx *store.Tx) error {
			_, err := tx.AppendEvent(t.Context(), "hook", id, 0, []byte(strings.Repeat("1", size)))
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	want := func(s *store.Store, lost bool, want ...string) {
		t.Helper()
		events, gotLost, err := s.EventsAfter(t.Context(), 0, "", 100)
		if got := eventNames(events); err != nil || gotLost != lost || !slices.Equal(got, want) {
			t.Fatalf("events = %v, lost %v (%v), want %v, lost %v", got, gotLost, err, want, lost)
		}
	}
	s := open(1000)
	for _, id := range []string{"a", "b", "c"} {
		add(s, id, 300)
	}
	want(s, false, "hook/a", "hook/b", "hook/c")
	add(s, "c", 300) // it is there
	add(s, "d", 100)
	want(s, false, "hook/a", "hook/b", "hook/c", "hook/d")
	add(s, "e", 700) // more than one has to go
	want(s, true, "hook/d", "hook/e")
	// What is dropped for its age counts no more.
	c.Advance(store.EventAge + time.Second)
	add(s, "f", 900)
	add(s, "g", 100)
	want(s, true, "hook/f", "hook/g")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	// A store of the version before webhooks knows what its log holds.
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`DROP TABLE webhooks`, `DROP INDEX objects_child_of`, `DROP INDEX objects_target`, `DELETE FROM counters WHERE name = 'eventsBytes'`,
		`UPDATE meta SET value = '11' WHERE key = 'schemaVersion'`,
	} {
		if _, err := db.ExecContext(t.Context(), q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s = open(1000)
	defer func() { _ = s.Close() }()
	add(s, "h", 1)
	want(s, true, "hook/g", "hook/h")
}
