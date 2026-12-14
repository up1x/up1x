package secret

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/up1x/up1x/kernel/store"
)

// BlobDigest returns the address of content: "sha256:" and its SHA-256 in
// lowercase hex, as the store addresses blobs.
func BlobDigest(content []byte) store.Blob {
	sum := sha256.Sum256(content)
	return store.Blob{Digest: "sha256:" + hex.EncodeToString(sum[:]), Size: int64(len(content))}
}

// PutBlob seals content and keeps it within tx as a sensitive blob of the
// object with the UID owner. The digest is of content, and binds the
// sealed content as its additional data. It returns the address of the
// blob.
func (s *Sealer) PutBlob(ctx context.Context, tx *store.Tx, owner string, content []byte) (store.Blob, error) {
	b := BlobDigest(content)
	sealed, err := seal(s.aead, []byte(b.Digest), content)
	if err != nil {
		return store.Blob{}, fmt.Errorf("seal blob %s: %w", b.Digest, err)
	}
	if err := tx.PutSensitiveBlob(ctx, owner, b, sealed); err != nil {
		return store.Blob{}, err
	}
	return b, nil
}

// ReadBlob returns the content of the sensitive blob with digest that the
// object with the UID owner keeps. It returns an error wrapping
// store.ErrNotFound when the owner keeps no such blob.
func (v *Values) ReadBlob(ctx context.Context, owner, digest string) ([]byte, error) {
	b, sealed, err := v.opts.Store.SensitiveBlob(ctx, owner, digest)
	if err != nil {
		return nil, err
	}
	aead, err := v.key(ctx)
	if err != nil {
		return nil, err
	}
	content, err := open(aead, []byte(digest), sealed)
	if err != nil {
		return nil, fmt.Errorf("open blob %s: %w", digest, err)
	}
	if got := BlobDigest(content); got != b {
		return nil, fmt.Errorf("open blob %s: %w", digest, errBlobDigest)
	}
	return content, nil
}

// errBlobDigest is the error of a sensitive blob whose content does not
// have the digest it is kept under.
var errBlobDigest = errors.New("the content does not have the digest of the blob")
