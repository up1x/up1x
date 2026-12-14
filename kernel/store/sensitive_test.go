package store_test

import (
	"errors"
	"testing"

	"github.com/up1x/up1x/kernel/store"
)

func TestASensitiveBlobGoesWithItsOwner(t *testing.T) {
	s := newStore(t, nil)
	rec := newRun(t, s, "r1")
	other := newRun(t, s, "r2")
	b := store.Blob{Digest: "sha256:aa", Size: 3}
	put := func(owner string) {
		t.Helper()
		if err := s.Tx(t.Context(), func(tx *store.Tx) error {
			return tx.PutSensitiveBlob(t.Context(), owner, b, []byte("sealed"))
		}); err != nil {
			t.Fatal(err)
		}
	}
	put(rec.Object.Metadata.UID)
	put(other.Object.Metadata.UID)
	if _, sealed, err := s.SensitiveBlob(t.Context(), rec.Object.Metadata.UID, b.Digest); err != nil || string(sealed) != "sealed" {
		t.Fatalf("SensitiveBlob = %q, %v", sealed, err)
	}
	deleteObject(t, s, rec)
	if _, _, err := s.SensitiveBlob(t.Context(), rec.Object.Metadata.UID, b.Digest); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("the blob of a deleted owner: %v, want not found", err)
	}
	if _, _, err := s.SensitiveBlob(t.Context(), other.Object.Metadata.UID, b.Digest); err != nil {
		t.Errorf("the blob of another owner went too: %v", err)
	}
}

func TestASensitiveBlobNeedsAnOwner(t *testing.T) {
	s := newStore(t, nil)
	err := s.Tx(t.Context(), func(tx *store.Tx) error {
		return tx.PutSensitiveBlob(t.Context(), "no-such-uid", store.Blob{Digest: "sha256:aa", Size: 1}, []byte("sealed"))
	})
	if !errors.Is(err, store.ErrNotFound) {
		t.Errorf("PutSensitiveBlob without an owner = %v, want not found", err)
	}
}
