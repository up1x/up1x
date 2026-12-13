package secret

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"fmt"
)

// keySize is the size of the key of a store: AES-256.
const keySize = 32

// sealVersion is the first byte of a sealed value: AES-256-GCM with a
// random 12 byte nonce, which follows it, then the ciphertext and its tag.
const sealVersion byte = 1

// errOpen is the error of a sealed value that does not open: the wrong
// key, the wrong Secret or key name, or a damaged value.
var errOpen = errors.New("the value does not open with the key of this store")

// newAEAD returns AES-256-GCM with key.
func newAEAD(key []byte) (cipher.AEAD, error) {
	if len(key) != keySize {
		return nil, fmt.Errorf("the key is %d bytes, want %d", len(key), keySize)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// additionalData binds a sealed value to the UID of its Secret and the
// name of its key. A UID has a fixed length, and a zero byte separates the
// two anyway.
func additionalData(uid, key string) []byte {
	return []byte(uid + "\x00" + key)
}

// seal encrypts value for key of the Secret with the UID uid.
func seal(aead cipher.AEAD, uid, key string, value []byte) ([]byte, error) {
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, fmt.Errorf("make a nonce: %w", err)
	}
	out := make([]byte, 0, 1+len(nonce)+len(value)+aead.Overhead())
	out = append(append(out, sealVersion), nonce...)
	return aead.Seal(out, nonce, value, additionalData(uid, key)), nil
}

// open decrypts sealed, the value of key of the Secret with the UID uid.
func open(aead cipher.AEAD, uid, key string, sealed []byte) ([]byte, error) {
	n := aead.NonceSize()
	if len(sealed) < 1+n+aead.Overhead() || sealed[0] != sealVersion {
		return nil, errOpen
	}
	value, err := aead.Open(nil, sealed[1:1+n], sealed[1+n:], additionalData(uid, key))
	if err != nil {
		return nil, errOpen
	}
	return value, nil
}
