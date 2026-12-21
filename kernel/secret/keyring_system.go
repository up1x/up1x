//go:build !nokeyring

package secret

import (
	"errors"
	"fmt"

	"github.com/zalando/go-keyring"
)

// SystemKeyring returns the keyring of the system: the Keychain on macOS,
// the Secret Service on Linux and other Unix systems, and the Credential
// Manager on Windows. Built with the nokeyring tag, it is NoKeyring.
func SystemKeyring() Keyring { return systemKeyring{} }

type systemKeyring struct{}

func (systemKeyring) Get(service, account string) (string, error) {
	s, err := keyring.Get(service, account)
	if errors.Is(err, keyring.ErrNotFound) {
		return "", ErrNotInKeyring
	}
	if errors.Is(err, keyring.ErrUnsupportedPlatform) {
		return "", ErrNoKeyring
	}
	if err != nil {
		return "", fmt.Errorf("read the keyring: %w", err)
	}
	return s, nil
}

func (systemKeyring) Set(service, account, secret string) error {
	if err := keyring.Set(service, account, secret); err != nil {
		return fmt.Errorf("write the keyring: %w", err)
	}
	return nil
}

func (systemKeyring) Delete(service, account string) error {
	err := keyring.Delete(service, account)
	if err != nil && !errors.Is(err, keyring.ErrNotFound) {
		return fmt.Errorf("write the keyring: %w", err)
	}
	return nil
}
