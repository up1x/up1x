package secret

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Keyring keeps secrets of the user, such as the keyring of the system.
type Keyring interface {
	// Get returns the secret of the item named by service and account, or
	// an error wrapping ErrNotInKeyring when there is no such item.
	Get(service, account string) (string, error)
	// Set writes secret as the item named by service and account.
	Set(service, account, secret string) error
	// Delete removes the item named by service and account. It returns nil
	// when there is no such item.
	Delete(service, account string) error
}

var (
	// ErrNotInKeyring is the error of a Keyring that holds no such item.
	ErrNotInKeyring = errors.New("no such item in the keyring")
	// ErrNoKeyring is the error of a Keyring that cannot be used here.
	ErrNoKeyring = errors.New("no keyring can be used")
)

// NoKeyring is a Keyring that cannot be used: the key of a store goes to
// its key file.
type NoKeyring struct{}

// Get fails with ErrNoKeyring.
func (NoKeyring) Get(string, string) (string, error) { return "", ErrNoKeyring }

// Set fails with ErrNoKeyring.
func (NoKeyring) Set(string, string, string) error { return ErrNoKeyring }

// Delete fails with ErrNoKeyring.
func (NoKeyring) Delete(string, string) error { return ErrNoKeyring }

// Places of the key of a store.
const (
	// PlaceKeyring is the keyring of the system.
	PlaceKeyring = "keyring"
	// PlaceFile is the key file in the directory of the store.
	PlaceFile = "file"
)

// KeyFile is the name of the file, in the directory of a store, that holds
// its key when the keyring of the system cannot.
const KeyFile = "key"

// keyringAccount is the account of the keyring item of the key of a store.
const keyringAccount = "key"

// KeyringService returns the service of the keyring item that holds the
// key of the store with the id storeID.
func KeyringService(storeID string) string { return "up1x.dev/store/" + storeID }

// ForgetKey removes the key of the store with the id storeID from kr, where it need
// not be. Nil is the keyring of the system.
func ForgetKey(kr Keyring, storeID string) error {
	if kr == nil {
		kr = SystemKeyring()
	}
	return kr.Delete(KeyringService(storeID), keyringAccount)
}

// KeyError is the error of a key of a store that cannot be read. Values of
// Secrets cannot be written or opened without it, and no new key is made
// in its place.
type KeyError struct {
	// Store is the id of the store.
	Store string
	// Place is where the key was put: PlaceKeyring or PlaceFile.
	Place string
	// Path is the key file, for PlaceFile.
	Path string
	Err  error
}

func (e *KeyError) Error() string {
	where := "keyring item " + KeyringService(e.Store)
	switch e.Place {
	case PlaceFile:
		where = "key file " + e.Path
	case "":
		where = "keyring or the key file"
	}
	return fmt.Sprintf("the key of store %s cannot be read from the %s: %v; values of Secrets cannot be opened without it, and no new key is made in its place",
		e.Store, where, e.Err)
}

func (e *KeyError) Unwrap() error { return e.Err }

// ErrKeyFileMode is the error of a key file that someone other than the
// user may read or write, or that is not a regular file.
var ErrKeyFileMode = errors.New("the key file must be a regular file with mode 0600")

// StatKeyFile reports whether the directory dir of a store holds a key
// file, and returns an error wrapping ErrKeyFileMode when that file is not
// a regular file that only the user can read and write.
func StatKeyFile(dir string) (path string, found bool, err error) {
	path = filepath.Join(dir, KeyFile)
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return path, false, nil
	}
	if err != nil {
		return path, false, err
	}
	if !fi.Mode().IsRegular() {
		return path, true, fmt.Errorf("%s is not a regular file: %w", path, ErrKeyFileMode)
	}
	if perm := fi.Mode().Perm(); perm&0o077 != 0 {
		return path, true, fmt.Errorf("%s has mode %04o: %w", path, perm, ErrKeyFileMode)
	}
	return path, true, nil
}

// encodeKey returns the text form of key, as the keyring and the key file
// hold it.
func encodeKey(key []byte) string { return base64.StdEncoding.EncodeToString(key) }

// decodeKey returns the key whose text form is s.
func decodeKey(s string) ([]byte, error) {
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(s))
	if err != nil || len(key) != keySize {
		return nil, fmt.Errorf("it is not %d bytes in base64", keySize)
	}
	return key, nil
}

// loadKey returns the key of the store, making it when the store has none.
func (v *Values) loadKey(ctx context.Context) ([]byte, error) {
	place, err := v.opts.Store.SecretKeyPlace(ctx)
	if err != nil {
		return nil, err
	}
	switch place {
	case "":
		return v.makeKey(ctx)
	case PlaceKeyring:
		return v.keyFromKeyring()
	case PlaceFile:
		return v.keyFromFile()
	}
	return nil, &KeyError{Store: v.opts.Store.ID(), Place: place, Err: fmt.Errorf("the store says it is at %q, which this up1x does not know", place)}
}

func (v *Values) keyFromKeyring() ([]byte, error) {
	s, err := v.opts.Keyring.Get(KeyringService(v.opts.Store.ID()), keyringAccount)
	if err != nil {
		return nil, &KeyError{Store: v.opts.Store.ID(), Place: PlaceKeyring, Err: err}
	}
	key, err := decodeKey(s)
	if err != nil {
		return nil, &KeyError{Store: v.opts.Store.ID(), Place: PlaceKeyring, Err: err}
	}
	return key, nil
}

func (v *Values) keyFromFile() ([]byte, error) {
	path, found, err := StatKeyFile(v.opts.Dir)
	if err == nil && !found {
		err = fs.ErrNotExist
	}
	if err != nil {
		return nil, &KeyError{Store: v.opts.Store.ID(), Place: PlaceFile, Path: path, Err: err}
	}
	data, err := os.ReadFile(path) //nolint:gosec // the path is the key file of the store
	if err != nil {
		return nil, &KeyError{Store: v.opts.Store.ID(), Place: PlaceFile, Path: path, Err: err}
	}
	key, err := decodeKey(string(data))
	if err != nil {
		return nil, &KeyError{Store: v.opts.Store.ID(), Place: PlaceFile, Path: path, Err: err}
	}
	return key, nil
}

// makeKey makes the key of a store that has none and records where it was
// put. A key already in the keyring or the key file of this store, left
// there when the store was not told, is taken instead.
func (v *Values) makeKey(ctx context.Context) ([]byte, error) {
	id := v.opts.Store.ID()
	left, err := v.leftKey()
	if err != nil {
		return nil, err
	}
	key, place := left.key, left.place
	if key == nil {
		// Values sealed with a key the store lost track of cannot be
		// opened with a new one, so none is made.
		has, err := v.opts.Store.HasSecretValues(ctx)
		if err != nil {
			return nil, fmt.Errorf("make the key of store %s: %w", id, err)
		}
		if has {
			return nil, &KeyError{Store: id, Err: errors.New("the store holds values of Secrets but does not say where their key is")}
		}
		if key, place, err = v.newKey(ctx, left.keyringErr); err != nil {
			return nil, fmt.Errorf("make the key of store %s: %w", id, err)
		}
	}
	if err := v.opts.Store.SetSecretKeyPlace(ctx, place); err != nil {
		return nil, fmt.Errorf("make the key of store %s: %w", id, err)
	}
	return key, nil
}

// newKey makes a new key and puts it in the keyring or, when the keyring
// cannot hold it, in the key file. keyringErr is why the keyring could not
// be read, if it could not: then the keyring is not written, so a key
// that may be in it is never overwritten.
func (v *Values) newKey(ctx context.Context, keyringErr error) ([]byte, string, error) {
	key := make([]byte, keySize)
	if _, err := rand.Read(key); err != nil {
		return nil, "", err
	}
	if keyringErr == nil {
		keyringErr = v.opts.Keyring.Set(KeyringService(v.opts.Store.ID()), keyringAccount, encodeKey(key))
		if keyringErr == nil {
			return key, PlaceKeyring, nil
		}
	}
	if err := writeKeyFile(v.opts.Dir, key); err != nil {
		return nil, "", fmt.Errorf("the keyring cannot hold it (%w), nor the key file: %w", keyringErr, err)
	}
	v.opts.Logger.WarnContext(ctx, "the keyring cannot hold the key of the store; it is in the key file",
		"path", filepath.Join(v.opts.Dir, KeyFile), "error", keyringErr)
	return key, PlaceFile, nil
}

// leftover is what leftKey finds.
type leftover struct {
	// key is a key of this store already in place, or nil, and place
	// where it is.
	key   []byte
	place string
	// keyringErr is why the keyring could not be read, other than that it
	// holds no such item.
	keyringErr error
}

// leftKey returns a key of this store that is already in the keyring or
// the key file, and where it is.
//
// A keyring that fails for another reason than holding no such item, such
// as a locked keychain or a Secret Service that does not answer, may still
// hold a key, so it is never written afterwards: keyringErr says why.
func (v *Values) leftKey() (leftover, error) {
	var left leftover
	_, err := v.opts.Keyring.Get(KeyringService(v.opts.Store.ID()), keyringAccount)
	switch {
	case err == nil:
		key, err := v.keyFromKeyring()
		return leftover{key: key, place: PlaceKeyring}, err
	case errors.Is(err, ErrNotInKeyring):
	default:
		left.keyringErr = err
	}
	_, found, err := StatKeyFile(v.opts.Dir)
	if err != nil || found {
		key, err := v.keyFromFile()
		return leftover{key: key, place: PlaceFile}, err
	}
	return left, nil
}

// writeKeyFile writes key to a new key file in dir that only the user can
// read and write.
func writeKeyFile(dir string, key []byte) (err error) {
	path := filepath.Join(dir, KeyFile)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // the path is the key file of the store
	if err != nil {
		return err
	}
	defer func() {
		if cerr := f.Close(); cerr != nil && err == nil {
			err = cerr
		}
		if err != nil {
			_ = os.Remove(path)
		}
	}()
	if _, err := f.WriteString(encodeKey(key) + "\n"); err != nil {
		return err
	}
	return f.Sync()
}
