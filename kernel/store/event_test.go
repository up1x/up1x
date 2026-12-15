package store_test

import (
	"context"
	"errors"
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
