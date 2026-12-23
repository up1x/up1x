package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// metaServer marks a store that a server opened.
const metaServer = "server"

// Token is a token with which a client reaches the kernel of a server. The
// token itself is never stored.
type Token struct {
	// ID names the token; it is no secret.
	ID string
	// Principal is who calls with it, as user:<name> or agent:<user>.
	Principal string
	Created   time.Time
	Expires   time.Time
}

// AuditToken records that a token was made or revoked.
type AuditToken struct {
	ID string `json:"id"`
	// Principal is who calls with the token.
	Principal string `json:"principal"`
	// Expires is when it ends, for one that was made.
	Expires time.Time `json:"expires,omitzero"`
	Revoked bool      `json:"revoked,omitzero"`
}

// CreateToken stores t, whose hash is hash, and records by, who made it, in
// the audit log.
func (s *Store) CreateToken(ctx context.Context, t Token, hash []byte, by AuditEntry) error {
	err := s.Tx(ctx, func(tx *Tx) error {
		if _, err := tx.tx.ExecContext(ctx, `INSERT INTO tokens (id, hash, principal, created, expires) VALUES (?, ?, ?, ?, ?)`,
			t.ID, hash, t.Principal, t.Created.UnixNano(), t.Expires.UnixNano()); err != nil {
			return err
		}
		by.Token = &AuditToken{ID: t.ID, Principal: t.Principal, Expires: t.Expires.UTC()}
		_, err := tx.AppendAudit(ctx, by)
		return err
	})
	if err != nil {
		return fmt.Errorf("keep the token: %w", err)
	}
	return nil
}

// Tokens returns every token, oldest first, those that expired included.
func (s *Store) Tokens(ctx context.Context) (out []Token, err error) {
	err = s.view(ctx, func(tx *sql.Tx) error {
		return eachRow(ctx, tx, `SELECT id, principal, created, expires FROM tokens ORDER BY created, id`, nil, func(rows *sql.Rows) error {
			t, err := scanToken(rows)
			out = append(out, t)
			return err
		})
	})
	if err != nil {
		return nil, fmt.Errorf("list the tokens: %w", err)
	}
	return out, nil
}

// TokenByHash returns the token whose hash is hash, or an error wrapping
// ErrNotFound when there is none, or it has expired.
func (s *Store) TokenByHash(ctx context.Context, hash []byte) (t Token, err error) {
	err = s.view(ctx, func(tx *sql.Tx) error {
		t, err = scanToken(tx.QueryRowContext(ctx, `SELECT id, principal, created, expires FROM tokens WHERE hash = ? AND expires > ?`, hash, s.now().UnixNano()))
		return err
	})
	if errors.Is(err, sql.ErrNoRows) {
		return Token{}, fmt.Errorf("find the token: %w", ErrNotFound)
	}
	if err != nil {
		return Token{}, fmt.Errorf("find the token: %w", err)
	}
	return t, nil
}

// RevokeToken removes the token named id, and records by, who revoked it, in
// the audit log. It returns an error wrapping ErrNotFound when there is none.
func (s *Store) RevokeToken(ctx context.Context, id string, by AuditEntry) error {
	err := s.Tx(ctx, func(tx *Tx) error {
		t, err := scanToken(tx.tx.QueryRowContext(ctx, `DELETE FROM tokens WHERE id = ? RETURNING id, principal, created, expires`, id))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		by.Token = &AuditToken{ID: t.ID, Principal: t.Principal, Revoked: true}
		_, err = tx.AppendAudit(ctx, by)
		return err
	})
	if err != nil {
		return fmt.Errorf("revoke token %s: %w", id, err)
	}
	return nil
}

func scanToken(row interface{ Scan(dest ...any) error }) (Token, error) {
	var t Token
	var created, expires int64
	err := row.Scan(&t.ID, &t.Principal, &created, &expires)
	t.Created, t.Expires = time.Unix(0, created), time.Unix(0, expires)
	return t, err
}

// OfServer reports whether a server opened the store before: no local kernel
// may then, as it would judge no rights.
func (s *Store) OfServer(ctx context.Context) (bool, error) {
	v, err := s.readMeta(ctx, metaServer)
	return v != "", err
}

// MarkServer records that a server opened the store.
func (s *Store) MarkServer(ctx context.Context) error {
	if err := s.Tx(ctx, func(t *Tx) error { return t.setMeta(ctx, metaServer, "true") }); err != nil {
		return fmt.Errorf("mark the store as that of a server: %w", err)
	}
	return nil
}
