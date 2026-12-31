# Secrets

A Secret ([`kinds.md`](kinds.md)) declares where its value lives. With
`source: store`, the default, the kernel keeps its values in the store,
encrypted with the key of the store. A Secret whose source is
`{ref: <kind>/<name>}` takes no value: an object of a kind that
implements `secretsource.up1x.dev/v1` ([`interfaces/`](interfaces/))
keeps them, and the kernel resolves them there. That is a kind of a plugin: a
Composition cannot implement the Interface yet.

## Keys

A Secret without `keys` has exactly one key, `value`. A Secret with
`keys` has those keys and no other. Writing a key the Secret does not
have is refused, and the message names the keys it has; so a Secret with
`keys: [token]` refuses a value without a key. A key has at most 253
characters.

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

## Resolving a value

Only the plugin of a Run gets a value, when it has the permission
`secret:resolve`, with the call `secret/resolve`, and only of
a key that the target of the Run or an object it refers to directly
refers to ([`protocol/README.md`](protocol/README.md)), or that a step got from the
Run that made it ([below](#secrets-of-steps)). On a server it is given
only when someone who may use the Secret applied the object that refers to it
([`rbac.md`](rbac.md#the-secrets-granted-to-an-object)). Each call, given
or refused, is recorded in the audit log without the value, but for one that the missing
permission refuses, which is not recorded. As a refused call
may name anything, the Secret and the key that it names are masked there
([below](#masking)), and one that names no Secret or key there can be is
recorded without them.

The value reaches the plugin in the answer to that call, never in its arguments or
its environment. A plugin may put it into the environment of the program that an
object asks it to run, as `secrets` of a `Command` and of a `Service` do
([`plugins.md`](official/runtime.md#service)). The log of a Run masks it. What the program of a
`Service` writes later is no log of a Run, and nothing masks it there.

The key that the requests for a webhook are signed with is read by the kernel
alone ([`server.md`](server.md#webhooks)), under the same rights, and only when
the store keeps it: a secret source resolves within a Run, and there is none.

A key of a Secret whose value a secret source keeps is resolved, once the
Secret declares it, by a child Run of the action `resolve` of the
Interface on the source, which inherits the decision about the Run that
needs the value and is never judged again ([`runs.md`](runs.md)). The
value goes only to the plugin that asked for it, and is never stored:
neither in the outputs, the log or the status of the child, nor in the
audit log.

A Run that raises its privileges resolves the password of its privilege
with `secret/resolve` and `privilege: true` instead of a reference: the
kernel gives the answer to its Input, the cache, or the Secret the object
of its place refers to in a field marked `x-up1x-privilege-secret`
([`runs.md`](runs.md#privilege)). That field is resolved by reference only
by such a Run whose place is that object; any other Run is refused with
`PrivilegeSecret`. The answer to an Input with `purpose: privilege` is
never a Secret: it lives only in the memory of the kernel.

A plugin also resolves the temporary Secrets of its own Run: those of its
sensitive inputs and of the answers to its `secret` Inputs
([`runs.md`](runs.md)).

### Secrets of steps

The target of a [step](package.md#steps) is often an object that refers to no Secret, such as
`host/local`. So a step passes on a reference `{secret, key}` in an input that the action of its
target marks `x-up1x-sensitive`, and its Run resolves that reference when one of these holds:

- The effective spec of the object whose action has the step refers to it. A step of `finally`
  goes by the spec that was judged, as its expressions do ([`runs.md`](runs.md#finally)).
- It names the temporary Secret of a sensitive input of the Run of that action.
- A step before it, of the same Run of that action, succeeded and gave the reference in an output that its
  action marks `x-up1x-sensitive`. A retry that reuses that step counts as the same Run. So one step
  logs in, and the next ones, those of `finally` too, use the token.
- That Run is a step itself, which got the reference in such an input under these same rules.

Any other reference is refused with `SecretNotReferenced`: one that the kind writes itself, one
that the caller gives as an input, the temporary Secret of another Run, the Secret that the kernel
keeps for what a step of another Run gave, and one that an output without the mark holds, such as `value` of
`exec` of a Host, as a program could then ask for any Secret by printing its name. A field marked
`x-up1x-privilege-secret` passes nothing on. On a server the Secret is one granted to the object
that refers to it, as that object is when the step asks: `finally` gets none that its object does
not refer to any more. What a step before it made, which the kernel keeps for the target of that step, takes no
grant. When that target gave a reference of its own spec instead, the Secret is one granted to that target.

A step that gives such a reference to an input without the mark, also inside a list or an object,
fails with `InvalidInputs`, before the first step where that is known then. A value that is no
reference, such as one that an earlier step gave, is kept in a temporary Secret of the Run of the
step.

The temporary Secrets of a Run last until that Run is final, so `finally` still gets what was
typed, also after a cancel and when another kernel goes on with the Run.

## Secrets the kernel keeps

The kernel keeps sensitive values in Secrets of its own, written by the
field manager `kernel` (which `api/apply` refuses), with one key `value`.
Such a Secret refers to the object it goes with in
`metadata.ownerReferences`, records in the annotation `up1x.dev/field` the
JSON Pointer of the field that refers to it, and is deleted with that
object, whatever deletes it. Its value is masked from then on in the Run
that gave it. Only the kernel writes its value: `api/setSecretValue` and
`up1x secret set` are refused with `-32010`, reason `SecretKeptByKernel`.

- **Sensitive outputs.** An output that the schema of an action, or of
  `status.outputs` of a kind, marks `x-up1x-sensitive` and that a plugin
  gives as a literal (in the outputs of `action/invoke`, or in
  `object/status`) is kept in the Secret `<kind>-<name>-<field>` of the
  object: the kind in lower case, the name of the object, and the tokens
  of the JSON Pointer of the output within the outputs joined by `-`. The
  output then holds the reference `{secret, key: value}`, whatever type
  the schema gives it, and later writes replace the value. A plugin may
  give a reference for the output instead, but only to that Secret, once it
  is there, or to
  a key of a Secret that the effective spec of the object refers to (not
  through a field marked `x-up1x-privilege-secret`); any other reference
  is refused as `InvalidOutput`, so that nothing that renders from the
  output resolves a Secret nobody gave it. Null and the empty string stay
  as they are. A literal that is not a string is kept
  as its canonical JSON (RFC 8785). When a Secret of that name exists
  that the kernel does not keep for the same output of the same object,
  such as one of the user, the name is cut as one that is too long (below)
  and ends in the hash of the UID of the object followed by the JSON
  Pointer of the output. It stays in that Secret from then on, also when
  the other one is gone. So whoever reads the output takes the name from
  its reference, and never makes it up. When something else has that name
  as well, the outputs are refused (`SecretNameTaken`, a Run fails with
  `InvalidOutput`), and none of them is kept.
- **Sensitive outputs of steps.** An output of an action with [steps](package.md#steps) is
  sensitive when its expression gives a field that refers to a Secret, such as
  `${steps.x.outputs.token}`, `${inputs.password}` or `${self.spec.password}`, also behind a
  condition or a default, or when `schema.status` marks an output of the converge
  `x-up1x-sensitive`. The value is kept as above, for the object that has the action: the Secret
  of the target of a step changes with the next Run there, and that of an input goes with its Run.
  A reference that the effective spec of the object holds stays as it is. A reference to a Secret that the
  kernel keeps for something else, which a program wrote into an output that only the status marks, fails the Run. A reference to a Secret
  in an output that is not marked, as in a list, fails the Run.
- **Sensitive inputs** are each kept in a temporary Secret of their own,
  `<run>-input-<field>-<hash>`: `<run>-input-<field>` is cut as a name that is
  too long (below), and the hash is that of the JSON Pointer of the input, as
  the names of two inputs may join to the same. The reference in the spec of
  the Run gives the name. The answer to a `secret` Input is kept in the
  temporary Secret named after the Input. A temporary Secret also carries
  the label `up1x.dev/run` with the name of its Run, and goes once the Run
  is final, however it ends.

A name that is not a valid object name, or is longer than 63 characters,
is shortened, the same way each time: in lower case, each character other
than a letter, a digit or `-` turned into `-`, cut to its first 52
characters without `-` at either end, then `-` and the first 10 hex
characters of the SHA-256 of the whole name. A name that is all cut away
is the 10 hex characters alone.

## Masking

Each Run has one mask: the values its plugin resolved, and the values it
added with `secret/mask`, such as a token made from a password. The mask
lasts from the dry run for an approval until the Run has ended, however it
ended, but it is kept in memory only: a kernel that stops loses it, and
the kernel of a workspace may stop while a Run waits for an approval or an
answer. So each invoke registers again with `secret/mask`, before it writes
anything, the secrets that it reads from its `planRef`, its checkpoint or
from outside rather than with `secret/resolve`.

Before the kernel writes or passes on what the Run produced, it replaces
each masked value with the marker `***`. That covers its log (also when the
action's logs are `ephemeral`, which the kernel holds in memory for the clients
that follow the Run and never writes to the store or its own log),
its progress,
its outputs, its plan and any error of its dry run, the statuses its
plugin writes with `object/status`, the message, reason and details of
its error, and what its audit entries hold of them.

Masking works on strings as decoded from JSON. In each string a masked
value is found as it is, in standard and URL base64 with and without
padding, percent-encoded (as a query and as a path, with upper or lower
case hex digits), escaped as in a JSON string, also with every character
beyond ASCII written `\uXXXX` in upper or lower case hex digits, and
escaped as a token of a JSON Pointer. Where several forms start at the
same place, the longest is replaced.

A number of JSON whose text is exactly a masked value of 6 characters or
more is replaced with the string `***`. Outputs are checked against
their schema before they are masked, so a field that the schema types as a
number may hold `***`; an object whose spec takes a number from such an
output does not render (`RenderFailed`).

The names of members are masked in the outputs of a Run, in a status
written with `object/status`, in the plan of a dry run and in the details of
an error, where a plugin copies data from outside. A name that is declared
for the value it is in, in `properties` or `required` at that place of the
schema, is public and never changes:

| Value | Names declared by |
| --- | --- |
| outputs | the `outputs` schema of the action |
| `status.outputs` | the status schema of the Definition |
| the rest of a status | [`object-status.params`](protocol/object-status.params.schema.json) |
| plan | [`plan.schema.json`](plan.schema.json) |
| details of an error | [`error-data`](protocol/error-data.schema.json) |

Names that become the same are told apart by a number, in the order of
the names as they were: `***`, `***-2`, `***-3`. The reference
`{secret, key}` that stands for a sensitive output is never masked.
Everywhere else, as in a checkpoint, the schema of an Input and an event,
the names of members stay as they are.

A log is masked line by line as it arrives, so a value sent in pieces,
over several lines or not, is masked as well. The kernel writes a line
once its line end has arrived and the end of the log after it is at
least as long as the longest masked form, and never cuts the log inside
a masked value. A line that grows past 64 KiB is written without waiting
for its end, cut where no masked value and no character spans the cut. What is left is
written when the invoke ends.

A value shorter than 6 characters is masked only where a whole string,
or a whole line of a log, is that value, so that it does not mask pieces
of words. When a value is written the store records whether it is that
short, and nothing else about it; `up1x doctor` warns of each such
Secret and key, never showing the value.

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
