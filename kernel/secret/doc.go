// Package secret holds the key of a store and the values of its Secrets.
//
// The key is made the first time a value is written. It is kept in the
// keyring of the system or, where there is none, in a file next to the
// store that only the user can read; never in the store itself. Each value
// is sealed with AES-256-GCM, bound to its Secret and key name, so a
// sealed value moved to another row does not open. A key that cannot be
// read is an error: a new key is never made in its place, since that
// would leave every value written before it unreadable.
//
// Values are only written through this package and read by the kernel; no
// client ever gets one back.
package secret
