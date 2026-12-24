package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// How long the store keeps what it only keeps for a while.
const (
	// RevisionsKept and RevisionAge bound the revisions of each object: a
	// revision is kept while it is one of the latest RevisionsKept or
	// younger than RevisionAge, whichever keeps more.
	RevisionsKept = 50
	RevisionAge   = 90 * 24 * time.Hour

	// ChangeAge is how long the change log keeps a change.
	ChangeAge = 24 * time.Hour
)

// Prune removes what the store no longer has to keep: revisions beyond
// RevisionsKept that are older than RevisionAge, changes older than
// ChangeAge whose system events are made, events older than EventAge, leases that have lapsed, audit
// entries older than AuditAge, and blobs that nothing has referred to for
// BlobGrace. The kernel calls it when it starts and then every hour.
func (s *Store) Prune(ctx context.Context) error {
	err := s.Tx(ctx, func(t *Tx) error {
		if _, err := t.tx.ExecContext(ctx,
			`DELETE FROM revisions WHERE at < ?
			AND number <= (SELECT MAX(r.number) FROM revisions r WHERE r.uid = revisions.uid) - ?`,
			t.now.Add(-RevisionAge).UnixNano(), RevisionsKept); err != nil {
			return fmt.Errorf("revisions: %w", err)
		}
		if _, err := t.tx.ExecContext(ctx,
			`DELETE FROM leases WHERE expires <= ?`, t.now.UnixNano()); err != nil {
			return fmt.Errorf("leases: %w", err)
		}
		if _, err := t.tx.ExecContext(ctx,
			`DELETE FROM audit WHERE at < ?`, t.now.Add(-AuditAge).UnixNano()); err != nil {
			return fmt.Errorf("audit log: %w", err)
		}
		if _, err := t.tx.ExecContext(ctx,
			`DELETE FROM blobs WHERE unreferenced_since <= ?`, t.now.Add(-BlobGrace).UnixNano()); err != nil {
			return fmt.Errorf("blobs: %w", err)
		}
		if err := t.dropEvents(ctx); err != nil {
			return err
		}
		return t.compactChanges(ctx, t.now.Add(-ChangeAge))
	})
	if err != nil {
		return fmt.Errorf("prune store: %w", err)
	}
	return nil
}

// compactChanges removes the changes up to the latest one made before
// cutoff, but none that the system events do not cover yet. The log always holds every change after the compacted resource
// version, even when the clock went back between writes.
func (t *Tx) compactChanges(ctx context.Context, cutoff time.Time) error {
	var through sql.NullInt64
	if err := t.tx.QueryRowContext(ctx,
		`SELECT MAX(resource_version) FROM changes WHERE at < ?`, cutoff.UnixNano()).Scan(&through); err != nil {
		return fmt.Errorf("changes: %w", err)
	}
	if !through.Valid {
		return nil
	}
	// The changes that the kernel made no system events of yet stay until it
	// did, unless it never made any.
	var seen int64
	if err := t.tx.QueryRowContext(ctx, `SELECT value FROM counters WHERE name = 'systemEventsThrough'`).Scan(&seen); err != nil {
		return fmt.Errorf("changes: %w", err)
	}
	if seen > 0 {
		through.Int64 = min(through.Int64, seen)
	}
	if _, err := t.tx.ExecContext(ctx,
		`DELETE FROM changes WHERE resource_version <= ?`, through.Int64); err != nil {
		return fmt.Errorf("changes: %w", err)
	}
	if _, err := t.tx.ExecContext(ctx,
		`UPDATE counters SET value = MAX(value, ?) WHERE name = ?`, through.Int64, counterCompacted); err != nil {
		return fmt.Errorf("changes: %w", err)
	}
	return nil
}
