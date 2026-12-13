//go:build nokeyring

package secret

// SystemKeyring returns NoKeyring: this up1x was built with the nokeyring
// tag, so the key of a store is always in its key file.
func SystemKeyring() Keyring { return NoKeyring{} }
