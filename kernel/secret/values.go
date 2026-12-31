package secret

import (
	"context"
	"crypto/cipher"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/value"
)

// Options configure Values.
type Options struct {
	Store *store.Store
	// Dir is the directory of the store, which holds the key file when the
	// keyring cannot hold the key.
	Dir string
	// Keyring is where the key is kept; nil means the keyring of the
	// system.
	Keyring Keyring
	Logger  *slog.Logger
}

// Values writes and opens the values of the Secrets of one store.
type Values struct {
	opts Options

	mu   sync.Mutex
	aead cipher.AEAD
}

// New returns the Values of the store of opts.
func New(opts Options) *Values {
	if opts.Keyring == nil {
		opts.Keyring = SystemKeyring()
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	return &Values{opts: opts}
}

// SetRequest asks to write a value of a Secret.
type SetRequest struct {
	// Secret names the Secret; an empty namespace is the default one.
	Secret object.Key
	// Key is the key of the Secret; empty means value, the one key of a
	// Secret that declares none.
	Key   string
	Value Value
	// Principal writes the value through Surface.
	Principal principal.Principal
	Surface   principal.Surface
}

// Set seals r.Value and stores it as the value of r.Key of r.Secret, and
// records in the audit log who wrote it, without the value.
func (v *Values) Set(ctx context.Context, r SetRequest) error {
	r.Secret.APIVersion, r.Secret.Kind = kinds.APIVersion, kinds.Secret
	if r.Secret.Namespace == "" {
		r.Secret.Namespace = object.DefaultNamespace
	}
	if r.Key == "" {
		r.Key = kinds.DefaultSecretKey
	}
	if r.Value.Len() == 0 {
		return fmt.Errorf("the value for Secret %s is empty: %w", r.Secret.Name, store.ErrInvalid)
	}
	// The request is checked before the key is read, so a refused one
	// never makes a key.
	rec, err := v.opts.Store.Get(ctx, r.Secret)
	if err != nil {
		return err
	}
	if err := checkWritable(rec, r.Key); err != nil {
		return err
	}
	aead, err := v.key(ctx)
	if err != nil {
		return err
	}
	return v.opts.Store.Tx(ctx, func(tx *store.Tx) error {
		rec, err := tx.Get(ctx, r.Secret)
		if err != nil {
			return err
		}
		if err := checkWritable(rec, r.Key); err != nil {
			return err
		}
		uid := rec.Object.Metadata.UID
		sealed, err := seal(aead, additionalData(uid, r.Key), r.Value.Bytes())
		if err != nil {
			return fmt.Errorf("seal the value of Secret %s: %w", r.Secret.Name, err)
		}
		short := utf8.RuneCount(r.Value.Bytes()) < MinMaskLength
		if err := tx.SetSealedSecretValue(ctx, uid, r.Key, sealed, short); err != nil {
			return err
		}
		_, err = tx.AppendAudit(ctx, store.AuditEntry{
			Principal: r.Principal.String(), Surface: string(r.Surface),
			Target:      store.AuditTarget{APIVersion: kinds.APIVersion, Kind: kinds.Secret, Namespace: r.Secret.Namespace, Name: r.Secret.Name},
			SecretValue: &store.AuditSecretValue{Key: r.Key},
		})
		return err
	})
}

// Read returns the value of key of the Secret named by secret. Only the
// kernel reads values; no client ever gets one.
//
// Only a key the Secret declares is read: a value kept for a key that was
// removed from its keys is never given back. A Secret without a value for
// key fails with ErrNoValue, a key it does not declare with
// ErrUndeclaredKey, and a declared key of a Secret whose value lives in a
// secret source with a *SourceError.
func (v *Values) Read(ctx context.Context, secret object.Key, key string) (Value, error) {
	secret.APIVersion, secret.Kind = kinds.APIVersion, kinds.Secret
	if secret.Namespace == "" {
		secret.Namespace = object.DefaultNamespace
	}
	if key == "" {
		key = kinds.DefaultSecretKey
	}
	rec, err := v.opts.Store.Get(ctx, secret)
	if err != nil {
		return Value{}, err
	}
	var spec kinds.SecretSpec
	if err := value.UnmarshalValue(rec.Object.Spec, &spec); err != nil {
		return Value{}, fmt.Errorf("read the spec of Secret %s: %w", secret.Name, err)
	}
	if keys := spec.ValueKeys(); !slices.Contains(keys, key) {
		return Value{}, fmt.Errorf("the Secret %s has no key %q; its keys are: %s: %w",
			secret.Name, key, strings.Join(keys, ", "), ErrUndeclaredKey)
	}
	if !spec.FromStore() {
		return Value{}, &SourceError{Secret: secret.Name, Key: key, Source: spec.Source.Ref}
	}
	uid := rec.Object.Metadata.UID
	sealed, err := v.opts.Store.SealedSecretValue(ctx, uid, key)
	if errors.Is(err, store.ErrNotFound) {
		return Value{}, fmt.Errorf("the Secret %s has no value for key %s yet; write one with up1x secret set: %w",
			secret.Name, key, ErrNoValue)
	}
	if err != nil {
		return Value{}, err
	}
	aead, err := v.key(ctx)
	if err != nil {
		return Value{}, err
	}
	b, err := open(aead, additionalData(uid, key), sealed)
	if err != nil {
		return Value{}, fmt.Errorf("open key %s of Secret %s: %w", key, secret.Name, err)
	}
	return Value{b: b}, nil
}

// ErrNoValue reports a Secret that has no value for a key yet.
var ErrNoValue = errors.New("the Secret has no value")

// ErrUndeclaredKey reports a key that a Secret does not declare.
var ErrUndeclaredKey = errors.New("the Secret does not declare the key")

// SourceError reports a key of a Secret whose value lives in a secret
// source, which the store does not keep: a child Run of the Run that needs
// it resolves it there.
type SourceError struct {
	Secret string
	Key    string
	// Source is the <kind>/<name> of the source.
	Source string
}

func (e *SourceError) Error() string {
	return fmt.Sprintf("the Secret %s takes its value from %s, not from the store", e.Secret, e.Source)
}

// key returns the cipher of the key of the store, reading or making the
// key the first time.
func (v *Values) key(ctx context.Context) (cipher.AEAD, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.aead != nil {
		return v.aead, nil
	}
	key, err := v.loadKey(ctx)
	if err != nil {
		return nil, err
	}
	aead, err := newAEAD(key)
	if err != nil {
		return nil, fmt.Errorf("use the key of store %s: %w", v.opts.Store.ID(), err)
	}
	v.aead = aead
	return aead, nil
}

// ErrKeptByKernel reports a Secret that the kernel keeps for a sensitive
// value of another object: only the kernel writes its value.
var ErrKeptByKernel = errors.New("the kernel keeps the value of this Secret")

// checkWritable checks that a value can be written for key of the Secret
// rec by a person: the kernel does not keep it, and checkKey holds.
func checkWritable(rec store.Record, key string) error {
	if rec.DeleteWith != "" {
		return fmt.Errorf("the Secret %s keeps a sensitive value of another object, which only the kernel writes: %w",
			rec.Object.Metadata.Name, ErrKeptByKernel)
	}
	return checkKey(rec.Object, key)
}

// checkKey checks that a value can be written for key of the Secret obj:
// the store keeps its values, and key is one of its keys.
func checkKey(obj object.Object, key string) error {
	var spec kinds.SecretSpec
	if err := value.UnmarshalValue(obj.Spec, &spec); err != nil {
		return fmt.Errorf("read the spec of Secret %s: %w", obj.Metadata.Name, err)
	}
	if !spec.FromStore() {
		return fmt.Errorf("the Secret %s reads its value from %s, so no value can be written to it: %w",
			obj.Metadata.Name, spec.Source.Ref, store.ErrInvalid)
	}
	keys := spec.ValueKeys()
	if !slices.Contains(keys, key) {
		return fmt.Errorf("the Secret %s has no key %q; its keys are: %s: %w",
			obj.Metadata.Name, key, strings.Join(keys, ", "), store.ErrInvalid)
	}
	return nil
}

// ShortValues returns the values of Secrets that are shorter than
// MinMaskLength characters, which are masked only where a whole string is
// that value, as <secret>/<key>, prefixed with <namespace>/ outside the
// default namespace. Only keys the Secrets declare count. No value or
// length is read.
func (v *Values) ShortValues(ctx context.Context) ([]string, error) {
	rows, err := v.opts.Store.ShortSecretValues(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, r := range rows {
		rec, err := v.opts.Store.Get(ctx, object.Key{APIVersion: kinds.APIVersion, Kind: kinds.Secret, Namespace: r.Namespace, Name: r.Secret})
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		var spec kinds.SecretSpec
		if value.UnmarshalValue(rec.Object.Spec, &spec) != nil || !slices.Contains(spec.ValueKeys(), r.Key) {
			continue
		}
		name := r.Secret + "/" + r.Key
		if r.Namespace != object.DefaultNamespace {
			name = r.Namespace + "/" + name
		}
		out = append(out, name)
	}
	return out, nil
}

// Sealer writes and reads values of the Secrets that the kernel keeps itself, within
// a transaction of the store, with the key of the store read beforehand.
type Sealer struct {
	aead cipher.AEAD
}

// Sealer returns a Sealer, reading or making the key of the store the
// first time. Call it outside a transaction: making the key writes to the
// store.
func (v *Values) Sealer(ctx context.Context) (*Sealer, error) {
	aead, err := v.key(ctx)
	if err != nil {
		return nil, err
	}
	return &Sealer{aead: aead}, nil
}

// Open returns, within tx, the value of key of the Secret with the UID uid, one that the kernel
// keeps itself.
func (s *Sealer) Open(ctx context.Context, tx *store.Tx, uid, key string) (Value, error) {
	sealed, err := tx.SealedSecretValue(ctx, uid, key)
	if err != nil {
		return Value{}, err
	}
	b, err := open(s.aead, additionalData(uid, key), sealed)
	if err != nil {
		return Value{}, fmt.Errorf("open key %s of secret %s: %w", key, uid, err)
	}
	return Value{b: b}, nil
}

// Put seals value and writes it within tx as the value of key of the
// Secret with the UID uid, replacing the one there.
func (s *Sealer) Put(ctx context.Context, tx *store.Tx, uid, key string, value Value) error {
	sealed, err := seal(s.aead, additionalData(uid, key), value.Bytes())
	if err != nil {
		return fmt.Errorf("seal a value of secret %s: %w", uid, err)
	}
	return tx.SetSealedSecretValue(ctx, uid, key, sealed, utf8.RuneCount(value.Bytes()) < MinMaskLength)
}
