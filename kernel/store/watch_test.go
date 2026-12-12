package store_test

import (
	"context"
	"errors"
	"iter"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/store"
)

// next pulls the next change of a watch and fails the test on an error.
func next(t *testing.T, pull func() (store.Change, error, bool)) store.Change {
	t.Helper()
	c, err, ok := pull()
	if !ok || err != nil {
		t.Fatalf("watch ended: %v", err)
	}
	return c
}

// pulled is what one pull of a watch returned.
type pulled struct {
	c   store.Change
	err error
	ok  bool
}

// pullAsync pulls the next change of a watch in a goroutine of its own, for
// a watch that has to wait for a change the test is yet to make.
func pullAsync(pull func() (store.Change, error, bool)) <-chan pulled {
	done := make(chan pulled, 1)
	go func() {
		c, err, ok := pull()
		done <- pulled{c, err, ok}
	}()
	return done
}

// received returns the change that p carries and fails the test when the
// watch ended instead.
func received(t *testing.T, p pulled) store.Change {
	t.Helper()
	if !p.ok || p.err != nil {
		t.Fatalf("watch ended: %v", p.err)
	}
	return p.c
}

func change(typ store.ChangeType, rv, name string) store.Change {
	return store.Change{Type: typ, ResourceVersion: rv, Key: key(name)}
}

// ignoreUID compares changes without their UIDs.
var ignoreUID = cmp.Transformer("noUID", func(c store.Change) store.Change {
	c.UID = ""
	return c
})

func TestWatchReplaysMissedChangesThenFollowsNewOnes(t *testing.T) {
	t.Parallel()
	s := newStore(t, nil)
	web := create(t, s, service("web", map[string]any{"image": "nginx:1"}), alice) // 1
	from := web.Object.Metadata.ResourceVersion
	web.Object.Spec = map[string]any{"image": "nginx:2"}
	web, err := update(t.Context(), s, web, alice) // 2
	if err != nil {
		t.Fatal(err)
	}
	db := create(t, s, service("db", nil), alice) // 3

	pull, stop := iter.Pull2(s.Watch(t.Context(), from))
	defer stop()
	got := []store.Change{next(t, pull), next(t, pull)}

	// A change made while the watch waits reaches it.
	done := pullAsync(pull)
	if err := s.Tx(t.Context(), func(tx *store.Tx) error {
		return tx.Delete(t.Context(), key("db"), db.Object.Metadata.ResourceVersion) // 4
	}); err != nil {
		t.Fatal(err)
	}
	got = append(got, received(t, <-done))

	want := []store.Change{
		change(store.Modified, "2", "web"),
		change(store.Added, "3", "db"),
		change(store.Deleted, "4", "db"),
	}
	if diff := cmp.Diff(want, got, ignoreUID); diff != "" {
		t.Errorf("changes (-want +got):\n%s", diff)
	}
	if got[0].UID != web.Object.Metadata.UID || got[2].UID != db.Object.Metadata.UID {
		t.Error("changes do not carry the UID of their object")
	}
}

func TestWatchFromNowSkipsEarlierChanges(t *testing.T) {
	t.Parallel()
	s := newStore(t, nil)
	create(t, s, service("web", nil), alice)
	// The watch starts when Watch is called, not when the first change is
	// pulled, so the change below follows and the one above does not.
	seq := s.Watch(t.Context(), "")
	create(t, s, service("db", nil), alice)
	pull, stop := iter.Pull2(seq)
	defer stop()
	if diff := cmp.Diff(change(store.Added, "2", "db"), next(t, pull), ignoreUID); diff != "" {
		t.Errorf("change (-want +got):\n%s", diff)
	}
}

func TestWatchFromCompactedResourceVersionFails(t *testing.T) {
	t.Parallel()
	c := newClock()
	s := newStore(t, c)
	web := create(t, s, service("web", nil), alice) // 1
	web.Object.Status = map[string]any{"ready": true}
	if _, err := update(t.Context(), s, web, nil); err != nil { // 2
		t.Fatal(err)
	}
	c.Advance(store.ChangeAge + time.Minute)
	create(t, s, service("db", nil), alice) // 3
	if err := s.Prune(t.Context()); err != nil {
		t.Fatal(err)
	}

	for _, from := range []string{"0", "1"} {
		for _, err := range s.Watch(t.Context(), from) {
			if !errors.Is(err, store.ErrCompacted) {
				t.Errorf("Watch from %s = %v, want ErrCompacted", from, err)
			}
			break
		}
	}
	pull, stop := iter.Pull2(s.Watch(t.Context(), "2"))
	defer stop()
	if diff := cmp.Diff(change(store.Added, "3", "db"), next(t, pull), ignoreUID); diff != "" {
		t.Errorf("Watch from 2 (-want +got):\n%s", diff)
	}
}

func TestWatchEndsWhenContextIsDone(t *testing.T) {
	t.Parallel()
	s := newStore(t, nil)
	ctx, cancel := context.WithCancel(t.Context())
	pull, stop := iter.Pull2(s.Watch(ctx, ""))
	defer stop()
	done := pullAsync(pull)
	cancel()
	if p := <-done; !errors.Is(p.err, context.Canceled) {
		t.Errorf("watch ended with %v, want context.Canceled", p.err)
	}
}

func TestWatchEndsWhenStoreCloses(t *testing.T) {
	t.Parallel()
	s, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "store.db"), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	pull, stop := iter.Pull2(s.Watch(t.Context(), ""))
	defer stop()
	done := pullAsync(pull)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if p := <-done; p.err == nil {
		t.Error("watch of a closed store ended without an error")
	}
}

func TestWatchRejectsMalformedResourceVersion(t *testing.T) {
	t.Parallel()
	s := newStore(t, nil)
	for _, from := range []string{"x", "-1", "1.5"} {
		for _, err := range s.Watch(t.Context(), from) {
			if !errors.Is(err, store.ErrInvalid) {
				t.Errorf("Watch from %q = %v, want ErrInvalid", from, err)
			}
			break
		}
	}
}
