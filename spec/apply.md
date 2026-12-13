# Apply

An apply stores the declared spec of objects. It never acts outside the
store: every effect comes from a Run.

## Field managers and owners

Each part of a declared object has exactly one owner, the field manager
that wrote it:

- each top-level field of `spec`;
- each key of `metadata.labels` and `metadata.annotations`;
- `metadata.ownership`.

An array or a nested object is owned whole. The object itself also
records the field manager that declared it first.

| Field manager | Who writes |
| --- | --- |
| `up1x.yaml` | The kernel, when it loads the root files of the workspace |
| `package/<name>` | The kernel, for the built-in objects of a Package |
| `cli`, `web`, `mcp`, ... | A client, named by its surface |
| `plugin/<name>` | A plugin |

Clients never send `up1x.yaml` or `package/<name>`: the API refuses them.

An apply is the whole intent of one field manager for each object it
sends:

1. A part it sends that no one owns becomes its own.
2. A part it sends with the value it has now keeps its owner, whoever
   that is. Numbers compare by value.
3. A part it sends with another value, owned by another field manager,
   is a conflict, unless the apply forces: the part then moves to the
   field manager that forces. An agent never forces, through any surface.
4. A part it owns and no longer sends is removed.

Each apply that changes the declared spec records a revision with the
origin principal and the field manager (see [`store.md`](store.md)).

## What an apply may write

| Kinds | Field managers |
| --- | --- |
| Package, Definition, Plugin, Run, Input | None: the kernel writes them |
| Project, Policy, Role, RoleBinding | `up1x.yaml` only |
| Secret, Overlay, kinds from Packages | Any |

A label or an annotation whose key starts with `up1x.dev/` is refused
from every field manager; only the kernel writes them. An apply never
writes `status`.

## Rendering

An apply renders each object it stores, with the Overlays that the store
holds, and then renders again the objects that depend on those whose
digest, outputs, actions or contribution through the API changed. The
objects of kernel kinds are stored first, then the objects from Packages
in the order of their dependencies; a cycle among them is refused. An
object that reads outputs not written yet is stored with `Ready=False`
and the reason `RefsNotReady`, and with how writes through the API shaped
it, so that the objects that refer to it see that.

An object that waits for its deletion (`status.deletionRequested`) and is
declared again no longer waits: the Run that deletes it becomes Stale with
the reason `Redeclared` while it has not been invoked. Once that Run is
Running, or its outcome is unknown, the object keeps its name until the
Run ends, and declaring it again is refused.

A dry run returns the same diff and stores nothing.

## Diff

An apply returns its changes as described by
[`diff.schema.json`](diff.schema.json): one for each object it sends, in
their order, then one for each object it rendered again. `diff` is a JSON
Patch (RFC 6902) of the effective spec.

## Applying the workspace

An apply of the workspace has the kernel read the root files itself, from
the workspace it manages; a client never sends their content. One apply
of a workspace runs at a time: the next waits for the store lease
`workspace-apply`, held for one minute and renewed every 20 seconds while
the apply runs, and then reads the files as they are. `up1x trust` takes
the same lease.

1. The kernel loads the root files, the file of the active layer and the
   local Packages, installs them into a catalog, resolves the objects
   written under shorthand keys and loads the Policies. Problems are
   refused with `InvalidSpec` and listed in `data.details.problems` as
   `{file, line, column, message}`.
2. It computes the lock (see [`lock.md`](lock.md)) and compares it with
   `up1x.lock`.
3. A workspace that the user does not trust as it is now, with no trust
   record or with a `up1x.lock` whose digest is not the one recorded, is
   refused with `WorkspaceNotTrusted`, before any plugin runs, also when
   it has no Package (see [`trust.md`](trust.md)).
4. A locked apply whose lock would change is refused with
   `LockOutdated`; `data.details.changes` describes each change in one
   line. Nothing is stored.
5. A lock that adds a Package or changes one (its source, version,
   content, the schema of a Definition, or a policy proposal it refers
   to) needs the user to confirm the install table, described by
   [`install.schema.json`](install.schema.json). The apply returns the
   table in `needsConfirmation` and stores nothing; the client shows it
   and applies again with `confirm` set to its `digest`. A table that no
   longer has that digest is returned again. An agent cannot confirm:
   `AgentCannotTrust`. Removing a Package, or a change of the Policies of
   the root files alone, needs no confirmation.
6. In one transaction, the kernel stores each Package, its Definitions
   (`status.origin: Package`, owned by the Package) and its Plugin;
   applies the built-in objects of each Package for the security profile
   of the Project, with the field manager `package/<name>` on behalf of
   the owner; then applies the objects of the root files and of the active
   layer with the field manager `up1x.yaml`. It records the active layer
   in the status of the Project, `status.layer`: `{}` for no layer,
   `{name}` for one.
7. Once the transaction commits, it writes `up1x.lock` when it changed
   and records the trust of the workspace with the new lock.

A Package whose kinds still have objects that the built-in objects of
the Package do not account for cannot be removed: `PackageInUse`, with
`{package, objects}` in `data.details`.

### Layers

A store with no record of the active layer, for a workspace with layer
files, is refused with `LayerRequired` until the apply names a layer or
no layer. An apply that names neither keeps the recorded layer. A layer
without a file is refused with `LayerNotFound`. Both list the layers of
the workspace in `data.details.layers`.

### What is no longer declared

An object that the store holds and that neither the root files, the
active layer nor the built-in objects of a Package declare any more:

| First field manager | What happens |
| --- | --- |
| `up1x.yaml` | Pruned, reason `NotDeclared` |
| `package/<name>` | Pruned, reason `NotBuiltIn`, such as a built-in object of another profile |
| Any other | Kept; the root files take back the parts they own |

An Overlay, Policy, Role or RoleBinding that is pruned is removed in the
same transaction, since it acts on nothing outside the store. The other
objects to prune are returned in `prune`, each with the parts that other
field managers own, for their deletion through a Run.

### Labels and Policies

Each change of an object from a Package lists the labels it lost,
`droppedLabels`, and the Policies whose `match` selected it by kind,
name and labels before and no longer does, `unmatchedPolicies`, such as
when the active layer changes.

## Errors

| Code | Reason | When |
| --- | --- | --- |
| -32010 | `KindNotApplicable` | A kind that the field manager may not write |
| -32010 | `ReservedLabel` | A label or an annotation under `up1x.dev/` |
| -32010 | `ForceByAgent` | An agent forces |
| -32018 | `FieldConflict` | Parts owned by other field managers; `data.details.conflicts` lists `{target, field, owner}`, `field` as a JSON Pointer such as `/spec/env` |
| -32018 | `DeletionInProgress` | The name is held by an object being deleted; `data.details` holds `{target, run}` |
| -32016 | `InvalidSpec` | An object that is not valid, or that is sent twice; root files or Packages with problems, listed in `data.details.problems` |
| -32010 | `WorkspaceNotTrusted` | A workspace that the user does not trust as it is now |
| -32010 | `AgentCannotTrust` | An agent trusts a workspace or confirms its Packages |
| -32018 | `LockOutdated` | A locked apply whose lock would change; `data.details.changes` |
| -32018 | `PackageInUse` | A Package removed while objects of its kinds exist; `data.details` holds `{package, objects}` |
| -32016 | `LayerRequired` | No layer recorded and the workspace has layer files; `data.details.layers` |
| -32016 | `LayerNotFound` | A layer without a file; `data.details.layers` |

An apply that fails stores nothing.
