# Apply

An apply stores the declared spec of objects. It never acts outside the
store: every effect comes from a Run.

## Field managers and owners

Each part of a declared object has exactly one owner, the field manager
that wrote it:

- each top-level field of `spec`;
- each key of `metadata.labels` and `metadata.annotations`.

An array or a nested object is owned whole. The object itself also
records the field manager that declared it first.

| Field manager | Who writes |
| --- | --- |
| `up1x.yaml` | The kernel, when it loads the root files of the workspace |
| `package/<name>` | The kernel, for the built-in objects of a Package |
| `cli`, `web`, `mcp`, ... | A client, named by its surface |
| `plugin/<name>` | A plugin |
| `composition` | The kernel, for the children of a Composition |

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

One field has a rule besides these, [`suspend`](#stopping).

Each apply that changes the declared spec records a revision with the
origin principal and the field manager (see [`store.md`](store.md)).

## Reverting an object

A revert applies the declared spec of an earlier revision of an object, as a
write through the API whose field manager is the surface of the caller. The
result is a new revision, and the converge follows as for any apply. Labels
and annotations are not part of a revision and stay.

A field that has the value of the revision keeps its owner. Each other field,
those that the revision does not have included, is set back:

- one that a person reverts moves to the surface, whichever client or plugin
  wrote it;
- one that another field manager owns is a conflict for an agent;
- one that the kernel writes, for the root files, a Package or a Composition,
  is a conflict for everyone, and so is one that the object no longer has
  because one of these removed it. For the root files the error says to change
  the file or git revert it.

As an apply does, a revert declares the object: one that waits for its deletion
no longer waits ([below](#rendering)). A kind that only the root files declare
is refused with `KindNotApplicable`, which says the same as above.

## Stopping

A field `suspend` in the spec of a kind, a boolean, means the same in every kind that
has it: while it is `true`, what the object stands for does not work, and nothing of it
is deleted. What that is, the kind says.

`suspend: true` written through the API stops an object for now, and in the files of
the workspace for good. So an apply of the files (`api/applyWorkspace`,
`api/updateLock`) takes back a `suspend` that neither `up1x.yaml` nor `package/<name>`
owns from each object that the files or a Package declare, also when nothing else
changes; the converge that this makes due starts it. The change of the object then has
`started: true`. With `saveOnly` it is left. An object that only the API declares keeps
its `suspend`.

Nothing else takes it back: not a new start of the kernel, nor a new rendering as what
the object refers to changed. While it is there, the object has a part that was written
through the API, so an `allow` does not count for it ([`runs.md`](runs.md)). A
revert to a revision that has it stops the object again.

The children of a Composition take their spec from their parent alone. A Composition
whose own spec has `suspend`, which its templates pass on, stops them through its
converge.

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
digest, outputs, actions or contribution through the API changed. One that
the apply sends is among these when it depends on an object that is rendered
again, and its change is then that of both renderings. The
objects of kernel kinds are stored first, then the objects from Packages
in the order of their dependencies; a cycle among them, or with objects that
are rendered again, is refused. An
object that reads outputs not written yet is stored with `Ready=False`
and the reason `RefsNotReady`, and with how writes through the API shaped
it, so that the objects that refer to it see that.

An object that does not render for any other reason refuses the apply with
`InvalidSpec`, which names it, and nothing is stored. That goes for the
objects the apply sends, and for one that it renders again and that rendered,
or waited, before.

One that was `RenderFailed` before the apply
([`rendered.md`](rendered.md#refs)) refuses nothing when the apply does not
send it, or sends it with the spec, labels and annotations that it has: what it
reads can thus be repaired while it fails. It stays `RenderFailed` and gets no Run, and its change, also with the
`op` `none`, has a warning that says why it does not render, without the
reason for a principal that may not get it. A file or folder that it names is
read again, and one that cannot be read is among the reasons. An apply that
changes what is installed is the exception: every object that does not render
refuses it.

An object that waits for its deletion (`status.deletionRequested`) and is
declared again no longer waits: the Run that deletes it becomes Stale with
the reason `Redeclared` while it has not been invoked, unless it deletes
another object, after which this one was to be forgotten. Once that Run is
Running, or its outcome is unknown, the object keeps its name until the
Run ends, and declaring it again is refused.

A dry run returns the same diff and stores nothing.

## Validation by plugins

Before it stores anything, an apply asks the plugin that owns a kind
from a Package, when its manifest lists the kind in `roles.kinds`,
whether each object of that kind that the apply writes is valid, with
`object/validate` ([`protocol/README.md`](protocol/README.md#objectvalidate)).
These are the objects it sends and changes, the objects it renders again
because an Overlay, an output or an object they refer to changed, and the
children of Compositions it renders. The kernel first computes the apply
as a dry run, so that plugins start and answer outside the transaction
that stores it. An object that its plugin refuses, or that its plugin
fails to answer for, refuses the whole apply; so does a plugin that is
installed and does not start. A plugin that answers that it does not
know `object/validate` (`-32601`) finds no problem. A dry run asks the
plugins too.

When an object to validate, its effective spec, labels, annotations or what
it refers to is not as a plugin validated it, nor as it was before the apply,
by the time the apply stores it, because another write came in between, such as
the outputs of a Run that ended, nothing is stored, and the kernel does the apply
again, which validates it anew. After the third time it is refused with
`ValidationStale`.

The answer for an object of a kind with an orchestrating action also names
its calls, which the apply keeps with the object
([`rendered.md`](rendered.md#calls-of-an-orchestrator)). An object that is
not validated keeps the calls named for its effective spec before; once
that spec changes, it has none until its plugin names them again: an apply
that validates it, or a Run of the object, which asks before it is judged
([`runs.md`](runs.md#runs-of-an-orchestrator)).

Not validated:

- an object that is being deleted, as a prune or a delete asks: its
  plugin never refuses its going away;
- an object that waits for the outputs of others (`RefsNotReady`) or does not
  render (`RenderFailed`), until an apply writes it again once it renders;
- the objects of a Package that the same apply of the workspace installs
  or changes: the plugin that runs, if any, knows the Package as the
  kernel installed it. They are validated when an apply after the
  install writes them again.

## Diff

An apply returns its changes as described by
[`diff.schema.json`](diff.schema.json): one for each object it sends, in
their order, then one for each object it rendered again and that changed or
does not render. `diff` is a JSON Patch (RFC 6902) of the effective spec, whose ops `replace` and
`remove` also have `was`, the value that they replace or remove. `was` tells nothing of:

- a field, or a whole spec, that the schema of the kind marks `x-up1x-sensitive` now. It may be from before the
  schema did, and then it is the value itself. `was` is not there, and inside a larger value the
  field is `"***"`. So it is for what an Overlay patches, by the schema of its target;
- what the short form of a Project holds of another object, whose own change has it;
- an object that the principal may not get as it was before the apply, as on a server, also when it
  may get what it makes of it.

An object of which nothing changed that someone writes or that a template gives (its spec, labels,
annotations and effective spec, of a Composition with those of its children) has the `op` `none`, also
when it was rendered again and the kernel stored what it keeps with it, such as the digests of
what it refers to.

## Applying the workspace

An apply of the workspace has the kernel read the root files itself, from
the workspace it manages; a client never sends their content. One apply
of a workspace runs at a time: the next waits for the store lease
`workspace-apply`, held for one minute and renewed every 20 seconds while
the apply runs, and then reads the files as they are. `up1x trust` takes
the same lease.

1. The kernel loads the root files and `up1x.lock`. Problems are refused
   with `InvalidSpec` and listed in `data.details.problems` as
   `{file, line, column, message}`. So are those of an object of the files that
   does not fit its kind, at the place of the field, which is in an Overlay when that
   writes it. One that no file writes, as it came through the API, has a `message`
   with the JSON Pointer alone. A workspace with a Package from git that the user
   does not trust as it is now, with no trust record or with a `up1x.lock` whose
   digest is not the one recorded, and no rule that covers it, is refused with `WorkspaceNotTrusted`,
   before any Package is fetched or any plugin runs. An apply by an agent, but for a
   dry run, to a workspace without a trust record and without such a rule is refused with
   `OwnerAppliesFirst` (see [`trust.md`](trust.md)).
2. It loads the Packages, fetching those that are not local and not in the
   cache ([`package.md`](package.md#packages-from-git)). The fetch comes
   before the lease and holds up nothing else; when the root files or
   `up1x.lock` changed meanwhile, the kernel fetches again. It installs the
   Packages into a catalog, resolves the objects written under shorthand keys and loads
   the Policies and the file of the active layer. Problems are refused in
   the same way.
3. It computes the lock (see [`lock.md`](lock.md)) and compares it with
   `up1x.lock`.
4. A locked apply whose lock would change is refused with
   `LockOutdated`; `data.details.changes` describes each change in one
   line. Nothing is stored.
5. A lock that adds a Package from git or changes one (its source, version,
   commit, content, the archives of its release, the schema of a Definition,
   or a policy proposal the root files refer to) needs the user to confirm the install table, described by
   [`install.schema.json`](install.schema.json). For a Package that changes,
   the table says what the store has installed of it, `was`: its version,
   permissions and the traits of its actions. The apply returns the
   table in `needsConfirmation` and stores nothing; the client shows it
   and applies again with `confirm` set to its `digest`. A table that no
   longer has that digest is returned again. An agent cannot confirm:
   `AgentCannotTrust`. Removing a Package, or a change of what is in the folder of the workspace,
   such as its Policies and its local Packages, needs no confirmation, nor does anything in a
   workspace that a rule of the user trusts ([`trust.md`](trust.md#trusting-by-a-rule)).
6. In one transaction, the kernel stores each Package, its Definitions
   (`status.origin: Package`, owned by the Package) and its Plugin;
   applies the built-in objects of each Package for the security profile
   of the Project, with the field manager `package/<name>` on behalf of
   the owner; then applies the objects of the root files and of the active
   layer with the field manager `up1x.yaml`. It records the active layer
   in the status of the Project, `status.layer`: `{}` for no layer,
   `{name}` for one. When what is installed, by its digest
   ([`kernel.md`](kernel.md#what-is-installed)), is not what the store last installed, every object of a kind from a Package renders again and is
   validated against the schema of its kind, also one that was written
   through the API; a child of a Composition is rendered by its parent alone.
   When any stored object does not fit, nothing is stored:
   `InvalidSpec`, with every such object in `data.details.objects` as
   `{target, problems}`, each problem `{field, message}`, with `file`, `line` and
   `column` when a file writes the field.
7. Once the transaction commits, it writes `up1x.lock` when it changed, or removes it
   when no Package is from git, and records the trust of the workspace with the new
   lock, unless only a rule trusts it. The first apply of the owner makes that record,
   also without a Package from git.

A Package whose kinds still have objects that the built-in objects of
the Package do not account for cannot be removed: `PackageInUse`, with
`{package, objects}` in `data.details`. The objects are those of every kind
of the Package that goes, without the children of a Composition among them,
which go with it.

### Updating the lock

An apply keeps the version and the commit that `up1x.lock` records of a
Package from git. `api/updateLock` (`up1x lock update`) applies the
workspace in the same way, under the same lease, but resolves the items of
`packages` again, or only that of the Package it names: a requirement to
the highest version that matches now, and a branch to its tip. It reads the
checksum file of each release again too, also when the commit stays, so
that an archive added to the release after it was locked becomes known. An
archive whose checksum changed is listed in `lockChanges` and needs the
confirmation, as any change of a Package does.

- A dry run returns the whole plan before anything is written: `lockChanges`,
  the install table to confirm, the diff of the effective spec of each
  object, and the Run of each converge with its traits. Nothing of a Package
  that is not confirmed runs.
- Once confirmed, the lock is written and every object whose effective spec
  changed gets its converge. The Runs share the id of the apply. With
  `saveOnly`, the lock is written and the specs are stored without a Run.
- A local Package has no version to resolve; its content is read as it is,
  as in every apply.
- A named Package that is local, or that `up1x.lock` does not have, is
  refused with `InvalidSpec`.

A Run that a plugin of the previous version runs ends with that version, and
its instance then stops; a Run that starts after the update uses the new one
([`plugins.md`](plugins.md)).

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
field managers own, and deleted through Runs caused by the apply (see
"Converge, delete and prune").

### Labels and Policies

Each change of an object from a Package lists the labels it lost,
`droppedLabels`, and the Policies whose `match` selected it by kind,
name and labels before and no longer does, `unmatchedPolicies`, such as
when the active layer changes.

## Converge, delete and prune

Every effect outside the store comes from a Run of the lifecycle of an
object, made in the transaction of the apply or the delete. The names of
these Runs are returned in `runs`; each change names its Run in `converge` or
`prune`. A change whose Run an earlier apply or delete made makes no other one: `runs`
holds that one, as long as it has not ended, so that a client which waits for `runs` ends
as it does. On a server a caller that may not `get` the object is not told its name. A dry
run makes no Run and names none.

### Converge

After an apply stores the spec, every object whose kind has a
`lifecycle.converge`, that is not observed, and whose `generation` is
past `status.convergedGeneration` gets one Run of its converge. The
principal is the one who applied, the surface the one of the apply, and
`causedBy.apply` holds the id of the apply, which every Run of one apply
shares, the principal and the revision of the object. The idempotency
key is internal, `converge/<uid>/<generation>`, so an apply again without
a change makes no Run.

A converge of an older generation that has not been invoked becomes
`Stale` (`Superseded`); one that runs already goes on, and the new one
waits for its lease. `saveOnly` stores the spec without making any Run:
older converges still become `Stale`, and the next apply makes one for
the latest generation. The status of the Run records the `generation` its
digest covers.

A converge whose target refers to objects with a converge path under way
is made `Pending` with the condition `WaitingForRefs`. The executor moves
it on once each object it refers to has no converge that has not ended,
and none whose outcome is not written yet, and has converged its
generation; an object without a converge to wait for is ready once it has
outputs, or at once when nothing gives it any: its kind has no converge and is of a plugin that
types no outputs in `schema.status`, as a Command. A Secret is never waited for: the Run reads its value when it
resolves it. An object that does not exist is no reason to refuse the apply, which warns
of it on the object that refers to it (`warnings`), as it may be written through the
API before the Run looks: one that is still not there then fails it with `RefsFailed`.
On a server only an apply of the files of the workspace warns so, as others may not
read which objects there are.
A path that ended without converging fails it with `RefsFailed`,
without invoke.

An object that does not render yet, such as one that reads the outputs of another object of
the same apply (`RefsNotReady`), has no converge path. A converge that needs it waits as long
as an object that it reads from or refers to, itself or through others, has one under way, or
a Run that changed such outputs still has to end. Once there is none and the object still does
not render, the converge fails with `RefsFailed` and a message that says why. So one apply is
enough for a machine, a Host that reads its address, and what runs on that Host.

Once ready it is judged, by Policy, with the outputs that
its target reads then. A converge by [steps](package.md#a-lifecycle-by-steps), its own or that of a child, waits in the same way for the objects
that these steps run on, those of `finally` too, and that the actions with steps which they run do in turn. It waits for the
converge of such an object, or of the Composition that it is a child of, and not for its outputs, which a step
does not read: an observed Host is ready at once. It does not wait for
what only another action of the kind runs on, for the target of a step that its `when` is known to skip, nor for an object
that itself waits for the target of the converge, by what it refers to or calls. A step whose `when` or `with` fails to
evaluate counts as one that runs, and fails the Run once it is judged. A target of a step that does not
exist fails the Run once it is judged, with the step.
A converge that only stops its target
([`suspend: true`](#stopping)) waits for none of them, as what is broken must not keep
the rest from being stopped; that of a Composition does, for its children.

When a converge ends, the kernel writes its outcome into the target once:

| Outcome | Target |
| --- | --- |
| `Succeeded` | `status.convergedGeneration` = the generation of the Run; `Ready=False ConvergeFailed` goes |
| `Failed` | `Ready=False`, reason `ConvergeFailed` |
| Other | Nothing; an apply proposes it again |

For a kind that converges [by steps](package.md#a-lifecycle-by-steps), the transaction that ends the
Run as `Succeeded` writes `Ready=True` and `status.outputs` as well, which are the outputs of the
Run, or `{}`. After any other outcome the outputs stay as they were.

A target that is `RenderFailed` stays so after both, whatever its plugin wrote
during the Run.

The objects that refer to the target then render again with its final
outputs, and get their converge, caused by the Run, with the surface
`controller`. One that does not render with them becomes `RenderFailed`
([`rendered.md`](rendered.md#refs)) and gets none; the outcome is written and
the others converge all the same. The same holds once any other Run of the
target has ended, however it did, when `object/status` changed
`status.outputs` of the target during it. When that Run is a step, of an orchestrator or of
an [action with steps](package.md#steps), itself or through others, they render once every
such Run above it has ended too, however it did, with the outputs as they are then: rendered
between two steps, they would end the Run above before the next one. Until then every Run on
an object that reads such an output, that Run above too, goes by the effective spec that the
store holds. The next steps read the new value from the outputs of the step.

### Delete

A delete of objects makes, for each, a Run of its `lifecycle.delete`, and
records `status.deletionRequested: <run>` on the object. Objects whose
kind has no delete, observed objects and data are only forgotten, with
the warning "up1x only forgets it and runs nothing": at once, unless an object of the same
delete refers to one or calls it. Then it keeps its record until the Runs that
delete those have succeeded, and is forgotten with the outcome of the last of
them. Until then `status.deletionRequested` names one of these Runs, and it has
another warning that says so. When one of them does not succeed, what refers to
the object stays, so it stays too, without the mark, and so does one whose kind got
a delete meanwhile: another delete of it makes its Run. Declaring it again takes the
mark away as well, and leaves those Runs as they are. An object that waits for the outputs
of others (`RefsNotReady`) or does not render (`RenderFailed`), or a child of
a Composition that does, cannot get such a Run. It is forgotten too, with the
warning "never run: up1x only forgets it and runs nothing", when no Run on it was ever
invoked, dry runs aside, and none of its children is [`observed`](kinds.md#ownership). Otherwise what the Runs made may still exist, so the
delete fails with that reason.
An object that an object left out of the delete refers to is not deleted:
the delete fails with `ObjectInUse`.
When objects of one delete refer to each other, the Run that deletes an
object referred to waits, with `WaitingForRefs`, until the Runs that
delete its referrers have ended and they are gone; one that ends without
deleting fails it with `RefsFailed`. It waits for those that call it too, but not
for one that the object itself needs, by what it refers to or calls. The same goes
for an object that is only forgotten.

What an apply may not write, a delete does not take either (`KindNotApplicable`): a kind
that only the kernel writes, such as an Input, or that only the files of the workspace
declare, such as a Policy. A Run is history, which may go once it has ended, and so has
each Run above it (`RunNotEnded` before that).

A delete judges, and gives the plugin, the effective spec, labels and annotations that the
store holds: what the object was made with. While the object is being deleted
(`status.deletionRequested`), an Overlay, a layer or an output that changes leaves it as it
is: only a default that its kind gets meanwhile is added. It gets no converge, and its
delete does not become `Stale` for that. The same goes for
an object that is pruned by the apply that changes or removes the Overlay, also when
`saveOnly` or `noPrune` puts the prune off. Other objects that the Overlay patches render
again as usual. An object that stays, as its delete did not succeed or is held, takes the
Overlays as they are when an apply next sends it or renders it again.

When an Overlay is deleted, the objects from Packages render again without it in the
same transaction, and those that change converge, as after an apply. The result lists
them behind the objects deleted, and has no warning that the Overlay is only forgotten.
One that no longer renders refuses nothing: it becomes `RenderFailed`
([`rendered.md`](rendered.md#refs)) and takes no Run.

An Overlay is not deleted (`ObjectInUse`) while an object is being deleted, by the same
delete or an earlier one, that would change without it, or that refers to one that would,
itself or through a child. The Run that deletes the object was judged by what the Overlay
made of them, and deletes that: delete the Overlay once the object is gone. The error names
the objects that the caller may `get`, and says when there are others.

When the Run starts, the kernel checks that the mark still names it, or
the Run becomes `Stale` (`Redeclared`), and sets
`metadata.deletionTimestamp`. When it ends:

| Outcome | Object |
| --- | --- |
| `Succeeded` | Removed from the store |
| `Failed` | Stays, with the condition `DeletionBlocked` |
| `Denied` by a person, for a prune | Stays, with the condition `PruneRejected` |
| `Denied` by Policy, for a prune | Stays, with the condition `PruneDenied` |
| Other | Stays |

An object that stays loses its mark and its `deletionTimestamp`.

### Prune

A Run of a delete that carries `causedBy.apply` is a prune. An apply with
`saveOnly` or `noPrune` makes no prune, and counts them in
`prunePostponed`. An apply does not propose a prune that is held, listed
in `held` with its condition:

- `PruneRejected`: held until an apply with `retryPrune`, or a delete.
- `PruneDenied`: judged again by Policy, without a Run but as its Run would be,
  a Composition with all of its children; held, with the Policy, while a Policy
  still denies it, proposed once none does.

An object that a held one refers to or calls, itself or through others, is held
with it, listed with the same condition and Policy, and proposed again with it.
Any other prune of the same apply goes on.

`noneActive` of the result names the kinds that a plugin serves as event sources, such as
`Trigger`, of which the apply deleted or suspended the last active object. The children of a
Composition count as it declares them now, though they change only with its Run.

A Package that cannot be removed because of built-in objects that only
it declares gets them deleted first, by its kinds as the store has them
installed. When none of them needs a Run for that, the same apply forgets
them, with their warnings, and removes the Package. Otherwise the Runs are
made and the apply still fails with `PackageInUse`, its
`data.details.runs` naming the Runs, and an apply after them removes the
Package. A dry run succeeds instead, with those deletes as its only changes
and a warning that the rest waits for them. The same goes for a kind that a
new version of a Package drops.

A kernel that started after the files changed has nothing installed. It then
loads what the latest apply installed, for the deletes and their Runs, from the
Project and the Policies in the store, the cache of Packages from git and the
folders of local ones. When those are no longer what that apply recorded,
the apply makes no Run, and the message of `PackageInUse` says so: put the
Package back in the files as it was, apply, and take it out again.

## Compositions

A Composition whose kind names a [`lifecycle` by steps](package.md#a-lifecycle-by-steps) converges and
is deleted by these actions, and its children, none of which has a converge or a delete, are
written as below, "Without a converge". Inside another Composition, the Run that converges it
writes them, before its first step.

Any other one has no `lifecycle` of its own. It converges, through the
action `converge`, when one of its children has a converge, and is
deleted, through the action `delete`, when one of them has a delete;
their traits are the heaviest of those of the children (see
[`rendered.md`](rendered.md)).

- **Records of children.** An apply writes only the parent, unless none of its
  children has a converge (see "Without a converge" below). The kernel
  writes the record of a child in a Run of its parent, just before the
  first child Run on it: its effective spec as the parent renders it
  then, with no value left unknown, its labels, and `ownerReferences` to
  its parent. The field manager `composition` owns every part of it. Its
  author is whoever set the spec of the Composition at the top last, and not
  the origin principal of the Run, who may only have changed an output: a
  Trigger among the children has Runs made with the rights of its author. A child is
  never rendered on its own, never pruned by an apply, and never gets a
  Run of its converge from an apply: its parent renders it, and the
  converge of its parent converges it.
- **Order.** The converge of a parent makes one child Run per child that
  has a converge, in the order of its graph: a child after those whose
  outputs it reads, and after those that it or a child of its own refers
  to, themselves or by a child of theirs. Children that depend on each
  other in a cycle do not render, though a Composition that has them can be
  deleted. Each child
  is rendered again, with the outputs that the children before it wrote,
  just before its child Run is made. A child that has no converge, such as
  data, gets no Run: in its place in that order the kernel writes its
  record, and those of its own children, so that what refers to it can read
  it. A parent that does not render with what it wrote gets the condition
  `RenderFailed`, as with the outputs that a child Run writes. One that is
  not what it was when the Run was judged is not written,
  and fails the Run once what refers to it, or reads its outputs, had its
  turn and went stale. An action of the parent does not write it. The delete of a parent deletes each child that has a delete in the reverse
  order, and skips a child that was never written. It is judged by, and
  gives the plugin, the effective spec that the record of each child holds,
  which is what there is to delete, and not one that the parent, changed
  since its last converge, would render now. Only a record that the schema
  of its kind no longer takes, as after an upgrade, is rendered as the
  parent renders the child now, and written so before its plugin is asked.
  A child that has no record is not judged. The same goes for a delete by steps, and for what
  its steps run on the children: one on a child without a record is skipped. A parent that does not render
  is refused as any object is, whatever its records hold.
- **Without a converge.** A Composition none of whose children has a converge, such as
  one of a Source and a Trigger, gets no Run of its own from an apply. The
  transaction that stores its effective spec writes the records of its children too,
  and of theirs in turn, as it does for objects that are written directly: for every
  apply, a revert and `--save-only`, but not for `--dry-run`. The author is
  whoever set the spec of the Composition last, whatever else made it render again. A child that is no longer rendered is
  forgotten there, unless its kind has a delete and a Run was invoked on it, or it is
  [`observed`](kinds.md#ownership) or has a child that is. A
  child whose spec holds a value that is not known yet is not written, and
  the parent has `Ready=False` with a message that names it; once the value is known,
  the change that gave it writes the child. The changes of the apply do not
  list the children.
- **A child that its parent no longer renders.** Its record stays, as after a new
  version of the Definition: always under a parent that has a converge, and otherwise as
  said above. It stays too when that parent is deleted. No Run is made for it on its
  own. A delete of the child makes a Run of the delete of its kind, or only forgets a
  child whose kind has none. That Run is judged by, and gives the plugin, the effective
  spec and the labels that the record holds, as they are: a new version of its kind adds
  no default to that spec and refuses nothing in it, except a value written as it is where
  the kind now wants the key of a Secret (`x-up1x-sensitive`). A `traitsWhen` that cannot
  be told from that spec counts as holding. The same goes for the children of such a child
  that is a Composition. No other Run can be made on such a child (`RenderFailed`), and an
  apply of it may only change whether it is [`observed`](kinds.md#ownership). A parent that has
  a child again that is `observed` does not render until that child no longer is, and
  neither an apply nor a delete of it is taken.
- **Outcome.** A child Run that ends writes its outcome into the child as
  any converge or delete does, and the parent then renders again, which
  may raise its `generation`. This makes no Run of its converge while
  that Run of its parent goes on: the `status.generation` of the converge
  of the parent rises with it, and becomes `status.convergedGeneration` once
  that Run succeeds. It stays from the first change of the parent on that
  came from anywhere else, such as a spec saved with `--save-only`: children
  that had their turn did not get that, so the next apply converges the
  parent again. The objects outside that refer to a child
  render again, and get their converge, once that Run of its parent has
  ended, however it did, or once the child has, when that Run was cancelled
  before: a child whose converge succeeded gave its outputs
  even when a later one failed. The same holds for a Run of another action of
  the parent, whose calls may converge a child. A delete of the parent that succeeds
  removes it and the records of the children it renders that are left.
- **Drift.** A plugin that writes the status of a child outside a Run
  makes its parent render again, and converge when its `generation`
  rises, with the principal that last set the spec of the child and
  `causedBy.object` naming the child. So does a converge of the child in a
  Run that its parent did not make, such as a repair its controller asks
  for or a call of a slot that it fills, and any other such Run that changed
  its outputs, with the origin principal of that
  Run and `causedBy.run` naming it. In a Composition inside another, the
  inner one renders first and the outermost one converges.
- A parent whose kind has no delete is forgotten with the records of its
  children.

## Errors

| Code | Reason | When |
| --- | --- | --- |
| -32010 | `KindNotApplicable` | A kind that the field manager may not write, or that a delete does not take |
| -32010 | `ReservedLabel` | A label or an annotation under `up1x.dev/`, but for the annotation [`up1x.dev/ownership`](kinds.md#ownership), which a child that its Composition has does not take either |
| -32010 | `ForceByAgent` | An agent forces |
| -32018 | `FieldConflict` | Parts owned by other field managers; `data.details.conflicts` lists `{target, field, owner}`, `field` as a JSON Pointer such as `/spec/env` |
| -32018 | `DiffChanged` | An apply or a delete with `expect` that would not do what the dry run with that digest showed |
| -32018 | `DeletionInProgress` | The name is held by an object being deleted; `data.details` holds `{target, run}` |
| -32016 | `InvalidSpec` | An object that is not valid, or that is sent twice; root files or Packages with problems, listed in `data.details.problems` |
| -32010 | `WorkspaceNotTrusted` | A workspace with Packages from git that the user does not trust as it is now |
| -32010 | `OwnerAppliesFirst` | An agent applies a workspace that its owner has not applied yet |
| -32010 | `AgentCannotTrust` | An agent trusts a workspace or confirms its Packages |
| -32018 | `LockOutdated` | A locked apply whose lock would change; `data.details.changes` |
| -32018 | `WorkspaceChanged` | The root files or `up1x.lock` kept changing while Packages were fetched |
| -32016 | `PackageNotFetched` | A check ([`check.md`](check.md)) of root files with a Package from git that the cache does not hold |
| -32018 | `PackageInUse` | A Package removed while objects of its kinds exist; `data.details` holds `{package, objects, runs}` |
| -32018 | `ObjectInUse` | A delete of objects that objects not deleted refer to, or of an Overlay that shapes what is being deleted; `data.details.objects` lists `{target, referrers}` |
| -32018 | `RunNotEnded` | A delete of a Run that has not ended, or that is part of one that has not |
| -32016 | `RefsNotReady` | A delete, or a prune, of an object that was run before and that reads the outputs of others that have none; the message names the object and what it reads |
| -32016 | `RenderFailed` | A delete, or a prune, of an object that was run before and that does not render for another reason; the message names the object, the field and what is wrong |
| -32019 | `NotFound` | A delete of an object that does not exist, or a revision that the store does not have |
| -32016 | `LayerRequired` | No layer recorded and the workspace has layer files; `data.details.layers` |
| -32016 | `LayerNotFound` | A layer without a file; `data.details.layers` |
| -32016 | `InvalidSpec` | Stored objects that do not fit the Packages to install; `data.details.objects` lists `{target, problems}`, each problem `{field, message}`, with `file`, `line` and `column` when a file writes the field |
| -32016 | `InvalidSpec` | An object its plugin refuses; `data.details` holds `{target, plugin, problems}`, each problem `{field, message}` |
| -32015 | `ValidationFailed` | The plugin of an object did not start, failed or did not answer in time |
| -32018 | `ValidationStale` | Objects to validate changed while their plugins validated them, three times in a row; apply again |

An apply that fails stores nothing.
