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

## Errors

| Code | Reason | When |
| --- | --- | --- |
| -32010 | `KindNotApplicable` | A kind that the field manager may not write |
| -32010 | `ReservedLabel` | A label or an annotation under `up1x.dev/` |
| -32010 | `ForceByAgent` | An agent forces |
| -32018 | `FieldConflict` | Parts owned by other field managers; `data.details.conflicts` lists `{target, field, owner}`, `field` as a JSON Pointer such as `/spec/env` |
| -32018 | `DeletionInProgress` | The name is held by an object being deleted; `data.details` holds `{target, run}` |
| -32016 | `InvalidSpec` | An object that is not valid, or that is sent twice |

An apply that fails stores nothing.
