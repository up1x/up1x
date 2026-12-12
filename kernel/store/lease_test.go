package store_test

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/store"
)

// acquire takes the lease on key for holder in a transaction of its own.
func acquire(t *testing.T, s *store.Store, key store.LeaseKey, holder string, ttl time.Duration) (store.Lease, error) {
	t.Helper()
	var l store.Lease
	err := s.Tx(t.Context(), func(tx *store.Tx) error {
		var err error
		l, err = tx.Acquire(t.Context(), key, holder, ttl)
		return err
	})
	return l, err
}

// mustAcquire is acquire for a lease that must be granted.
func mustAcquire(t *testing.T, s *store.Store, key store.LeaseKey, holder string, ttl time.Duration) store.Lease {
	t.Helper()
	l, err := acquire(t, s, key, holder, ttl)
	if err != nil {
		t.Fatalf("Acquire %s for %s: %v", key, holder, err)
	}
	return l
}

func release(t *testing.T, s *store.Store, key store.LeaseKey, holder string) error {
	t.Helper()
	return s.Tx(t.Context(), func(tx *store.Tx) error {
		return tx.Release(t.Context(), key, holder)
	})
}

// wantLocked fails the test unless err reports that holder has key.
func wantLocked(t *testing.T, err error, key store.LeaseKey, holder string) {
	t.Helper()
	var locked *store.LockedError
	if !errors.As(err, &locked) || !errors.Is(err, store.ErrLocked) {
		t.Fatalf("Acquire of a held lease = %v, want a *LockedError", err)
	}
	if locked.Key != key || locked.Holder != holder {
		t.Errorf("LockedError names %s held by %s, want %s held by %s", locked.Key, locked.Holder, key, holder)
	}
}

const (
	run1 = "019b1d2e-0000-7000-8000-000000000001"
	run2 = "019b1d2e-0000-7000-8000-000000000002"
)

func TestAcquireOfHeldLeaseNamesItsHolder(t *testing.T) {
	t.Parallel()
	s := newStore(t, nil)
	key := store.ObjectKey("019b1d2e-0000-7000-8000-0000000000aa")
	mustAcquire(t, s, key, run1, 0)
	_, err := acquire(t, s, key, run2, 0)
	wantLocked(t, err, key, run1)

	got, ok, err := s.Lease(t.Context(), key)
	if err != nil || !ok || got.Holder != run1 {
		t.Errorf("Lease = %+v, %v, %v; want held by %s", got, ok, err, run1)
	}
}

func TestFencingTokenRisesWithEveryGrant(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "store.db")
	s, err := store.Open(t.Context(), path, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	a, b := store.ObjectKey("a"), store.ObjectKey("b")
	tokens := []int64{mustAcquire(t, s, a, run1, 0).Token}
	if err := release(t, s, a, run1); err != nil {
		t.Fatal(err)
	}
	tokens = append(tokens, mustAcquire(t, s, a, run2, 0).Token)
	// A holder that acquires its lease again gets a new token too.
	tokens = append(tokens, mustAcquire(t, s, a, run2, 0).Token)
	tokens = append(tokens, mustAcquire(t, s, b, run1, time.Minute).Token)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = open(t, path, store.Options{})
	tokens = append(tokens, mustAcquire(t, s, b, run1, 0).Token)

	if diff := cmp.Diff([]int64{1, 2, 3, 4, 5}, tokens); diff != "" {
		t.Errorf("tokens (-want +got):\n%s", diff)
	}
}

func TestLeaseOutlivesReopenAndPrune(t *testing.T) {
	t.Parallel()
	c := newClock()
	path := filepath.Join(t.TempDir(), "store.db")
	s, err := store.Open(t.Context(), path, store.Options{Now: c.Now})
	if err != nil {
		t.Fatal(err)
	}
	key := store.ObjectKey("019b1d2e-0000-7000-8000-0000000000aa")
	granted := mustAcquire(t, s, key, run1, 0)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	// A lease without a ttl lasts until it is released, however long that
	// takes.
	c.Advance(365 * 24 * time.Hour)
	s = open(t, path, store.Options{Now: c.Now})
	if err := s.Prune(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.Lease(t.Context(), key)
	if err != nil || !ok {
		t.Fatalf("Lease after reopen = %v, %v; want held", ok, err)
	}
	if diff := cmp.Diff(granted, got); diff != "" {
		t.Errorf("Lease after reopen (-want +got):\n%s", diff)
	}
	_, err = acquire(t, s, key, run2, 0)
	wantLocked(t, err, key, run1)
}

func TestKindLeaseHoldsOnlyItsKind(t *testing.T) {
	t.Parallel()
	s := newStore(t, nil)
	services := store.KindKey("runtime.up1x.dev", "Service")
	mustAcquire(t, s, services, run1, 0)
	_, err := acquire(t, s, services, run2, 0)
	wantLocked(t, err, services, run1)

	mustAcquire(t, s, store.KindKey("runtime.up1x.dev", "Network"), run2, 0)
	mustAcquire(t, s, store.KindKey("other.example.com", "Service"), run2, 0)
	// The lease on a kind is not the lease on any one object.
	mustAcquire(t, s, store.ObjectKey("019b1d2e-0000-7000-8000-0000000000aa"), run2, 0)
}

func TestLeaseWithTTLLapsesUnlessRenewed(t *testing.T) {
	t.Parallel()
	c := newClock()
	s := newStore(t, c)
	const ttl = 30 * time.Second
	key := store.LeaseKey("apply")
	start := c.Now()

	first := mustAcquire(t, s, key, "kernel", ttl)
	if !first.Expires.Equal(start.Add(ttl)) {
		t.Errorf("Expires = %v, want %v", first.Expires, start.Add(ttl))
	}
	c.Advance(ttl - time.Second)
	_, err := acquire(t, s, key, "other", ttl)
	wantLocked(t, err, key, "kernel")

	// Acquiring again renews the lease from now.
	mustAcquire(t, s, key, "kernel", ttl)
	c.Advance(ttl - time.Second)
	_, err = acquire(t, s, key, "other", ttl)
	wantLocked(t, err, key, "kernel")

	c.Advance(time.Second)
	if _, ok, err := s.Lease(t.Context(), key); err != nil || ok {
		t.Errorf("Lease after the ttl = %v, %v; want none", ok, err)
	}
	if l := mustAcquire(t, s, key, "other", ttl); l.Holder != "other" {
		t.Errorf("Holder = %s, want other", l.Holder)
	}
	// The lapsed holder cannot release what is now someone else's.
	if err := release(t, s, key, "kernel"); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("Release by the lapsed holder = %v, want ErrInvalid", err)
	}
}

func TestLeaseScopeIsStoreID(t *testing.T) {
	t.Parallel()
	s := newStore(t, nil)
	key := store.ObjectKey("a")
	l := mustAcquire(t, s, key, run1, 0)
	got, _, err := s.Lease(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	if l.Scope != s.ID() || got.Scope != s.ID() {
		t.Errorf("Scope = %q and %q, want the store id %q", l.Scope, got.Scope, s.ID())
	}
}

func TestRelease(t *testing.T) {
	t.Parallel()
	s := newStore(t, nil)
	key := store.ObjectKey("a")
	mustAcquire(t, s, key, run1, 0)
	if err := release(t, s, key, run2); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("Release by another holder = %v, want ErrInvalid", err)
	}
	if _, ok, _ := s.Lease(t.Context(), key); !ok {
		t.Error("Release by another holder ended the lease")
	}
	if err := release(t, s, key, run1); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.Lease(t.Context(), key); ok {
		t.Error("lease still held after Release")
	}
	// Releasing again does nothing.
	if err := release(t, s, key, run1); err != nil {
		t.Errorf("second Release = %v, want nil", err)
	}
	mustAcquire(t, s, key, run2, 0)
}

func TestAcquireOfSeveralLeasesIsAllOrNothing(t *testing.T) {
	t.Parallel()
	s := newStore(t, nil)
	object, kind := store.ObjectKey("a"), store.KindKey("runtime.up1x.dev", "Service")
	mustAcquire(t, s, kind, run1, 0)
	err := s.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Acquire(t.Context(), object, run2, 0); err != nil {
			return err
		}
		_, err := tx.Acquire(t.Context(), kind, run2, 0)
		return err
	})
	wantLocked(t, err, kind, run1)
	if _, ok, _ := s.Lease(t.Context(), object); ok {
		t.Error("the lease granted before the failing one was kept")
	}
}

func TestAcquireRejectsInvalidRequests(t *testing.T) {
	t.Parallel()
	s := newStore(t, nil)
	for name, tt := range map[string]struct {
		key    store.LeaseKey
		holder string
		ttl    time.Duration
	}{
		"no key":       {holder: run1},
		"no holder":    {key: store.ObjectKey("a")},
		"negative ttl": {key: store.ObjectKey("a"), holder: run1, ttl: -time.Second},
	} {
		if _, err := acquire(t, s, tt.key, tt.holder, tt.ttl); !errors.Is(err, store.ErrInvalid) {
			t.Errorf("%s: Acquire = %v, want ErrInvalid", name, err)
		}
	}
}
