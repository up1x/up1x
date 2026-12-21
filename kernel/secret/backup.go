package secret

import (
	"context"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"

	"golang.org/x/crypto/scrypt"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/value"
)

// The scrypt parameters with which a backup seals the key of a store. A
// sealed key names its version rather than its parameters, so a crafted
// backup cannot make a restore spend unbounded memory or time.
const (
	sealedKeyVersion = 1
	scryptN          = 1 << 15
	scryptR          = 8
	scryptP          = 1
)

// ErrPassphrase is the error of a passphrase that does not open the key
// in a backup.
var ErrPassphrase = errors.New("the passphrase does not open the key in the backup")

// sealedKey is the key of a store sealed with a passphrase, as a backup
// holds it.
type sealedKey struct {
	V      int    `json:"v"`
	Salt   []byte `json:"salt"`
	Sealed []byte `json:"sealed"`
}

// keyAAD binds a sealed key to the store it belongs to.
func keyAAD(storeID string) []byte { return []byte("up1x store key " + storeID) }

// SealKey returns the key of the store sealed with passphrase, as a
// backup with the key holds it. A store without a key gets one.
func (v *Values) SealKey(ctx context.Context, passphrase []byte) (string, error) {
	if len(passphrase) == 0 {
		return "", fmt.Errorf("the passphrase is empty: %w", store.ErrInvalid)
	}
	v.mu.Lock()
	key, err := v.loadKey(ctx)
	v.mu.Unlock()
	if err != nil {
		return "", err
	}
	defer clear(key)
	k := sealedKey{V: sealedKeyVersion, Salt: make([]byte, 16)}
	if _, err := rand.Read(k.Salt); err != nil {
		return "", err
	}
	aead, err := passphraseAEAD(passphrase, k)
	if err != nil {
		return "", err
	}
	if k.Sealed, err = seal(aead, keyAAD(v.opts.Store.ID()), key); err != nil {
		return "", err
	}
	b, err := json.Marshal(k)
	return string(b), err
}

// OpenKey returns the key that SealKey sealed for the store with the id
// storeID. A wrong passphrase fails with ErrPassphrase.
func OpenKey(sealed, storeID string, passphrase []byte) ([]byte, error) {
	var k sealedKey
	if err := json.Unmarshal([]byte(sealed), &k); err != nil {
		return nil, fmt.Errorf("read the key in the backup: %w", err)
	}
	if k.V != sealedKeyVersion || len(k.Salt) != 16 {
		return nil, fmt.Errorf("read the key in the backup: version %d is not one this up1x takes", k.V)
	}
	aead, err := passphraseAEAD(passphrase, k)
	if err != nil {
		return nil, err
	}
	key, err := open(aead, keyAAD(storeID), k.Sealed)
	if err != nil {
		return nil, ErrPassphrase
	}
	if len(key) != keySize {
		return nil, errors.New("read the key in the backup: it has the wrong size")
	}
	return key, nil
}

func passphraseAEAD(passphrase []byte, k sealedKey) (cipher.AEAD, error) {
	dk, err := scrypt.Key(passphrase, k.Salt, scryptN, scryptR, scryptP, keySize)
	if err != nil {
		return nil, fmt.Errorf("derive a key from the passphrase: %w", err)
	}
	defer clear(dk)
	return newAEAD(dk)
}

// InstallKey puts key, restored from a backup, where the store of opts
// keeps its key: in the keyring, or else in the key file. It records the
// place in the store.
func InstallKey(ctx context.Context, opts Options, key []byte) error {
	v := New(opts)
	keyringErr := v.opts.Keyring.Set(KeyringService(v.opts.Store.ID()), keyringAccount, encodeKey(key))
	place := PlaceKeyring
	if keyringErr != nil {
		if err := writeKeyFile(v.opts.Dir, key); err != nil {
			return fmt.Errorf("put the key of store %s: the keyring cannot hold it (%w), nor the key file: %w", v.opts.Store.ID(), keyringErr, err)
		}
		place = PlaceFile
	}
	if err := v.opts.Store.SetSecretKeyPlace(ctx, place); err != nil {
		if keyringErr == nil {
			// The entry is this restore's own; the store it belongs to goes.
			err = errors.Join(err, v.opts.Keyring.Delete(KeyringService(v.opts.Store.ID()), keyringAccount))
		}
		return err
	}
	return nil
}

// Missing returns, as <secret>/<key>, the keys of Secrets kept in the
// store that have no value, in the order of their Secrets.
func (v *Values) Missing(ctx context.Context) ([]string, error) {
	var out []string
	opts := store.ListOptions{APIVersion: kinds.APIVersion, Kind: kinds.Secret}
	for {
		page, err := v.opts.Store.List(ctx, opts)
		if err != nil {
			return nil, err
		}
		for _, rec := range page.Items {
			var spec kinds.SecretSpec
			if err := value.UnmarshalValue(rec.Object.Spec, &spec); err != nil || !spec.FromStore() {
				continue
			}
			for _, key := range spec.ValueKeys() {
				_, err := v.opts.Store.SealedSecretValue(ctx, rec.Object.Metadata.UID, key)
				if errors.Is(err, store.ErrNotFound) {
					out = append(out, rec.Object.Metadata.Name+"/"+key)
				} else if err != nil {
					return nil, err
				}
			}
		}
		if page.Continue == "" {
			return out, nil
		}
		opts.Continue = page.Continue
	}
}
