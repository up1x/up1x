# Interfaces of the kernel

The kernel brings these Interfaces to every Project, like the kernel
kinds: a workspace without Packages has them, and no Package declares
them. Each file here holds the abstract Definition of one Interface, as
data. The kernel embeds the files, checks each Definition as it checks
the Definitions of Packages ([`../package.md`](../package.md)), and adds
the Interface to the catalog with the origin `Kernel`. Kinds of Packages
implement them with `implements`, and slots refer to them, as to any
Interface.

`up1x.lock` records each of them under `interfaces`, with the digest of
the spec of its Definition ([`../lock.md`](../lock.md)), so that a new
up1x that changes a contract changes the lock.

| File | Interface | Kind |
| --- | --- | --- |
| [`connection.yaml`](connection.yaml) | `connection.up1x.dev/v1` | `Connection`, plural `connections` |
| [`notify.yaml`](notify.yaml) | `notify.up1x.dev/v1` | `Notifier`, plural `notifiers` |
| [`secretsource.yaml`](secretsource.yaml) | `secretsource.up1x.dev/v1` | `SecretSource`, plural `secretsources` |
| [`statestore.yaml`](statestore.yaml) | `statestore.up1x.dev/v1` | `StateStore`, plural `statestores` |

## connection.up1x.dev/v1

An object of a kind that implements it is a way to reach a service, such
as a web API. An object whose slot refers to a Connection may resolve the
Secrets that the spec of that Connection refers to, one step and no
further ([`../secrets.md`](../secrets.md)).

- **Outputs.** `endpoint`, required: where the service is reached, such
  as the base URL of an API. `auth`, optional: `{secret, key}`, the key of
  a Secret that holds the credential. How the credential is sent is up to
  the kind.
- **Actions.** None: the kind may have its own.

## notify.up1x.dev/v1

An object of a kind that implements it sends messages, such as to a chat.

- **Outputs.** `ready`, required: whether the object can send a message
  now.
- **Action `send`.** It sends a message.
  - Inputs: `text`, required, the text; `level`, one of `info`, `warn`
    and `error`.
  - Traits: `effect: write`, `reversibility: irreversible`,
    `privilege: user`.

## secretsource.up1x.dev/v1

An object of a kind that implements it keeps the values of Secrets
elsewhere, such as in a password manager. A Secret whose `source` is
`{ref: <kind>/<name>}` names such an object, and its values are resolved
there ([`../secrets.md`](../secrets.md)).

- **Status.** The Interface requires no output. An object is ready to
  resolve once its condition `Ready` is `True`.
- **Action `resolve`.** It gives the value of a key of a Secret.
  - Inputs, both required: `secret`, the name of the Secret, and `key`,
    the key.
  - Output, required: `value`, the value as text.
  - Traits: `effect: read`, `reversibility: reversible`,
    `idempotent: true`, `dryRun: true`, `privilege: user`. An
    implementation is never lighter, and never writes: the Run that
    resolves a value is not judged by Policy.

The kernel makes one Run of `resolve` for each key of a Secret it
resolves, as a child of the Run that needs the value
([`../runs.md`](../runs.md)).

## statestore.up1x.dev/v1

An object of a kind that implements it keeps the state of a tool that has
no place for it: blobs under keys, and locks of keys. The value of a blob
is text; a binary blob is written in base64 by its user.

- **Status.** The Interface requires no output. An object is ready once
  its condition `Ready` is `True`.
- **Action `get`.** Inputs: `key`, required. Outputs: `found`, required,
  and `value`, when a blob is kept under the key. Traits: `effect: read`,
  `reversibility: reversible`, `idempotent: true`, `dryRun: true`,
  `privilege: user`.
- **Action `put`.** Inputs: `key` and `value`, both required. It keeps
  the blob in place of the one kept under the key.
- **Action `delete`.** Inputs: `key`, required. It removes the blob.
- **Action `lock`.** Inputs: `key` and `holder`, both required, and
  `ttlSeconds`, how long the lock is held unless it is given back first.
  Outputs: `acquired`, required, whether the holder has the lock, and
  `holder`, who has it. Taking a lock the holder already has acquires it
  again.
- **Action `unlock`.** Inputs: `key` and `holder`, both required. It
  gives back the lock that the holder has.

The traits of `put` and `delete` are `effect: write`,
`reversibility: irreversible`, `idempotent: true`, `privilege: user`;
those of `lock` and `unlock` are the same, with
`reversibility: reversible`.
