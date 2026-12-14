package store_test

import (
	"bytes"
	"errors"
	"testing"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/store"
)

func secretRecord(name string) store.Record {
	return store.Record{Object: object.Object{
		APIVersion: kinds.APIVersion,
		Kind:       kinds.Secret,
		Metadata:   object.Meta{Name: name},
		Spec:       map[string]any{},
	}}
}

func setSealed(t *testing.T, s *store.Store, uid, key string, sealed []byte) error {
	t.Helper()
	return s.Tx(t.Context(), func(tx *store.Tx) error {
		return tx.SetSealedSecretValue(t.Context(), uid, key, sealed, false)
	})
}

func TestSealedSecretValueIsReplacedAndReadBack(t *testing.T) {
	t.Parallel()
	s := newStore(t, nil)
	sec := create(t, s, secretRecord("token"), alice)
	uid := sec.Object.Metadata.UID
	if _, err := s.SealedSecretValue(t.Context(), uid, "value"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("SealedSecretValue before any write: %v, want ErrNotFound", err)
	}
	for _, sealed := range [][]byte{[]byte("first"), []byte("second")} {
		if err := setSealed(t, s, uid, "value", sealed); err != nil {
			t.Fatalf("SetSealedSecretValue: %v", err)
		}
		got, err := s.SealedSecretValue(t.Context(), uid, "value")
		if err != nil {
			t.Fatalf("SealedSecretValue: %v", err)
		}
		if !bytes.Equal(got, sealed) {
			t.Errorf("SealedSecretValue = %q, want %q", got, sealed)
		}
	}
}

func TestOnlyASecretHasValues(t *testing.T) {
	t.Parallel()
	s := newStore(t, nil)
	svc := create(t, s, service("web", nil), alice)
	if err := setSealed(t, s, svc.Object.Metadata.UID, "value", []byte("x")); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("value of a Service: %v, want ErrInvalid", err)
	}
	if err := setSealed(t, s, "0190a8a0-0000-7000-8000-000000000000", "value", []byte("x")); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("value of no object: %v, want ErrNotFound", err)
	}
}

func TestSecretValuesGoWithTheirSecret(t *testing.T) {
	t.Parallel()
	s := newStore(t, nil)
	sec := create(t, s, secretRecord("token"), alice)
	uid := sec.Object.Metadata.UID
	for _, key := range []string{"value", "token"} {
		if err := setSealed(t, s, uid, key, []byte("sealed")); err != nil {
			t.Fatalf("SetSealedSecretValue: %v", err)
		}
	}
	k := object.Key{APIVersion: kinds.APIVersion, Kind: kinds.Secret, Name: "token"}
	err := s.Tx(t.Context(), func(tx *store.Tx) error {
		return tx.Delete(t.Context(), k, sec.Object.Metadata.ResourceVersion)
	})
	if err != nil {
		t.Fatalf("Delete: %v", err)
	}
	for _, key := range []string{"value", "token"} {
		if _, err := s.SealedSecretValue(t.Context(), uid, key); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("value of %s after its Secret was deleted: %v, want ErrNotFound", key, err)
		}
	}
}

func TestSecretKeyPlaceIsRecorded(t *testing.T) {
	t.Parallel()
	s := newStore(t, nil)
	if place, err := s.SecretKeyPlace(t.Context()); err != nil || place != "" {
		t.Fatalf("SecretKeyPlace of a new store = %q, %v; want none", place, err)
	}
	if err := s.SetSecretKeyPlace(t.Context(), "keyring"); err != nil {
		t.Fatalf("SetSecretKeyPlace: %v", err)
	}
	if place, err := s.SecretKeyPlace(t.Context()); err != nil || place != "keyring" {
		t.Errorf("SecretKeyPlace = %q, %v; want keyring", place, err)
	}
}

func TestTheStoreKnowsOnlyWhetherAValueIsShort(t *testing.T) {
	t.Parallel()
	s := newStore(t, nil)
	pin := create(t, s, secretRecord("pin"), alice).Object.Metadata.UID
	token := create(t, s, secretRecord("token"), alice).Object.Metadata.UID
	write := func(uid string, short bool) {
		t.Helper()
		err := s.Tx(t.Context(), func(tx *store.Tx) error {
			return tx.SetSealedSecretValue(t.Context(), uid, "value", []byte("sealed"), short)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	write(pin, true)
	write(token, false)
	got, err := s.ShortSecretValues(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := []store.ShortSecretValue{{Namespace: object.DefaultNamespace, Secret: "pin", Key: "value"}}
	if len(got) != 1 || got[0] != want[0] {
		t.Errorf("ShortSecretValues = %v, want %v", got, want)
	}
	write(pin, false)
	if got, err := s.ShortSecretValues(t.Context()); err != nil || len(got) != 0 {
		t.Errorf("ShortSecretValues after a long value = %v, %v", got, err)
	}
}
