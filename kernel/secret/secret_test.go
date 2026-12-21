package secret_test

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/value"
)

// keyring is a Keyring in memory. getErr, when set, is what every Get
// fails with, as a locked keychain or a Secret Service that does not
// answer does. sets counts the calls of Set.
type keyring struct {
	mu     sync.Mutex
	items  map[string]string
	getErr error
	sets   int
}

func newKeyring() *keyring { return &keyring{items: map[string]string{}} }

func (k *keyring) Get(service, account string) (string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.getErr != nil {
		return "", k.getErr
	}
	s, ok := k.items[service+"\x00"+account]
	if !ok {
		return "", secret.ErrNotInKeyring
	}
	return s, nil
}

func (k *keyring) Set(service, account, s string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.sets++
	k.items[service+"\x00"+account] = s
	return nil
}

func (k *keyring) Delete(service, account string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	delete(k.items, service+"\x00"+account)
	return nil
}

func (k *keyring) clear() {
	k.mu.Lock()
	defer k.mu.Unlock()
	clear(k.items)
}

func (k *keyring) len() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return len(k.items)
}

// env is a store in a directory of its own, with a keyring.
type env struct {
	t       *testing.T
	dir     string
	store   *store.Store
	keyring secret.Keyring
}

func newEnv(t *testing.T, kr secret.Keyring) *env {
	t.Helper()
	dir := t.TempDir()
	s, err := store.Open(t.Context(), filepath.Join(dir, "store.db"), store.Options{Workspace: "/work/shop"})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return &env{t: t, dir: dir, store: s, keyring: kr}
}

// values returns new Values of the store, as a kernel that has just
// started has.
func (e *env) values() *secret.Values {
	return secret.New(secret.Options{Store: e.store, Dir: e.dir, Keyring: e.keyring})
}

// secret stores a Secret with the JSON spec.
func (e *env) secret(name string, spec map[string]any) {
	e.t.Helper()
	err := e.store.Tx(e.t.Context(), func(tx *store.Tx) error {
		_, err := tx.Create(e.t.Context(), store.Record{Object: object.Object{
			APIVersion: kinds.APIVersion, Kind: kinds.Secret, Metadata: object.Meta{Name: name}, Spec: spec,
		}}, &store.Author{Principal: "user:alice", FieldManager: "up1x.yaml"})
		return err
	})
	if err != nil {
		e.t.Fatalf("create Secret %s: %v", name, err)
	}
}

func (e *env) uid(name string) string {
	e.t.Helper()
	rec, err := e.store.Get(e.t.Context(), secretKey(name))
	if err != nil {
		e.t.Fatalf("get Secret %s: %v", name, err)
	}
	return rec.Object.Metadata.UID
}

func secretKey(name string) object.Key {
	return object.Key{APIVersion: kinds.APIVersion, Kind: kinds.Secret, Name: name}
}

func set(t *testing.T, v *secret.Values, name, key, val string) error {
	t.Helper()
	return v.Set(t.Context(), setRequest(name, key, val))
}

// setRequest returns the request of the agent of alice to write val to key
// of the Secret name.
func setRequest(name, key, val string) secret.SetRequest {
	return secret.SetRequest{
		Secret: secretKey(name), Key: key, Value: secret.NewValue([]byte(val)),
		Principal: principal.Agent("alice"), Surface: principal.CLI,
	}
}

func mustSet(t *testing.T, v *secret.Values, name, key, val string) {
	t.Helper()
	if err := set(t, v, name, key, val); err != nil {
		t.Fatalf("Set %s %s: %v", name, key, err)
	}
}

func read(t *testing.T, v *secret.Values, name, key string) (string, error) {
	t.Helper()
	val, err := v.Read(t.Context(), secretKey(name), key)
	return string(val.Bytes()), err
}

func wantRead(t *testing.T, v *secret.Values, name, key, want string) {
	t.Helper()
	got, err := read(t, v, name, key)
	if err != nil {
		t.Fatalf("Read %s %s: %v", name, key, err)
	}
	if got != want {
		t.Errorf("Read %s %s = %q, want %q", name, key, got, want)
	}
}

func TestASecretWithoutKeysTakesAValueWithoutAKey(t *testing.T) {
	t.Parallel()
	e := newEnv(t, newKeyring())
	e.secret("token", map[string]any{})
	v := e.values()
	mustSet(t, v, "token", "", "s3cret-one")
	wantRead(t, v, "token", "", "s3cret-one")
	wantRead(t, v, "token", "value", "s3cret-one")
	mustSet(t, v, "token", "value", "s3cret-two")
	wantRead(t, e.values(), "token", "", "s3cret-two")

	err := set(t, v, "token", "token", "x")
	if !errors.Is(err, store.ErrInvalid) || !strings.Contains(err.Error(), "its keys are: value") {
		t.Errorf("Set with a key the Secret does not have: %v, want ErrInvalid naming the key value", err)
	}
}

func TestASecretWithKeysTakesOnlyThoseKeys(t *testing.T) {
	t.Parallel()
	kr := newKeyring()
	e := newEnv(t, kr)
	e.secret("bot", map[string]any{"keys": []any{"token", "chat"}})
	v := e.values()
	err := set(t, v, "bot", "", "x")
	if !errors.Is(err, store.ErrInvalid) || !strings.Contains(err.Error(), "its keys are: token, chat") {
		t.Fatalf("Set without a key: %v, want ErrInvalid naming the keys token and chat", err)
	}
	if kr.len() != 0 {
		t.Errorf("a refused value made a key")
	}
	mustSet(t, v, "bot", "token", "tok-123456")
	mustSet(t, v, "bot", "chat", "chat-123456")
	wantRead(t, v, "bot", "token", "tok-123456")
	wantRead(t, v, "bot", "chat", "chat-123456")
}

func TestASecretFromASourceTakesNoValue(t *testing.T) {
	t.Parallel()
	e := newEnv(t, newKeyring())
	e.secret("vaulted", map[string]any{"source": map[string]any{"ref": "vaultsource/main"}})
	if err := set(t, e.values(), "vaulted", "", "x"); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("Set on a Secret from a source: %v, want ErrInvalid", err)
	}
}

func TestAnEmptyValueOrAMissingSecretIsRefused(t *testing.T) {
	t.Parallel()
	e := newEnv(t, newKeyring())
	e.secret("token", map[string]any{})
	if err := set(t, e.values(), "token", "", ""); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("Set of an empty value: %v, want ErrInvalid", err)
	}
	if err := set(t, e.values(), "nothing", "", "x"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Set on no Secret: %v, want ErrNotFound", err)
	}
}

func TestASealedValueMovedToAnotherRowDoesNotOpen(t *testing.T) {
	t.Parallel()
	e := newEnv(t, newKeyring())
	e.secret("a", map[string]any{})
	e.secret("b", map[string]any{"keys": []any{"one", "two"}})
	v := e.values()
	mustSet(t, v, "a", "", "value-of-a")
	mustSet(t, v, "b", "one", "value-of-b-one")
	mustSet(t, v, "b", "two", "value-of-b-two")

	move := func(fromUID, fromKey, toUID, toKey string) {
		t.Helper()
		sealed, err := e.store.SealedSecretValue(t.Context(), fromUID, fromKey)
		if err != nil {
			t.Fatalf("SealedSecretValue: %v", err)
		}
		err = e.store.Tx(t.Context(), func(tx *store.Tx) error {
			return tx.SetSealedSecretValue(t.Context(), toUID, toKey, sealed, false)
		})
		if err != nil {
			t.Fatalf("SetSealedSecretValue: %v", err)
		}
	}
	move(e.uid("a"), "value", e.uid("b"), "one")
	if got, err := read(t, v, "b", "one"); err == nil {
		t.Errorf("the value of another Secret opened as %q", got)
	}
	move(e.uid("b"), "two", e.uid("b"), "two")
	wantRead(t, v, "b", "two", "value-of-b-two")
	// The same Secret, another key.
	mustSet(t, v, "b", "one", "value-of-b-one")
	move(e.uid("b"), "two", e.uid("b"), "one")
	if got, err := read(t, v, "b", "one"); err == nil {
		t.Errorf("the value of another key opened as %q", got)
	}
}

func TestTheStoreFilesHoldNeitherValuesNorTheKey(t *testing.T) {
	t.Parallel()
	kr := newKeyring()
	e := newEnv(t, kr)
	e.secret("token", map[string]any{})
	const val = "plain-text-that-must-not-leak"
	mustSet(t, e.values(), "token", "", val)
	if err := e.store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	var key string
	for _, k := range kr.items {
		key = k
	}
	if key == "" {
		t.Fatal("no key in the keyring")
	}
	entries, err := os.ReadDir(e.dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, de := range entries {
		data, err := os.ReadFile(filepath.Join(e.dir, de.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(data, []byte(val)) {
			t.Errorf("%s holds the value in the clear", de.Name())
		}
		if bytes.Contains(data, []byte(key)) {
			t.Errorf("%s holds the key", de.Name())
		}
	}
}

func TestTheKeyIsInTheKeyringNamedAfterTheStore(t *testing.T) {
	t.Parallel()
	kr := newKeyring()
	e := newEnv(t, kr)
	e.secret("token", map[string]any{})
	mustSet(t, e.values(), "token", "", "s3cret")
	if _, err := kr.Get(secret.KeyringService(e.store.ID()), "key"); err != nil {
		t.Errorf("the keyring has no item for the store: %v", err)
	}
	if place, _ := e.store.SecretKeyPlace(t.Context()); place != secret.PlaceKeyring {
		t.Errorf("the store records the key at %q, want keyring", place)
	}
	if _, found, _ := secret.StatKeyFile(e.dir); found {
		t.Error("a key file was written although the keyring holds the key")
	}
}

func TestWithoutAKeyringTheKeyIsInAFileOnlyTheUserReads(t *testing.T) {
	t.Parallel()
	e := newEnv(t, secret.NoKeyring{})
	e.secret("token", map[string]any{})
	mustSet(t, e.values(), "token", "", "s3cret")
	fi, err := os.Lstat(filepath.Join(e.dir, secret.KeyFile))
	if err != nil {
		t.Fatalf("no key file: %v", err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Errorf("key file mode %04o, want 0600", perm)
	}
	if place, _ := e.store.SecretKeyPlace(t.Context()); place != secret.PlaceFile {
		t.Errorf("the store records the key at %q, want file", place)
	}
	wantRead(t, e.values(), "token", "", "s3cret")
}

func TestAKeyFileOthersCanReadIsRefused(t *testing.T) {
	t.Parallel()
	e := newEnv(t, secret.NoKeyring{})
	e.secret("token", map[string]any{})
	mustSet(t, e.values(), "token", "", "s3cret")
	path := filepath.Join(e.dir, secret.KeyFile)
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := read(t, e.values(), "token", "")
	if ke, ok := errors.AsType[*secret.KeyError](err); !ok || !errors.Is(err, secret.ErrKeyFileMode) {
		t.Errorf("Read with a key file of mode 0644: %v, want a KeyError for its mode", err)
	} else if ke.Path != path {
		t.Errorf("KeyError names %s, want %s", ke.Path, path)
	}
	if _, _, err := secret.StatKeyFile(e.dir); !errors.Is(err, secret.ErrKeyFileMode) {
		t.Errorf("StatKeyFile: %v, want ErrKeyFileMode", err)
	}
}

func TestALostKeyIsAnErrorAndNoNewKeyIsMade(t *testing.T) {
	t.Parallel()
	t.Run("keyring", func(t *testing.T) {
		t.Parallel()
		kr := newKeyring()
		e := newEnv(t, kr)
		e.secret("token", map[string]any{})
		mustSet(t, e.values(), "token", "", "s3cret")
		kr.clear()
		v := e.values()
		if _, err := read(t, v, "token", ""); !isKeyError(err, secret.PlaceKeyring) {
			t.Errorf("Read without the key: %v, want a KeyError of the keyring", err)
		}
		if err := set(t, v, "token", "", "other"); !isKeyError(err, secret.PlaceKeyring) {
			t.Errorf("Set without the key: %v, want a KeyError of the keyring", err)
		}
		if kr.len() != 0 {
			t.Error("a new key was put in the keyring")
		}
		if _, found, _ := secret.StatKeyFile(e.dir); found {
			t.Error("a new key file was written")
		}
	})
	t.Run("file", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, secret.NoKeyring{})
		e.secret("token", map[string]any{})
		mustSet(t, e.values(), "token", "", "s3cret")
		if err := os.Rename(filepath.Join(e.dir, secret.KeyFile), filepath.Join(e.dir, "moved")); err != nil {
			t.Fatal(err)
		}
		v := e.values()
		_, err := read(t, v, "token", "")
		if !isKeyError(err, secret.PlaceFile) || !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Read without the key file: %v, want a KeyError of the missing file", err)
		}
		if err := set(t, v, "token", "", "other"); !isKeyError(err, secret.PlaceFile) {
			t.Errorf("Set without the key file: %v, want a KeyError of the file", err)
		}
		if _, found, _ := secret.StatKeyFile(e.dir); found {
			t.Error("a new key file was written")
		}
	})
	t.Run("damaged file", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, secret.NoKeyring{})
		e.secret("token", map[string]any{})
		mustSet(t, e.values(), "token", "", "s3cret")
		if err := os.WriteFile(filepath.Join(e.dir, secret.KeyFile), []byte("not a key\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := read(t, e.values(), "token", ""); !isKeyError(err, secret.PlaceFile) {
			t.Errorf("Read with a damaged key file: %v, want a KeyError of the file", err)
		}
	})
}

func isKeyError(err error, place string) bool {
	ke, ok := errors.AsType[*secret.KeyError](err)
	return ok && ke.Place == place && strings.Contains(err.Error(), "no new key is made")
}

func TestAKeyLeftInTheKeyringIsTaken(t *testing.T) {
	t.Parallel()
	kr := newKeyring()
	e := newEnv(t, kr)
	e.secret("token", map[string]any{})
	mustSet(t, e.values(), "token", "", "s3cret")
	// A store that was not told where its key went, as after a crash
	// between making the key and recording it, finds it again.
	other := newEnv(t, kr)
	key, _ := kr.Get(secret.KeyringService(e.store.ID()), "key")
	if err := kr.Set(secret.KeyringService(other.store.ID()), "key", key); err != nil {
		t.Fatal(err)
	}
	other.secret("token", map[string]any{})
	mustSet(t, other.values(), "token", "", "s3cret-2")
	got, _ := kr.Get(secret.KeyringService(other.store.ID()), "key")
	if got != key {
		t.Error("the key left in the keyring was replaced")
	}
}

func TestWritingAValueIsAuditedWithoutTheValue(t *testing.T) {
	t.Parallel()
	e := newEnv(t, newKeyring())
	e.secret("bot", map[string]any{"keys": []any{"token"}})
	const val = "audited-value-must-not-show"
	mustSet(t, e.values(), "bot", "token", val)
	var b bytes.Buffer
	if err := e.store.ExportAudit(t.Context(), &b, store.AuditFilter{}); err != nil {
		t.Fatalf("ExportAudit: %v", err)
	}
	out := b.String()
	if strings.Contains(out, val) {
		t.Errorf("the audit log holds the value: %s", out)
	}
	for _, want := range []string{`"principal":"agent:alice"`, `"surface":"cli"`, `"name":"bot"`, `"secretValue":{"key":"token"}`} {
		if !strings.Contains(out, want) {
			t.Errorf("audit entry %s lacks %s", out, want)
		}
	}
}

func TestAValuePrintsAndLogsRedacted(t *testing.T) {
	t.Parallel()
	const val = "hunter2-hunter2"
	v := secret.NewValue([]byte(val))
	var b bytes.Buffer
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%d"} {
		fmt.Fprintf(&b, verb+"\n", v)
	}
	fmt.Fprintln(&b, v, struct{ V secret.Value }{v})
	slog.New(slog.NewJSONHandler(&b, nil)).Info("value", "value", v)
	slog.New(slog.NewTextHandler(&b, nil)).Info("value", "value", v)
	if strings.Contains(b.String(), val) || strings.Contains(b.String(), fmt.Sprintf("%x", val)) {
		t.Errorf("the value shows: %s", b.String())
	}
	if !strings.Contains(b.String(), "[REDACTED]") {
		t.Errorf("no [REDACTED] in %s", b.String())
	}
}

func TestAKeyringThatCannotBeReadIsNeverWritten(t *testing.T) {
	t.Parallel()
	kr := newKeyring()
	kr.getErr = errors.New("the keychain is locked")
	e := newEnv(t, kr)
	e.secret("tg", map[string]any{})
	if err := e.values().Set(t.Context(), setRequest("tg", "", "v")); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if kr.sets != 0 {
		t.Errorf("the keyring was written %d times after it could not be read", kr.sets)
	}
	if _, err := os.Stat(filepath.Join(e.dir, secret.KeyFile)); err != nil {
		t.Errorf("the key is not in the key file: %v", err)
	}
}

func TestNoKeyIsMadeForValuesWhoseKeyIsUnknown(t *testing.T) {
	t.Parallel()
	e := newEnv(t, newKeyring())
	e.secret("tg", map[string]any{})
	rec, err := e.store.Get(t.Context(), object.Key{APIVersion: kinds.APIVersion, Kind: kinds.Secret, Name: "tg"})
	if err != nil {
		t.Fatal(err)
	}
	// Values the store holds without saying where their key is.
	err = e.store.Tx(t.Context(), func(tx *store.Tx) error {
		return tx.SetSealedSecretValue(t.Context(), rec.Object.Metadata.UID, "value", []byte("sealed elsewhere"), false)
	})
	if err != nil {
		t.Fatal(err)
	}
	err = e.values().Set(t.Context(), setRequest("tg", "", "v"))
	if _, ok := errors.AsType[*secret.KeyError](err); !ok || !strings.Contains(err.Error(), "no new key is made") {
		t.Errorf("Set = %v, want a KeyError that makes no new key", err)
	}
	if place, _ := e.store.SecretKeyPlace(t.Context()); place != "" {
		t.Errorf("the store records a key at %q", place)
	}
}

func TestTheAuditEntryOfAValueNamesTheNamespaceOfItsSecret(t *testing.T) {
	t.Parallel()
	e := newEnv(t, newKeyring())
	e.secret("tg", map[string]any{})
	// A request without a namespace is in the default one.
	mustSet(t, e.values(), "tg", "", "v")
	r := setRequest("tg", "", "w")
	r.Secret.Namespace = object.DefaultNamespace
	if err := e.values().Set(t.Context(), r); err != nil {
		t.Fatalf("Set: %v", err)
	}
	var b bytes.Buffer
	if err := e.store.ExportAudit(t.Context(), &b, store.AuditFilter{}); err != nil {
		t.Fatal(err)
	}
	var namespaces []string
	for line := range strings.Lines(b.String()) {
		var en store.AuditEntry
		if err := value.Unmarshal([]byte(line), &en); err != nil {
			t.Fatal(err)
		}
		namespaces = append(namespaces, en.Target.Namespace)
	}
	if !slices.Equal(namespaces, []string{object.DefaultNamespace, object.DefaultNamespace}) {
		t.Errorf("audit targets in namespaces %q, want both in %s", namespaces, object.DefaultNamespace)
	}
}

// A value too short to be masked inside other text is recorded as short,
// never its length, and only while its key is declared.
func TestShortValuesAreNamedWithoutTheirValue(t *testing.T) {
	t.Parallel()
	e := newEnv(t, newKeyring())
	v := e.values()
	e.secret("pin", map[string]any{})
	e.secret("bot", map[string]any{"keys": []any{"token", "chat"}})
	mustSet(t, v, "pin", "", "1234")
	mustSet(t, v, "bot", "token", "long-enough-token")
	mustSet(t, v, "bot", "chat", "ab")
	got, err := v.ShortValues(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"bot/chat", "pin/value"}; !slices.Equal(got, want) {
		t.Errorf("ShortValues = %v, want %v", got, want)
	}
	// Writing a longer value clears it; dropping a key from keys hides it.
	mustSet(t, v, "pin", "", "123456")
	err = e.store.Tx(t.Context(), func(tx *store.Tx) error {
		rec, err := tx.Get(t.Context(), secretKey("bot"))
		if err != nil {
			return err
		}
		rec.Object.Spec = map[string]any{"keys": []any{"token"}}
		_, err = tx.Update(t.Context(), rec, &store.Author{Principal: "user:alice", FieldManager: "up1x.yaml"})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := v.ShortValues(t.Context()); err != nil || len(got) != 0 {
		t.Errorf("ShortValues = %v, %v, want none", got, err)
	}
}

func TestASealerWritesAValueWithinATransaction(t *testing.T) {
	t.Parallel()
	e := newEnv(t, newKeyring())
	e.secret("web-token", map[string]any{})
	v := e.values()
	sealer, err := v.Sealer(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	err = e.store.Tx(t.Context(), func(tx *store.Tx) error {
		rec, err := tx.Get(t.Context(), object.Key{APIVersion: kinds.APIVersion, Kind: kinds.Secret, Namespace: object.DefaultNamespace, Name: "web-token"})
		if err != nil {
			return err
		}
		return sealer.Put(t.Context(), tx, rec.Object.Metadata.UID, kinds.DefaultSecretKey, secret.NewValue([]byte("abc")))
	})
	if err != nil {
		t.Fatal(err)
	}
	wantRead(t, e.values(), "web-token", "", "abc")
	short, err := v.ShortValues(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(short, []string{"web-token/value"}) {
		t.Errorf("short values = %v, want web-token/value", short)
	}
}
