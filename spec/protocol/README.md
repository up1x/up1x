# Plugin protocol, version 1

The kernel and a plugin talk JSON-RPC 2.0 over the plugin's standard input
and output. Each message is one line of JSON, at most 16 MiB including the
newline. A longer message is a parse error and closes the connection.

## Messages

- Text is decoded strictly: invalid UTF-8, unpaired surrogates and
  duplicate member names are a parse error (`-32700`). So is a message of
  more than 16 MiB, reason `MessageTooLarge`, which ends the connection.
- An answer that would be larger than 16 MiB is not sent. The request is
  answered with `-32603` and the reason `MessageTooLarge` instead, not
  retryable, and the connection goes on. The call was handled by then, so it
  may have taken effect: an `action/invoke` answered like this fails the Run.
  An answer that has no JSON form, such as one whose `data` or `result` holds
  invalid UTF-8, is replaced the same way, with the reason `InvalidMessage`.
  Invalid UTF-8 in the `message` of an error does not lose it: each run of such bytes
  becomes U+FFFD.
- The kernel writes every message in the canonical form of RFC 8785
  (JCS). Numbers therefore reach the plugin with the text the kernel hashed:
  `0.10` arrives as `0.1`. An integer outside ±(2^53−1) is never sent as a
  number; it travels as a string.
- Batches are not used. A message that is a JSON array is answered with
  `-32600`.
- Request ids are unique per direction. Both sides may send requests at the
  same time.
- Every call has a time limit set by the caller: the effective timeout of
  the action for `action/invoke`, 30 seconds for every other call. It also
  ends a call whose other side does not read its input; a message that was
  not begun by then is never sent.
- The W3C trace context travels in `params._meta.traceparent`. A message
  without it is accepted.
- Members a schema does not list are refused with `-32602`, except inside
  `capabilities`, `inputs`, `outputs`, `object` and `status`.

## Handshake

```
kernel → initialize   params: initialize.params.schema.json
plugin ← result:      initialize.result.schema.json
kernel → initialized  (notification, empty params)
```

A plugin that speaks none of `protocolVersions` answers `initialize` with
`-32602`, reason `UnsupportedProtocol`.

The kernel sends nothing else before `initialized`. Roles beyond the
manifest of the Package, or beyond the granted permissions, shut the
instance down and set the Plugin `Ready=False`.

### Capabilities

`capabilities` in both messages names the optional features each side
supports. A side ignores names it does not know, and neither side uses a
feature that both sides have not announced. A plugin may leave
`capabilities` out.

| Capability | Announced by |
| --- | --- |
| `webhook` | The kernel of a server ([`server.md`](../server.md#webhooks)), and a plugin whose sources have webhooks: the answer to `source/start` may hold `webhook`, and the kernel sends `source/request`. Its value is `{}`. |

## Methods

| Direction | Method | Kind | Params | Result |
| --- | --- | --- | --- | --- |
| kernel → plugin | `initialize` | request | [`initialize.params`](initialize.params.schema.json) | [`initialize.result`](initialize.result.schema.json) |
| kernel → plugin | `initialized` | notification | [`empty`](empty.schema.json) | |
| kernel → plugin | `action/invoke` | request | [`action-invoke.params`](action-invoke.params.schema.json) | [`action-invoke.result`](action-invoke.result.schema.json) |
| kernel → plugin | `action/dryRun` | request | [`action-dryRun.params`](action-dryRun.params.schema.json) | a plan, [`../plan.schema.json`](../plan.schema.json) |
| kernel → plugin | `action/cancel` | request | [`action-cancel.params`](action-cancel.params.schema.json) | [`empty`](empty.schema.json) |
| kernel → plugin | `action/privilegedArgv` | request | [`action-privilegedArgv.params`](action-privilegedArgv.params.schema.json) | [`action-privilegedArgv.result`](action-privilegedArgv.result.schema.json) |
| kernel → plugin | `object/validate` | request | [`object-validate.params`](object-validate.params.schema.json) | [`object-validate.result`](object-validate.result.schema.json) |
| kernel → plugin | `source/start` | request | [`source-start.params`](source-start.params.schema.json) | [`source-start.result`](source-start.result.schema.json) |
| kernel → plugin | `source/stop` | request | [`source-stop.params`](source-stop.params.schema.json) | [`empty`](empty.schema.json) |
| kernel → plugin | `source/request` | request | [`source-request.params`](source-request.params.schema.json) | [`empty`](empty.schema.json) |
| kernel → plugin | `object/reconcile` | request | [`object-reconcile.params`](object-reconcile.params.schema.json) | [`empty`](empty.schema.json) |
| kernel → plugin | `$/health` | request | [`empty`](empty.schema.json) | [`empty`](empty.schema.json) |
| kernel → plugin | `shutdown` | request | [`empty`](empty.schema.json) | [`empty`](empty.schema.json) |
| plugin → kernel | `run/log` | notification | [`run-log.params`](run-log.params.schema.json) | |
| plugin → kernel | `run/progress` | notification | [`run-progress.params`](run-progress.params.schema.json) | |
| plugin → kernel | `run/checkpoint` | request | [`run-checkpoint.params`](run-checkpoint.params.schema.json) | [`empty`](empty.schema.json) |
| plugin → kernel | `object/status` | request | [`object-status.params`](object-status.params.schema.json) | [`object-status.result`](object-status.result.schema.json) |
| plugin → kernel | `object/get` | request | [`object-get.params`](object-get.params.schema.json) | [`object-get.result`](object-get.result.schema.json) |
| plugin → kernel | `object/list` | request | [`object-list.params`](object-list.params.schema.json) | [`object-list.result`](object-list.result.schema.json) |
| plugin → kernel | `object/watch` | request | [`object-watch.params`](object-watch.params.schema.json) | [`object-watch.result`](object-watch.result.schema.json) |
| plugin → kernel | `secret/resolve` | request | [`secret-resolve.params`](secret-resolve.params.schema.json) | [`secret-resolve.result`](secret-resolve.result.schema.json) |
| plugin → kernel | `secret/mask` | request | [`secret-mask.params`](secret-mask.params.schema.json) | [`empty`](empty.schema.json) |
| plugin → kernel | `blob/get` | request | [`blob-get.params`](blob-get.params.schema.json) | [`blob-get.result`](blob-get.result.schema.json) |
| plugin → kernel | `privilege/accepted` | request | [`privilege-accepted.params`](privilege-accepted.params.schema.json) | [`empty`](empty.schema.json) |
| plugin → kernel | `input/request` | request | [`input-request.params`](input-request.params.schema.json) | [`input-request.result`](input-request.result.schema.json) |
| plugin → kernel | `run/create` | request | [`run-create.params`](run-create.params.schema.json) | [`run-create.result`](run-create.result.schema.json) |
| plugin → kernel | `event/emit` | request | [`event-emit.params`](event-emit.params.schema.json) | [`empty`](empty.schema.json) |
| plugin → kernel | `event/watch` | request | [`event-watch.params`](event-watch.params.schema.json) | [`event-watch.result`](event-watch.result.schema.json) |

After answering `shutdown` the plugin exits. A plugin that has not exited
10 seconds after `shutdown` is killed.

A plugin stops an action it was asked to cancel and answers its
`action/invoke` with an error whose reason is `Cancelled`. A plugin that
does not stop within 10 seconds of `action/cancel` is killed, and the
outcome of the Run becomes unknown, unless the Run was cancelled and its
action changes nothing: it is then Cancelled.

### Run tokens

Each invoke gets a new `runToken`: 16 random bytes from a CSPRNG, written
in base64url without padding. It is valid only on the instance it was
sent to and only until the invoke ends; calls that carry another token
are refused with `-32010` and the reason `InvalidRunToken`. A second
attempt of the same Run gets a new token.

### Deadlines

`deadline` is when the timeout of the action ends. At that time the
kernel sends `action/cancel` with the reason `Timeout`. The plugin stops
the action, then or at its deadline on its own, and answers in one of two
ways:

- `-32017`, with the reason `Timeout` and `details` of `{"ended": true}`,
  when it knows that nothing of the action runs any more, as when it saw
  its program end and nothing holds the output of it any more. The Run is
  Failed with the reason `Timeout`, or
  Cancelled when it was cancelled too. Its message is the kernel's, which
  names the timeout.
- `Cancelled`, when it does not know, as after a request to another
  machine that it gave up. The outcome of the Run is unknown, not failed,
  and so it is after any other error that comes later than
  `action/cancel` with the reason `Timeout`, and after a `-32017`
  without `ended`.

An answer without an error counts as it is only when it comes before
`action/cancel` with the reason `Timeout`. After that the outcome of the
Run is unknown, also when the action succeeded. Only an answer
`Cancelled` after `action/cancel` with the reason
`Cancelled` makes the Run Cancelled, or one that asks to go on, such as
`Waiting`, that crossed it ([`../runs.md`](../runs.md#invoking-a-run)).

### Files and folders

A field of the object with the format `up1x-file` holds `{path, digest,
size}`, and one with `up1x-dir` `{path, digest, files, size}`, as the
latest apply read them (see
[`../rendered.md`](../rendered.md#files-and-folders)). The action reads
their content with `blob/get`; the blob of a folder is a tar archive. For
each folder of the object, `action/invoke` and `action/dryRun` also carry
in `dirs`, by its path, a read-only copy of the snapshot in the TMPDIR of
the plugin: files of mode 0444, or 0555 when executable, in folders of
mode 0555. A Run whose folders cannot be copied there fails with the
reason `DirsNotCopied`, before anything is invoked. The copies go once
the invoke ends, and copies that a kernel which stopped during an invoke
left go when the plugin starts again.

### object/status

The `status` of `object/status` is everything the plugin wants in the
status: members it leaves out are removed. The kernel keeps what it owns
from the stored status: `results`, `convergedGeneration`, `ownership`,
`deletionRequested`, and the conditions `DeletionBlocked`,
`PruneDenied` and `PruneRejected`. A status that sets any of them is
refused with `-32010` and the reason `KernelOwnedStatus`. An object of a
kind the plugin does not own is refused with `-32010` and the reason
`NotOwner`. `status.outputs` whose numbers break the number rule, or that
hold a member named `up1x.dev/unknown`, are refused with `-32016` and the
reason `InvalidOutput`. A `runToken`, when given, must be live on the
calling instance. The write is a compare-and-swap on the stored object,
retried by the kernel; the answer carries the new `resourceVersion`. One without
a `runToken` is refused with `-32018` and the reason `ObjectChanged` while the
plugin reconciles an object that changed since ([below](#objectreconcile)).

### secret/resolve

`secret/resolve` gives the plugin of a Run the value of the key of a
Secret, named `{secret, key}` as a spec writes the reference. It is
answered only with a `runToken` live on the calling instance, so only
during an invoke, and only for a reference that one of these holds:

- the effective spec of the target of the Run, in a field whose
  `x-up1x-ref` is the kind Secret;
- the effective spec of an object that the target refers to directly
  through a field with `x-up1x-ref`, a slot included, in such a field of
  that object. One hop only: what that object refers to does not count;
- the inputs of the Run or the answers to its Inputs, for a temporary Secret of that Run;
- for a step, a sensitive input that passes on a reference of the object or of
  the Run whose step it is, or of a sensitive output of a step before it ([`../secrets.md`](../secrets.md#secrets-of-steps)).

A reference that an input marked `x-up1x-sensitive` holds is not looked for in the
objects that the target refers to, nor as the password of a privilege: whoever asks for a
Run would get the key that a plugin logs in to a Host with. So a plugin resolves each
reference in such an input, and leaves it to the kernel which ones the Run may have. The
target itself still counts: a plugin whose own objects hold what is not for the
caller refuses that itself, as `exec` does.

The plugin needs the permission `secret:resolve`, but for the password of the
privilege of its Run (`privilege: true`); without it the call is refused with
`-32010`, reason `MissingPermission`, before anything is looked up or recorded.
A Secret that no such field refers to is refused, even when it exists.
A key of a Secret whose value a secret source keeps is resolved by a
child Run on the source, which the call waits for
([`../runs.md`](../runs.md)); the errors that name the source say which
Secret and key, and which source, they are about.
The value is added to the mask of the Run before it is given
([`../secrets.md`](../secrets.md)), and every other call, given or refused, is
recorded in the audit log without the value ([`../store.md`](../store.md)):
a refused one with its `secret` and `key` masked, and one with `InvalidParams`
without them.

| Case | Code | Reason |
| --- | --- | --- |
| `runToken` not live on the instance | -32010 | `InvalidRunToken` |
| `secret` that is not the name of an object, or a `key` that is empty or has more than 253 characters | -32602 | `InvalidParams` |
| reference held by none of these fields | -32010 | `SecretNotReferenced` |
| on a server, reference that nobody who may use the Secret applied | -32010 | `SecretNotGranted` ([`../rbac.md`](../rbac.md#the-secrets-granted-to-an-object)) |
| reference held only by a field marked `x-up1x-privilege-secret` of an object that is not the place of a Run with privilege root | -32010 | `PrivilegeSecret` |
| `privilege: true` from a Run given no password: not root, or `privilege.password: false` | -32010 | `PrivilegeNotGiven` |
| no Secret of that name | -32019 | `SecretNotFound` |
| key the Secret does not declare | -32019 | `SecretKeyNotDeclared` |
| key without a value | -32019 | `SecretValueNotSet` |
| secret source not found: no installed kind, or no object, of the name the Secret gives | -32019 | `SecretSourceNotFound` |
| kind of the secret source does not implement `secretsource.up1x.dev/v1` | -32016 | `SecretSourceNotImplemented` |
| secret source, for a Run that ended, or that is being cancelled or timed out | -32018 | `ParentEnding` |
| secret source not `Ready`, or what it refers to not ready, retryable | -32020 | `SecretSourceNotReady` |
| root files make `resolve` of the secret source write | -32010 | `SecretSourceNotReadOnly` |
| root files make `resolve` of the secret source need root | -32010 | `SecretSourceNeedsRoot` |
| secret source that already resolves a value for the Run, or a chain longer than 5 | -32010 | `SecretSourceCycle` |
| the child Run that resolves the value did not succeed | its code, or -32603 | `SecretSourceFailed` |
| the key of the store cannot be read | -32603 | `SecretKeyUnavailable` |
| the stored value cannot be read or opened, such as a damaged sealed value | -32603 | `SecretValueUnreadable` |

A field marked `x-up1x-privilege-secret` holds the password of a
privilege, which only the Run that needs it may resolve: an executing Run
with privilege root whose obligations are met and whose place is the
object holding the field.

### object/get, object/list and object/watch

`object/get` gives the plugin an object, by `apiVersion`, `kind` and
`name`, with its effective spec and its status. Values of Secrets are
never in it: a spec holds references `{secret, key}`. Within a Run, with a
`runToken` live on the calling instance, it gives the target of the Run,
an object that the target refers to directly through a field with
`x-up1x-ref`, a slot included, as the last rendering of the target found
it (one hop only, as with `secret/resolve`), or an object of a kind the
plugin owns. A Command reads the Host it runs on this way. Outside a Run,
without a `runToken`, the plugin reads as `plugin:<name>`, and only
objects of the kinds it owns.

`object/list` gives a page of the objects of a kind the plugin owns, in
the order of their names: 500 by default, 1000 at most. `continue` asks
for the next page. `resourceVersion` is where to watch from.

`object/watch` waits up to 20 seconds for the next change of an object of
a kind the plugin owns after `resourceVersion`, or from now on without
one, and answers with the change, or with none once the wait ended, and
the `resourceVersion` to watch from next. A change is `ADDED` or
`MODIFIED` with the object as it stands now, or `DELETED` with its kind
and metadata only. An instance that watches is not stopped as idle.

| Case | Code | Reason |
| --- | --- | --- |
| `runToken` not live on the instance | -32010 | `InvalidRunToken` |
| within a Run, neither the target, nor an object it refers to directly, nor one of a kind the plugin owns | -32010 | `ObjectNotReferenced` |
| `object/get` outside a Run, `object/list` or `object/watch`: a kind the plugin does not own | -32010 | `NotOwner` |
| no such object | -32019 | `NotFound` |
| a `resourceVersion` whose changes are no longer kept: list again | -32013 | `Compacted` |
| a `continue` or `resourceVersion` the kernel did not give | -32602 | `InvalidParams` |

### Privilege

`action/invoke` of an action that runs with privilege root carries
`privilege: {password}`, and only such an invoke does. `password: true`
says the kernel gives a password; `false` says the place takes none
([`../runs.md`](../runs.md#privilege)). The plugin asks for it only when
sudo asks: `secret/resolve` with `{runToken, privilege: true}` and no
reference. The kernel picks where it comes from (the Input, its cache, or
the Secret of the place); the plugin need not know. The value is masked
like any secret. Once sudo accepted it, the plugin calls
`privilege/accepted` with its `runToken`, and only then may the kernel
cache it; a password sudo refused is never reported. A Run that reports
it before `secret/resolve` gave it the password is refused with `-32010`
`PasswordNotResolved`, and nothing is cached; with no password at all,
`PrivilegeNotGiven`. Sudo that asks for a
password the invoke was not given fails the Run with `-32010`
`SudoPasswordRequired`, without running the program.
A key that a Secret no longer declares is refused even when the store
still holds a value written for it. Values from a secret source arrive
in a later version.

### Programs of an agent

`action/invoke` carries `fromAgent: true` when an agent asked for the Run, chose
its inputs, or was the last to write the spec of its target or of a Run above it
([`../runs.md`](../runs.md#programs-from-an-agent)). The plugin then marks each
program that it runs on a machine for the Run, as
[`../plugins.md`](../plugins.md#programs-of-an-agent) says.

### action/privilegedArgv

`action/privilegedArgv` asks what an action with privilege root gives to
sudo when it runs on an object, sent with its effective spec. `up1x doctor
--sudoers` makes rules of sudoers from the answers
([`../cli.md`](../cli.md#sudoers)). It comes outside a Run, without a
`runToken`: the plugin only reads the params, and runs no tool, resolves no
secret and changes nothing. In a kernel that runs as root it goes to the
instance that runs as `runAs`.

The answer is `argv`, the program by its absolute path and its arguments,
when every Run of the action on that object gives exactly these to sudo and
passes no variables, with `dir`, the folder it runs in, relative to the
workspace unless it is absolute, and left out for the workspace itself;
otherwise `message` says why not. The kernel decides
by itself whether a rule may name that argv, and shows the message as one
line, without control characters. The message never holds the value of a
variable or a secret. A plugin that answers `-32601`, as the SDK does for
an action without a handler, gets no rule. The kernel waits 5 seconds for
an answer, and 30 seconds for all the answers of one `api/sudoRules`; an
action without an answer in time gets no rule.

### object/validate

An apply asks `object/validate` of the plugin that owns a kind, when the
manifest of its Package lists the kind in `roles.kinds`, for each object
of that kind that the apply writes, once the object has passed the schema
of its kind and before anything is stored (see
[`../apply.md`](../apply.md#validation-by-plugins)). It comes outside a
Run, without a `runToken`, and goes to the instance that runs as `runAs`
in a kernel that runs as root: the plugin only reads the params, and runs
no tool, resolves no secret and changes nothing.

The params hold the object with its effective spec, and in `refs` the
objects it names in its fields with `x-up1x-ref`, slots included, each
with the events that the Definition of its kind declares. The objects
those name in turn are left out. An object that waits for the outputs of
others is not validated until they are known, nor are the objects of a
Package that the same apply installs or changes.

`problems` refuse the apply with `-32016` and the reason `InvalidSpec`;
`data.details` holds `{target, plugin, problems}`, each problem a `field` as a
JSON Pointer within the object and a `message`. An error, a plugin that
cannot start, or no answer within 30 seconds refuses the apply with
`-32015` and the reason `ValidationFailed`. Nothing is stored in either
case. `calls` name, for an object of a kind with an orchestrating
action, the actions it may run as child Runs (see
[`../rendered.md`](../rendered.md#calls-of-an-orchestrator)); for any
other object they refuse the apply with `InvalidSpec`, as does a call
with `retry: true` to a literal target whose action is not idempotent, and
one whose `timeoutMs` is longer than the `maxTimeout` of its action. With
`field`, the JSON Pointer of the call, the error names its place.
The SDK answers with no problems
for a kind without a validate handler, and the kernel takes a plugin that
answers `-32601` (method not found) the same way: the object is valid.

### secret/mask

`secret/mask` adds values derived from secrets, such as a token made
from a resolved password, to the mask of the Run, with the same
`runToken` rule. An empty string is ignored. A restart of the kernel empties
the mask, so every invoke adds the values it uses, also those that the dry
run or an invoke before it added ([`secrets.md`](../secrets.md#masking)).

### run/checkpoint

`run/checkpoint` keeps the checkpoint of a Running Run, with the same
`runToken` rule: the whole object, in place of the one before, masked
like the log of the Run. Every later `action/invoke` of the Run carries
it in `checkpoint`, after a restart of the kernel, an Unknown outcome or a
wait, so that the action goes on from there. The kernel answers `{}` once
it is kept. A checkpoint of more than 64 KiB as JSON, or with a number
that breaks the number rule, is refused with `-32602`
`InvalidCheckpoint`, and a Run that is not Running with `-32018`
`NotAnswerable`.

### Orchestrators

An action with `orchestrates: true` runs the steps of its object as child
Runs through `run/create`, each with the key `<parentRun>/<step>`, and
ends an invoke that waits for them with `-32020` `Waiting`, whose
`data.details` is `{runs, wakeAt}`: the child Runs it waits for, and when
to invoke it again at the latest. No invoke stays open while it waits.
The kernel invokes it again, with the same `attempt` and its last
checkpoint, once one of the Runs ended or `wakeAt` came; `run/create`
with the key of a step then returns the child Run of that step, with its
phase and outputs. Each Run in `runs` must be a child of the Run that
waits. Waiting for no Run and no time fails the Run with the reason
`NothingToWaitFor`, and details that are not `{runs, wakeAt}`, a `wakeAt`
that is no RFC 3339 time, or a Run that is no child of the Run, with
`InvalidWaiting`, both with code `-32602`; another action that ends with
`-32020` fails with that error. An orchestrator that asks a person uses `input/request`
and `-32011`, as any action that may ask.

A Run that retries one of an orchestrator, a redrive
([`../runs.md`](../runs.md#retrying-a-run)), is invoked as a new Run,
without the checkpoint of the Run it retries. `run/create` with the key
`<parentRun>/<step>` of a step that succeeded in that Run returns the
child Run that succeeded, with its phase and outputs, so the plugin goes
through its steps from the first and only the steps that did not succeed
run. That child's `parentRun` is the earlier Run, and `Waiting` may name
it.

### input/request

An action asks a person for an Input with `input/request`: a `text`, one
of the options of a `choice` (listed as `schema.enum`), or a `secret`. It
gets the name of the Input and then ends `action/invoke` with `-32011`
`AwaitingInput`. The Run waits in `AwaitingInput`. Once every Input it
asked for is answered, the kernel invokes the action again with the same
`idempotencyKey`, `attempt` one higher, and `answers`: by Input name, the
text, the option chosen, or for a `secret` a reference `{secret, key}` to a
temporary Secret of the Run, which the action resolves with
`secret/resolve`. An attempt after a retry carries the same answers.

| Refusal | Code | Reason |
| --- | --- | --- |
| the effective traits of the action are not idempotent (`effect` `none` or `read`, or `write` with `idempotent: true`) and it does not orchestrate | -32010 | `InputRequestNotAllowed` |
| a dry run, or a Run that resolves a value for another Run | -32010 | `InputRequestNotAllowed` |
| `type: approval`: approval is asked for by the kernel before the action, through a Policy | -32010 | `InputTypeNotRequestable` |
| another type, no prompt, a `secret` with a schema, a `choice` without `schema.enum`, a schema that does not compile | -32602 | `InvalidParams` |
| the Run is not Running | -32018 | `NotAnswerable` |

The Input expires after 24 hours. A rejected Input denies the Run
(`Rejected`), an expired one expires it (`Expired`), and a changed digest
makes it Stale, as for an approval. An invoke that ends with `-32011`
without a pending Input it asked for fails the Run with the reason
`NoInputRequested`. Inputs an attempt asked for that are still pending
when it ends any other way become Stale.

### blob/get

`blob/get` reads a part of a blob that the Run was given, with the same
`runToken` rule: `length` bytes (at most 8 MiB, the most when left out)
from `offset` on, as base64, with the size of the whole blob. Fewer bytes
come only at the end, and none when `offset` is the size. A Run is given
the files and folder snapshots (`up1x-file` and `up1x-dir`) of the
effective spec of its target and of the objects that target refers to, one
step away, when the Run is made, never those that only the children of a
Composition hold; the `planRef` it was approved with
(`approvedPlan`); and the blobs it wrote itself, such as the blobs of its
plan. Any other digest, a blob of another Run or the file of another
object included, is refused before a byte of it is read. The kernel does not
know which part of a blob is a secret: the plugin adds the secrets it reads
from one, such as a `planRef`, with `secret/mask` before it writes them
anywhere.

| Refusal | Code | Reason |
| --- | --- | --- |
| a digest the Run was not given, or one gone since | -32010 | `BlobNotGiven` |
| a negative offset, a length above 8 MiB, an offset past the end | -32602 | `InvalidParams` |

### run/create

`run/create` asks for a Run. Its `target` is an object by kind and name,
or a reference `<kind>/<name>`, such as `command/hello` or
`command.exec.up1x.dev/hello`, which the kernel resolves as it resolves
the field of a reference; a kind it does not know, or an object that does
not exist, is `NotFound`. The target is not a reference of the object of
`onBehalfOf`: deleting it is not refused. It needs the permission
`runs:create:<group>/<Kind>` for the kind of the target, or
`runs:create:*`. The kernel, never the plugin, fills in who the Run is
for, its surface, its depth and its cause; `createdBy` is
`plugin:<name>`. `timeoutMs`, from 1 to 604800000 (168 hours), bounds
each invoke of the Run in place of the timeout of its action, as the
timeout of a step of an orchestrator does, and may be longer, up to the
`maxTimeout` of the action ([`../package.md`](../package.md)); the Run
keeps it in `spec.timeoutMs`. The Run is judged by Policy as its origin principal, like
any Run, and the plugin gains no right through it.

With a `runToken`, the new Run is a child of that Run: the origin
principal of its parent (an agent's when the action of the parent is
`agentic`, or orchestrates and an agent set the spec of its target last),
one deeper, the surface of its parent or `orchestrator` when the action of
the parent orchestrates. An `idempotencyKey` that starts with
`<parentRun>/` returns the child of the same parent with that key, whatever
its phase, an action that only reads included. The child of an
orchestrator must have such a key, and must be one of the calls of the
spec of its target. A step is retried with a new key, such as
`<parentRun>/<step>/<n>`. Whatever its key, a new child on a target and
action on which an earlier child of the same parent failed, was cancelled
or expired (an Unknown answered `assume-failed` is Failed) is made only
when the effective traits of the action are idempotent. A child whose target holds a lease taken by a Run it descends
from fails `-32012` with the reason `HeldByAncestor`, without waiting.

Without a `runToken`, `onBehalfOf` is needed: `<kind>/<name>` of an
object of a kind the plugin owns. The origin principal is the last one to
set the spec of that object (the owner for a built-in object of a
Package; an agent stays an agent), at depth 0. It is the Run of a
controller: surface `controller`, `causedBy: {apply: {principal,
revision}}` of that last spec, and while a Run of the same target, action
and `onBehalfOf` from a controller has not ended, `run/create` returns it
with `existing: true`. So it does for 10 minutes after the last such Run ended `Denied`,
`Failed`, `Expired` or `Cancelled`, but not `Stale`, unless the generation of the target changed since: a drift that stays would
otherwise make another Run, and ask for another approval, at each reconcile.

With an `event`, `<source>/<id>` of an event in the event log, the Run
is caused by that event, as a Trigger asks for it: outside a Run only,
with the origin principal of `onBehalfOf` as above, surface `event`, and
`causedBy: {run, event}`, where `run` is the `up1xrun` of the event. Its
depth is one more than that Run had when the event was logged, even once
that Run is gone, or 0 for an event born from no Run, as for a controller.
An `idempotencyKey` starts with `<name>/<source>/<id>/`, the name of the
object of `onBehalfOf` and the event, as in `<name>/<source>/<id>/<index>`.
It returns the Run already made with it on behalf of the same object, in
a namespace of its own that no key of a person enters. Such a Run is not a controller's: it
does not wait for a converge and is not returned for the same target. On
a kernel of one user, the origin principal sees the object of every event.

| Case | Code | Reason |
| --- | --- | --- |
| `runToken` not live on the instance | -32010 | `InvalidRunToken` |
| no `onBehalfOf` outside a Run | -32602 | `InvalidParams` |
| `event` within a Run, or not of the form `<source>/<id>` | -32602 | `InvalidParams` |
| `event` not in the event log | -32019 | `EventNotFound` |
| with `event`, an `idempotencyKey` that does not start with `<name>/<source>/<id>/` | -32016 | `InvalidKey` |
| no permission `runs:create` for the kind of the target | -32010 | `MissingPermission` |
| `onBehalfOf` of a kind the plugin does not own | -32010 | `NotOwner` |
| target or `onBehalfOf` not found | -32019 | `NotFound` |
| no one recorded as setting the spec of `onBehalfOf` | -32016 | `NoApplier` |
| a Run deeper than 5 | -32010 | `DepthExceeded` |
| `timeoutMs` is longer than the `maxTimeout` of the action | -32016 | `TimeoutTooLong` |
| the delete or the adopt of the lifecycle of the target, as `api/run` | -32010 | `LifecycleAction` |
| a controller's Run while the converge of the generation of the target has not ended, retryable | -32012 | `ConvergePending` |
| a controller's Run on behalf of an object that changed since the reconcile of it that is under way was sent | -32018 | `ObjectChanged` |
| a controller's Run, not a dry run, of the converge of a target with the annotation `up1x.dev/ownership: observed` | -32010 | `Observed` |
| sensitive inputs (not supported yet) | -32016 | `InvalidInputs` |
| a child of an orchestrator that is none of its calls | -32010 | `CallNotListed` |
| a child of an orchestrator whose key does not start with `<parentRun>/` | -32016 | `InvalidKey` |
| a new child of an orchestrator on a target and action that are not idempotent, after a child of the same parent on them failed, was cancelled or expired | -32010 | `RetryNotIdempotent` |
| in a redrive, a child whose step succeeded in an earlier Run with another digest than it would run with now | -32018 | `StepChanged` |
| a child of an orchestrator whose target has another generation than when the parent started | -32018 | `SpecChanged` |
| a child of a Run that ended, or that is being cancelled or timed out | -32018 | `ParentEnding` |

A Run made by `run/create` is refused, as any Run, for an unknown action,
inputs that do not fit, or an idempotency key taken with other inputs.

### event/emit

`event/emit` adds a CloudEvent 1.0 in the JSON format to the event log
([`../events/README.md`](../events/README.md)). It needs the permission
`events:emit`. An event with the `source` and `id` of one already in the
log is kept once, so a source that gives the same `id` to the same
happening, also after a restart, adds it once. The `source` is the name of
an object of a kind the plugin owns, such as one of its Sources, and of
no kind another plugin owns, so that no plugin speaks for another. Within a
Run (`runToken`), the kernel sets the extension attribute `up1xrun` to the
name of the Run and masks the secrets the Run resolved in `data` and in
every attribute but `specversion` and `source`; outside a Run, `up1xrun`
is removed. The fields that the `events` of a Definition of
a kind the plugin owns mark `x-up1x-sensitive` for the `type` of the event
are masked as well.

| Refusal | Code | Reason |
| --- | --- | --- |
| no permission `events:emit` | -32010 | `MissingPermission` |
| a source that is no object of a kind the plugin owns, `system` included, or that is also an object of a kind another plugin owns | -32010 | `NotOwner` |
| not a CloudEvent 1.0, `data_base64`, or a number that has to be a string, as it is beyond 2^53-1 or has more digits than a 64-bit float keeps | -32602 | `InvalidEvent` |
| the workspace is not loaded, retryable | -32020 | `WorkspaceNotLoaded` |

### event/watch

`event/watch` reads the event log after `cursor`, oldest first, only the
events of `source` when it is given (`system` for the events of the
kernel). It needs the permission `events:watch`. Without a `cursor` only
the events from now on follow. When there is no event yet, the kernel
waits up to 20 seconds and then answers with none, or with `noWait: true` at once,
which without a `cursor` tells where the log ends; an answer holds no more than
8 MiB of events, but at least one; the plugin calls again
with the `cursor` of the answer, which it keeps, for instance in the
status of its object, to go on after a restart. When events after the
`cursor` left the log before they were read, the answer starts with the
oldest event the log holds and carries `lost: true`.

| Refusal | Code | Reason |
| --- | --- | --- |
| no permission `events:watch` | -32010 | `MissingPermission` |
| a cursor that is not a number | -32602 | `InvalidParams` |

### source/start and source/stop

A plugin serves as event sources the kinds its manifest names in
`roles.sources`, which must be kinds it owns. The kernel sends
`source/start`, outside any Run, for every object of such a kind: when
the kernel starts with what an apply installed, when the object is
created or its spec changes (a new `generation`), and again on a new
instance after the instance it ran on stopped or was replaced. The
object carries its effective spec and the status the plugin last wrote,
so a source goes on after the cursor it keeps there with `object/status`.
A `source/start` for an object whose source already runs replaces it.
`source/stop` comes when the object is deleted, its kind is no longer a
source, or the source moves to another instance, and before the `source/start` for a
new `generation`: the sources of the objects that changed together, as in one apply,
all stop before one of them starts, so none takes, as it was, what another emits as
it is now. `source/start` answers
at once, and the source runs in the plugin until it is stopped or the plugin is shut
down. `source/stop` answers only once the source has ended, with the last status that it
writes: what starts after that relies on it.

Only the instance that serves calls outside a Run gets them, never the one
that keeps root. An active source keeps its instance from being stopped as
idle, but never keeps the kernel alive: sources run only while the kernel
does. A `source/start` answered with an error is sent again 30 seconds
later, or at once when the object changes or the instance starts again;
`source/stop` is sent for every object whose source a `source/start`
started on the instance, even when a later start failed. The plugin keeps
a source running until `source/stop`: one that ends on its own runs again
after a backoff, as the SDK does.

### source/request

With the capability `webhook` the answer to `source/start` may ask for the
requests of a webhook: `path`, below `/hooks/` of the server
([`server.md`](../server.md#webhooks)); either `verify`, which says how they are
signed, or `insecure: true`; and `idHeader`, the header that names a delivery.
`verify.secret` is a reference that a field with `x-up1x-ref` in the spec of the
object holds, one to a Secret whose value the store keeps. The kernel reads that
value itself and never gives it to the plugin.

A webhook that is none of that is refused, as is one whose `path` another object
has. The object is then `Ready=False`, reason `WebhookRefused` or
`WebhookPathTaken`, and `source/start` is sent again as after an error. The store
keeps which object has a path, so it stays with that object, also while its source
does not run and when the kernel starts again, until the object is gone, is no
source any more, or gives another path or none.

While the Secret cannot be read, or was not granted to the object, the source runs
but takes no request, and the object is `Ready=False`, reason `WebhookRefused`,
until it can. A value that a secret source keeps cannot be read either
(`SecretFromSource`), as only a Run asks one. The plugin cannot write over the `Ready` of the kernel; the one that
it wrote last comes back in its place.

The kernel sends `source/request`, outside any Run, for each request that is
verified, with what names the delivery as `id`. The plugin answers once it has
added the event with `event/emit`, whose `id` it makes of that one; only then is
the sender told that the request arrived. An error, or no answer within 10
seconds, tells the sender to try again.

### object/reconcile

A plugin serves as a controller the kinds its manifest names in
`roles.controllers`, which must be kinds it owns. The kernel sends
`object/reconcile`, outside any Run, for every object of such a kind: once
when the kernel starts with what an apply installed, once on each new
instance, whenever the object changes (its spec or its status), and again
a minute after its last reconcile when nothing changed. What the
reconcile itself writes asks for no other. A reconcile answered with an
error is sent again 30 seconds later, or at once when the object changes.
Reconciles of different objects may run at the same time; an object never
has two at once: when the kernel gave up waiting for one after 30 seconds,
the plugin refuses another for the same object with `-32018`, reason
`AlreadyReconciling`, until the first ends, and the kernel sends it again
as after any error. The object carries its effective spec and its status.

A reconcile only reads the tool and writes what it found with
`object/status`, such as the condition `Ready` `False` on a drift. No
method writes a spec. Every change goes through a Run the plugin asks for
with `run/create`, on behalf of the object: while that Run has not ended,
asking again returns it, as it does for a while after one that failed
or was refused, and while the converge of the generation of the object has not ended, it is refused with `ConvergePending`, so the
controller corrects drifts and the converge brings in changes of spec.

What a reconcile finds holds for the object as it was sent. Once the object
changed since, by a converge that wrote its outputs, a spec that was saved, or
an object made again under the name, the kernel refuses with `-32018`, reason
`ObjectChanged`, an `object/status` for it and a `run/create` on behalf of it,
on any target, that carry no `runToken`. Only what the plugin itself wrote with
an `object/status` without a `runToken` is no such change; a status it wrote
within a Run is one, since the tool changed with it. The plugin ends the reconcile then,
with that error or without: it is no failure, and the kernel sends the object
as it is now at once. This holds on for a reconcile that the kernel gave up
waiting for, until the plugin answers one of the object with anything but
`AlreadyReconciling`.

Only the instance that serves calls outside a Run gets it, never the one
that keeps root. An object of a controller keeps its instance from being
stopped as idle, but never keeps the kernel alive: controllers run only
while the kernel does.

## Errors

Every error up1x sends carries `data` as described by
[`error-data.schema.json`](error-data.schema.json): `reason` in CamelCase,
`retryable`, and optional `details`. An error from a plugin's
`action/invoke` fails the Run with its code, reason and message, which the Run
keeps up to 64 KiB each, and with details of up to 64 KiB
([`runs.md`](../runs.md#invoking-a-run)).

| Code | Name |
| --- | --- |
| -32700 | ParseError |
| -32600 | InvalidRequest |
| -32601 | MethodNotFound |
| -32602 | InvalidParams |
| -32603 | InternalError |
| -32010 | Denied |
| -32011 | AwaitingInput |
| -32012 | Locked |
| -32013 | Expired |
| -32014 | Stale |
| -32015 | Unknown |
| -32016 | InvalidInput |
| -32017 | Timeout |
| -32018 | Conflict |
| -32019 | NotFound |
| -32020 | Waiting |
| -32021 to -32029 | reserved |

The range -32000 to -32099 belongs to up1x.

An error that names no reason of its own has the reason `InternalError`. The
Go SDK also answers with these:

| Case | Code | Reason |
| --- | --- | --- |
| the plugin has no handler for the action, or for the kind of a source, a webhook or a controller | -32019 | `NoHandler` |
| `source/start` after `shutdown` | -32019 | `ShuttingDown` |

## Examples

[`examples/`](examples/) holds a valid payload for each schema. The file
`<schema>.json` or `<schema>.<case>.json` is valid against
`<schema>.schema.json`.
