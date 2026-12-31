# Manifests of the kernel kinds

The kernel kinds that manifests declare are Project, Package, Definition,
Policy, Role, RoleBinding, Secret and Overlay. The kernel writes Run, Input
and Plugin objects itself; a manifest of one of them is rejected.

The JSON Schema of the spec of each kind is in
[`kinds/<kind>.schema.json`](kinds/), in lowercase, such as
`kinds/rolebinding.schema.json`. The schemas follow the rules of
[`schema.md`](schema.md), so a field that no schema describes is rejected.
The examples in [`examples/`](examples/) are valid manifests.

Each kernel kind is also known by a lowercase singular and plural:
`project`/`projects`, `package`/`packages`, `definition`/`definitions`,
`run`/`runs`, `input`/`inputs`, `policy`/`policies`, `role`/`roles`,
`rolebinding`/`rolebindings`, `secret`/`secrets`, `overlay`/`overlays`
and `plugin`/`plugins`.

## Envelope

- `apiVersion` is `up1x.dev/v1alpha1`. Only a Definition may
  [leave it out](package.md#definitions-in-the-short-form).
- `metadata` has the shape of `ObjectMeta` of Kubernetes, and may only hold
  `name`, `namespace`, `labels` and `annotations`.
  - `name` is required. The name of a Definition is a DNS-1123 subdomain, at
    most 253 characters; every other name is a DNS-1123 label, at most 63
    lowercase letters, digits and dashes.
  - `namespace` is `default` or left out.
  - No key of a label or an annotation starts with `up1x.dev/`, which only
    the kernel writes, but for the annotation `up1x.dev/ownership`
    ([below](#ownership)).
  - `uid`, `generation`, `resourceVersion`, `ownerReferences`, `finalizers`
    and `deletionTimestamp` are written by the kernel and rejected in a
    manifest.
- `status` is written by the owner of the kind and rejected in a manifest.

## Ownership

The annotation `up1x.dev/ownership` says whether up1x creates and deletes what
an object describes:

- `managed`, as without it: up1x does.
- `observed`: up1x only reads it. It makes no Run of its converge by itself,
  and a delete or a prune only forgets it.

It has an owner like any other annotation ([`apply.md`](apply.md#field-managers-and-owners)).
No other annotation of a manifest changes what the kernel does, and no Overlay writes
this one. A Run that waits, for an approval or for its turn, becomes `Stale` when it changes.
The `object` and `oldObject` of a Policy or a Role do not have it.

A child of a Composition does not take the annotation, with either value: the Composition
converges and deletes it, so the apply is refused and names the parent. A child that its
parent [no longer renders](apply.md#compositions) takes it, and a delete then only forgets it.
When the parent has such a child again, as a new version of its Definition may, the parent
does not render (`RenderFailed`) for as long as the child is `observed`, nor does a
Composition that the parent is in: nothing converges or deletes any of them, and a delete is
refused. The error names the child. An apply of the child without the annotation, by the
field manager that wrote it, makes up1x manage it again; `managed` is refused as above.

`status.ownership` is `observed` while the annotation is, and `adopted` after an
[adopt](runs.md#adopting); otherwise the object has none.

## Values

- **Durations** (`timeout`, `maxTimeout` and `timeoutFrom.max` of an action, `timeout` of a
  step, `expiresIn` of a required Input) are whole positive numbers of hours, minutes and
  seconds, in that order and each at most once: `10m`, `24h`, `1h30m`, `90s`.
  There is no unit for days. `7d`, `10`, `0m` and `1.5h` are rejected, and so
  is a duration too long to represent.
- **Package version.** `version` is required and is a Semantic Versioning
  2.0.0 version, such as `0.1.3` or `0.1.0-alpha.1`, without a leading `v`.
- **Closed enums.** A value outside these lists is rejected:

  | Field | Values |
  | --- | --- |
  | `effect` | `none`, `read`, `write` |
  | `reversibility` | `reversible`, `compensable`, `irreversible` |
  | `privilege` | `user`, `root` |
  | `concurrency` | `object`, `kind`, `none` |
  | `logs` | `stored`, `ephemeral` |
  | Policy `decision` | `allow`, `deny`, `require` |
  | Policy `match.surfaces` | `cli`, `tui`, `web`, `mcp`, `chat`, `event`, `orchestrator`, `controller` |
  | Role `rules[].verbs` | `get`, `list`, `watch`, `apply`, `delete`, `run`, `approve`, `cancel`, `adopt`, `use` |
  | Project `profile`, Package `objects[].profiles` | `local`, `serve` |
  | `metadata.annotations["up1x.dev/ownership"]` | `managed`, `observed` |

- **Overlays.** `target` names its objects by exactly one of `name` and
  `labelSelector`. An object matches a selector when it declares every
  label of the selector, so an empty selector matches every object of the
  kind. `patch` is a JSON Merge Patch
  ([RFC 7396](https://www.rfc-editor.org/rfc/rfc7396)) of `spec`,
  `metadata.labels` and `metadata.annotations` only. A label in the patch
  is a string and never `null`, since an Overlay only adds labels, and no
  label or annotation key of the patch starts with `up1x.dev/`,
  `up1x.dev/ownership` included.
- **Project policies.** Each item of `policies` in a Project is an object.
  Its fields are checked by the policy engine.
- **Project shorthands.** A member of a Project spec that is not one of its
  fields holds objects of the kind that claims that key: a map from object
  names, which are DNS-1123 labels, to their specs. An item may have
  `metadata` with `labels` and `annotations`. `up1x`,
  `project`, `name`, `apiVersion`, `kind`, `metadata`, `spec` and `status`
  are never shorthand keys.

## Not supported yet

These have a valid shape but are rejected with a message that says they are
not supported yet:

- a second version of a Definition;
- a Package plugin of a type other than `exec`;
- the `values` of a Package;
- an action with `interactive: true`.
