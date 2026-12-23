package store

import (
	"context"
	"database/sql"
	"fmt"
)

// ClaimWebhook gives the path of a webhook to the object with the UID uid, and
// takes any other from it, or reports false when another object has it. The
// path is free again once that object is deleted or ReleaseWebhook takes it.
func (t *Tx) ClaimWebhook(ctx context.Context, path, uid string) (bool, error) {
	if err := t.ReleaseWebhook(ctx, uid); err != nil {
		return false, err
	}
	res, err := t.tx.ExecContext(ctx, `INSERT INTO webhooks (path, uid) VALUES (?, ?) ON CONFLICT (path) DO NOTHING`, path, uid)
	if err != nil {
		return false, fmt.Errorf("claim the webhook %s: %w", path, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ReleaseWebhook takes its path, if it has one, from the object with the UID
// uid.
func (t *Tx) ReleaseWebhook(ctx context.Context, uid string) error {
	if _, err := t.tx.ExecContext(ctx, `DELETE FROM webhooks WHERE uid = ?`, uid); err != nil {
		return fmt.Errorf("release the webhook of %s: %w", uid, err)
	}
	return nil
}

// Webhooks returns the UID of the object that has each path of a webhook.
func (s *Store) Webhooks(ctx context.Context) (map[string]string, error) {
	out := map[string]string{}
	err := s.view(ctx, func(tx *sql.Tx) error {
		return eachRow(ctx, tx, `SELECT path, uid FROM webhooks`, nil, func(rows *sql.Rows) error {
			var path, uid string
			if err := rows.Scan(&path, &uid); err != nil {
				return err
			}
			out[path] = uid
			return nil
		})
	})
	if err != nil {
		return nil, fmt.Errorf("list the webhooks: %w", err)
	}
	return out, nil
}

// HasWebhook reports whether some object has path.
func (s *Store) HasWebhook(ctx context.Context, path string) (bool, error) {
	var has bool
	err := s.view(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM webhooks WHERE path = ?)`, path).Scan(&has)
	})
	if err != nil {
		return false, fmt.Errorf("find a webhook: %w", err)
	}
	return has, nil
}
