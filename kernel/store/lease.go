package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// counterFencingToken is the latest fencing token. Every grant of a lease
// takes the next one, whatever its key.
const counterFencingToken = "fencingToken"

// ErrLocked is matched by a *LockedError.
var ErrLocked = errors.New("lease is held by another holder")

// LockedError reports a key whose lease another holder has.
type LockedError struct {
	Key    LeaseKey
	Holder string
}

// Error implements the error interface.
func (e *LockedError) Error() string {
	return fmt.Sprintf("lease %s is held by %s", e.Key, e.Holder)
}

// Is reports whether target is ErrLocked, so errors.Is matches a
// *LockedError without naming its holder.
func (e *LockedError) Is(target error) bool { return target == ErrLocked }

// LeaseKey names what a lease is for. Keys made by ObjectKey and KindKey
// never equal each other or a key without a slash, so a caller can name a
// lease of its own, such as one that serializes a kind of work, with a
// plain word.
type LeaseKey string

// ObjectKey returns the key of the lease on the object with uid. A Run
// holds it while it may write the object.
func ObjectKey(uid string) LeaseKey { return LeaseKey("object/" + uid) }

// KindKey returns the key of the lease on every object of a kind, for a
// Run that may write any object of the kind.
func KindKey(group, kind string) LeaseKey { return LeaseKey("kind/" + group + "/" + kind) }

// Lease is the right of one holder to a key.
type Lease struct {
	Key    LeaseKey
	Holder string

	// Token is the fencing token of the grant: each grant in a store takes
	// a higher token than every grant before it, so a tool that remembers
	// the highest token it has seen can refuse a holder whose lease has
	// since passed to someone else.
	Token int64

	// Scope is the fencing scope: the id of the store that granted the
	// lease. Tokens are only comparable within one scope.
	Scope string

	// Granted is when the lease was granted. Expires is when it lapses
	// unless it is granted again; it is zero for a lease that only Release
	// ends.
	Granted, Expires time.Time
}

// Acquire grants holder the lease on key and returns it. When another
// holder has the lease, Acquire fails with a *LockedError that names it.
//
// A ttl of zero grants the lease until Release, also across a restart of
// the kernel: that is the lease a Run holds while it may write. A positive
// ttl grants a lease that lapses after ttl, for a short lock that would
// otherwise stay held when its holder stops; acquiring it again before then
// renews it.
//
// Every grant takes a new fencing token, also when holder already has the
// lease, so the latest grant always carries the highest token.
func (t *Tx) Acquire(ctx context.Context, key LeaseKey, holder string, ttl time.Duration) (Lease, error) {
	if key == "" || holder == "" || ttl < 0 {
		return Lease{}, fmt.Errorf("acquire lease %q for %q: give a key, a holder and a ttl of at least zero: %w",
			key, holder, ErrInvalid)
	}
	cur, held, err := lease(ctx, t.tx, key, t.now)
	if err != nil {
		return Lease{}, fmt.Errorf("acquire lease %s: %w", key, err)
	}
	if held && cur.Holder != holder {
		return Lease{}, &LockedError{Key: key, Holder: cur.Holder}
	}
	token, err := t.next(ctx, counterFencingToken)
	if err != nil {
		return Lease{}, fmt.Errorf("acquire lease %s: %w", key, err)
	}
	// Times are in UTC, as they are when the lease is read back.
	l := Lease{Key: key, Holder: holder, Token: token, Scope: t.scope, Granted: t.now.UTC()}
	var expires sql.NullInt64
	if ttl > 0 {
		l.Expires = t.now.Add(ttl).UTC()
		expires = sql.NullInt64{Int64: l.Expires.UnixNano(), Valid: true}
	}
	if _, err := t.tx.ExecContext(ctx,
		`INSERT INTO leases (key, holder, token, granted, expires) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (key) DO UPDATE SET holder = excluded.holder, token = excluded.token,
		granted = excluded.granted, expires = excluded.expires`,
		string(key), holder, token, t.now.UnixNano(), expires); err != nil {
		return Lease{}, fmt.Errorf("acquire lease %s: %w", key, err)
	}
	return l, nil
}

// Release ends the lease of holder on key. Releasing a lease that is not
// held, or that has lapsed, does nothing; releasing one that another
// holder has fails with ErrInvalid and leaves it.
func (t *Tx) Release(ctx context.Context, key LeaseKey, holder string) error {
	cur, held, err := lease(ctx, t.tx, key, t.now)
	if err != nil {
		return fmt.Errorf("release lease %s: %w", key, err)
	}
	if held && cur.Holder != holder {
		return fmt.Errorf("release lease %s: held by %s, not %s: %w", key, cur.Holder, holder, ErrInvalid)
	}
	if _, err := t.tx.ExecContext(ctx, `DELETE FROM leases WHERE key = ? AND holder = ?`, string(key), holder); err != nil {
		return fmt.Errorf("release lease %s: %w", key, err)
	}
	return nil
}

// Lease returns the lease on key as this transaction sees it, and false
// when no one holds it.
func (t *Tx) Lease(ctx context.Context, key LeaseKey) (Lease, bool, error) {
	l, ok, err := lease(ctx, t.tx, key, t.now)
	if err != nil || !ok {
		return Lease{}, false, wrapRead(key, err)
	}
	l.Scope = t.scope
	return l, true, nil
}

// Lease returns the lease on key, and false when no one holds it.
func (s *Store) Lease(ctx context.Context, key LeaseKey) (l Lease, ok bool, err error) {
	now := s.now()
	err = s.view(ctx, func(tx *sql.Tx) error {
		l, ok, err = lease(ctx, tx, key, now)
		return err
	})
	if err != nil || !ok {
		return Lease{}, false, wrapRead(key, err)
	}
	l.Scope = s.id
	return l, true, nil
}

// wrapRead returns err, if any, with the key whose lease was being read.
func wrapRead(key LeaseKey, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("read lease %s: %w", key, err)
}

// lease returns the lease on key, and false when there is none or it has
// lapsed by now. The returned lease has no scope.
func lease(ctx context.Context, tx *sql.Tx, key LeaseKey, now time.Time) (Lease, bool, error) {
	l := Lease{Key: key}
	var granted int64
	var expires sql.NullInt64
	err := tx.QueryRowContext(ctx,
		`SELECT holder, token, granted, expires FROM leases WHERE key = ?`, string(key)).
		Scan(&l.Holder, &l.Token, &granted, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return Lease{}, false, nil
	}
	if err != nil {
		return Lease{}, false, err
	}
	l.Granted = time.Unix(0, granted).UTC()
	if expires.Valid {
		l.Expires = time.Unix(0, expires.Int64).UTC()
		if !now.Before(l.Expires) {
			return Lease{}, false, nil
		}
	}
	return l, true, nil
}
