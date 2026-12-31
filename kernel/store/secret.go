package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/up1x/up1x/kernel/kinds"
)

// SecretKeyPlace returns where the key that seals the values of Secrets
// was put when it was made, or "" when no key has been made for the store.
func (s *Store) SecretKeyPlace(ctx context.Context) (string, error) {
	var place string
	err := s.view(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, metaSecretKey).Scan(&place)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	})
	if err != nil {
		return "", fmt.Errorf("read where the secret key is: %w", err)
	}
	return place, nil
}

// SetSecretKeyPlace records where the key that seals the values of Secrets
// was put. The key itself is never written to the store.
func (s *Store) SetSecretKeyPlace(ctx context.Context, place string) error {
	if place == "" {
		return fmt.Errorf("record where the secret key is: no place given: %w", ErrInvalid)
	}
	return s.Tx(ctx, func(t *Tx) error { return t.setMeta(ctx, metaSecretKey, place) })
}

// SetSealedSecretValue writes sealed as the value of key of the Secret
// with the UID uid, replacing the one there. The value must already be
// sealed with a key the store does not hold; the store never sees a value
// in the clear. short records whether the value is too short to be masked
// inside other text, the only thing the store knows about it.
func (t *Tx) SetSealedSecretValue(ctx context.Context, uid, key string, sealed []byte, short bool) error {
	if key == "" || len(sealed) == 0 {
		return fmt.Errorf("set a value of secret %s: key and sealed value are both needed: %w", uid, ErrInvalid)
	}
	var apiVersion, kind string
	err := t.tx.QueryRowContext(ctx, `SELECT api_version, kind FROM objects WHERE uid = ?`, uid).Scan(&apiVersion, &kind)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("set a value of secret %s: no object has this uid: %w", uid, ErrNotFound)
	}
	if err != nil {
		return fmt.Errorf("set a value of secret %s: %w", uid, err)
	}
	if apiVersion != kinds.APIVersion || kind != kinds.Secret {
		return fmt.Errorf("set a value of %s %s: only a Secret has values: %w", kind, uid, ErrInvalid)
	}
	if _, err := t.tx.ExecContext(ctx,
		`INSERT INTO secret_values (secret, key, sealed, short) VALUES (?, ?, ?, ?)
		ON CONFLICT (secret, key) DO UPDATE SET sealed = excluded.sealed, short = excluded.short`,
		uid, key, sealed, short); err != nil {
		return fmt.Errorf("set a value of secret %s: %w", uid, err)
	}
	return nil
}

// SealedSecretValue returns the sealed value of key of the Secret with the
// UID uid, or an error wrapping ErrNotFound when it has none.
func (s *Store) SealedSecretValue(ctx context.Context, uid, key string) ([]byte, error) {
	var sealed []byte
	err := s.view(ctx, func(tx *sql.Tx) (err error) {
		sealed, err = sealedValue(ctx, tx, uid, key)
		return err
	})
	return sealed, err
}

// SealedSecretValue is Store.SealedSecretValue within t.
func (t *Tx) SealedSecretValue(ctx context.Context, uid, key string) ([]byte, error) {
	return sealedValue(ctx, t.tx, uid, key)
}

func sealedValue(ctx context.Context, tx *sql.Tx, uid, key string) ([]byte, error) {
	var sealed []byte
	err := tx.QueryRowContext(ctx, `SELECT sealed FROM secret_values WHERE secret = ? AND key = ?`, uid, key).Scan(&sealed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("secret %s has no value for key %s: %w", uid, key, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("read a value of secret %s: %w", uid, err)
	}
	return sealed, nil
}

// HasSecretValues reports whether the store holds a value of any Secret.
func (s *Store) HasSecretValues(ctx context.Context) (bool, error) {
	var has bool
	err := s.view(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM secret_values)`).Scan(&has)
	})
	if err != nil {
		return false, fmt.Errorf("look for values of secrets: %w", err)
	}
	return has, nil
}

// ShortSecretValue names a value of a Secret that is too short to be
// masked inside other text.
type ShortSecretValue struct {
	Namespace string
	Secret    string
	Key       string
}

// ShortSecretValues returns the values of Secrets written as short, in the
// order of their Secrets and keys.
func (s *Store) ShortSecretValues(ctx context.Context) ([]ShortSecretValue, error) {
	var out []ShortSecretValue
	err := s.view(ctx, func(tx *sql.Tx) error {
		return eachRow(ctx, tx,
			`SELECT o.namespace, o.name, v.key FROM secret_values v JOIN objects o ON o.uid = v.secret
			WHERE v.short ORDER BY o.namespace, o.name, v.key`, nil,
			func(rows *sql.Rows) error {
				var v ShortSecretValue
				if err := rows.Scan(&v.Namespace, &v.Secret, &v.Key); err != nil {
					return err
				}
				out = append(out, v)
				return nil
			})
	})
	if err != nil {
		return nil, fmt.Errorf("look for short values of secrets: %w", err)
	}
	return out, nil
}
