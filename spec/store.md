# Store

The kernel keeps the state of a workspace in its store: one SQLite
database in WAL mode with `synchronous=FULL`, which only the kernel
process opens. A write is on disk before the kernel goes on, so a Run
is stored before any plugin is called for it.

A store has an id, a version 7 UUID chosen when the store is created. It
also has a schema version, which goes up with each change of what it holds.

During the alpha, an up1x opens only the stores of its own schema version. It
refuses an older or a newer one, and leaves it as it was. The message names both
versions and how to make the store anew: `up1x workspace remove --force`
([`workspace.md`](workspace.md#removing-a-workspace)), then `up1x apply`. The up1x that
wrote the store still opens it.

Whatever its schema version, a store has the table `meta` with the text columns `key` and
`value`, and in it `id`, `schemaVersion`, `workspace`, the path of its workspace, and
`secretKey`, where its key is: `keyring`, `file`, or no entry without a key. That is all
that up1x reads of a store of another version.

## Objects

| Field | Value |
| --- | --- |
| `metadata.uid` | A version 7 UUID chosen when the object is created. Deleting an object and creating it again with the same name gives a new UID. |
| `metadata.resourceVersion` | A decimal integer, written as a string. Every write of an object in a store takes the next one, whatever its kind. A write that carries a resource version fails with a conflict when the object has another one by then. |
| `metadata.generation` | 1 when the object is created. It rises by one when the value of the effective spec changes. A number written another way, such as `0.10` for `0.1`, is the same value. The effective spec of an object whose kind is a Composition includes those of its children, so the generation also rises when one of them changes. |

The store keeps the spec as it was declared, with the text of every
number as written, and the effective spec beside it, with what the
kernel derives when it renders the object (see [`rendered.md`](rendered.md)).
For each object it also keeps the objects its rendering depends on, so
that the objects that depend on one can be found when its outputs change.
It also keeps the owner of each part of the declared object (see
[`apply.md`](apply.md)), who last changed what each field manager owns of the
spec, by its principal and surface (the record field `writers`, which
[`runs.md`](runs.md#programs-from-an-agent) reads), and the same of each Overlay that
patched the object as its effective spec was rendered (the record field
`overlayWriters`, by the name of the Overlay). Once a Run on the object that
was invoked is deleted, it keeps that there was one (the record field
`invoked`), which is no change of the object.

## Revisions

Each write that changes the declared spec as written, the text of
numbers included, adds a revision: the spec, the principal on whose
behalf the write was made, the field manager that made it, and the time.
Revisions are numbered from 1 for each object.

A revision is kept while it is one of the 50 latest of its object or is
younger than 90 days, whichever keeps more. Deleting an object deletes
its revisions, and the objects that go with it (the record field
`deleteWith` holds the UID of the object they go with), such as the
Secrets that keep its sensitive values ([`secrets.md`](secrets.md)).

## Changes

Every write of an object adds a change to the change log: `ADDED`,
`MODIFIED` or `DELETED`, the resource version of the write, and the
UID and identity of the object. A watch from a resource version first
replays the changes after it, then follows new ones as they are made.

The log keeps a change for 24 hours, and until the kernel has made the system
events of it ([`events/README.md`](events/README.md)): a kernel that died before
that makes them when it starts again, however late. A watch from a resource version
whose following changes are no longer in the log fails; list the
objects again and watch from the resource version of the list. A change
made for a Run, such as the status a plugin writes within it, names that
Run.

## Event log

The event log keeps CloudEvents, each under its `source` and `id`, which
are unique: an event already there is not added again. Each entry has a
number, higher for later ones, that `event/watch` uses as its cursor, and
the depth of the Run the event was born from. The log keeps an event for
24 hours, and at most 100,000 events and 512 MiB of them, the events of the kernel
and of all plugins together; the oldest go first, and a read from before them
reports them lost ([`events/README.md`](events/README.md)).

## Leases

A Run that may write an object holds a lease: on the object, or on
every object of its kind. A lease lasts until the Run releases it, also
across restarts of the kernel.

Each grant of a lease takes a fencing token, an integer higher than
every token the store has granted before, and has the id of the store as
its fencing scope. A tool that remembers the highest token it has seen
for a scope can refuse a request that carries a lower one. Tokens of
different scopes cannot be compared.

## Blobs

A blob is content addressed by its SHA-256: `sha256:` and the lowercase
hex digest. The store keeps the same content once, inside the database,
so a backup of the database holds every blob. One read of a blob returns
at most 8 MiB, from an offset in the blob.

An object, such as a Run, refers to the blobs it needs, and they stay
while it does. A blob that nothing refers to is removed one hour after
it was stored or after its last reference went, so its writer has that
long to refer to it.

A sensitive blob, such as the `planRef` of a plan ([`runs.md`](runs.md)),
is kept apart: encrypted with the key of the store, with the digest of its
content as additional data, and owned by one Run. It is deleted when that
Run is final, and with it.

## Values of Secrets

The store keeps the values of Secrets only encrypted, with a key it does
not hold ([`secrets.md`](secrets.md)). It records where that key is, not
the key, and of each value only whether it is shorter than 6 characters,
never the value or its length. Deleting a Secret deletes its values.

## Run logs

The log of a Run is a sequence of entries, numbered from 1 across its
streams, such as `stdout` and `stderr`. A stream keeps its first 1 MiB
in the log itself. The data of an append that takes the stream past
1 MiB, and of every later append to it, is stored as a blob that the Run
refers to. A log reads the same either way. Deleting the Run deletes its
log.

## Audit log

The audit log records what happens to Runs, one entry each time: who
asked for the Run, through which surface and, through `mcp`, what the client
calls itself (`client`, a claim), its target, action and effective traits, the folder that it was called from when the target asks for that (`callerDir`), the Policies that matched it and what they decided,
the phases it entered, and who answered its Inputs and through what. An
answer is recorded without its value. It also records each value written
to a Secret: who wrote it, through which surface, the Secret in
`target` with its `namespace`, and in `secretValue.key` the key, never
the value ([`secrets.md`](secrets.md)); such an entry names no Run and is
never privileged. Each call of `secret/resolve` by the plugin of a Run,
granted or refused, adds an entry of that Run with `secretResolve`: the
Secret and key, the field of the target that holds the reference or, for
a reference one hop away, the field of the target in `viaField`, the
object it refers to in `via` and the field of that object in `field`,
for one that a step passes on the input of the step in `viaField`, the object or the Run that
holds it in `via` and the field there in `field`,
for a Secret whose value a secret source keeps the source in `source`
and the child Run that resolved it there in `sourceRun`, and `refused`
with the reason when no value was given. A call for the password of the
privilege of the Run records in `privilege` where the password came
from: `input`, `cache`, or `secret` with the Secret and key; never the value
([`secrets.md`](secrets.md)). The Secret and key of a refused call are masked, and
left out when they are no names of a Secret and a key. An entry with `secretResolve` that names no Run is
of the kernel itself, which read the key of the webhook of `target`
([`server.md`](server.md#webhooks)): one for each value it read, or for each
reason that it could not, in the name of who applied that object last; it is never
privileged. On a server it records each right
to use a Secret or to get an object that an apply, or the deletion of an
Overlay, was judged by ([`rbac.md`](rbac.md)), in `access`: the `verb`, the `object`, whose `name` is
empty for a right on every object of the kind, and `refused` when the
principal does not have it, with the applied object in `target`; such an entry
names no Run and is never privileged. Nor does one of a token that was made or
revoked, in `token`: its `id`, its `principal`, `expires`, and `revoked`
([`server.md`](server.md#tokens)), and one of a change of whether the user trusts agents,
in `trust.agents` ([`trust.md`](trust.md#trusting-agents)), and one of an apply that a rule
let install what the user was not asked about, whose name is in `trust.rule`
([`trust.md`](trust.md#trusting-by-a-rule)), and one of the permissions that plugins of up1x
got with another up1x, by plugin in `trust.permissions` ([`kernel.md`](kernel.md#another-up1x)). Traits are recorded complete: a trait the
Action leaves out is recorded as its most dangerous value. What an entry
holds that a plugin wrote, such as the message of an error, is masked
first.

Entries are numbered in the order they are added and cannot be changed
or replaced. An entry is kept for 90 days. `up1x audit export` writes the log as
JSON Lines, one entry per line, oldest first; an export of privileged entries
holds only those of Runs whose traits ask for root.

## Retention

The kernel removes what is past its time when it starts and then every hour:
first the finished Runs past their retention ([`runs.md`](runs.md)), then the
revisions, changes, events, audit entries, lapsed leases and blobs that the
sections above no longer keep. The hour of a blob that only such a Run
referred to starts when the Run is removed. A removal that fails is logged and
tried again. The database file does not get smaller; it uses the space again.

## Summary

The kernel keeps a summary of its workspace in the store folder, for
`up1x workspace list` and `up1x doctor`, which never open the store of
another workspace. Its format is in
[`workspace.md`](workspace.md#summaries-and-stores-left-behind).

## Folders of objects

Each object of a kind with [steps](package.md#steps) may have a folder for files and the state of
a tool: `objects/<plural>.<group>/<name>` in the store folder, on the machine of the kernel.
`self.dir` is its path. The kernel makes it, mode 0700, before the first step that reads `self.dir`,
or as the Run ends when only the outputs of the action do, and puts nothing in it. It reaches no
Host with `ssh`.

It stays when the object is deleted, and an object of the same kind made again with that name
finds it. A kind that wants it gone removes what is in it in a step of its `lifecycle.delete`.

A backup does not have these folders, and `up1x store backup` names each that holds something.
`up1x store restore`, `relink` and `fork` do not move them either: they stay in the store folder that
they were made in. To take them along, copy `objects` from there into the store folder that
`.up1x/store-path` names, while no kernel runs (`up1x kernel stop`). `up1x workspace remove` deletes
them, and only with `--force` when one holds something.

## Backup and restore

`up1x store backup <file>` asks the kernel (`api/backup`) for a copy of the
store as it stands at one point in time, made with SQLite `VACUUM INTO`
while Runs go on. The file is new, has mode 0600, and is itself a store:
objects, revisions, changes, Runs, logs, blobs (the content of
`up1x-file` and `up1x-dir`), the audit log and the event log, but not the
[folders of objects](#folders-of-objects). It is a private copy of the workspace, not something to share.

Without `--with-key` the values of Secrets and the sensitive blobs in the
backup stay sealed with a key it does not hold. With `--with-key` the meta
entry `backupKey` holds the key of the store sealed with a passphrase, as
the JSON object

| Field | Value |
| --- | --- |
| `v` | `1`: the key is sealed under the 32 bytes that scrypt with N=32768, r=8 and p=1 derives from the passphrase and `salt`. A restore takes no other version, and no parameters from the file |
| `salt` | 16 random bytes, in base64 |
| `sealed` | the 32 byte key sealed with AES-256-GCM: a version byte `1`, the 12 byte nonce, then the ciphertext and its tag, in base64. The additional data is `up1x store key ` followed by the id of the store backed up |

A backup with the key records, in the store, that its key was backed up;
until then `up1x doctor` warns of a key in no backup.

`up1x store restore <file>` restores a backup into a workspace without a
store, before any kernel runs on it, holding the lock a kernel takes. A
store folder that holds a database, its `-wal` or `-shm` file, or a key
file is refused, and left as it is. A store folder that is missing, though the
workspace has an id, is made again for that id, with the store in it, and both
pointers of the workspace are written; until then, and when the restore fails, the
folder stays missing and the pointers as they were. That is refused while a kernel
still answers on the socket of the workspace, which the removal of the folder does not
stop; the message gives the command that stops it.
A backup of another schema version than that of this up1x is refused too, before
anything is written: only the up1x that made it restores it.
It copies the file into the store folder and readies the copy there, so
a restore that fails, as with a wrong passphrase, leaves no store:

1. The store keeps the id of the store backed up, and with it the fencing
   scope, unless `--fork` gives it a new one. Without `--fork` the person
   confirms that the store backed up is no longer used, and the next
   fencing token is above the time of the restore in Unix nanoseconds, so
   no token the store backed up granted after the backup is granted again.
2. The plugin processes the store backed up recorded are forgotten: they
   are not this store's to stop. So are the tokens of a server, one of which may
   have been revoked since ([`server.md`](server.md#tokens)); that the store is
   one of a server stays.
3. A backup with the key restores the values of Secrets and the sensitive
   blobs, and the key goes to the keyring, or else to the key file, once
   the store is in place. A
   backup without it restores neither: the Secrets have no value until
   they are written again.
4. Runs that have not ended and whose action has an effect other than
   `none` or `read` become Stale with the reason `Restored`, without an
   invoke, when they are Pending or await an Input other than one about
   an unknown outcome; a Run that was being invoked becomes Unknown and is
   resolved as after a crash of the kernel ([`runs.md`](runs.md)). An
   orchestrator that waits for its children stays as it is.
5. The audit log records the restore: `restore` with `from`, the fencing
   scope of the store backed up, `scope`, that of the store restored, and
   `fork`; a restore without `fork` is one whose person confirmed that the
   store backed up is no longer used.
