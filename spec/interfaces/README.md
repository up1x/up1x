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
| [`secretsource.yaml`](secretsource.yaml) | `secretsource.up1x.dev/v1` | `SecretSource`, plural `secretsources` |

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
