# Render

The kernel renders every object it keeps, from what is in the store,
never in a client. Plugins, Policies and the digest of a Run always use
the effective spec that render gives, and `/rendered` shows it with what
the kernel derives from it.

## Effective spec

The effective spec of an object of a kind from a Package is its declared
spec after these steps, in this order:

1. The Overlays that target the object are applied.
2. The defaults of the spec schema are filled in, and each member whose
   value is `null` where the schema does not accept `null` is dropped. A
   `null` in an array is kept. Only the schemas that always apply to a
   value count: those at its place and those that `$ref`, `$dynamicRef`
   and `allOf` add; a default inside `anyOf`, `oneOf`, `not`, `if`,
   `then`, `else` or `dependentSchemas` is never filled in. A
   default within itself is left out.
3. Each string value that is a `${...}` template is replaced by its value,
   with the variables `refs` and `project` (see
   [`expressions.md`](expressions.md)). Step 2 is then applied to the
   values the templates give.
4. The result is validated against the spec schema of the kind. A kind
   whose Definition writes no spec schema has the schema
   `{"type": "object", "properties": {}}`: its objects have no fields.
5. Each value that the schema marks `x-up1x-sensitive` is a reference to
   the key of a Secret, `{"secret": "<name>", "key": "<key>"}`. A value
   written as it is fails render.
6. Each path that a field with the format `up1x-file` or `up1x-dir` holds
   is replaced by what the file or folder holds (see "Files and folders"
   below). The path is validated in step 4 as the string it is.

The spec of an object of a kernel kind is effective as it is declared.

Render fails, with every problem at the JSON Pointer of the value it is
about within the object, when a template does not compile or evaluate,
when the result does not match the schema, and in the cases below.

## Files and folders

A field with the format `up1x-file` holds the path of a file, relative to
the workspace; one with `up1x-dir` the path of a folder. These fail
render:

- a path that leads out of the workspace, through a symbolic link as well;
- a path in a folder `.git` or in the folder `.up1x` at the root of the
  workspace, or that leads there through a symbolic link;
- a path that a template gives, or that is not known when the spec is
  applied, such as one a child of a Composition takes from the outputs of
  another child: the kernel reads the file when the spec is applied, so
  the path must be known then. A child may take it from the spec of its
  parent;
- a file that is not a regular file, such as a FIFO;
- an ignore file (below) that is there but is not a regular file, cannot
  be read or holds more than 1 MiB.

An apply reads the file and keeps its content as a blob, and the effective
spec holds `{"path": "<path>", "digest": "sha256:<hex>", "size": <bytes>}`
in place of the path. A file may hold at most 64 MiB.

For a folder, an apply takes a snapshot of the files in it and keeps it as
one blob, a tar archive, and the effective spec holds `{"path", "digest",
"files", "size"}`: the digest of the archive, the number of files and their
bytes together. A snapshot holds at most 10,000 files and 512 MiB. It
leaves out:

- every folder named `.git`, and the folder `.up1x` at the root of the
  workspace;
- what the `.gitignore` and `.up1xignore` files of the folder, of its
  folders and of the folders above it up to the workspace ignore. Their
  patterns follow the rules of gitignore: blank lines and lines that start
  with `#` match nothing; a trailing space counts only when a backslash
  quotes it; `!` includes again what an earlier pattern ignored, but never
  a file in a folder that is ignored; a `/` at the start or in the middle
  ties the pattern to the folder of its file, else it matches at any depth
  below it; a trailing `/` matches folders only; `*`, `?` and `[...]`
  never match `/`; `**/`, `/**` and `/**/` match any folders; a backslash
  escapes the character after it. The last pattern that matches decides,
  the patterns of a folder after those of the folders above it, and in one
  folder those of `.up1xignore` after those of `.gitignore`. Patterns from
  `.git/info/exclude` and `core.excludesFile` do not count.

A folder that a field names is always taken, though a file above it ignores it,
as is usual for what a build writes: a pattern of a folder above does not count
when it names a folder and matches the one taken, such as `dist/`, `dist` or
`build/**` for `build/dist`, or does so without the segments `*` and `**` at its
end, such as `dist/*`, `dist/**` and `dist/**/*`. It names a folder when the last
segment before those holds no `*`, `?` or `[`. Every other pattern from above
counts for what is in the folder: `.env` or `node_modules/`, and also `*` or
`d*`, so a list such as `*`, `!*/`, `!*.ts` leaves out all but what it includes
again. So do all patterns of the ignore files in the folder.

A symbolic link in the folder counts as the file it leads to, which must be
in the workspace and outside `.git` and `.up1x`; one that leads to a
folder fails render, unless the ignore files ignore it, as a folder. The archive
holds each file as a regular file, in the order of a walk of the folder,
with no time or owner and the mode 0644, or 0755 for an executable file, so
the same content always gives the same digest. A file that is ignored
changes nothing.

A changed file thus changes the effective spec, raises the generation and
starts a converge; a Run that was judged before is Stale. Runs take the
files as the latest apply read them: what the workspace holds since then
counts at the next apply. A Run reads the blobs with `blob/get`, and an
invoke carries a read-only copy of each folder (see
[`protocol/README.md`](protocol/README.md)).

## refs

A template reads another object through `refs["<key>"]`:

- `<singular>/<name>`, such as `service/db`, with the singular name of a
  kind from a Package: `names.singular`, or its Kind in lowercase when the
  Definition writes none;
- `<singular>.<group>/<name>` when two groups have kinds with the same
  singular name;
- `<name>` alone when exactly one kind from a Package has an object with
  that name.

A key that names no kind, or that may name several, fails render.

`refs["<key>"]` gives `{apiVersion, kind, metadata: {name, uid}, status:
{outputs}}` and nothing else of the object. While the object does not
exist, has no `status.outputs`, or has outputs that hold a value not known
yet, the object that reads it is not ready:
its condition `Ready` is `False` with the reason `RefsNotReady`, and it is
rendered again once the outputs are written. An object that is not ready
still shows how writes through the API shaped it, as far as its
declaration and the objects it reads or refers to show, in its
`apiContribution`.

An object may also no longer render once an object it reads changes: the
output it reads is not there, or its schema refuses the value. Its condition
`Ready` is then `False` with the reason `RenderFailed` and a message that
names the field and what is wrong. For a child of a Composition the parent,
which renders it, has the condition. The object keeps its last effective
spec and its `apiContribution`, gets no Run, and loses the condition once it
renders again. The status or the outcome of the Run that the outputs came
from is kept all the same, and so is the rendering of every other object that
reads them.

## References

A field whose schema has `x-up1x-ref` refers to another object:

| `x-up1x-ref` | The value |
| --- | --- |
| `{"kind": "up1x.dev/Secret"}` | `{"secret": "<name>", "key": "<key>"}` |
| `{"kind": "<group>/<Kind>"}` | `<singular>/<name>` or `<singular>.<group>/<name>` of that kind |
| `{"interface": "<group>/v<N>"}` (a slot) | `<singular>/<name>` or `<singular>.<group>/<name>` of a kind that implements the Interface |
| `{"interface": "<group>/v<N>", "many": true}` | an array of such values |

A value of another form fails render. A reference to an object that does
not exist is recorded as missing; it does not fail render.

The objects that an object reads through `refs` and those it refers to
are the objects its rendering depends on. They must not depend on it in
turn: objects that depend on each other in a cycle are rejected when they
are applied. So are children of one Composition that do, by the outputs that
their templates read, by fields with `x-up1x-ref`, or by way of the children of a
Composition among them; when an output that a child writes makes such a cycle,
the Composition is `RenderFailed`. When the outputs of an object change, the objects that
depend on it are rendered again.

## Objects of data kinds

The kernel writes the status of each object of a data kind when it
renders it:

- the condition `Ready`: `True`, or `False` with the reason `RefsNotReady`
  when an object that one of its fields with `x-up1x-ref` refers to does
  not exist;
- `status.outputs`: the effective spec without the values that the schema
  marks `x-up1x-sensitive`.

The `lastTransitionTime` of the condition changes only when its status
changes.

## Compositions

The kernel renders an object whose kind is a Composition (`owner:
{compose: true}`) into its children, one object for each item of
`compose`:

- **Spec.** The spec of a child is the `spec` of its template, with each
  `${...}` evaluated with the variables `self`, the parent with its
  effective spec, and the id of each other child, which gives `{apiVersion,
  kind, metadata: {name, uid}, status: {outputs}}` of that child. A value
  that reads a child that does not exist yet, or the outputs of one that
  has written none, is not known yet: it is kept as
  `{"up1x.dev/unknown": [<attributes>]}`, render does not fail, and it is
  not validated. The outputs of a child that exists and whose status the
  kernel writes, one that is data or a Composition, are those that this
  rendering gives it. The spec is then rendered as the spec of a declared
  object is, from step 2 on, and its text is never read as a template
  again.
- **Name.** `metadata.name` of the template, or `<parent>-<id>`. Two
  children with the same kind and name, or a child whose name an object
  that is not a child of this parent already has, fail render.
- **Labels.** The labels of the template, then those of the parent, which
  win, then `up1x.dev/parent: <singular>/<parent>`, which the kernel adds.
  The child has no annotations and is owned by the parent through
  `ownerReferences`. Overlays do not target children.
- **Writes through the API.** A parent that writes through the API shaped
  shapes its children, and a child shapes its parent in turn.

The effective spec of the parent covers those of its children: its
`digest` is taken over `{"spec": <effective spec>, "children": {<id>:
<digest of the child>}}`, so a change in a child alone changes the
digest and the generation of the parent. Its `stableDigest` is the same
with every value that a child reads from another child not known yet, so
that outputs that children write later do not change it.

The objects that the children depend on, and the children themselves,
count as what the parent depends on.

The kernel writes the status of the parent, here unless its kind converges it by an action of its
own, whose Run then does ([`apply.md`](apply.md#compositions)):

- the condition `Ready`: `True` when `composeStatus.ready` gives `true`,
  or, without it, when each child exists and its condition `Ready` is
  `True`. A child without that condition counts as ready when its kind has no
  `lifecycle.converge`, as such a kind may never write it: `Command`, `HttpApi`,
  `Workflow`. When no child has a converge, a child whose spec reads a value that is not
  known yet is not written ([`apply.md`](apply.md#compositions)), and the condition is
  `False` with a message that names it, also with `composeStatus.ready`. Otherwise it is `False` with the reason `ChildrenNotReady`, or
  `Suspended` when the parent has `suspend: true` and every child that is not ready
  has that reason.
  `composeStatus.ready` reads each child with `status.conditions`
  besides; a value it reads that is not known yet counts as not ready.
- `status.outputs`: what `composeStatus.outputs` gives, an object, or no
  outputs while a value it reads is not known yet.

## Actions

For each action of the kind, render derives from the effective spec:

- **Traits:** the traits of the Definition, each unwritten one as its most
  dangerous value, made heavier by each `traitsWhen` whose `when` holds for
  `self` and then by the `traits` of the root files. They are written
  complete. A `traitsWhen` whose `when` reads a value not known yet counts
  as holding. For an action of a Composition, the traits of the
  Definition are the heaviest of those of the actions its steps run, those of `finally` too,
  each field as the heaviest, with `idempotent` and `dryRun` true only
  when they are true for every step, and `runsPrograms` when it is for any,
  made heavier by the traits it writes: a step on a child has the effective traits of the action of
  that child, where a `traitsWhen` that reads a value another child gives
  counts as holding whatever that value is now, and a step on a slot those
  of the action of the object in the slot that implements the action of
  the Interface, or the most dangerous traits when the slot is empty or
  that object has not been rendered. A step on another object has the
  effective traits of the action of that object, or the heaviest traits that
  its Definition allows while there is none. What the action of a step leaves open is as the
  action with the steps [says](package.md#steps). For an orchestrating action they are
  the heaviest of the traits of its `calls` (below), made heavier by the
  traits it writes, or the most dangerous traits while its calls are not
  known.
- **Timeout:** the value of the field that `timeoutFrom.path` names, when
  it is not empty, or else the `timeout` of the action, or 5m. A value
  that is not a duration such as `10m` or `1h30m`, or that is longer than
  `timeoutFrom.max`, fails render. For an orchestrating action the
  timeout is that of one invoke, its `timeout` or 5m, and the value of the
  field that `timeoutFrom` names, when it is set, is `totalTimeoutMs`, the
  bound of the whole Run. A Run that a step gives another timeout has
  that one instead (`spec.timeoutMs`).
- **Logs:** the value of the field that `logsFrom.path` names, `stored` or
  `ephemeral`, when it is not empty, or else the `logs` of the action, or
  `stored`. An action whose `logs` is `ephemeral` stays ephemeral. Another
  value fails render.
- **Inputs:** for an action with `inputsFrom`, the JSON Schema that the
  field names, compiled under the rules of [`schema.md`](schema.md). A
  schema that does not compile fails render, with the field named. The
  inputs of a Run are validated and their defaults filled in with it.

A field is empty when the spec does not have it or its value is `null`.

A step that names its target as `<kind>/<name>` makes the object depend on that target: a
change of the traits of its action renders the object again, and the target is not deleted
while the object is there. A converge of the object waits for it when a step of that converge
runs on it ([`apply.md`](apply.md#converge)).

## Calls of an orchestrator

The plugin of a kind with an orchestrating action names, when it
validates an object ([`apply.md`](apply.md#validation-by-plugins)), the
actions that the object may run as child Runs: `calls`, each
`{apiVersion, kind, name, action, retry, timeoutMs, field}`, `name` empty for a target the
spec does not write literally, or `{target, action, retry, timeoutMs, field}` with the
target written `<kind>/<name>`, which the kernel resolves as it resolves
a reference when it takes the calls; one it cannot resolve refuses the
object. The kernel keeps them with the digest of
the effective spec they were named for, and uses them only while the
effective spec has that digest. Render resolves each call: the UID and
the digest of the effective spec of a literal target that exists, and
the effective traits of its action, or the heaviest traits the
Definition allows (its traits made heavier by every `traitsWhen`) for a
target that is not literal or does not exist. A call with `retry: true`
whose traits are not idempotent fails render, unless its action runs,
itself or through what it calls, an orchestrator whose calls are not known
for its effective spec: the traits are then the heaviest only for want of
them (`callsUnknown`). An apply renders the object again once the plugins
named their calls; where none does, only a Run refuses to run the step
again ([`runs.md`](runs.md)). A literal target is
something the object depends on: a change of its effective spec renders
the object again, and changes the digest of a Run of the object that has
not been invoked yet.

For a child of a Composition the plugin names them
when the first Run that runs the child is judged ([`runs.md`](runs.md)), not in an
apply; until then its action has the
heaviest traits. The Composition keeps those of a child that is not stored yet
in its `composed`. A change of what the calls name renders the Composition again,
and what they name is not deleted while the Composition is there. In a delete
of both, the Run that deletes it waits for the Composition as for a referrer
([`apply.md`](apply.md#delete)), unless it depends on the Composition itself. A
converge of the Composition does not wait for it, and it may read the outputs of
the Composition.

## `/rendered`

`/rendered` is a JSON object:

| Member | Value |
| --- | --- |
| `spec` | The effective spec. |
| `digest` | `sha256:` and the hex SHA-256 of the canonical JSON (RFC 8785) of the effective spec, or, for a Composition, of the effective spec with the digests of its children. |
| `labels`, `annotations` | Each key of the labels and annotations of the object, with the Overlays applied, mapped to `{value, origin}`. `origin` is `{fieldManager}` for a key that is declared, `{overlay, overlayOrigin}` for a key that an Overlay writes (`overlayOrigin` is `RootFile` or `API`), or `{kernel: true}` for a key that the kernel adds. An Overlay only adds labels, so a label comes from the first Overlay that writes it; an annotation comes from the last. |
| `apiContribution` | How writes through the API shaped the object; see below. Left out when none did. |
| `waiting` | `true` while the object waits for the outputs of others or does not render (`RenderFailed`): the other members, `spec` among them, are those of its last rendering. Left out otherwise. |
| `failed` | For an object that is `RenderFailed`, why it does not render, also while its plugin has written another condition `Ready`. Left out otherwise. |
| `actions` | Each action of the kind mapped to `{traits, reversibilityAssumed, idempotentAssumed, agentic, callsUnknown, callerDir, timeoutMs, totalTimeoutMs, logs, inputs}`: its effective traits, whether its Runs carry [the folder of the caller](runs.md#the-folder-of-the-caller) (`callerDir`), whether the traits are `irreversible` only because nobody wrote a `reversibility` ([`runs.md`](runs.md#what-a-person-types)), and not idempotent only because nobody wrote that (`idempotentAssumed`), whether it is agentic, whether they are the heaviest because the calls of an orchestrator it runs are not known, its timeout in milliseconds, the bound of a whole Run of an orchestrating action, its logs, and the JSON Schema of its inputs for an action with `inputsFrom`. |
| `calls`, `callsFor` | For an object with an orchestrating action, its resolved calls, each `{apiVersion, kind, name, action, retry, timeoutMs, field, uid, digest, traits, reversibilityAssumed}`, the last as in `actions`, and the digest of the effective spec they were named for. Left out while its plugin has named none for the spec. |
| `stableDigest` | For a Composition, the digest of its effective spec with the values that children read from other children not known yet. |
| `lifecycle` | For a Composition, the traits of its `converge` and its `delete`, each the heaviest of the traits of the actions that converge and delete its children. A step that none of its children has is left out, and so are those that its kind [names itself](package.md#a-lifecycle-by-steps), which are among `actions`. |
| `composed` | For a Composition, its children in the order of `compose`, each `{id, object, digest}`, with `calls` and `callsFor`, as below but not resolved, for an orchestrator among them that is not stored yet. |
| `refs` | The objects that the object refers to, each `{via, key, path, object, uid, digest, missing}`: first those it reads through `refs`, by key (`via` is `refs`), then those that its fields with `x-up1x-ref` name, in the order of the fields (`via` is `ref`, or `slot` for a slot, and `path` the JSON Pointer of the field within the spec). `object` is `{apiVersion, kind, name}`; `uid` and `digest` are the UID of the object and the digest of its effective spec, or `missing` is `true` when it does not exist. |

Each item of `apiContribution` has one of:

- `declaredBy`: the field manager that declared the object through the
  API;
- `field` and `fieldManager`: a top-level field of the declared spec that
  a field manager of the API owns. One that only an Overlay adds has none, and
  counts as the Overlay does;
- `overlay`: an Overlay that patches the object and was written through the
  API: one that the root files do not declare, or of whose `spec` they no
  longer own each field, as after `up1x apply -f --force`;
- `ref` and `via`: an object that the object reads or refers to, and the
  first item of its own `apiContribution`, so that the chain of objects
  that leads to the write shows.

A field manager writes through the API unless it is `up1x.yaml`, for the
root files, or `package/<name>`, for the built-in objects of a Package.
