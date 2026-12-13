package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// Process is a plugin process the kernel started, in its own process group
// whose id is its PID.
type Process struct {
	PID int
	// Start is when the process started, as the OS counts it. A process
	// with the same PID and another start is a different process.
	Start int64
	// Plugin is the name of the plugin.
	Plugin string
	// Started is when the kernel recorded the process.
	Started time.Time
}

// RecordProcess records a process the kernel started. A record with the
// same PID is replaced: that PID now names this process.
func (t *Tx) RecordProcess(ctx context.Context, p Process) error {
	if _, err := t.tx.ExecContext(ctx,
		`INSERT OR REPLACE INTO processes (pid, start, plugin, started) VALUES (?, ?, ?, ?)`,
		p.PID, p.Start, p.Plugin, p.Started.UnixNano()); err != nil {
		return fmt.Errorf("record process %d: %w", p.PID, err)
	}
	return nil
}

// ForgetProcess removes the record of the process with pid and start. A
// record of another process with the same PID stays.
func (t *Tx) ForgetProcess(ctx context.Context, pid int, start int64) error {
	if _, err := t.tx.ExecContext(ctx, `DELETE FROM processes WHERE pid = ? AND start = ?`, pid, start); err != nil {
		return fmt.Errorf("forget process %d: %w", pid, err)
	}
	return nil
}

// Processes returns the recorded processes, by PID.
func (s *Store) Processes(ctx context.Context) (ps []Process, err error) {
	err = s.view(ctx, func(tx *sql.Tx) error {
		return eachRow(ctx, tx, `SELECT pid, start, plugin, started FROM processes ORDER BY pid`, nil,
			func(rows *sql.Rows) error {
				var p Process
				var started int64
				if err := rows.Scan(&p.PID, &p.Start, &p.Plugin, &started); err != nil {
					return err
				}
				p.Started = time.Unix(0, started)
				ps = append(ps, p)
				return nil
			})
	})
	if err != nil {
		return nil, fmt.Errorf("list processes: %w", err)
	}
	return ps, nil
}
