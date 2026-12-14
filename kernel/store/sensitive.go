package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// PutSensitiveBlob keeps sealed, the sealed content of a sensitive blob
// with digest and size, for the object with the UID owner. The store never
// sees the content in the clear; digest is of the content, not of sealed.
// The blob goes with its owner, or before with DropSensitiveBlobs.
func (t *Tx) PutSensitiveBlob(ctx context.Context, owner string, b Blob, sealed []byte) error {
	if b.Digest == "" || b.Size < 0 || len(sealed) == 0 {
		return fmt.Errorf("put sensitive blob of %s: digest, size and sealed content are all needed: %w", owner, ErrInvalid)
	}
	if err := checkOwner(ctx, t.tx, owner); err != nil {
		return fmt.Errorf("put sensitive blob %s: %w", b.Digest, err)
	}
	if _, err := t.tx.ExecContext(ctx,
		`INSERT INTO sensitive_blobs (owner, digest, size, sealed) VALUES (?, ?, ?, ?)
		ON CONFLICT (owner, digest) DO UPDATE SET size = excluded.size, sealed = excluded.sealed`,
		owner, b.Digest, b.Size, sealed); err != nil {
		return fmt.Errorf("put sensitive blob %s: %w", b.Digest, err)
	}
	return nil
}

// SensitiveBlob returns the sealed content of the sensitive blob with
// digest that the object with the UID owner keeps, and its size. It
// returns an error wrapping ErrNotFound when the owner keeps no such blob.
func (s *Store) SensitiveBlob(ctx context.Context, owner, digest string) (Blob, []byte, error) {
	b := Blob{Digest: digest}
	var sealed []byte
	err := s.view(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx,
			`SELECT size, sealed FROM sensitive_blobs WHERE owner = ? AND digest = ?`, owner, digest).Scan(&b.Size, &sealed)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return Blob{}, nil, fmt.Errorf("sensitive blob %s of %s: %w", digest, owner, ErrNotFound)
	}
	if err != nil {
		return Blob{}, nil, fmt.Errorf("sensitive blob %s of %s: %w", digest, owner, err)
	}
	return b, sealed, nil
}

// DropSensitiveBlobs removes the sensitive blobs that the object with the
// UID owner keeps.
func (t *Tx) DropSensitiveBlobs(ctx context.Context, owner string) error {
	if _, err := t.tx.ExecContext(ctx, `DELETE FROM sensitive_blobs WHERE owner = ?`, owner); err != nil {
		return fmt.Errorf("drop sensitive blobs of %s: %w", owner, err)
	}
	return nil
}

// HasBlobRef reports whether the object with the UID owner refers to the
// blob with digest, and returns its address when it does.
func (s *Store) HasBlobRef(ctx context.Context, owner, digest string) (Blob, bool, error) {
	b := Blob{Digest: digest}
	err := s.view(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx,
			`SELECT b.size FROM blob_refs r JOIN blobs b ON b.id = r.blob WHERE r.owner = ? AND b.digest = ?`,
			owner, digest).Scan(&b.Size)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return Blob{}, false, nil
	}
	if err != nil {
		return Blob{}, false, fmt.Errorf("blob %s of %s: %w", digest, owner, err)
	}
	return b, true, nil
}
