package secret_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/up1x/up1x/kernel/secret"
)

func TestASealedKeyOpensOnlyWithItsPassphraseStoreAndVersion(t *testing.T) {
	e := newEnv(t, newKeyring())
	sealed, err := e.values().SealKey(t.Context(), []byte("pass"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := secret.OpenKey(sealed, e.store.ID(), []byte("pass")); err != nil {
		t.Fatalf("OpenKey with the passphrase: %v", err)
	}
	with := func(field string, v any) string {
		var m map[string]any
		if err := json.Unmarshal([]byte(sealed), &m); err != nil {
			t.Fatal(err)
		}
		m[field] = v
		b, _ := json.Marshal(m)
		return string(b)
	}
	for _, tc := range []struct {
		name, sealed, store, pass string
		passphrase                bool
	}{
		{name: "wrong passphrase", sealed: sealed, store: e.store.ID(), pass: "other", passphrase: true},
		{name: "another store", sealed: sealed, store: "01a2972f-d047-7a2d-ab6f-6f99af7918a6", pass: "pass", passphrase: true},
		{name: "another version", sealed: with("v", 2), store: e.store.ID(), pass: "pass"},
		{name: "a short salt", sealed: with("salt", "AAAA"), store: e.store.ID(), pass: "pass"},
		// Parameters asking for gigabytes of memory are not read at all.
		{name: "scrypt parameters given", sealed: with("n", 1<<20), store: e.store.ID(), pass: "other", passphrase: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := secret.OpenKey(tc.sealed, tc.store, []byte(tc.pass))
			if err == nil || errors.Is(err, secret.ErrPassphrase) != tc.passphrase {
				t.Errorf("OpenKey = %v, want ErrPassphrase %v", err, tc.passphrase)
			}
		})
	}
}

func TestARestoredKeyGoesToTheKeyFileWhenTheKeyringCannotHoldIt(t *testing.T) {
	e := newEnv(t, secret.NoKeyring{})
	key := make([]byte, 32)
	if err := secret.InstallKey(t.Context(), secret.Options{Store: e.store, Dir: e.dir, Keyring: secret.NoKeyring{}}, key); err != nil {
		t.Fatal(err)
	}
	if place, err := e.store.SecretKeyPlace(t.Context()); err != nil || place != secret.PlaceFile {
		t.Errorf("the key is recorded at %q, %v; want the key file", place, err)
	}
	fi, err := os.Stat(filepath.Join(e.dir, secret.KeyFile))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("key file: %v, %v; want mode 0600", fi, err)
	}
}

func TestARestoredKeyLeavesNoKeyringEntryWhenItCannotBeRecorded(t *testing.T) {
	kr := newKeyring()
	e := newEnv(t, kr)
	if err := e.store.Close(); err != nil {
		t.Fatal(err)
	}
	if err := secret.InstallKey(t.Context(), secret.Options{Store: e.store, Dir: e.dir, Keyring: kr}, make([]byte, 32)); err == nil {
		t.Fatal("InstallKey into a closed store succeeded")
	}
	if n := kr.len(); n != 0 {
		t.Errorf("the keyring holds %d entries after a failed InstallKey, want none", n)
	}
}
