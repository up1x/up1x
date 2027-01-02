# Checks

`up1x check` (`api/check`) looks for what is valid in a workspace but likely
not what its author wants, and for what an apply would refuse. It reads the
files as they are now, installs them and applies them in a transaction of the
store that is always rolled back, and looks at the result. It writes neither
the store nor `up1x.lock`, makes no Run, fetches nothing and starts no plugin, so a
workspace of somebody else can be looked at before the first apply.
So it does not find what only a plugin finds when it validates an object. An
agent may run it.

Packages from git must be trusted and in the cache:
`WorkspaceNotTrusted` and `PackageNotFetched`. A store without a record of the
active layer needs `--layer` or `--no-layer` when the workspace has layer
files, as for an apply. These are errors of the command, not findings. Files
that do not load come first: they are `InvalidSpec` findings, also in a
workspace that is not trusted.

Each finding has:

| Field | Value |
| --- | --- |
| `level` | `error` or `warning`. `up1x check` exits with 2 when there is an error. |
| `code` | The check, from the tables below |
| `message` | What is found |
| `suggestion` | What to do instead |
| `file`, `line`, `column` | Where it is written. Absent for an object that no file of the workspace declares. A finding about a child of a Composition is at the Composition. |
| `object` | The object, as `<Kind>/<name>` |
| `related` | With `StopsWithKernel`, the other objects that stop with it, as `<Kind>/<name>`: those that refer to it, such as the Triggers of a Source, and the outermost Composition of any of these that is a child |

A new check gets a row here and a test of a file that has it and one that does
not.

## What an apply refuses

| Code | Level | Finds |
| --- | --- | --- |
| `InvalidSpec` | error | Files or objects that are not valid: every problem of the files, or, once they load, the first object that does not fit its kind. |
| `FieldConflict` | error | A field that the files write and that another field manager owns. |
| `PackageInUse` | error | A Package, or a kind of one, that the files no longer have while objects of it exist that the Package did not bring. |
| `ObjectInUse` | error | An object that still refers to one that the files no longer declare, so the apply cannot delete that one. The finding is at the object that refers to it. |
| `RefsNotReady` | error | An object that the files no longer declare, that was run before and that reads the outputs of another one that has none, so the apply cannot delete it. One that was never run is forgotten, and is no finding. |
| `RenderFailed` | error | The same for an object that does not render for another reason, such as an output that it reads and that is not there. |
| `WaitsForDeletion` | warning | The apply is refused with `PackageInUse` or `DeletionInProgress` only until built-in objects of a Package, or objects that a Run deletes already, are gone. Some checks did not run: check again after that. |

Any other reason for which an apply refuses files ([`apply.md`](apply.md)) is
an error with that reason as its code. When the apply is refused, also for
`WaitsForDeletion`, the other checks read the objects as they are declared,
without the built-in objects of Packages and the children of Compositions. So
`AllowsAnyCommand`, `PolicyNeedsRuntimeValue`, `MissingReference` and `LayerDropsLabels` find
nothing then.

## Policies and Roles

| Code | Level | Finds |
| --- | --- | --- |
| `AllowsAnyCommand` | warning | An `allow` that frees an action with arguments of an object that a Package brings, `exec` or `exec-root` of `host/local`, from approval whatever the arguments are: it names the action, or the traits behind every approval that the action asks for, and matches for the owner, or an agent of theirs, on any surface without reading `run.inputs`. |
| `AllowsByLabel` | warning | An `allow` with `match.labels`, or a `when` that reads `object.metadata.labels`, that covers an action whose traits declare neither `effect` nor `reversibility`, such as `run` of a Command. An `allow` that names no action and neither `irreversible` nor `root` takes no approval away, and is no finding. |
| `ApprovalMerged` | warning | A `require` with a `from` other than the owner, a `quorum` over 1 or `selfApprove: false`, as written or as the profile `serve` gives it: in local mode the owner alone answers it. |
| `RoleNotInForce` | warning | Each Role and RoleBinding, which only `up1x serve` judges. On a server neither this nor `ApprovalMerged` is a finding. |
| `TimeWithoutZone` | warning | A call such as `getHours()` on a timestamp without a time zone, in a Policy, a Role or a `${...}` of a spec. `getSeconds` and `getMilliseconds` depend on no zone. |
| `UnguardedMapKey` | warning | A key of a map that the `when` of a Policy or a Role, reads without testing it with `has()` or `in` somewhere in the expression, reading it as an optional, or taking it from a macro over the same map. A `${...}` of a spec needs no check: an apply evaluates it. |
| `PolicyNeedsRuntimeValue` | warning | A Composition whose converge, delete or action has a node that a Policy cannot judge before the Run, for the owner or an agent of theirs ([`runs.md`](runs.md)). An action whose steps cannot be told without its inputs is left out. |

The Policies are those of the root files. Of a proposal of a Package that they
take, only `ApprovalMerged` is checked, without a place.

## Objects

The checks also look at the children of Compositions. The kernel knows no kind
of a Package: but for `MissingReference` and `DataNearLimit`, these checks come from the `up1x`
program that runs it.

| Code | Level | Finds |
| --- | --- | --- |
| `SecretInLog` | warning | A Command that names `.ssh`, `.aws`, `.env` or `.env.<name>` as a part of a path in `argv`, `script`, `env` or `workdir`, without `logs: ephemeral`. |
| `SecretInSpec` | warning | A variable in `env` of a Command or a Service whose name has `PASSWORD`, `TOKEN` or `SECRET` in it or ends in `_KEY`, in any case, with a value that is written there: neither empty nor a `${...}`. |
| `EventInArguments` | warning | A Trigger that puts a `${...}` over `event` in the input of an action that is the arguments of a command, the one marked `x-up1x-args`. An event that reaches them through the inputs of a Workflow, or in the `inputs` that a Command marks itself, is not found. |
| `InvalidVolume` | error | An item of `volumes` of a Service with neither `volume` nor `bind`. One that a template gives and that is not known yet is no finding. |
| `ServicesWithoutNetwork` | warning | A child Service with `backend: docker` that reads the outputs of another one, while the two have no Network in common. |
| `ProcessBackend` | warning | Each Service with `backend: process`. |
| `StopsWithKernel` | warning | An object of a kind that its plugin serves as an event source, a Source or a Trigger, on a local kernel without a kernel service: it works only while the kernel runs ([`kernel.md`](kernel.md#stopping)). One with `suspend: true` is no finding, nor is one that refers to another such object, as a Trigger does to its Source, which has it as `related`. A child of a Composition that is not written, as it reads a value not known yet, is none either ([`apply.md`](apply.md#compositions)). |
| `TriggerWaitsForApproval` | warning | An item of `run` of a Trigger whose Run waits for an approval each time, as the Policies are, since nobody asks for it at a terminal. When it runs a Workflow, the steps of that count, and of the Workflows that it runs in turn, and the finding names the step. The steps of an action of a kind count with that action, also one whose `when` reads an input. What a Policy decides by the inputs, which only the event gives, is not told, and neither is an action that the Policies deny. |
| `ConvergeAsks` | warning | A kind whose `lifecycle.converge` is an action with [steps](package.md#steps), one of which, or one below it, writes something of which nobody says whether it can be undone: neither its own action nor the one that holds the step. Each apply that changes an object of the kind asks for an approval then. The finding is at the action. |
| `TraitsTooLight` | warning | An `effect`, a `privilege` or `runsPrograms` that an action with [steps](package.md#steps) writes lighter than one of these has, or one below it: it changes nothing. A step whose target only a Run tells counts with what its Interface promises, and one that runs a Workflow does not count. The finding is at the trait. |
| `KernelInSystemService` | error | A Service with `scope: system` that runs `up1x kernel`. |
| `UnverifiedWebhook` | warning | A Source of type `webhook` with `insecure: true`. |
| `SourceReadsServer` | warning | A rule of a Role that grants `apply` on Sources without a `when`: one of type `file` or `poll` reads from the server ([`rbac.md`](rbac.md#sources-read-from-the-server)). |
| `MissingReference` | warning | An object that refers to one that no file declares and the store does not have: in a field with `x-up1x-ref`, a slot or `refs` of a `${...}`, or as the target of a step of a Workflow or of a Trigger, of a Trigger once its plugin named it. The finding is where the reference is written, in an Overlay too, or at the object when no file writes it, as for a child of a Composition. When one object of the kind has a name that is close, it is suggested. An apply warns of the same. |
| `DataNearLimit` | warning | A data kind with 80 % or more of the 1000 objects it may have, or an object of one whose effective spec takes 80 % or more of 64 KiB as JSON. Nothing refuses more yet. |

`up1x apply` also warns of `StopsWithKernel`, `TriggerWaitsForApproval` and `ProcessBackend` in
the objects that it makes or changes, or whose `related` it does. For `StopsWithKernel` it
offers the kernel service at a terminal ([`cli.md`](cli.md#offering-the-kernel-service)).

## Files and the store

| Code | Level | Finds |
| --- | --- | --- |
| `NestedWorkspace` | warning | Each folder with its own `up1x.yaml` or `up1x.yml`, but for those in `.up1x`, `.git` and `node_modules` and those in another nested workspace. |
| `UnquotedBoolean` | warning | A value written `on`, `off`, `yes`, `no`, `y` or `n` without quotes, in the entry file, an included file, a file of `policies` or any layer file ([`yaml.md`](yaml.md)). |
| `LayerDropsLabels` | warning | An object that loses labels, or that Policies no longer match, when the layer chosen is not the active one. |
| `OnlyInStore` | warning | An object that no file declares, as one written through the API: it is lost with the store. |
