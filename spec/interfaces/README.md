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
  as the base URL of an API. `auth`, optional: how the credential is sent
  and where it is kept, `{type, secret, key, name}`:
  - `type`: `bearer`, `basic`, `header`, `query` or `pathSegment`;
  - `secret` and `key`: the Secret and its key that hold the credential.
    For `basic` the key holds `user:password`;
  - `name`: the name of the header for `header`, and of the query
    parameter for `query`; required for those two, and absent for the
    others.

  An optional output that the map of a kind reads from a field the object
  lacks is left out; the outputs must fit the schema of the Interface.
- **Actions.** None: the kind may have its own.

## notify.up1x.dev/v1

An object of a kind that implements it sends messages, such as to a chat.

- **Outputs.** `ready`, required: whether the object can send a message
  now.
- **Action `send`.** It sends a message.
  - Inputs: `text`, required, the text; `level`, one of `info`, `warn`
    and `error`.
  - Traits: `effect: write`, `reversibility: irreversible`,
    `privilege: user`, `runsPrograms: false`.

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
    `idempotent: true`, `dryRun: true`, `privilege: user`,
    `runsPrograms: false`. An
    implementation is never lighter, and never writes: the Run that
    resolves a value is not judged by Policy.
- **Not for a Composition yet.** A kind whose `owner` is `compose` cannot
  implement it, and a Package with one is refused: the Runs below its
  `resolve` would keep the value in their outputs.

The kernel makes one Run of `resolve` for each key of a Secret it
resolves, as a child of the Run that needs the value
([`../runs.md`](../runs.md)).

## statestore.up1x.dev/v1

An object of a kind that implements it keeps the state of a tool that has
no place for it: blobs under keys, and locks of keys. The value of a blob
is text; a binary blob is written in base64 by its user.

- **Status.** The Interface requires no output.
- **Versions.** Each blob kept has a `version`, an opaque string that
  changes whenever the blob does. `put` and `delete` take an optional
  `ifVersion`: given, the blob kept under the key must have that version,
  or the Run fails with the reason `Conflict` and nothing is written;
  not given, the action writes whatever is kept.
- **Action `get`.** Inputs: `key`, required. Outputs: `found`, required,
  and `value` and `version`, required when `found` is true.
- **Action `put`.** Inputs: `key` and `value`, both required, and
  `ifVersion`. It keeps the blob in place of the one kept under the key.
  Output, required: `version`, that of the blob now kept.
- **Action `delete`.** Inputs: `key`, required, and `ifVersion`. It
  removes the blob.
- **Action `lock`.** Inputs: `key` and `holder`, both required, and
  `ttlSeconds`, how long the lock is held unless it is given back first.
  Outputs: `acquired`, required, whether the holder has the lock;
  `holder`, who has it; and `token`, required when `acquired` is true.
  Taking a lock the holder already has acquires it again, with a new
  token, so `lock` is not idempotent.
- **Fencing.** The `token` of a key grows each time a holder acquires its
  lock, and never goes back. A tool that the holder writes to through the
  lock may refuse a token lower than the highest it has seen.
- **Action `unlock`.** Inputs, all required: `key`, `holder`, and the
  `token` that `lock` gave. It gives back the lock that the holder has
  with that token.

The traits of `get` are `effect: read`, `reversibility: reversible`,
`idempotent: true`, `dryRun: true`, `privilege: user`, `runsPrograms: false`; those of `put` and
`delete` are `effect: write`, `reversibility: irreversible`,
`idempotent: true`, `privilege: user`, `runsPrograms: false`; those of `unlock` are the same,
with `reversibility: reversible`; those of `lock` are those of `unlock`
with `idempotent: false`.

The kernel checks the outputs of a Run against the outputs schema of the
action of the kind, not of the Interface: an implementation writes the
conditions on `found` and `acquired` in its own schema.
