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
)

// counterEventsDropped is the number of the latest event the log dropped.
const counterEventsDropped = "eventsDroppedThrough"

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
// drops the events older than EventAge and those beyond MaxEvents.
func (t *Tx) AppendEvent(ctx context.Context, source, id string, depth int, event []byte) (bool, error) {
	if source == "" || id == "" {
		return false, fmt.Errorf("append event: source and id are both needed: %w", ErrInvalid)
	}
	res, err := t.tx.ExecContext(ctx,
		`INSERT INTO events (source, id, at, event, depth) VALUES (?, ?, ?, ?, ?) ON CONFLICT (source, id) DO NOTHING`,
		source, id, t.now.UnixNano(), event, depth)
	if err != nil {
		return false, fmt.Errorf("append event %s/%s: %w", source, id, err)
	}
	n, err := res.RowsAffected()
	if err != nil || n == 0 {
		return false, err
	}
	t.changed = true
	return true, t.dropEvents(ctx)
}

// dropEvents drops the events older than EventAge and those beyond
// MaxEvents, and every event before them, so that the log always holds
// every event after the last one dropped.
func (t *Tx) dropEvents(ctx context.Context) error {
	// Both reads use an index: events_at for the old ones, which are few
	// since they go at once, and the key for the latest.
	var old, last sql.NullInt64
	if err := t.tx.QueryRowContext(ctx,
		`SELECT (SELECT MAX(seq) FROM events WHERE at < ?), (SELECT MAX(seq) FROM events)`,
		t.now.Add(-EventAge).UnixNano()).Scan(&old, &last); err != nil {
		return fmt.Errorf("drop events: %w", err)
	}
	through := max(old.Int64, last.Int64-MaxEvents)
	if through <= 0 {
		return nil
	}
	res, err := t.tx.ExecContext(ctx, `DELETE FROM events WHERE seq <= ?`, through)
	if err != nil {
		return fmt.Errorf("drop events: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return err
	}
	if _, err := t.tx.ExecContext(ctx,
		`UPDATE counters SET value = MAX(value, ?) WHERE name = ?`, through, counterEventsDropped); err != nil {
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

// EventsAfter returns up to limit events of the log after the number
// after, oldest first, only those with source unless source is empty. When
// the log dropped events after after, it returns the events from the
// oldest it holds and lost is true.
func (s *Store) EventsAfter(ctx context.Context, after int64, source string, limit int) (events []Event, lost bool, err error) {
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
				e.At = time.Unix(0, at)
				events = append(events, e)
				return nil
			})
	})
	if err != nil {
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
