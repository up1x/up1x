package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// LogInline is how much of each stream of a Run its log holds itself. The
// data of an append that takes the stream past it, and of every later append
// to the stream, is kept as a blob that the Run refers to.
const LogInline = 1 << 20

// LogEntry is one append to the log of a Run.
type LogEntry struct {
	// Seq numbers the entries of the Run from 1, across its streams.
	Seq    int64
	Stream string
	At     time.Time
	Data   []byte
}

// AppendLog adds data to stream in the log of the Run whose object has the
// UID run, and returns the number of the new entry. The log goes when the
// object is deleted.
func (t *Tx) AppendLog(ctx context.Context, run, stream string, data []byte) (int64, error) {
	seq, err := t.appendLog(ctx, run, stream, data)
	if err != nil {
		return 0, fmt.Errorf("append to log of run %s: %w", run, err)
	}
	return seq, nil
}

func (t *Tx) appendLog(ctx context.Context, run, stream string, data []byte) (int64, error) {
	if stream == "" {
		return 0, fmt.Errorf("no stream: %w", ErrInvalid)
	}
	if err := checkOwner(ctx, t.tx, run); err != nil {
		return 0, err
	}
	var before int64
	err := t.tx.QueryRowContext(ctx,
		`SELECT bytes FROM log_streams WHERE run = ? AND stream = ?`, run, stream).Scan(&before)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	total := before + int64(len(data))
	if _, err := t.tx.ExecContext(ctx,
		`INSERT INTO log_streams (run, stream, bytes) VALUES (?, ?, ?)
		ON CONFLICT (run, stream) DO UPDATE SET bytes = excluded.bytes`, run, stream, total); err != nil {
		return 0, err
	}
	var seq int64
	if err := t.tx.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(seq), 0) + 1 FROM logs WHERE run = ?`, run).Scan(&seq); err != nil {
		return 0, err
	}

	// Kept in the log itself, the data is never NULL, even when empty.
	inline, blob := append([]byte{}, data...), sql.NullInt64{}
	if total > LogInline {
		_, id, err := t.putBlob(ctx, bytes.NewReader(data))
		if err != nil {
			return 0, err
		}
		if err := t.addBlobRef(ctx, run, id); err != nil {
			return 0, err
		}
		inline, blob = nil, sql.NullInt64{Int64: id, Valid: true}
	}
	if _, err := t.tx.ExecContext(ctx,
		`INSERT INTO logs (run, seq, stream, at, data, blob) VALUES (?, ?, ?, ?, ?, ?)`,
		run, seq, stream, t.now.UnixNano(), inline, blob); err != nil {
		return 0, err
	}
	return seq, nil
}

// errLogPage ends a read of a log that reached its limit.
var errLogPage = errors.New("the page is full")

// ReadLog returns the entries of the log of the Run whose object has the UID
// run that come after the entry numbered after, in order, and whether more
// follow them. It returns at most limit entries, and ends before the entry
// that takes their data past maxBytes, unless that is the first; zero means no
// limit. To follow a log, read again after the last entry returned.
func (s *Store) ReadLog(ctx context.Context, run string, after int64, limit, maxBytes int) (entries []LogEntry, more bool, err error) {
	if limit < 0 || maxBytes < 0 {
		return nil, false, fmt.Errorf("read log of run %s: a limit of %d entries or %d bytes is negative: %w", run, limit, maxBytes, ErrInvalid)
	}
	err = s.view(ctx, func(tx *sql.Tx) error {
		if err := checkOwner(ctx, tx, run); err != nil {
			return err
		}
		type stored struct {
			blob sql.NullInt64
			size int64
		}
		var blobs []stored
		total := int64(0)
		err := eachRow(ctx, tx,
			`SELECT l.seq, l.stream, l.at, l.data, l.blob, COALESCE(b.size, 0) FROM logs l
			LEFT JOIN blobs b ON b.id = l.blob
			WHERE l.run = ? AND l.seq > ? ORDER BY l.seq`,
			[]any{run, after}, func(rows *sql.Rows) error {
				if limit > 0 && len(entries) == limit {
					return errLogPage
				}
				var e LogEntry
				var at int64
				var b stored
				if err := rows.Scan(&e.Seq, &e.Stream, &at, &e.Data, &b.blob, &b.size); err != nil {
					return err
				}
				total += int64(len(e.Data)) + b.size
				if maxBytes > 0 && len(entries) > 0 && total > int64(maxBytes) {
					return errLogPage
				}
				e.At = time.Unix(0, at).UTC()
				entries = append(entries, e)
				blobs = append(blobs, b)
				return nil
			})
		if more = errors.Is(err, errLogPage); err != nil && !more {
			return err
		}
		// The data kept as blobs is read after the query of the entries is
		// done.
		for i, b := range blobs {
			if !b.blob.Valid {
				continue
			}
			if entries[i].Data, err = readBlob(ctx, tx, b.blob.Int64, 0, b.size); err != nil {
				return fmt.Errorf("entry %d: %w", entries[i].Seq, err)
			}
		}
		return nil
	})
	if err != nil {
		return nil, false, fmt.Errorf("read log of run %s: %w", run, err)
	}
	return entries, more, nil
}
