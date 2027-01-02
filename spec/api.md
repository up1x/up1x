# The local API

Every client of the kernel, the command line, the TUI, `up1x mcp` and the
web, uses one API, JSON-RPC 2.0 over the socket of the local kernel
([`kernel.md`](kernel.md)). A client never reads the store itself.

## The connection

The kernel reads the user at the other end of the socket from the system:
`SO_PEERCRED` on Linux, `LOCAL_PEERCRED` (what `getpeereid` reads) on
macOS. A connection of another user than the one the kernel runs as gets one
error, code `-32010`, reason `PeerNotOwner`, with `id` null, and is
closed; no method of it is read.
Local mode serves one user; `up1x serve` serves many, also over the network, where
a token takes the place of the user of the socket ([`server.md`](server.md)), and
judges the rights of each ([`rbac.md`](rbac.md)).

The first API call of a connection is `api/hello`:

| Param | |
| --- | --- |
| `surface` | `cli`, `tui`, `web` or `mcp`. Any other is refused. |
| `markers` | The names of the agent markers the client found in its environment. |

It returns `principal`, `surface`, and `server: true` for a server, where an
approval may be someone else's to give. The principal is the user of the
kernel, or `agent:<user>` when a marker names an agent. Markers can only
lower what a connection may do. They are not a security boundary: an
agent that drops them is not caught, but an honest one gets the defaults
of agents. Principal and
surface come from the connection for every later call, never from params.
A second `api/hello` is refused. Before it, only the methods of the kernel
process (`kernel/status`, `kernel/toolProblems`, `kernel/shutdown`) are
answered; a server answers only `kernel/status` before it, and on its socket
alone.

A W3C `traceparent` in `params._meta` is kept with every Run the call
makes, in `spec.traceparent`, in its audit entries, and in the messages
of its invoke. A value not in the W3C form is dropped. A `client` there, on
a connection with the surface `mcp`, is what the MCP client calls itself; it
is kept as a claim in `spec.client` of the Run and in its audit entries
([`mcp.md`](mcp.md#who-calls)).

## Objects

An object is named by `apiVersion`, `kind`, `namespace` (default
`default`) and `name`.

| Method | Params | Result |
| --- | --- | --- |
| `api/get` | the object, `subresource`, `after`, `revision` | the object, or its subresource |
| `api/list` | `apiVersion`, `kind`, `labelSelector`, `fieldSelector`, `reverse`, `limit`, `continue` | `items`, `resourceVersion`, `continue` |
| `api/watch` | `apiVersion`, `kind` (both optional), `resourceVersion` | nothing until it ends; changes come as `api/watchEvent` notifications |
| `api/discover` | `entry` | `source` and `fileError` ([below](#before-the-first-apply)); `kinds`: `apiVersion`, `names`, `origin`, `package` (the Package that brings the kind), `owner` (`plugin`, `compose` or `data`; none for a kernel kind and an Interface), `abstract`, `shorthand`, `actions`, `defaultAction`, `lifecycle`, `columns` (each with a `name` and the `path` of a field); `notLoaded`, why the kernel has nothing installed, when it has not |
| `api/schema` | `apiVersion`, `kind` | the schema of the object of a kernel kind, or of the spec and status of a plugin kind |
| `api/explain` | `apiVersion`, `kind`, `field`, `entry` | what there is to know of a kind ([below](#explaining-a-kind)) |
| `api/filesSchema` | `entry` | `source` and `fileError` ([below](#before-the-first-apply)); `schema`, one JSON Schema for each document of the files of the workspace, and `packageSchema`, one for each document of the files of a Package ([below](#the-schema-of-the-files)) |
| `api/expand` | `entry` | `objects`, what the files of the workspace declare, and `definitions`, those of its local Packages, in full ([below](#expanding-the-files)) |
| `api/check` | `entry`, `layer`, `noLayer` | `findings`, each with `level`, `code`, `message`, `suggestion`, `file`, `line`, `column`, `object` and `related` ([`check.md`](check.md)) |
| `api/audit` | `since`, `until`, `run`, `privileged`, `after` | `entries`, `next` ([below](#the-audit-log)) |
| `api/sudoRules` | | `user`, the owner, and `actions`: for every action with `privilege: root` of an object, `target` (`<kind>/<name>`), `action`, `place`, and either `rule`, a rule of sudoers, or `reason`, why there is none; an object that has not been rendered yet has one entry with empty `action` and `place` and a `reason` ([`cli.md`](cli.md#sudoers)) |

Subresources of `api/get`:

| Subresource | Gives |
| --- | --- |
| `status` | the status |
| `rendered` | `spec`, the effective spec, with what rendering added and the objects it read |
| `runs` | the Runs whose target is the object, oldest first |
| `logs` | for a Run, the entries of its log after `after`: `entries` (`seq`, `stream`, `at`, `data`), `next`, and `ended` once the Run is final and no entry follows. A page ends after 1000 entries, or before the one that takes its data past 1 MiB; a larger entry is a page of its own. A client follows a log by asking again from `next` until `ended`: a page that is short, or empty, is not the end. The log of a Run with `ephemeral` logs is what the kernel still holds of it in memory ([`runs.md`](runs.md)). |
| `input` | for a Run, its Inputs |
| `history` | `revisions`, those of the declared spec that the store keeps ([`store.md`](store.md#revisions)), oldest first: `revision` (its number), `principal`, `fieldManager`, `at`. With the param `revision`, that one alone, with its `spec`. |

### The audit log

`api/audit` returns a page of the audit log ([`store.md`](store.md#audit-log)):
`entries`, oldest first, and `next`, the `after` of the next page. A client
asks again with it until `entries` is empty; a page ends after 1 MiB.
`since` and `until` are RFC 3339 times and select the entries whose `at` is not
before `since` and is before `until`. `run`, a full id, selects the entries of
that Run, and `privileged` those of Runs with `privilege: root`. The entries
of a value written to a Secret, of a restore and of a token name no Run and are not
privileged. An entry never holds the value of a Secret.

### Expanding the files

`api/expand` reads the files of the workspace as they are now, from `entry` or
the entry file of the kernel, with the layer files left out, and returns
`objects`: what they declare, each object as a manifest. The objects of the
short form have their `apiVersion` and `kind`, and the items of `policies`,
with those of the files they name, are Policies whose `match.kinds` are written
`<group>/<Kind>`. The Project comes first, without its shorthand keys, its
`include` and the policies written out; an item `package: <package>/<name>`
stays as it is. Defaults are not filled in and templates not resolved: the
subresource `rendered` shows those. A kind that is ambiguous or not installed
is an error, as for an apply. Nothing is fetched: a Package from git that the user
does not trust, or that is not in the cache, is an error.

`definitions` are the Definitions of the local Packages, as manifests too, with what
[the short form](package.md#definitions-in-the-short-form) leaves out. It is absent
when there are none.

### Explaining a kind

`api/explain` without `field` returns `apiVersion`, `names`, `origin`,
`package`, `abstract`, `shorthand`, `defaultAction`, `schema` (as
`api/schema` gives it), `lifecycle`, `implements` (the Interfaces, as
`<group>/v<N>`), `events`, and `actions`, each with `name`, `description`,
`traits`, `inputs` or `inputsFrom` (the field of the spec of each object that
holds the schema), `outputs`, `orchestrates` and `agentic`. The traits are
the heaviest the action may have for an object of the kind, as in the install
table. Those of an action of a Composition come from the actions that it calls,
each at its heaviest; what a slot or an orchestrating action leads to is not
known for the kind, and counts as the heaviest of all.

With `field`, a path such as `spec.host`, it returns `apiVersion`, `names`,
`origin`, `field` and `fieldSchema`: the schema of that field, with what
`$ref` and `allOf` add to it; a part that shares a keyword with the rest stays
under `allOf`. Deeper in it, a `$ref` points into the whole schema. The outputs of
an object of a kind from a Package, which `schema.status` describes, are at
`status.outputs`, and `status` has nothing else. A path
goes through the elements of an array. A field that only branches of a
schema have (`anyOf`, `oneOf`, `then`, `else`) is found in them; when they
describe it in several ways, `fieldSchema` is the `anyOf` of those. A kind that
is not installed, or a field it does not have or that its schema forbids,
fails with `-32019`.

Either way it returns `source` and `fileError` too ([below](#before-the-first-apply)).
Texts that a Package wrote come as they are; the client marks or cuts them.

### Before the first apply

`api/discover`, `api/explain` and `api/filesSchema` also answer for a workspace that was
never applied. `source` tells where the kinds of the answer come from:

| `source` | The kinds are |
| --- | --- |
| `installed` | those that the latest apply installed, whatever the files say now |
| `files` | those that the files would install, as nothing was applied yet |
| `builtIn` | those of the kernel and of the plugins that are part of up1x, as nothing was applied yet and the files, or a Package that they list, do not load |

With `files` and `builtIn`, `fileError` is why an apply of the files would be refused, if it
would: `code`, `reason`, `message` and `details`, as the error of `api/applyWorkspace` has
them. The problems of the files are in `details.problems`, each with its `file`, `line` and
`column`. Files that load but hold an object with a wrong field have the source `files` and a
`fileError`.

The files are read as [`api/check`](check.md) reads them, without a layer: nothing is
stored or fetched, and no program of a Package runs. `entry` names the entry file, and is
that of the kernel when it is empty. A Package from outside that the user does not trust is
left out with its kinds, and `fileError` has the reason `WorkspaceNotTrusted`. With one that
the user trusts and that is not in the cache, the source is `builtIn` and `fileError` has the
reason `PackageNotFetched`: an apply fetches it.

### The schema of the files

`api/filesSchema` returns a JSON Schema 2020-12 that a general validator, such
as that of an editor, reads without knowing up1x. It is a `oneOf` of the short
form, with the shorthand keys of the installed kinds, and of the manifest of
each kind that a file of a workspace may declare
([`workspace.md`](workspace.md)). It describes the documents as they are
written: a field whose `default` rendering fills in is not required, and a
`${...}` template may stand for any value inside the spec of a kind from a
Package, but in a field marked `x-up1x-template: false`. As a template may
match several branches, a `oneOf` around one is an `anyOf` here. Fields that no
schema describes are forbidden in writing ([`schema.md`](schema.md)); the
`x-up1x-*` keywords and the formats `up1x-*` are left out.

The kernel checks more than this schema, such as references, and the items of
`policies`. The schema refuses some things that the kernel takes:

- a `null` that rendering would drop;
- a required field that only an Overlay or a layer gives;
- a missing field with a `default` that only a part of the schema that does not
  always apply requires, such as one under `then`;
- a template in a field that an `if` or a `not` looks at, when what then applies
  does not fit the rest of the object;
- `metadata` in an object of the short form, when the schema of its kind limits
  the members of the spec elsewhere than in the `additionalProperties` beside
  its top-level `properties`: in what it reaches through `$ref` or a branch, or
  with `propertyNames`, `patternProperties` or `maxProperties`. Such an object
  is written as a manifest.

`packageSchema` describes the documents of the Package file and of the files that its
`definitions` match ([`package.md`](package.md#local-packages)): the short form or a manifest of
the Package, and a Definition in the [short form](package.md#definitions-in-the-short-form) or in
full. Of a [step](package.md#steps) it knows the kinds that are installed now:

- `target` offers the built-in objects of the Packages, `<kind>/` for each kind with actions,
  `compose/` and `${self.spec.` (`examples`);
- after a `target` of an installed kind, `action` is one of its actions, whose description says
  what the action does and which outputs it gives, and `with` fits its inputs. A template may
  stand for any value there, and anything for an input marked `x-up1x-sensitive`;
- after `compose/<id>`, `${self.spec.<field>}` or a kind that is not installed, `action` offers
  the actions of all kinds and takes any other, and `with` is not checked.

The kernel checks more here too, such as the expressions and the names of the steps.

`labelSelector` is `key=value` terms joined by commas, or `!key` for the objects without that
label: `!up1x.dev/child-of` leaves out the Runs that are steps of others. `fieldSelector`
takes `metadata.name`, `metadata.namespace` and `status.phase`, each with
`=`, `==` or `!=`. A page of `api/list` holds at most `limit` objects, and ends
before the one that takes it past 8 MiB, also without a `limit`; a larger object is a
page of its own. It gives `continue` for the next page, and none on the last one;
every object is listed exactly once. The objects come in the order of their names, and with
`reverse` from the last to the first. The name of a Run rises with the time that it was made, so
`reverse` gives the newest Run first, and a Run that is made between two pages is in neither.

`api/watch` from a `resourceVersion` sends every change after it first,
then each new one: `type` (`ADDED`, `MODIFIED` or `DELETED`),
`resourceVersion`, `key`, and the `object` unless it was deleted. From a
version whose changes are no longer kept it fails with `-32013`, reason
`Compacted`; the client lists again and watches from the version of the
list. The watch ends when the connection does.

## Writes

| Method | Params | Result |
| --- | --- | --- |
| `api/apply` | `objects`, `fieldManager`, `force`, `dryRun`, `saveOnly`, `expect`, `noSudoCache` | the diff of the apply ([`apply.md`](apply.md)), with its `digest` for a dry run or with `expect` |
| `api/applyWorkspace` | `entry`, `layer`, `noLayer`, `locked`, `offline`, `confirm`, `force`, `dryRun`, `saveOnly`, `noPrune`, `retryPrune`, `noSudoCache` | the result of applying the workspace files, which the kernel reads itself |
| `api/revert` | the object, `revision`, `saveOnly` | the diff of applying the declared spec of that revision ([`apply.md`](apply.md#reverting-an-object)) |
| `api/updateLock` | `entry`, `package`, `confirm`, `dryRun`, `saveOnly`, `noSudoCache` | the result of applying the workspace files with the Packages from git resolved again ([`apply.md`](apply.md#updating-the-lock)) |
| `api/trust` | `entry`, `offline`, `expect`, the digest of what the user was asked about ([`trust.md`](trust.md#trusting-a-workspace)), and `agents`, whether the user [trusts agents](trust.md#trusting-agents), which stays as it is without it | `table`, the install table of what it trusted, `lockChanges`, `warnings`, and `agents`, whether they are trusted now |
| `api/delete` | `targets`, `dryRun`, `expect` | the diff, with the Runs that delete, and with its `digest` for a dry run or with `expect` |
| `api/adopt` | `targets`, `fromScope`, `noSudoCache` | `runs`, one Run of the adopt per object, and `skipped`, each `{target, message}` ([`runs.md`](runs.md#adopting)) |
| `api/run` | `target`, `action`, `inputs`, `dryRun`, `idempotencyKey`, `noSudoCache`, `args`, `callerDir`; or `retryOf`, `fromStart`, `noSudoCache` | `run`, and `existing` when the key named a Run already there |
| `api/answer` | `input`, `value` or `reject`, `resourceVersion`, `dryRun` | the Input. `dryRun: true` only tells whether the caller may answer it, and an approval of theirs would count, refusing as the answer would, and records nothing. |
| `api/cancel` | `run` | `run`, the Run |
| `api/setSecretValue` | `name`, `namespace`, `key`, `value` | `secret` and `key`, never the value |
| `api/backup` | `path`, `passphrase` | `path`, `withKey` when the backup holds the key, and `folders`, each `{path, size}`, the [folders of objects](store.md#folders-of-objects) that hold something and are not in it ([`store.md`](store.md#backup-and-restore)) |

`entry` is the path of the entry file to read, relative to the workspace;
one outside it is refused. Without it, the kernel reads the entry file it was
started with, which another command may have chosen, so a client always sends
it.

`api/apply` writes as `fieldManager`, or as the surface of the caller
when it is empty. `up1x.yaml`, `composition`, `kernel` and `package/<name>` are kept
for the kernel and refused with `-32010`, reason `FieldManagerReserved`.

The `digest` covers what the apply changes and the objects as it leaves them.
An apply with the `digest` of a dry run in `expect` is refused with `-32018`,
reason `DiffChanged`, when it would no longer do the same; the two are
compared in the transaction that stores the objects. So it is for a delete, whose
`digest` covers which objects go, by `uid`, how each does, with the action and the
traits of its Run or only forgotten, and the children of a Composition. When an Overlay
goes it covers which others change with it too, by `uid`, how, and the action and the
traits of their converge.

`api/setSecretValue` writes `value` to `key` of the Secret `name`; an
empty `key` is `value`, the one key of a Secret without `keys`. A key the
Secret does not have is refused with `-32602`, naming its keys. The value
is only written: `api/get` of the subresource `value` is refused, and no
method gives it back ([`secrets.md`](secrets.md)). A key of the store that
cannot be read fails it with `-32603`, reason `SecretKeyUnavailable`. A
Secret that the kernel keeps for a sensitive value of another object
([`secrets.md`](secrets.md)) takes no value from it: `-32010`, reason
`SecretKeptByKernel`.

`api/backup` writes a copy of the store to `path`, an absolute path where
no file is yet; otherwise `-32602`. With `passphrase`, the key of the store
goes in it, sealed with the passphrase, which is never kept. An agent is
refused with `-32010`, reason `AgentCannotBackUp`: the kernel writes the
file where the caller says.

`api/run` with `retryOf` retries that Run ([`runs.md`](runs.md#retrying-a-run))
and takes none of `target`, `action`, `inputs`, `args`, `dryRun` and
`idempotencyKey`; `fromStart` without `retryOf` is refused with `-32602`.
`callerDir` is the folder that the client works in, an absolute path of a folder that is there.
A local client sends it with every `api/run`, and only a Run whose target asks for it keeps it
([`runs.md`](runs.md#the-folder-of-the-caller)). A server refuses it.

`api/run` refuses the delete and the adopt of a target, with a hint to
`up1x delete` or `up1x adopt` ([`runs.md`](runs.md)). An agent answering
an approval is denied ([`runs.md`](runs.md)). `reject: true` rejects an
Input that a plugin asked for; the answer to its `secret` Input is taken
only from the surface `cli` and kept in a temporary Secret, never in the
Input. `api/run` and `api/answer` read, or make, the key of the store when
they keep a sensitive value, and fail with `-32603`, reason
`SecretKeyUnavailable`, when it cannot be read. `api/cancel` of a Run that
has ended fails, and the Run stays as it was. Its answer has the Run as it stands then, which
may still be Running ([`runs.md`](runs.md#moving-a-run-on)).

`api/applyWorkspace`, `api/updateLock` and `api/revert` go one at a time.

Every Run that a write makes is taken up at once. After
`api/applyWorkspace` and `api/updateLock`, the kernel installs what it gave and checks again
every Run that waits.

Calls that need what the workspace installs, every write but
`api/answer`, `api/cancel` and `api/setSecretValue`, and `api/discover`, `api/schema`, `api/explain`, `api/filesSchema` and `api/sudoRules`, first load the workspace again while the
kernel has nothing installed ([`kernel.md`](kernel.md#what-is-installed)), and fail
with `-32020`, reason `WorkspaceNotLoaded`, `retryable: true`, when it does not
load, except `api/applyWorkspace` and
`api/updateLock`, which install it, and the three that answer
[before the first apply](#before-the-first-apply). After one, `api/discover` still gives the kinds of the
latest apply, and why the workspace does not load, so that what is stored can be read.

`api/apply`, `api/applyWorkspace`, `api/revert`, `api/updateLock`, `api/delete`,
`api/adopt` and `api/run` fail with `-32020`, reason `KernelStopping`,
`retryable: true`, while the kernel waits for the Runs that are Running before it
stops ([`kernel.md`](kernel.md#stopping)), and `api/answer` does once they have
ended. The next kernel takes them.

`api/get` of an object or its status, and `api/list`, may wait up to 3 seconds just
after the kernel started, until the controllers have looked at the objects
([`kernel.md`](kernel.md#after-a-start)).

Errors use the codes of the protocol ([`protocol/README.md`](protocol/README.md)).
A call before `api/hello` fails with `-32600`, reason `HelloFirst`, but for those
that a client makes to look at a kernel, such as for its version.
