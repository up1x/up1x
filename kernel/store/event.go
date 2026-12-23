package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// How much of the event log the store keeps.
const (
	// EventAge is how long the event log keeps an event.
	EventAge = 24 * time.Hour
	// MaxEvents is the most events the event log keeps; the oldest go
	// first.
	MaxEvents = 100_000
	// MaxEventBytes is how many bytes the events of the log take at most,
	// unless Options says otherwise; the oldest go first.
	MaxEventBytes = 512 << 20
)

const (
	// counterEventsDropped is the number of the latest event the log dropped.
	counterEventsDropped = "eventsDroppedThrough"
	// counterEventsBytes is how many bytes the events of the log take.
	counterEventsBytes = "eventsBytes"
)

// Event is an entry of the event log.
type Event struct {
	// Seq is the number of the entry, higher for later ones.
	Seq    int64
	Source string
	ID     string
	// At is when the store took the event.
	At time.Time
	// JSON is the CloudEvent, as JSON.
	JSON []byte
	// Depth is the depth of the Run the event was born from, kept with it
	// so that it outlives that Run.
	Depth int
}

// AppendEvent adds the CloudEvent event, as JSON, with source and id to
// the event log, with depth, that of the Run it was born from, and reports
// whether it did: an event with the same source and id is kept once. It
// drops the events older than EventAge and those beyond MaxEvents or
// MaxEventBytes.
func (t *Tx) AppendEvent(ctx context.Context, source, id string, depth int, event []byte) (bool, error) {
	if source == "" || id == "" {
		return false, fmt.Errorf("append event: source and id are both needed: %w", ErrInvalid)
	}
	// A conflict would take a number all the same, and MaxEvents counts those.
	res, err := t.tx.ExecContext(ctx,
		`INSERT INTO events (source, id, at, event, depth) SELECT ?1, ?2, ?3, ?4, ?5 WHERE NOT EXISTS (SELECT 1 FROM events WHERE source = ?1 AND id = ?2)`,
		source, id, t.now.UnixNano(), event, depth)
	if err != nil {
		return false, fmt.Errorf("append event %s/%s: %w", source, id, err)
	}
	n, err := res.RowsAffected()
	if err != nil || n == 0 {
		return false, err
	}
	if _, err := t.tx.ExecContext(ctx, `UPDATE counters SET value = value + ? WHERE name = ?`, len(event), counterEventsBytes); err != nil {
		return false, fmt.Errorf("append event %s/%s: %w", source, id, err)
	}
	t.changed = true
	return true, t.dropEvents(ctx)
}

// dropEvents drops the events older than EventAge and those beyond
// MaxEvents or the most bytes, and every event before them, so that the log
// always holds every event after the last one dropped.
func (t *Tx) dropEvents(ctx context.Context) error {
	// These reads use an index: events_at for the old ones, which are few
	// since they go at once, and the key for the latest.
	var old, last sql.NullInt64
	var size int64
	if err := t.tx.QueryRowContext(ctx,
		`SELECT (SELECT MAX(seq) FROM events WHERE at < ?), (SELECT MAX(seq) FROM events), (SELECT value FROM counters WHERE name = ?)`,
		t.now.Add(-EventAge).UnixNano(), counterEventsBytes).Scan(&old, &last, &size); err != nil {
		return fmt.Errorf("drop events: %w", err)
	}
	through := max(old.Int64, last.Int64-MaxEvents)
	dropped := false
	// This reads the events that go, and one more.
	err := eachRow(ctx, t.tx, `SELECT seq, LENGTH(event) FROM events ORDER BY seq`, nil, func(rows *sql.Rows) error {
		var seq, n int64
		if err := rows.Scan(&seq, &n); err != nil {
			return err
		}
		if seq > through && size <= t.maxEventBytes {
			return errEventsFull
		}
		size -= n
		through, dropped = max(through, seq), true
		return nil
	})
	if err != nil && !errors.Is(err, errEventsFull) {
		return fmt.Errorf("drop events: %w", err)
	}
	if !dropped {
		return nil
	}
	if _, err := t.tx.ExecContext(ctx, `DELETE FROM events WHERE seq <= ?`, through); err != nil {
		return fmt.Errorf("drop events: %w", err)
	}
	if _, err := t.tx.ExecContext(ctx,
		`UPDATE counters SET value = CASE name WHEN ? THEN ? ELSE MAX(value, ?) END WHERE name IN (?, ?)`,
		counterEventsBytes, size, through, counterEventsBytes, counterEventsDropped); err != nil {
		return fmt.Errorf("drop events: %w", err)
	}
	return nil
}

// Event returns the event of the log with source and id, or an error
// wrapping ErrNotFound.
func (s *Store) Event(ctx context.Context, source, id string) (Event, error) {
	e := Event{Source: source, ID: id}
	var at int64
	err := s.view(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT seq, at, event, depth FROM events WHERE source = ? AND id = ?`, source, id).
			Scan(&e.Seq, &at, &e.JSON, &e.Depth)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return Event{}, fmt.Errorf("event %s/%s: %w", source, id, ErrNotFound)
	}
	if err != nil {
		return Event{}, fmt.Errorf("event %s/%s: %w", source, id, err)
	}
	e.At = time.Unix(0, at)
	return e, nil
}

// LastEvent returns the number of the latest event of the log, or of the
// latest one dropped when the log is empty.
func (s *Store) LastEvent(ctx context.Context) (int64, error) {
	var seq int64
	err := s.view(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx,
			`SELECT MAX(COALESCE((SELECT MAX(seq) FROM events), 0), value) FROM counters WHERE name = ?`, counterEventsDropped).Scan(&seq)
	})
	if err != nil {
		return 0, fmt.Errorf("last event: %w", err)
	}
	return seq, nil
}

// maxEvents is how many bytes of events EventsAfter returns at most.
const maxEvents = 8 << 20

// errEventsFull ends a read of events that read enough of them.
var errEventsFull = errors.New("enough events")

// EventsAfter returns up to limit events of the log after the number
// after, oldest first, only those with source unless source is empty. When
// the log dropped events after after, it returns the events from the
// oldest it holds and lost is true. It returns fewer when they would take
// more than maxEvents, as one message holds them all, but at least one.
func (s *Store) EventsAfter(ctx context.Context, after int64, source string, limit int) (events []Event, lost bool, err error) {
	size := 0
	err = s.view(ctx, func(tx *sql.Tx) error {
		var dropped int64
		if err := tx.QueryRowContext(ctx,
			`SELECT value FROM counters WHERE name = ?`, counterEventsDropped).Scan(&dropped); err != nil {
			return err
		}
		if after < dropped {
			after, lost = dropped, true
		}
		return eachRow(ctx, tx,
			`SELECT seq, source, id, at, event, depth FROM events WHERE seq > ? AND (? = '' OR source = ?) ORDER BY seq LIMIT ?`,
			[]any{after, source, source, limit}, func(rows *sql.Rows) error {
				var e Event
				var at int64
				if err := rows.Scan(&e.Seq, &e.Source, &e.ID, &at, &e.JSON, &e.Depth); err != nil {
					return err
				}
				if size += len(e.JSON); size > maxEvents && len(events) > 0 {
					return errEventsFull
				}
				e.At = time.Unix(0, at)
				events = append(events, e)
				return nil
			})
	})
	if err != nil && !errors.Is(err, errEventsFull) {
		return nil, false, fmt.Errorf("read events: %w", err)
	}
	return events, lost, nil
}

// WaitEvents is EventsAfter that waits, until ctx is done, for at least
// one event when there is none yet. It returns no events and no error when
// ctx ends first.
func (s *Store) WaitEvents(ctx context.Context, after int64, source string, limit int) ([]Event, bool, error) {
	for {
		// Take the channel before reading, so an event appended after the
		// read still wakes the wait.
		wake := s.changes()
		events, lost, err := s.EventsAfter(ctx, after, source, limit)
		if err != nil || len(events) > 0 || lost {
			return events, lost, err
		}
		select {
		case <-ctx.Done():
			return nil, false, nil
		case <-wake:
		}
	}
}

// SystemEventsThrough returns the resource version through which the
// kernel has made the system events of the changes.
func (s *Store) SystemEventsThrough(ctx context.Context) (string, error) {
	var rv int64
	err := s.view(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT value FROM counters WHERE name = 'systemEventsThrough'`).Scan(&rv)
	})
	if err != nil {
		return "", fmt.Errorf("system events: %w", err)
	}
	return formatRV(rv), nil
}

// SetSystemEventsThrough records that the kernel has made the system
// events of the changes through the resource version rv.
func (t *Tx) SetSystemEventsThrough(ctx context.Context, rv string) error {
	if _, err := t.tx.ExecContext(ctx,
		`UPDATE counters SET value = MAX(value, CAST(? AS INTEGER)) WHERE name = 'systemEventsThrough'`, rv); err != nil {
		return fmt.Errorf("system events: %w", err)
	}
	return nil
}
