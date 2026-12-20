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
Local mode serves one user; `up1x serve` serves many.

The first API call of a connection is `api/hello`:

| Param | |
| --- | --- |
| `surface` | `cli`, `tui`, `web` or `mcp`. Any other is refused. |
| `markers` | The names of the agent markers the client found in its environment. |

It returns `principal` and `surface`. The principal is the user of the
kernel, or `agent:<user>` when a marker names an agent. Markers can only
lower what a connection may do. They are not a security boundary: an
agent that drops them is not caught, but an honest one gets the defaults
of agents. Principal and
surface come from the connection for every later call, never from params.
A second `api/hello` is refused. Before it, only the methods of the kernel
process (`kernel/status`, `kernel/toolProblems`, `kernel/shutdown`) are
answered.

A W3C `traceparent` in `params._meta` is kept with every Run the call
makes, in `spec.traceparent`, in its audit entries, and in the messages
of its invoke. A value not in the W3C form is dropped.

## Objects

An object is named by `apiVersion`, `kind`, `namespace` (default
`default`) and `name`.

| Method | Params | Result |
| --- | --- | --- |
| `api/get` | the object, `subresource`, `after` | the object, or its subresource |
| `api/list` | `apiVersion`, `kind`, `labelSelector`, `fieldSelector`, `limit`, `continue` | `items`, `resourceVersion`, `continue` |
| `api/watch` | `apiVersion`, `kind` (both optional), `resourceVersion` | nothing until it ends; changes come as `api/watchEvent` notifications |
| `api/discover` | | `kinds`: `apiVersion`, `names`, `origin`, `abstract`, `shorthand`, `actions` |
| `api/schema` | `apiVersion`, `kind` | the schema of the object of a kernel kind, or of the spec and status of a plugin kind |
| `api/sudoRules` | | `user`, the owner, and `actions`: for every action with `privilege: root` of an object, `target` (`<kind>/<name>`), `action`, `place`, and either `rule`, a rule of sudoers, or `reason`, why there is none; an object that has not been rendered yet has one entry with empty `action` and `place` and a `reason` ([`cli.md`](cli.md#sudoers)) |

Subresources of `api/get`:

| Subresource | Gives |
| --- | --- |
| `status` | the status |
| `rendered` | `spec`, the effective spec, with what rendering added and the objects it read |
| `runs` | the Runs whose target is the object, oldest first |
| `logs` | for a Run, the entries of its log after `after`: `entries` (`seq`, `stream`, `at`, `data`), `next`, and `ended` once the Run is final. A client follows a log by asking again from `next` until `ended`. |
| `input` | for a Run, its Inputs |

`labelSelector` is `key=value` terms joined by commas. `fieldSelector`
takes `metadata.name`, `metadata.namespace` and `status.phase`, each with
`=`, `==` or `!=`. A page of `api/list` holds at most `limit` objects and
gives `continue` for the next page; every object is listed exactly once.

`api/watch` from a `resourceVersion` sends every change after it first,
then each new one: `type` (`ADDED`, `MODIFIED` or `DELETED`),
`resourceVersion`, `key`, and the `object` unless it was deleted. From a
version whose changes are no longer kept it fails with `-32013`, reason
`Compacted`; the client lists again and watches from the version of the
list. The watch ends when the connection does.

## Writes

| Method | Params | Result |
| --- | --- | --- |
| `api/apply` | `objects`, `fieldManager`, `force`, `dryRun`, `saveOnly` | the diff of the apply ([`apply.md`](apply.md)) |
| `api/applyWorkspace` | `layer`, `noLayer`, `locked`, `offline`, `confirm`, `force`, `dryRun`, `saveOnly`, `noPrune`, `retryPrune` | the result of applying the workspace files, which the kernel reads itself |
| `api/updateLock` | `package`, `confirm`, `dryRun`, `saveOnly`, `noSudoCache` | the result of applying the workspace files with the Packages from git resolved again ([`apply.md`](apply.md#updating-the-lock)) |
| `api/delete` | `targets`, `dryRun` | the diff, with the Runs that delete |
| `api/adopt` | `targets`, `fromScope`, `noSudoCache` | `runs`, one Run of the adopt per object, and `skipped`, each `{target, message}` ([`runs.md`](runs.md#adopting)) |
| `api/run` | `target`, `action`, `inputs`, `dryRun`, `idempotencyKey`, `noSudoCache`, `args`; or `retryOf`, `fromStart`, `noSudoCache` | `run`, and `existing` when the key named a Run already there |
| `api/answer` | `input`, `value` or `reject`, `resourceVersion` | the Input |
| `api/cancel` | `run` | the Run |
| `api/setSecretValue` | `name`, `namespace`, `key`, `value` | `secret` and `key`, never the value |

`api/apply` writes as `fieldManager`, or as the surface of the caller
when it is empty. `up1x.yaml`, `composition`, `kernel` and `package/<name>` are kept
for the kernel and refused with `-32010`, reason `FieldManagerReserved`.

`api/setSecretValue` writes `value` to `key` of the Secret `name`; an
empty `key` is `value`, the one key of a Secret without `keys`. A key the
Secret does not have is refused with `-32602`, naming its keys. The value
is only written: `api/get` of the subresource `value` is refused, and no
method gives it back ([`secrets.md`](secrets.md)). A key of the store that
cannot be read fails it with `-32603`, reason `SecretKeyUnavailable`. A
Secret that the kernel keeps for a sensitive value of another object
([`secrets.md`](secrets.md)) takes no value from it: `-32010`, reason
`SecretKeptByKernel`.

`api/run` with `retryOf` retries that Run ([`runs.md`](runs.md#retrying-a-run))
and takes none of `target`, `action`, `inputs`, `args`, `dryRun` and
`idempotencyKey`; `fromStart` without `retryOf` is refused with `-32602`.
`api/run` refuses the delete and the adopt of a target, with a hint to
`up1x delete` or `up1x adopt` ([`runs.md`](runs.md)). An agent answering
an approval is denied ([`runs.md`](runs.md)). `reject: true` rejects an
Input that a plugin asked for; the answer to its `secret` Input is taken
only from the surface `cli` and kept in a temporary Secret, never in the
Input. `api/run` and `api/answer` read, or make, the key of the store when
they keep a sensitive value, and fail with `-32603`, reason
`SecretKeyUnavailable`, when it cannot be read. `api/cancel` of a Run that
has ended fails, and the Run stays as it was.

Every Run that a write makes is taken up at once. After
`api/applyWorkspace` and `api/updateLock`, the kernel installs what it gave and checks again
every Run that waits.

Calls that need what the workspace installs, every write but
`api/answer`, `api/cancel` and `api/setSecretValue`, and `api/discover`, `api/schema` and `api/sudoRules`, fail
with `-32020`, reason `WorkspaceNotLoaded`, `retryable: true`, while the
kernel has nothing installed, except `api/applyWorkspace` and
`api/updateLock`, which install it.

Errors use the codes of the protocol ([`protocol/README.md`](protocol/README.md)).
