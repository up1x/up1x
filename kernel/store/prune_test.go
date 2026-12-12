package store_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/store"
)

// revise writes n spec changes to rec and returns it as stored.
func revise(t *testing.T, s *store.Store, rec store.Record, n int) store.Record {
	t.Helper()
	for range n {
		rec.Object.Spec = map[string]any{"rev": fmt.Sprint(rec.Revision + 1)}
		var err error
		if rec, err = update(t.Context(), s, rec, alice); err != nil {
			t.Fatal(err)
		}
	}
	return rec
}

func TestPruneKeepsLatestRevisionsAndYoungOnes(t *testing.T) {
	t.Parallel()
	c := newClock()
	s := newStore(t, c)
	day := 24 * time.Hour

	// Creating an object writes revision 1; each revise after it one more.
	old := create(t, s, service("old", map[string]any{"rev": "1"}), alice)
	revise(t, s, old, store.RevisionsKept+9) // revisions 2..60, all aging past the limit
	mixed := create(t, s, service("mixed", map[string]any{"rev": "1"}), alice)
	mixed = revise(t, s, mixed, 4) // revisions 2..5, aging past the limit
	c.Advance(store.RevisionAge - day)
	revise(t, s, mixed, store.RevisionsKept+5) // revisions 6..60, still young at the prune
	c.Advance(2 * day)

	if err := s.Prune(t.Context()); err != nil {
		t.Fatal(err)
	}
	numbers := func(name string) (first, last int64, n int) {
		revs, err := s.Revisions(t.Context(), key(name))
		if err != nil {
			t.Fatal(err)
		}
		return revs[0].Number, revs[len(revs)-1].Number, len(revs)
	}
	// Only the latest RevisionsKept survive their age.
	if first, last, n := numbers("old"); first != 11 || last != 60 || n != store.RevisionsKept {
		t.Errorf("old: revisions %d..%d (%d), want 11..60 (%d)", first, last, n, store.RevisionsKept)
	}
	// Young revisions stay even beyond the latest RevisionsKept.
	if first, last, n := numbers("mixed"); first != 6 || last != 60 || n != 55 {
		t.Errorf("mixed: revisions %d..%d (%d), want 6..60 (55)", first, last, n)
	}
}
