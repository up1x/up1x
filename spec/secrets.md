# Secrets

A Secret ([`kinds.md`](kinds.md)) declares where its value lives. With
`source: store`, the default, the kernel keeps its values in the store,
encrypted with the key of the store. A Secret whose source is
`{ref: <kind>/<name>}` takes no value.

## Keys

A Secret without `keys` has exactly one key, `value`. A Secret with
`keys` has those keys and no other. Writing a key the Secret does not
have is refused, and the message names the keys it has; so a Secret with
`keys: [token]` refuses a value without a key.

## Writing a value

A value is written with `api/setSecretValue` ([`api.md`](api.md)) or
`up1x secret set` ([`cli.md`](cli.md)), and only written: no method
gives a value back. `api/get`, `api/list`, `api/watch`, the audit log and
the logs of the kernel never hold one, and `api/get` of the subresource
`value` is refused. A value is UTF-8 text of at least one byte. Writing
a key again replaces its value.

Each write adds an entry to the audit log ([`store.md`](store.md)): who
wrote it, through what, the Secret and the key, without the value. An
agent may write values; the entry names the agent.

Values go with their Secret: deleting the Secret deletes them.

## Encryption

Each value is encrypted with AES-256-GCM under the key of the store, with
a random 96 bit nonce and, as additional data, the UID of the Secret, a
zero byte, and the name of the key. A value moved to another Secret or
another key does not open. The store keeps, per Secret and key:

| Byte | Holds |
| --- | --- |
| 0 | `1`, the version of this form |
| 1-12 | the nonce |
| 13- | the ciphertext and its 16 byte tag |

## The key of the store

The key is 32 random bytes, made the first time a value is written to the
store. It is never written to the store, a log or the audit log. Its text
form is the bytes in standard base64.

It goes to the keyring of the system (the Keychain on macOS, the Secret
Service on Linux, the Credential Manager on Windows) as the item:

| Field | Value |
| --- | --- |
| service | `up1x.dev/store/<store id>` |
| account | `key` |
| secret | the key in its text form |

When the keyring cannot hold it, for example on Linux without a Secret
Service or in CI, it goes to the file `key` in the folder of the store
instead ([`workspace.md`](workspace.md)), created with mode `0600`,
holding its text form and a line end. The kernel logs a warning, and
`up1x doctor` warns as long as the file is there. An up1x built with the
Go build tag `nokeyring` never uses the keyring.

The store records where the key went, `keyring` or `file`, and the
kernel reads it from there only. A key already in the keyring item or the
key file of the store when the first key would be made, left there by an
earlier run, is taken instead of a new one. A keyring that fails to read
for another reason than holding no such item, such as a locked keychain
or a Secret Service that does not answer, is never written: the new key
goes to the key file, so a key that may be in the keyring is never
overwritten. No key is made for a store that already holds values but
does not record where their key is; that fails with
`SecretKeyUnavailable`.

A key file that is not a regular file, or whose mode lets the group or
others read or write it, is refused. A key that cannot be read, from a
missing keyring item, a missing or refused key file, or text that is not
32 bytes in base64, fails the call that needs it with `-32603`, reason
`SecretKeyUnavailable`, naming where the key should be. A new key is
never made in its place: it would leave every value written before
unreadable.
