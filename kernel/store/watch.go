package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"iter"
	"strconv"

	"github.com/up1x/up1x/kernel/object"
)

// watchBatch is the most changes a watch reads from the change log at once.
const watchBatch = 256

// ErrCompacted reports a watch from a resource version whose following
// changes are no longer in the change log. List the objects again and watch
// from the resource version of the list.
var ErrCompacted = errors.New("changes after this resource version are no longer kept")

// ChangeType says what a change did to an object.
type ChangeType string

// The change types.
const (
	Added    ChangeType = "ADDED"
	Modified ChangeType = "MODIFIED"
	Deleted  ChangeType = "DELETED"
)

// Change is an entry of the change log: one write of one object.
type Change struct {
	Type ChangeType
	// ResourceVersion is the resource version the write took. For a
	// deletion it is the resource version of the deletion itself.
	ResourceVersion string
	UID             string
	Key             object.Key
	// Run is the Run the write was made for, when the writer said so.
	Run string
}

// Watch returns the changes after the resource version from, in order:
// first those already in the change log, then each new one as it is made.
// An empty from is the resource version of the store when Watch is called,
// so only the changes made after the call follow.
//
// The sequence ends after it yields an error: ErrCompacted when the log no
// longer holds the changes right after from, the error of ctx when ctx is
// done, or the error of a read, for instance after the store is closed.
func (s *Store) Watch(ctx context.Context, from string) iter.Seq2[Change, error] {
	start, startErr := s.watchStart(ctx, from)
	return func(yield func(Change, error) bool) {
		if startErr != nil {
			yield(Change{}, startErr)
			return
		}
		last := start
		for {
			// Take the channel before reading, so a change committed after
			// the read still wakes the watch.
			wake := s.changes()
			batch, err := s.changesAfter(ctx, last)
			if err != nil {
				yield(Change{}, err)
				return
			}
			for _, c := range batch {
				if !yield(c.Change, nil) {
					return
				}
				last = c.rv
			}
			if len(batch) == watchBatch {
				continue
			}
			select {
			case <-ctx.Done():
				yield(Change{}, ctx.Err())
				return
			case <-wake:
			}
		}
	}
}

// watchStart returns the resource version after which a watch from from
// begins.
func (s *Store) watchStart(ctx context.Context, from string) (int64, error) {
	if from != "" {
		rv, err := strconv.ParseInt(from, 10, 64)
		if err != nil || rv < 0 {
			return 0, fmt.Errorf("watch from %q: not a resource version: %w", from, ErrInvalid)
		}
		return rv, nil
	}
	var rv int64
	err := s.view(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx,
			`SELECT value FROM counters WHERE name = ?`, counterResourceVersion).Scan(&rv)
	})
	if err != nil {
		return 0, fmt.Errorf("watch: %w", err)
	}
	return rv, nil
}

// loggedChange is a change with its resource version as a number.
type loggedChange struct {
	Change
	rv int64
}

// changesAfter returns up to watchBatch changes after the resource version
// after, oldest first.
func (s *Store) changesAfter(ctx context.Context, after int64) (batch []loggedChange, err error) {
	err = s.view(ctx, func(tx *sql.Tx) error {
		var compacted int64
		if err := tx.QueryRowContext(ctx,
			`SELECT value FROM counters WHERE name = ?`, counterCompacted).Scan(&compacted); err != nil {
			return err
		}
		if after < compacted {
			return fmt.Errorf("resource version %d: %w", after, ErrCompacted)
		}
		return eachRow(ctx, tx,
			`SELECT resource_version, type, uid, api_version, kind, namespace, name, run FROM changes
			WHERE resource_version > ? ORDER BY resource_version LIMIT ?`,
			[]any{after, watchBatch}, func(rows *sql.Rows) error {
				var c loggedChange
				if err := rows.Scan(&c.rv, &c.Type, &c.UID,
					&c.Key.APIVersion, &c.Key.Kind, &c.Key.Namespace, &c.Key.Name, &c.Run); err != nil {
					return err
				}
				c.ResourceVersion = formatRV(c.rv)
				batch = append(batch, c)
				return nil
			})
	})
	if err != nil {
		return nil, fmt.Errorf("watch: %w", err)
	}
	return batch, nil
}

// ResourceVersion returns the resource version of the last write of an
// object in the store.
func (s *Store) ResourceVersion(ctx context.Context) (int64, error) {
	return s.watchStart(ctx, "")
}
