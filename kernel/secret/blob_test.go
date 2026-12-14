package secret_test

import (
	"bytes"
	"errors"
	"testing"

	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/store"
)

func TestASensitiveBlobIsSealedUnderTheDigestOfItsContent(t *testing.T) {
	e := newEnv(t, newKeyring())
	e.secret("owner", map[string]any{})
	owner := e.uid("owner")
	v := e.values()
	sealer, err := v.Sealer(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	content := []byte("a saved plan with password=hunter2")
	var b store.Blob
	if err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		var err error
		b, err = sealer.PutBlob(t.Context(), tx, owner, content)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if b != secret.BlobDigest(content) {
		t.Errorf("address = %+v, want that of the content", b)
	}
	_, sealed, err := e.store.SensitiveBlob(t.Context(), owner, b.Digest)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sealed, []byte("hunter2")) {
		t.Error("the store holds the content in the clear")
	}
	got, err := e.values().ReadBlob(t.Context(), owner, b.Digest)
	if err != nil || !bytes.Equal(got, content) {
		t.Errorf("ReadBlob = %q, %v", got, err)
	}
	if _, err := v.ReadBlob(t.Context(), "another-owner", b.Digest); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("ReadBlob of another owner = %v, want not found", err)
	}
	if err := e.store.Tx(t.Context(), func(tx *store.Tx) error { return tx.DropSensitiveBlobs(t.Context(), owner) }); err != nil {
		t.Fatal(err)
	}
	if _, err := v.ReadBlob(t.Context(), owner, b.Digest); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("ReadBlob after drop = %v, want not found", err)
	}
}

func TestASensitiveBlobKeptUnderAnotherDigestDoesNotOpen(t *testing.T) {
	e := newEnv(t, newKeyring())
	e.secret("owner", map[string]any{})
	owner := e.uid("owner")
	v := e.values()
	sealer, err := v.Sealer(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var b store.Blob
	if err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		var err error
		b, err = sealer.PutBlob(t.Context(), tx, owner, []byte("plan one"))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	_, sealed, err := e.store.SensitiveBlob(t.Context(), owner, b.Digest)
	if err != nil {
		t.Fatal(err)
	}
	other := secret.BlobDigest([]byte("plan two"))
	if err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		return tx.PutSensitiveBlob(t.Context(), owner, other, sealed)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := v.ReadBlob(t.Context(), owner, other.Digest); err == nil {
		t.Error("content sealed for one digest opened under another")
	}
}
