package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"time"
)

const (
	// BlobGrace is how long a blob that nothing refers to is kept, after it
	// is put or after the last reference to it goes. It gives the writer of
	// a blob the time to refer to it.
	BlobGrace = time.Hour

	// MaxBlobRead is the most bytes that one GetBlob returns.
	MaxBlobRead = 8 << 20

	// blobChunk is the size of the pieces a blob is stored in.
	blobChunk = 1 << 20
)

// Blob is the address of a blob: the SHA-256 of its content, and its size.
type Blob struct {
	// Digest is "sha256:" followed by the lowercase hex SHA-256 of the
	// content.
	Digest string
	Size   int64
}

// PutBlob stores what r yields as a blob and returns its address. Content
// that is stored already is kept once. A blob that nothing refers to is
// removed BlobGrace after it is put, so refer to it with AddBlobRef first.
//
// PutBlob reads r while it holds the write transaction, so r should be quick
// to read, such as a file or a buffer.
func (t *Tx) PutBlob(ctx context.Context, r io.Reader) (Blob, error) {
	b, _, err := t.putBlob(ctx, r)
	if err != nil {
		return Blob{}, fmt.Errorf("put blob: %w", err)
	}
	return b, nil
}

// putBlob stores the content of r and returns its address and row id.
func (t *Tx) putBlob(ctx context.Context, r io.Reader) (Blob, int64, error) {
	// The content goes in under a row of its own, which takes the digest
	// once it is known, or goes again if the content is stored already.
	// Its grace period starts at once, so the row is pruned even if a
	// caller commits after a failed put.
	var id int64
	if err := t.tx.QueryRowContext(ctx,
		`INSERT INTO blobs (size, unreferenced_since) VALUES (0, ?) RETURNING id`, t.now.UnixNano()).Scan(&id); err != nil {
		return Blob{}, 0, err
	}
	h := sha256.New()
	buf := make([]byte, blobChunk)
	var size int64
	for n := 0; ; n++ {
		k, readErr := io.ReadFull(r, buf)
		if k > 0 {
			h.Write(buf[:k])
			size += int64(k)
			if _, err := t.tx.ExecContext(ctx,
				`INSERT INTO blob_chunks (blob, n, data) VALUES (?, ?, ?)`, id, n, buf[:k]); err != nil {
				return Blob{}, 0, err
			}
		}
		if errors.Is(readErr, io.EOF) || errors.Is(readErr, io.ErrUnexpectedEOF) {
			break
		}
		if readErr != nil {
			return Blob{}, 0, fmt.Errorf("read content: %w", readErr)
		}
	}
	b := Blob{Digest: "sha256:" + hex.EncodeToString(h.Sum(nil)), Size: size}

	var stored int64
	err := t.tx.QueryRowContext(ctx, `SELECT id FROM blobs WHERE digest = ?`, b.Digest).Scan(&stored)
	if errors.Is(err, sql.ErrNoRows) {
		_, err = t.tx.ExecContext(ctx, `UPDATE blobs SET digest = ?, size = ? WHERE id = ?`, b.Digest, b.Size, id)
		return b, id, err
	}
	if err != nil {
		return Blob{}, 0, err
	}
	if _, err := t.tx.ExecContext(ctx, `DELETE FROM blobs WHERE id = ?`, id); err != nil {
		return Blob{}, 0, err
	}
	// Putting the content again starts its grace period again, if nothing
	// refers to it yet.
	_, err = t.tx.ExecContext(ctx,
		`UPDATE blobs SET unreferenced_since = ? WHERE id = ? AND unreferenced_since IS NOT NULL`,
		t.now.UnixNano(), stored)
	return b, stored, err
}

// AddBlobRef records that the object with the UID owner refers to the blob
// with digest, so the blob is kept. The reference lasts until the object is
// deleted.
func (t *Tx) AddBlobRef(ctx context.Context, owner, digest string) error {
	if err := checkOwner(ctx, t.tx, owner); err != nil {
		return fmt.Errorf("refer to blob %s: %w", digest, err)
	}
	var id int64
	err := t.tx.QueryRowContext(ctx, `SELECT id FROM blobs WHERE digest = ?`, digest).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("refer to blob %s: %w", digest, ErrNotFound)
	}
	if err != nil {
		return fmt.Errorf("refer to blob %s: %w", digest, err)
	}
	if err := t.addBlobRef(ctx, owner, id); err != nil {
		return fmt.Errorf("refer to blob %s: %w", digest, err)
	}
	return nil
}

func (t *Tx) addBlobRef(ctx context.Context, owner string, id int64) error {
	if _, err := t.tx.ExecContext(ctx,
		`INSERT INTO blob_refs (owner, blob) VALUES (?, ?) ON CONFLICT DO NOTHING`, owner, id); err != nil {
		return err
	}
	_, err := t.tx.ExecContext(ctx, `UPDATE blobs SET unreferenced_since = NULL WHERE id = ?`, id)
	return err
}

// releaseBlobs removes the references of the object with the UID owner. A
// blob that nothing refers to any more starts its grace period.
func (t *Tx) releaseBlobs(ctx context.Context, owner string) error {
	if _, err := t.tx.ExecContext(ctx,
		`UPDATE blobs SET unreferenced_since = ?
		WHERE id IN (SELECT blob FROM blob_refs WHERE owner = ?)
		AND NOT EXISTS (SELECT 1 FROM blob_refs r WHERE r.blob = blobs.id AND r.owner != ?)`,
		t.now.UnixNano(), owner, owner); err != nil {
		return fmt.Errorf("release blobs: %w", err)
	}
	if _, err := t.tx.ExecContext(ctx, `DELETE FROM blob_refs WHERE owner = ?`, owner); err != nil {
		return fmt.Errorf("release blobs: %w", err)
	}
	return nil
}

// GetBlob returns up to length bytes of the blob with digest, from offset
// on. It returns fewer only at the end of the blob, and none when offset is
// the size. A length above MaxBlobRead or an offset past the end is
// invalid.
func (s *Store) GetBlob(ctx context.Context, digest string, offset, length int64) (data []byte, err error) {
	if offset < 0 || length < 0 || length > MaxBlobRead {
		return nil, fmt.Errorf("get blob %s: offset %d and length %d must not be negative, and length at most %d: %w",
			digest, offset, length, MaxBlobRead, ErrInvalid)
	}
	err = s.view(ctx, func(tx *sql.Tx) error {
		var id, size int64
		err := tx.QueryRowContext(ctx, `SELECT id, size FROM blobs WHERE digest = ?`, digest).Scan(&id, &size)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if offset > size {
			return fmt.Errorf("offset %d is past the end at %d: %w", offset, size, ErrInvalid)
		}
		data, err = readBlob(ctx, tx, id, offset, min(offset+length, size))
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("get blob %s: %w", digest, err)
	}
	return data, nil
}

// readBlob returns the bytes from offset from up to offset to of the blob
// with the row id.
func readBlob(ctx context.Context, tx *sql.Tx, id, from, to int64) ([]byte, error) {
	out := make([]byte, 0, to-from)
	if from == to {
		return out, nil
	}
	err := eachRow(ctx, tx,
		`SELECT n, data FROM blob_chunks WHERE blob = ? AND n BETWEEN ? AND ? ORDER BY n`,
		[]any{id, from / blobChunk, (to - 1) / blobChunk}, func(rows *sql.Rows) error {
			var n int64
			var chunk []byte
			if err := rows.Scan(&n, &chunk); err != nil {
				return err
			}
			start := n * blobChunk
			lo := max(from-start, 0)
			hi := min(to-start, int64(len(chunk)))
			if start+lo != from+int64(len(out)) || lo > hi {
				return errors.New("blob content is incomplete")
			}
			out = append(out, chunk[lo:hi]...)
			return nil
		})
	if err != nil {
		return nil, err
	}
	if int64(len(out)) != to-from {
		return nil, errors.New("blob content is incomplete")
	}
	return out, nil
}

// checkOwner returns an error wrapping ErrNotFound unless an object has the
// UID uid.
func checkOwner(ctx context.Context, tx *sql.Tx, uid string) error {
	var ok bool
	if err := tx.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM objects WHERE uid = ?)`, uid).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("no object has uid %q: %w", uid, ErrNotFound)
	}
	return nil
}

// HasBlob reports whether the content with digest is stored, so that a
// caller that knows the digest of content need not put it again.
func (t *Tx) HasBlob(ctx context.Context, digest string) (bool, error) {
	var ok bool
	if err := t.tx.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM blobs WHERE digest = ?)`, digest).Scan(&ok); err != nil {
		return false, fmt.Errorf("look up blob %s: %w", digest, err)
	}
	return ok, nil
}

// FileDigests returns the digests of the blobs that files, the Files of a
// Record, hold, each once and sorted.
func FileDigests(files map[string]any) []string {
	set := map[string]bool{}
	for _, v := range files {
		m, _ := v.(map[string]any)
		if d, _ := m["digest"].(string); d != "" {
			set[d] = true
		}
	}
	return slices.Sorted(maps.Keys(set))
}

// referFiles makes the object with the UID owner refer to the blobs that
// after holds in place of those that before held.
func (t *Tx) referFiles(ctx context.Context, owner string, before, after map[string]any) error {
	was, is := FileDigests(before), FileDigests(after)
	for _, d := range is {
		if slices.Contains(was, d) {
			continue
		}
		if err := t.AddBlobRef(ctx, owner, d); err != nil {
			return err
		}
	}
	for _, d := range was {
		if slices.Contains(is, d) {
			continue
		}
		if _, err := t.tx.ExecContext(ctx,
			`DELETE FROM blob_refs WHERE owner = ? AND blob = (SELECT id FROM blobs WHERE digest = ?)`, owner, d); err != nil {
			return fmt.Errorf("release blob %s: %w", d, err)
		}
		if _, err := t.tx.ExecContext(ctx,
			`UPDATE blobs SET unreferenced_since = ? WHERE digest = ?
			AND NOT EXISTS (SELECT 1 FROM blob_refs r WHERE r.blob = blobs.id)`, t.now.UnixNano(), d); err != nil {
			return fmt.Errorf("release blob %s: %w", d, err)
		}
	}
	return nil
}
