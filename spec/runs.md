# Runs, Inputs and Policies

Every effect goes through a Run. The kernel writes a Run before it calls
any plugin, judges it by the Policies of the workspace once, and asks a
person through Inputs when a Policy or a default requires it. Run and Input
objects are written by the kernel alone. Their specs and statuses are
described by [`kinds/run.schema.json`](kinds/run.schema.json) and
[`kinds/input.schema.json`](kinds/input.schema.json).

## Principals and surfaces

Each Run has an origin principal, `user:<name>` or `agent:<user>`, which
Policies judge, and a `createdBy`, which records the mechanism that made it:
the principal itself, `kernel`, or `plugin:<name>`. A caller is an agent
when it comes through the surface `mcp`, or when its client carries one of
the markers in [`agent-markers.md`](agent-markers.md). A Run the kernel makes is an
agent's when any principal among its causes is an agent.

The surface is one of `cli`, `tui`, `web`, `mcp`, `chat`, `event`,
`orchestrator` and `controller`.

## Creating a Run

- The action is resolved through the Definition of the target; an action
  of an Interface is resolved to the action of the implementor and recorded
  in `spec.implements`.
- The inputs are validated against the schema of the action, or the schema
  that `inputsFrom` gives, and their defaults filled in. Empty inputs are
  the same as none.
- An action that the kind does not have, or that it has from more than one
  Interface, is refused with −32016, reason `UnknownAction`.
- The converge and the delete of the lifecycle cannot be asked for
  directly; `api/run` and `run/create` refuse the delete and the adopt.
- A Run on an object whose spec does not render is refused with the reason
  of the rendering: `RefsNotReady` while it waits for the outputs of others,
  `RenderFailed` for anything else.
- `spec.depth` is at most 5; deeper is refused with `DepthExceeded`.

### Adopting

A real resource that a plugin marked with the `fencingScope` of another
Store is a Conflict for this one. `api/adopt` (`up1x adopt`) takes it
over: one Run of the action that `lifecycle.adopt` of the Definition
names, per object, with createdBy and the origin principal of the
caller, judged by Policy like any Run. The Run carries the label
`up1x.dev/lifecycle: adopt` even when its action is also the converge
or the delete, holds the lease on its object, and the plugin moves the
mark to the `fencingScope` of the invoke.

- With targets, each must exist, have an adopt, and not be `observed`,
  a child of a Composition, whose Runs act on it, or being deleted;
  otherwise the call is refused, `-32019 NotFound` or `-32016`, reason
  `NoAdopt`, and no Run is made. A target that does not render is
  refused with the reason of its rendering, as any Run on it. A
  target named twice is adopted once.
- With `fromScope`, the Runs carry it in `spec.fromScope` and the invoke
  in `fromScope`: the plugin takes over only a mark of that Store, and a
  mark of a third Store stays a Conflict. Without targets, every object
  of the kind of a plugin is adopted; one that would be refused as a
  target is skipped, and the result names it with a message.
- An adopt is idempotent. Every adopt that succeeds sets
  `status.ownership: adopted` on its object, also when its resource had
  no mark or already had the mark of this Store; up1x then manages it
  like any `managed` object. The objects that read its outputs then render
  again, and converge when due. Another outcome changes nothing. A converge
  that failed on the Conflict is tried again by the next apply.

### Runs from plugins

A plugin makes Runs with `run/create`
([`protocol/README.md`](protocol/README.md#runcreate)), with
`createdBy: plugin:<name>`:

| Made | Origin principal | Surface | Depth | `causedBy` |
| --- | --- | --- | --- | --- |
| within a Run | that of the parent | that of the parent; `orchestrator` when the parent orchestrates | parent + 1 | none; `parentRun` is set |
| outside a Run (a controller) | last setter of the spec of `onBehalfOf` | `controller` | 0 | `{apply: {principal, revision}}` |

The origin principal is an agent's when an agent is among its causes. A
controller gets back its Run of the same target, action and `onBehalfOf`
while that Run has not ended, or for 10 minutes after the last one ended `Denied`,
`Failed`, `Expired` or `Cancelled` for the same generation of the target, and gets none while the converge of the
current generation of the target has not ended (`-32012`,
`ConvergePending`, retryable), nor any converge of a target that is
`observed` (`-32010`, `Observed`).

### Idempotency keys

A key is at most 255 characters. Within the scope of the target, the
action and the key:

- a key that a caller gives belongs to the namespace of the origin
  principal; the kernel's own keys, such as `converge/<uid>/<generation>`
  and `<parentRun>/<id>`, are in a namespace no caller can enter;
- a Run that has not finished, or that succeeded, is returned as it is;
- after a Run that failed, was denied, cancelled, expired or went stale, a
  new Run is made;
- the same key with other inputs is a conflict (−32018, reason
  `InputsChanged`);
- a key of a child Run from the same parent replays that Run whatever its
  phase;
- a dry run and a Run of an action whose effect is `read` are never matched
  by their key, and never match another Run.

### Retrying a Run

`up1x run retry <run>` (`api/run` with `retryOf`) makes a new Run with
`spec.retryOf`: the target, action, inputs, dry run and `timeoutMs` of the Run it
retries, for the caller, judged as any Run. Only a Run that failed, was
denied, cancelled, expired or went stale is retried; another is refused
with `-32018`, reason `NotRetryable`, as is one whose target is another
object now. The key is the kernel's own `retry/<run>`, so asking again
before the new Run ends returns it, but for a dry run and an action that
only reads ([above](#idempotency-keys)).

A retry of a Run of an orchestrator, or on a Composition, is a
**redrive**: the steps that succeeded in the Run it retries, and in the
Runs that one retried back to one from the start, are reused rather than
run again ([orchestrators](#runs-of-an-orchestrator),
[Compositions](#runs-on-a-composition)). A redrive runs what the earlier
Run ran, so it is refused before any step runs, with `-32018` and a hint to
`--from-start` or a new Run:

- `SpecChanged`: the effective spec of the target is not the one the
  earlier Run ran with (`status.effectiveDigest`). That of a Composition
  covers its children, without the values that one reads from another,
  which the Run may have changed itself.
- `RetryChainGone`: a Run of that chain is gone, or, for a Composition,
  the Run of a step.
- `StepChanged`: a step of a Composition that succeeded would run with
  another digest now, or is no longer made. A step on a Composition whose
  own children read outputs that this step changed is among those. For an
  orchestrator this is told only when it asks for the step.

A step that did not succeed and has steps of its own, those of an
orchestrator or of a Composition, is redriven in turn, to any
depth: its new child Run has the earlier one as its `spec.retryOf`. What
refuses a redrive holds for it too, before any step of the outer Run runs;
one whose target is gone, or does not render, is `StepChanged`. A new try
of a step within the same Run is no redrive.

The Runs that retry each other, to any depth, are one family. In a family
of Runs that have steps:

- The same retry asked for again returns its Run until that one ends other
  than Succeeded. A dry run, and a Run whose steps only read, are never
  matched by their key, so asking again makes another Run.
- Any other retry, `--from-start` too, is refused with `-32018`, reason
  `ChildNotSettled`, while another Run of the family than the one it
  retries, or a descendant of any of them, has not ended or its outcome is
  not settled, so that no step runs twice at once.
- Only the latest Run is redriven. An earlier one is refused with `-32018`,
  reason `RetriedSince`, naming the latest: a redrive of it would not know
  what the later ones ran. When the latest succeeded, there is nothing to
  redrive. `--from-start` is not refused.

A child of an orchestrator, or of a Run on a Composition, is never retried
alone (`NotRetryable`): its parent is.

`--from-start` (`fromStart`, kept as
`spec.fromStart`) runs every step again, each a new child Run with the
obligations of its own; its key is `retry/<run>/from-start`. A Run whose
sensitive inputs the kernel held for it alone retries with references to
temporary Secrets that are gone, and fails when it resolves them.

### The folder of the caller

An object asks for the folder that its Runs are called from with a field that
`x-up1x-caller-dir` marks ([`package.md`](package.md)), such as `runIn: caller` of a
Command. A Run of one of its actions, but for the converge, the delete and the adopt, then
has it in `spec.callerDir`, without symbolic links: the working folder of `up1x run`, or that of
`-C`, and through `up1x mcp` the folder that this was started in, which an agent cannot
choose. No other Run has it.

- A child Run has that of its parent, whatever calls it. So a Run of an orchestrator, or on a
  Composition, has it too when something that it calls asks for it, or may do so as that is
  not known yet.
- It is part of the digest, and an approval and the audit log show it. The same idempotency
  key from another folder is a conflict, as with other inputs. A retry has the folder of the Run
  that it retries.
- A Run on an object that asks for it, made without one, fails before it is judged with
  `-32016`, reason `NoCallerDir`: one for an event or a controller, or on a server.

### Digest

`status.digest` is the SHA-256, written `sha256:<hex>`, of the JCS form of:
the UID of the target, the action and its inputs; the effective spec of the
target, with the digests of the children of a Composition; its labels and
annotations with the field manager or Overlay each comes from, and whether
anything of it was written through the API; the path, UID and digest of
each object it refers to; the effective traits and timeout of the action;
the version and schema digest of its kind; the digest of the Package of its
plugin, and for a Composition those of the kinds of all of its children; the digest of the set of Policies; `spec.callerDir`; and, for an adopt,
`spec.fromScope`. A Run whose digest changes before it starts goes stale.

A Run on a child of a Composition that no Run on that Composition made, be it
asked for by a caller, a plugin or an event, retried, or made by a step on a
slot, takes the child as the store holds it, which is what its plugin gets. A
change of the parent counts once the parent converged. When the schema of the
child no longer takes what is stored, or adds to it, no such Run is made until
then: it is refused with `RenderFailed`.

### Target and labels

`spec.target.uid` is the UID of the target when the Run was created; the
key scope, the retention and the digest use it, so an object deleted and
made again with the same name is another target. The kernel labels every
Run `up1x.dev/target: <uid>`, and a Run that takes part in deduplication
`up1x.dev/dedup: <hash>`, a hash of its key scope that never shows the key.
A Run that a plugin made outside a Run without an event, a controller's,
is labelled `up1x.dev/controller: <hash>`, a hash of its target, action
and `onBehalfOf`. Every child Run, a step of an orchestrator or of a Composition or one
that resolves a Secret, is labelled `up1x.dev/child-of: <parentRun>`, the name in its
`spec.parentRun`: a client lists by it what a Run made, one level at a time. One that is a
step also has `up1x.dev/step: <name>`, or `step-<n>` for a step of a Composition without a
name. A converge of an object that is due as another Run changed an output that the object
reads is labelled `up1x.dev/caused-by: <run>`, the name in its `spec.causedBy.run`. The kernel
makes it once that Run has ended, in the write that takes the label `up1x.dev/settle` from it, so that
a client finds all that follows from a Run without that label. Only the
kernel writes the labels of a Run, so no key, manifest or plugin makes another Run look like
a step.
`status.traits` holds the effective traits of the action, frozen when the
Run was created; the retention reads them.

## Policies

Policies come from the root files alone: Policy manifests, items of the
short form in `policies` of the Project, the files that items of the form
`file:` name, which hold Policy manifests only, and the proposals of
Packages that items of the form `package: <package>/<name>` refer to, which
only deny or require. A Policy that is not valid fails the whole load.

An item of the short form has exactly one of `approve`, `deny`,
`allow: true`, `file` and `package`. The rest selects its Runs, as `match`
and `when` of a Policy do: `effect`, `reversibility`, `kind`, `action`, `by`
and `via`, which take one value or a list, `labels`, `dryRun`, and the CEL
condition `when`. A name without a prefix in `approve` and `by` is a group.

A require asks only for an `approval`, and only from `user:<name>` and
`group:<name>`.

Judging a Run:

1. A Policy that matches and denies denies the Run. An expression that
   fails denies it too.
2. The requires that match become obligations; those with the same `from`
   merge: the largest quorum, the shortest `expiresIn`, `selfApprove` only
   when all allow it, and the names of all their Policies. A default obligation
   (3) merges with them in the same way. A local kernel has one user, who meets
   every `from`, so there all obligations of a Run merge into one, whose `from`
   holds that of each: a person is asked once about a Run.
3. An irreversible or root action, a [program from an agent](#programs-from-an-agent),
   and an agent, add a default obligation as
   the [security profile](#security-profiles) says, which leaves out one kind of Run
   that a [person typed](#what-a-person-types). Else only an allow that names
   it removes it: the action, or the reversibility, the privilege or `runsPrograms`, and
   for an agent, or a program from one, its principal.

An allow sees only the labels and annotations that the root files own, and
never frees a target whose spec or Overlays were written through the API. A
built-in object of a Package counts as one of the root files for an allow whose
`match.names` has it, and so do the children of a Composition that is one, each
by its own name; any other allow does not free it when the Package declares a
part of its spec. An allow that matches an action with [steps](package.md#steps) removes from
those steps what it removes from that action, and from the steps of what they run in turn, as
the Definition of the kind says what they do and not whoever runs the action. It does not
remove what is asked of a step for `privilege: root`, which needs an allow of its own, nor
anything of a step whose target was written through the API. Every deny and every require
that matches a step counts. A Run on a child itself is judged by the Composition at the
top in the same way. A child that is stored with what a write through the API
gave stays as such until its Composition converges, whatever took that write over.
A dry run is judged as a read unless a Policy matches `dryRun: true`.

The digest of a set of Policies covers each Policy and the name, timezone,
profile and groups of the Project.

### Security profiles

`profile` of the Project is `local`, the default, or `serve`. A server
([`rbac.md`](rbac.md)) has the profile `serve` whatever its files say; there
the Project that the store holds says so too. A kernel whose profile is not
that of the latest apply, as when a local kernel applied the store of a server,
has nothing installed until the workspace is applied again, which renders every
object anew. The profile gives what a Run
asks for without a Policy:

| | `local` | `serve` |
| --- | --- | --- |
| An irreversible or root action | An approval of `group:owner`, `selfApprove: true`, but for [what a person types](#what-a-person-types) | An approval of `group:owner`, `selfApprove: false` |
| An agent, an action that writes | Nothing | An approval of anyone who may approve on the target, the user of the agent too: no `from`, `selfApprove: true` |
| An agent, an irreversible action | An approval of `group:owner`, unless an allow names the agent | Denied, unless an allow names the agent |
| An agent, a root action | An approval of `group:owner`, unless an allow names the agent and `privilege: root` | Denied, unless an allow does |
| A [program from an agent](#programs-from-an-agent), whoever asks for the Run | An approval of `group:owner`, `selfApprove: true` | An approval of anyone who may approve on the target, as above |

An allow that names the agent takes away what is asked of agents, not the
approval of the first row, which it has to name too. A Run on a Composition
asks for what each node of its tree asks for, merged as that of one Run. An orchestrator
in that tree is denied to an agent by a Policy only, and so is a Composition for
traits that come from one alone: a step that the profile denies is denied when its
turn comes, after the steps before it ran. A child that is irreversible or root
itself denies the whole Run, and so do such traits that the kind or the root
files write for the action of the Composition. None of the
table is asked of a Run of an orchestrator itself, whose traits come from its
steps: each step is judged, and may be denied, as a Run of its own
([below](#runs-of-an-orchestrator)). A `require` without `selfApprove` has
`true` in the profile `local` and `false` in `serve`.

#### What a person types

In the profile `local`, an action that is irreversible only because nobody wrote its
`reversibility` asks for no approval for that when a person runs it by hand. `make`
does not ask either whether to do what it is told. All of this has to hold:

- Neither the Definition of the kind, nor the Interface whose action it implements, nor a
  `traitsWhen` that holds, nor the `traits` of the root files write `irreversible` for the
  action. Of an action of a Composition or
  an orchestrator, none of the actions that it calls does, and all of these are known.
- The origin principal is a `user:`, or an agent that the user
  [trusts](#an-agent-that-the-user-trusts), of which nothing is asked then for being an
  agent either.
- The Run was asked for with `api/run`, as by `up1x run`, by that principal, or is a
  child, to any depth, of one that was. No Run on the way was made by an apply, a delete,
  an adopt, an event or a controller, or for an agent.
- For a retry, all of this holds for the Run that it retries too, and for the one that that
  one retried, as the inputs are theirs: the Run of an agent or of a Trigger is asked about
  as much when a person retries it. So is a retry of a Run that is no longer kept.
- Nothing written through the API shaped its target, nor that of a Run on the way, but for
  what was applied [at the command line](#what-a-person-applied-with--f) when the origin
  principal is a `user:`.
- No agent was the last to write a part of the spec of its target, or of an Overlay
  that patches it, nor of the target of a Run on the way, as
  [below](#programs-from-an-agent). A person who applies sees what changes; of what an
  agent applied, the approval is the first to tell.

By hand means no more than that: `api/run` of a user without an agent marker. The kernel
looks for no terminal, so a script, a cron job or a CI job of the user runs as freely.

So the approval stays for an agent, for a Trigger, for a Command that came through the
API other than from a person at the command line, or that an agent applied last, for
`privilege: root`, for every delete, and on a server. The effective traits are `irreversible` all the same, for the Policies, wherever
they are shown, and for what is derived from them; `reversibilityAssumed` says so of an
action that nobody wrote it of
([`rendered.md`](rendered.md#rendered)).

##### What a person applied with `-f`

`up1x apply -f` writes through the API, and yet what a person applies with it is theirs as
what is in the files is. So a contribution through the API
([`rendered.md`](rendered.md#rendered)) does not count there when it is a field of the
declared spec of the object itself, or its declaration, whose field manager is `cli`, and the
last write as that field manager came through the surface `cli`. Every contribution has to be
such a one. These count as before:

- a field of any other field manager, such as `mcp`, `web` or `suspend`, or one written as
  `cli` through another surface;
- an Overlay written through the API, whoever wrote it;
- what came by way of an object that the target refers to, or, for a child, of its
  Composition;
- one of which the store does not tell the surface.

A revert counts as a write by whoever runs it, whoever wrote the revision that it goes back
to: what a person reverts to is theirs, and what an agent reverts to is not a person's.

It frees nothing for an agent, also not for one that the user trusts, and no `allow` counts
for such a target.

#### Programs from an agent

An action with `runsPrograms: true`, or that does not say, runs a program that the spec or
the inputs choose on the machine that its plugin works on: `run` of a Command, or the
converge of a Service with the backend `process`. Such a program does all that the user
can, `up1x approve` included, so it would give a shell to an agent that has only `up1x mcp`.
So a person is asked first, though the action can be undone and whoever asks for the Run,
about one that comes from an agent:

- an agent was the last to write a part of the spec of the target, or of an Overlay that
  patches it, or of the target of a Run above it; or
- the Run has inputs that an agent chose: an agent asked for the Run, or for one that it
  retries, or was the last to write the object on whose behalf it runs.

For what a person wrote and runs, the trait changes nothing.

Each part of a spec goes by the field manager that owns it ([`apply.md`](apply.md)): the
writer is who last changed what that declares. So a person who changes another part, or
only stops the object and starts it, does not take for their own what an agent wrote, and a
person who applies a change of a file does so for all that the file declares of the object.
An apply that leaves a part as it is changes nothing of this, and neither does one that
takes an Overlay away. A child of a Composition goes by the Composition at the top, an
object in a slot by itself and by the Composition that calls it, and a built-in object of a
Package counts as written by the owner. A Run or an object that is no longer there may have
been an agent's, and counts as such.

An object that is being deleted goes by the Overlays that it was made with, since its delete
takes what they made of it: also by one that someone else wrote anew since, or that is gone,
such as one that left the files together with the object. When the store does not tell who
wrote them, they count as an agent's.

Only an allow removes it that names the action, or has `traits: { runsPrograms: true }`,
and names in `principals` each agent that the program or its inputs come from. As any, it frees
nothing that was written through the API. As any with `principals`, it covers only the
Runs of those that it names: with the one below, a person who runs the Service that the
agent applied is asked all the same.

```yaml
policies:
  - { name: agent-services, kind: Service, action: apply, by: "agent:ana", allow: true }
```

The program is also marked as that of an agent, so that up1x takes no approval from it
([`plugins.md`](plugins.md#programs-of-an-agent)).

#### An agent that the user trusts

A user who works with an agent that has their shell can have it judged as themselves in a
workspace, with `up1x trust --agents` ([`trust.md`](trust.md#trusting-agents)). In the
profile `local`, for what a person types and for programs from an agent, an agent at the
command line, the surface `cli`, then counts as the user:

- what it asks for with `api/run` is typed, and the inputs that it gives are the user's;
- what it applied from the root files counts as written by the user, whoever asks for a Run
  of it then: a person, the agent, an event or a controller.

All else asks as before: an action that somebody wrote `irreversible` of, every delete
that nobody wrote `reversibility` of, `privilege: root`, what was written through the API,
a new Package, and a `require`. A `deny` denies. An agent through `up1x mcp` gets nothing
of this, nor does the model of an `agentic` action, nor any agent on a server or with the
profile `serve`. No agent answers an approval. The origin principal stays `agent:<user>`,
for the Policies and in the audit log, and the programs keep their mark.

The kernel reads the setting whenever it judges a Run, which it does once. So a Run that
waits for an approval goes on waiting when the user turns the setting on, and one that was
judged while it was on runs without an approval when the user turns it off meanwhile.

What counts as an answer does not follow the profile: a local kernel with
`profile: serve` still has one user, who meets it all ([Inputs](#inputs)).

In both profiles the permissions of the plugins of a new Package are shown and
confirmed as it is installed, and again when a Package changes them
([`apply.md`](apply.md), [`trust.md`](trust.md)).

## Inputs

Each obligation becomes an Input of type `approval`, named
`<run>-<index>` from 0. Its `policies` name the Policies it merges, and are
empty for a default obligation alone. Its `prompt` is what these Policies say in
`message`, or else, for a default obligation, a message ID such as
`approval.irreversible`, `approval.root`, `approval.program`, `approval.inputs` or
`approval.agent`. It expires
after its `expiresIn`, 24 hours unless a Policy says otherwise.

An approval is about a plan: the plan of a dry run of the action, or, for
an action without a dry run, a summary of intent that the kernel writes
with the target and its effective spec (`spec`), the action, its inputs, its
effective traits, the objects it refers to, and, when a plugin runs the action, the note that
it gives no preview. So the approval of a Command holds the `argv` or the `script` that will
run. A Secret stays the reference `{secret, key}`. For a Run on a Composition `nodes`
lists each node of its tree, with the spec of each that an approval is asked of, when it has
one. A step has its name in `step`, the `inputs` that it gives its action, its `when` while
that depends on what an earlier step gives, and `finally: true` when it is one of
[`finally`](#finally). `alongside` names the steps of the same action that may run while it
does, and `retries` is how often it runs again at most when it fails. A value in the inputs that is known
only once the Run is under way is `{"up1x.dev/unknown": [<attribute>]}`, and a literal
that the action marks `x-up1x-sensitive` is `***`.
In both, `why` says why the approval is asked for, as the kernel sees it: a list of
`{id, target, assumed, agents, policy, message, contributions}`. `target` names, as `<Kind>/<name>`,
the node of the tree of a Composition that it is about, when that is not the target of the
Run. The same cause of several nodes on one target is there once. A client shows a cause whose `id` it does not know as it is.

| `id` | Meaning |
| --- | --- |
| `approval.irreversible` | The action cannot be undone. With `assumed: true` nobody wrote its `reversibility`, so it only counts as such |
| `approval.root` | It runs as root |
| `approval.program` | It runs a program that comes from `agents`: they were the last to write the target, or the target of a Run above it |
| `approval.inputs` | It runs a program, and its inputs come from `agents`, who may not have written the program. In the tree of a Composition it is about the Run, without `target` |
| `approval.agent` | `agents`, the one that asks for the Run, needs a person for it |
| `approval.policy` | The `require` of `policy`, which says `message` |
| `approval.writer` | `agents` were the last to write the spec of the target, or of an Overlay that patches it |
| `approval.allow` | `policy` is an `allow` that would take some of this away, but does not count, as writes through the API shaped the target in the ways of `contributions` ([`rendered.md`](rendered.md)) |

The Input holds the plan in `spec.plan`, and `spec.digest` binds the Input to
the digest of its Run and to that plan. When the specs and the inputs in it take more
than 256 KiB together, `spec.plan` holds the start of each long text, as much as fits, and
how many bytes are left out, or of one of too many values only how large it is. A spec that
is shortened has `specCut: true` beside it, and inputs `inputsCut: true`; `spec.digest` is
that of the whole.

- An agent never answers an approval (−32010, reason `AgentAnswer`).
- In local mode the owner meets every `from` and the whole quorum, may
  approve their own Run, and each answer is recorded `selfApproved`.
- On a server ([`rbac.md`](rbac.md)) `from`, `quorum` and `selfApprove` count
  in full. Whoever answers needs the verb `approve` on the target of the Run,
  and besides, when the Input has a `from`, to be named in it or to be in a
  group that it names: otherwise the answer is refused with −32010, reason
  `NotAsked`. An owner of the server meets only `group:owner` and their own
  name. The Input is satisfied once `quorum` different people approved it; a
  second approval of the same person is a conflict (−32018, reason
  `AlreadyApproved`).
- A user and the agents of that user are one person: an approval of a Run
  that either of them asked for is recorded `selfApproved`. With
  `selfApprove: false` it is refused on a server (−32010, reason
  `SelfApproval`). A refused answer changes nothing: the Input goes on
  waiting. Whoever an Input asks may reject it, their own Run too.
- One reject denies the Run with the reason `Rejected`, and makes its other
  Pending Inputs Stale.
- An answer to an Input that no longer waits, or whose Run does not, or that
  lost a race with another answer, is a conflict (−32018, reason
  `Answered`). An answer that is none of those the Input takes, is empty, or
  does not fit its schema is refused with −32016, reason `InvalidAnswer`.
- Once every Input of a Run is satisfied, the Run waits for its lease.
- An Input that expires expires its Run, and its other Pending Inputs become
  Stale, also those past their own `expiresAt`: only the first to expire is
  Expired. A Run that goes stale makes its Inputs stale.

### Inputs a plugin asks for

An idempotent action asks for an Input of type `text`, `choice` or
`secret` with `input/request` ([`protocol/`](protocol/README.md)). The
Input is named `<run>-<index>` like the others, carries the label
`up1x.dev/requested: "true"`, has no Policies, and expires after 24 hours.
It is answered with `api/answer`: `value` holds the text, the option, or
the secret, and `reject: true` rejects it, which denies the Run. A `text`
or `choice` answer must fit the schema of the Input. Unlike an approval,
an agent may answer a `text` or `choice`. The answer to a `secret` comes
only from the `cli` surface (`up1x approve` at a hidden prompt; any other
surface is refused −32010, reason `SecretAnswerSurface`); the kernel keeps
it in a temporary Secret named after the Input, and the Input records only
who answered. The Run resolves that Secret; it is deleted once the Run is
final.

### Sensitive inputs

The literal value of an input that the schema of the action marks
`x-up1x-sensitive` is kept in a temporary Secret of the Run, and
`spec.inputs` holds only a reference `{secret, key}` to it, so neither the
digest nor the Store holds the value ([`secrets.md`](secrets.md)). A
reference given for such an input is kept as it is. A Run reached through
its idempotency key compares its inputs without the sensitive ones. The
Run resolves its temporary Secrets with `secret/resolve`, and so do its steps
that it passes them on to ([`secrets.md`](secrets.md#secrets-of-steps)); they are deleted
when the Run becomes final, however it ends, and with the Run.

## Plans

A plan of a dry run is described by [`plan.schema.json`](plan.schema.json).
A plan that does not fit it is refused with −32016, reason `InvalidPlan`,
and fails the Run.

A plan may carry content as base64: a `planRef`, what the plugin can run
exactly as planned (a saved plan file), and `blobs`, each marked
`sensitive` or not. The kernel takes the content out before it masks the
plan, and keeps in its place only `{digest, size}`, the SHA-256 of the
content as it was. So the diff that a surface shows comes only from the
masked `changes`; no surface ever gets the content.

- The content of a `planRef` and of a sensitive blob is sealed with
  AES-256-GCM under the key of the store, with its digest as additional
  data, and belongs to the Run. It is deleted once the Run is final,
  however it ends, and with the Run. A store backup without the key cannot
  read it.
- Other blobs are kept as ordinary blobs the Run refers to, unless their
  content holds a secret the Run resolved or masked: such a blob is kept
  as a sensitive one, with its content and digest unchanged, and is shown
  with `sensitive: true`.
- For an approval, the plan with these addresses is the plan of the Input,
  so the digest of the `planRef` is part of the digest of the Input.
- A Run with `spec.dryRun` ends with its plan, so the sensitive content is
  not kept at all; only its address stays in `status.plan`.

`action/invoke` of a Run approved with a plan that has a `planRef` carries
`approvedPlan`, the digest of that `planRef`. The action reads it with
`blob/get` and runs exactly that plan, or fails with `-32014` (Stale) when
the tool can no longer run it, for example because it planned differently
since; the Run then fails with that code. A plugin that does not support
saved plans ignores `approvedPlan`.

## Moving a Run on

The executor of the kernel moves every Run that has not ended:

0. A Run Pending with the condition `WaitingForRefs` waits for the
   objects around its target, as `apply.md` describes for a converge and
   a delete; it is then judged, or fails with `RefsFailed`. A converge
   whose target changed generation while it waited goes Stale, reason
   `Superseded`.
1. A Pending Run is judged by Policy once, against its target as it is
   then. A Run whose digest no longer matches goes Stale, reason
   `DigestChanged`. A Run that needs root asks for its password with its
   approvals, as [Privilege](#privilege) says. A deny makes it Denied. With obligations, the Run waits on its approvals. An
   approval of an action whose effective traits have `dryRun: true` is
   about the plan the plugin answers to `action/dryRun`, within the
   timeout of the action and without a lease, never from the instance
   that keeps root in a kernel that runs as root
   ([`plugins.md`](plugins.md#instances)); a plugin that answers with
   an error, or with a plan that does not fit its schema, fails the Run
   and no Input is made. An approval of any other action is about the
   summary of intent.
2. A Run with nothing left to answer waits for its lease, then has its
   digest computed again right before it starts: a change makes it
   Stale, and it is not invoked. A delete whose object no longer names
   it in `status.deletionRequested` goes Stale, reason `Redeclared`.
   - A step of the lifecycle (`converge`, `delete`, `adopt`) takes the
     lease on its object, whatever the concurrency of its action.
   - Another Run that writes takes the lease that the concurrency of its
     action names: `object` (the default) on its object, `kind` on every
     object of the kind. With `none` it takes no lease, but fails with
     code `-32012`, reason `Locked`, `retryable: true`, while a Run of
     the lifecycle of the object holds the lease on it.
   - A dry run, and a Run of an action that only reads, take no lease.
   - A Run that has waited 5m for its lease fails with code `-32012`,
     reason `Locked`, `retryable: true`. The time before the kernel started
     does not count. Until then the message of its condition `WaitingForLock` names
     the Run that has the lease, such as `waits for run/<name>, which runs on the same
     object`, and changes only when another Run has it.
   - Leases are not reentrant: a Run whose lease is held by a Run it
     descends from, through `spec.parentRun`, fails at once with code
     `-32012`, reason `HeldByAncestor`, `retryable: false`.
3. A Running Run is invoked. A dry run is answered by `action/dryRun`
   instead: the plan goes to `status.plan` and the Run Succeeded, or the
   Run fails with what the plugin answered. First, the `tools` of the
   Package of the plugin are checked ([`package.md`](package.md#tools)):
   one that fails fails the Run with `ToolMissing` or
   `ToolVersionMismatch`, before the plugin is asked for anything. A
   plugin that cannot be started fails the Run with the reason `PluginNotStarted`, before
   anything is invoked; one that is waiting out the backoff after a crash
   is tried again once it may start. In a kernel that runs as root, a
   plugin that cannot run as `runAs` ([`kernel.md`](kernel.md#root))
   fails the Run with `PrivilegeDropFailed` instead, with a message that
   says to fix `runAs` or to give the action `privilege: root` with
   `traits` in the root file. The dry run and the plan of an action that
   has it already run as `runAs` too, and their message says only to fix
   `runAs`. A Run whose digest no longer matches once its plugin is there,
   as after an upgrade of the plugin meanwhile, goes Stale, reason
   `DigestChanged`: its first invoke is of what it was judged as, or
   never comes. The same is checked before each later attempt: the Run is
   not invoked again, and what the attempt before did stays unknown.

Anything that may change the digest of a Run (an apply, a render, a
change of the Policies, an upgrade of a plugin) has every Run that has
been judged but not invoked checked again: one whose digest changed goes
Stale, with its Pending Inputs.

A cancel makes a Pending or AwaitingInput Run Cancelled, and its Inputs
Stale, so that they can no longer be answered. When its plugin is just
asked for the plan of its approval, that is sent `action/cancel`, and
what it still answers is dropped. A Running Run that is
being invoked is sent `action/cancel`, and one waiting for its next
attempt or for its children is Cancelled, as is one whose plugin was not asked
yet. Once `api/cancel` answered without an error, the Run is not invoked again
by itself and makes no more children, those that resolve a Secret included,
however the invoke that was under way ends ([below](#invoking-a-run)). Only the
kernel that took the cancel knows of it until then: when that stops before the
invoke has ended, the next one resolves the Run as any other that was Running.
A Run of an action with [steps](#finally) of which one ran stays Running, with
`status.cancelling: true`, until its `finally` ended; cancelled again, it is Cancelled at
once. A Run in the phase Unknown, until the kernel has
resolved it, is not cancelled (code `-32018`, reason `NotCancellable`).
A Run that has ended is not changed (code `-32018`, reason `Finished`).

When the kernel starts, it kills the plugin processes that a previous
kernel left, makes the Runs that were Running Unknown and resolves them
as below, and takes up every Run that has not ended. Finished Runs past
their retention are removed every hour, once their outcome is settled and each
Run above them has ended, which reads there what is done. The
target of one that was invoked, other than a dry run, keeps that it was, which a
delete reads
([`apply.md`](apply.md#delete)). So does that of a Run that `api/delete`
removes.

A kernel that starts uses what the latest stored apply installed only
when the workspace files still give it ([`kernel.md`](kernel.md)). Until
then, a Pending Run that needs judging or invoking waits with the
condition `WorkspaceNotLoaded`, which says to run `up1x apply`; its next
transition removes it.

Every change of the phase of a Run writes an entry to the audit log, and
so does every evaluation by Policy, with each Policy that matched and
what it decided, and every answer to one of its Inputs.

A Run keeps the kernel alive while it is Pending, Running or Unknown. A
Run that waits only for a person does not.

Runs of a converge, a delete or an adopt carry the label
`up1x.dev/lifecycle`.
A Run without it that changed `status.outputs` of its target carries
`up1x.dev/settle: outputs`, and keeps it after it ended while a Run above it, of an
orchestrator or of an action with steps, has not; until then it is not removed, and a retry
of that Run waits for it ([`apply.md`](apply.md#converge)). When one of either, or any Run on a Composition,
that is not a dry run ends, it gets the label `up1x.dev/settle: pending` in the same write, and the executor then
writes its outcome into its target, in one transaction that also removes
the label; a kernel that restarts takes these up again.

## Invoking a Run

A Running Run holds the lease on its target, or on its kind, unless it
takes none; `fencingToken` and `fencingScope` are sent only with a lease.
Each attempt is one
`action/invoke` to the plugin that owns the kind of the target (see
[`protocol/`](protocol/)), with the effective spec and traits of the
target and the inputs of the Run. The timeout of one invoke is the
effective timeout of the action, 5m when none is written.

How an invoke ends:

| The plugin | The Run |
| --- | --- |
| answers with outputs that fit | Succeeded, with `status.outputs`; sensitive outputs are references to Secrets ([`secrets.md`](secrets.md)) |
| answers with outputs the kernel cannot keep: the key of the store cannot be read for a sensitive output, or the store fails to write the outcome | Unknown, with the condition `OutcomeNotKept` whose reason is `SecretKeyUnavailable` or `OutcomeNotRecorded`; the action took effect, so the plugin is not blamed |
| ends with `-32011 AwaitingInput` after `input/request` | AwaitingInput, until the Inputs it asked for are answered; then Running with `attempt` one higher ([`protocol/`](protocol/README.md)) |
| answers with outputs whose numbers break the number rule, that do not fit the `outputs` schema of the action, or whose output marked `x-up1x-type-from` is not of the type that the caller wrote | Failed, reason `InvalidOutput`, code `-32016`, never retried: the action may already have taken effect |
| answers with outputs that make the answer larger than a message can be | Failed, reason `MessageTooLarge`, code `-32603`, never retried: the action may already have taken effect ([`protocol/`](protocol/README.md#messages)) |
| answers with an error | Failed with its code, reason (`PluginError` when it names none), message, `retryable` and `details`. A message or a reason of more than 64 KiB is cut there, once its secrets are masked, and ends with how many bytes are left out; the whole message is in the log of the Run, stream `stderr`, when its action stores logs. Details of more than 64 KiB as JSON are left out |
| stops after `action/cancel` with the reason `Cancelled` | Cancelled |
| answers a cancelled Run with something to go on after: `-32020 Waiting`, `-32011 AwaitingInput`, or an error that is `retryable` | Cancelled, with the children it waits for |
| says that it stopped the action at its timeout and that nothing of it runs any more ([`protocol/`](protocol/README.md#deadlines)), as `exec` does of a program on this machine | Failed, reason `Timeout`, code `-32017`, never retried by itself; the message names the timeout and the field that sets it. Cancelled when the Run was cancelled too |
| dies, times out without saying so, also when it answers with outputs after that, or is killed after `action/cancel` | Unknown, or Cancelled when the Run was cancelled and its action has the effect `none` or `read` |

`status.error.details` keeps the `details` of the plugin's error, such as
the `exitCode` of a program, so that a failed Run records them too. Details
whose numbers break the number rule are left out.

When an action with `keepResult: true` succeeds, the kernel writes
`status.results.<action>` of the target: `{value, at, run}`, where
`value` is `status.outputs` of the Run, `at` the time in RFC 3339 and
`run` the name of the Run.

A Run whose logs are `ephemeral`, which its `status.logs` then says, writes no
log to the Store: what the plugin sends with `run/log` goes only to the clients
that follow the Run. Of its outputs, the strings go to those clients too, as
`<name>: <text>` in the stream `outputs`; the other outputs are stored. The
kernel holds the latest 1 MiB of this in memory, and lets go of it 30 seconds
after the Run has ended or when it stops. A client reads it as any other log
([`api.md`](api.md)); where some of it is no longer held, a line in the stream
`stderr` says so.

A Run on a plugin with the permission `host-env` records in
`status.forwardedEnv` the names, never the values, of the variables of
the user's environment that the plugin received.

A Run that reaches a final phase lets go of its lease. A lease that
expired and was taken by another holder is left alone.

### Unknown outcomes

An Unknown Run keeps its lease, and is resolved once the instance that
ran it is gone:

- An action with the effect `none` or `read`, or a `write` that is
  idempotent, runs again with the next attempt, up to 3 attempts. The
  executor waits 10s before attempt 2 and 20s before attempt 3.
- A Run that was cancelled does not run again by itself, as though its attempts
  had run out: when its plugin did not stop and had to be killed, when it was past
  its timeout already, or when the kernel could not keep the outcome. One with the effect `none` or `read` is
  Cancelled instead, as nothing about it is unknown.
- When the attempts of an action with the effect `none` or `read` run
  out, the Run fails with the reason `UnknownRetriesExhausted`.
- A `write` with `privilege: root` never runs again by itself, idempotent or
  not: the program that it ran as root may still run, as a kernel that is not
  root cannot stop it. This does not hold for a dry run, nor for a Run of an
  orchestrator or on a Composition, whose child Runs follow it themselves.
- Any such Run, any other one, and an idempotent `write` whose attempts ran out,
  waits on an Input named `<run>-unknown-<attempt>` of type `choice`, whose
  schema is the enum `retry`, `assume-succeeded` and `assume-failed`. When the
  timeout passed, its prompt says so, as does the message of the condition
  `AwaitingInput` of the Run.
  It expires after 7 days, failing the Run with the reason
  `UnknownUnresolved`. `retry` runs the Run again with the next attempt,
  `assume-succeeded` makes it Succeeded, and `assume-failed` makes it
  Failed. In local mode only the owner answers it.

## Runs of an orchestrator

A Run of an action with `orchestrates: true` runs the calls of its target
as child Runs ([`protocol/`](protocol/README.md#orchestrators)). Its
traits are the heaviest of those of its calls
([`rendered.md`](rendered.md#calls-of-an-orchestrator)), and its digest
covers the calls with the digests of their targets, so a target whose spec
changes before the Run is invoked makes it Stale.

Before a Run of an orchestrator, or on a Composition, is judged, the kernel asks
the plugins for the calls it does not know yet
([`object/validate`](protocol/README.md)), as after the apply that installed
their Package: those of the target, and of each orchestrator that it runs through
others, once each. What they name counts from the start, for the Policies too. A
plugin that refuses one of those objects fails the Run, reason `InvalidSpec`,
before anything runs.

- **Policy.** The Run is judged for a deny of a Policy only, a `when` that
  fails included: an approval that a Policy or the
  [security profile](#security-profiles) asks for is asked of each child Run,
  which is judged as any Run, with its own traits. What the profile `serve`
  denies an agent it denies the child Run too, not its parent: such a step
  is Denied when its turn comes, after the steps before it ran, and its plugin
  is never invoked. In the tree of a Composition an orchestrator is judged as
  every other node. A dry run is not invoked: its plan lists
  each call, `op: call` on `<kind>/<name>` (`*` for a target that is not
  literal), with the effective traits of its action. `warnings` has an entry
  for each call whose action is written as `irreversible`, as the warning below says.
- **Children.** A child is at depth one more, for the origin principal of
  its parent, an agent when an agent set the spec of the target last, on
  the surface `orchestrator`, with the key `<parentRun>/<step>`, which
  returns the same child whatever its phase, for an action that only reads
  too. A child that is none of the calls is refused. A retry has a new key;
  after a child on a target and action failed, was cancelled or expired, or
  went stale once an invoke of it had ended without an outcome
  (`status.invoked`), a new child of the same parent on them, whatever its
  key, is refused (`RetryNotIdempotent`) unless their traits are idempotent.
  One that went stale before it was invoked may run again.
- **Warning.** When the kernel makes a child whose action is written as
  `irreversible`, it writes a line to the log of the parent, in the stream
  `stderr`, before the child is invoked: `up1x: step <step> runs
  <action> of <kind> <name>, which cannot be undone`. Written means in the
  Definition, a `traitsWhen` or the `traits` of the root files, of the action or of
  any that it calls. One that is irreversible only because nobody wrote a
  `reversibility`, as of a `Command`, is not warned of, but one whose target is not
  known is. A Policy may deny the
  step after that; one that lets it run without an approval does not silence
  the line. A child that is replayed, or
  reused in a redrive, adds none.
- **Redrive.** In a redrive, a child asked for with the key
  `<parentRun>/<step>` returns the child of an earlier Run that it reuses
  when that one succeeded with the key `<earlier>/<step>` or
  `<earlier>/<step>/<try>`, on the same target and action: the plugin
  learns its outputs from `run/create` as from a replay, and nothing runs.
  One that did not succeed and has steps of its own is redriven by the new
  child, whose `retryOf` names its last try. A child that would run with another digest now is refused with `-32018`,
  reason `StepChanged`: the step is neither reused nor run again. `Waiting`
  may name a reused child.
- **Calls not known.** A Run whose target has no calls named for its
  effective spec, such as an object that waited for the outputs of others
  or that the apply that installed its Package stored, asks the plugin for
  them with `object/validate` before it is judged, keeps them with the
  target, and takes the digest and traits that they give; a plugin that
  refuses the object fails the Run (`InvalidSpec`).
- **Waiting.** An invoke that ends with `-32020 Waiting` leaves the Run
  Running with the condition `WaitingForChildren` and `status.waiting`,
  `{runs, wakeAt}`, with no invoke open. A kernel that restarts keeps it
  so. Once one of the Runs ended or `wakeAt` came, the digest is computed
  again (changed means Stale) and the Run is invoked again, with the same
  attempt and its last checkpoint. A Run that ends while it waits, Stale,
  Cancelled or past its bound, cancels the Runs it waits for. A Run that
  waits keeps the kernel alive
  only with a `wakeAt`, and never holds back a kernel that is asked to
  stop for a new version.
- **Timeout.** `timeout` bounds one invoke; `timeoutFrom`, when its field
  is set, bounds the whole Run from when it started, waiting included. An
  invoke gets the lesser of the two that is left. Past the bound, the Runs
  it waits for are cancelled and the Run fails with the reason `Timeout`,
  also before an invoke and while it awaits an Input its plugin asked for.
- **Children that outlive it.** A child of an orchestrator, or of one of
  its children, whose parent ended or is gone while it did not is
  cancelled, whether it ran already or not; one whose outcome is unknown
  is resolved first.
- **Unknown.** An Unknown Run of an orchestrator runs again by itself, up
  to 3 attempts, and finds its children again by their keys. A Run on a
  Composition is never Unknown for a kernel that stopped, and does the same. It may ask for an Input with `input/request`.

### Steps from the spec of an object

A Run of an action with [`stepsFrom`](package.md#steps-from-the-spec) is one of an orchestrator, of
which the kernel itself runs the steps, as [those of a Composition](#runs-on-a-composition). No
plugin is asked for its calls, which are its steps. What is above holds for it, and this:

- A child has the kernel in `createdBy`. Only the same step again is a retry, which the traits of its action
  have to allow: another step on the same target and action is not. A server judges each child by the
  right of its origin principal to run that action.
- Who wrote the spec is told as the Run is judged, and holds for each of its steps: a spec that is
  written again, or back to what it was, changes neither whom they run for nor which are asked about.
- **ask.** A question is asked once no other step is under way, as an Input of the Run, with the
  name of the step in the label `up1x.dev/step`. The Run then is AwaitingInput. A redrive keeps
  the answers of the Run that it retries.
- **Bound.** `timeoutFrom`, or the `timeout` of a step above that runs the action, bounds the
  whole Run, but for its `finally`.
- **finally** runs also when the Run goes past its bound, when what it was judged by changed, and when a question
  is rejected or expires: what runs is cancelled, and the Run ends after `finally`, as Failed
  `Timeout`, Stale, Denied or Expired. Those of `finally` are as the spec that was judged has them, and run for
  who wrote that. Before any step ran or any question was answered, the Run ends at once.
- **Once all of its steps succeeded**, with `finally` or without, the Run ends as they did: neither its bound nor
  another spec makes it fail, and its outputs are those of the spec that was judged.

## Runs on a Composition

A Run on a Composition, `status.composition: true`, invokes no plugin:
it makes one child Run per step of its action, in the order they are
written, or per child for its converge and delete (see
[`apply.md`](apply.md)).

- **Judged once.** The Run is judged by Policy, while Pending, for every
  pair of target and action in its tree, its own included, with its
  origin principal and surface: a deny of any node denies it, naming the
  node; the obligations of all nodes merge into one set, and one
  approval covers the tree. The approval is about a summary of intent
  with `nodes`: each node, its target, action, traits, and `policies`,
  the Policies that ask for it (an empty name for a default obligation).
  A node is named by its path: the names of its steps or ids of its children from the
  top, joined by `/`; the Run itself is `.`.
- **Values not known yet.** The outputs of steps that have not run, the
  outputs of children not written yet, and the values a child reads from
  the other children, itself or by way of its parent, and those it takes
  from the UID of a parent that does not exist yet, count as not known
  when the tree is judged. A decision that depends on one fails the Run,
  before any child Run, with the reason `PolicyNeedsRuntimeValue`, naming
  the node and the Policy. A `traitsWhen` of a child that reads one counts
  as holding, so the tree is judged by the heaviest traits it may have;
  the child Run has those of the value it reads then.
- **Frozen contexts.** `status.contexts` holds, for each node, the
  digest of what its decision depended on: the effective spec of its
  target, its labels and annotations with their origins, its
  contributions through the API and the objects it refers to, with each
  value not known yet, listed in `unknown`, replaced by one marker. A
  value that becomes known thus changes nothing. An object it refers to
  counts with its UID and the digest of its effective spec. Another child
  in the same tree, which may not exist yet, counts differently, unless
  it fills a slot of the target:
  - one that is itself a node counts by its `apiVersion`, `kind` and name
    alone, since its own child Run checks its context; in a field listed
    in `unknown` it does not count at all;
  - one that is no node, as a child without a converge or one that the
    action runs nothing on, counts by its name and the digest of its
    effective spec, without its UID. What it reads from other children is
    replaced by the marker there when the Run runs an action of all of those, and
    changes it itself. That digest also covers how writes through the API
    shaped it from outside the tree, itself or by way of its children and
    of others that are no node and that it refers to;
  - a write through the API that shaped the target by way of a child in
    the tree, however many objects away, does not count otherwise. One
    that shaped its parent, or an object outside the tree that it refers
    to itself, does.

  In a converge, a child that reads the outputs of one that has no
  converge counts with the digest of that one besides, as its Run writes
  it. For each of those children `status.contexts` holds the digest of its
  effective spec and its labels alone, by the ids that lead to it, and for
  the parent, as `.`, that of its own: the kernel compares them before it
  writes such a child. One with a value that was not known is written only
  while the parent is as it was too, as the value may mix in one of the
  parent.

  The object in a slot starts a tree of its own, and its context holds its
  `apiVersion`, `kind`, name and UID besides: another object in the slot,
  or one made again with the same name, changes it.
- **Child Runs.** A child Run has the key `<parentRun>/<id>`, or `<parentRun>/<id>/<n>` for
  the nth retry of a step, the labels
  `up1x.dev/parent-run` and [`up1x.dev/child-of`](#target-and-labels), `spec.parentRun`, the depth of its parent, its
  origin principal, surface and `onBehalfOf`, and `createdBy: kernel`.
  It is not judged again: where it would be judged, again as it takes its
  lease, and before each attempt, the kernel computes the context of its
  target again;
  one that changed makes it Stale, never invoked, and its parent Failed.
- **Steps.** The [steps](package.md#steps) of an action run in the order written, each once
  those of the item before ended, or those that it `needs`, and those that it reads. The id of
  a step is its name, or `step-<n>` without one.
  `status.calls` lists the last child Run of each step, `{id, run, phase}`, and how far the steps
  are is read from the child Runs alone.
  - Steps whose turn has come start together. What each runs, and its inputs, are told for all
    of them first, so none starts when that fails for one. Once a step failed, those that run go
    on to their end, and no other one starts or is retried.
  - `continueOnError: true`: the step does not fail the Run, and the others go on. Its phase
    stays as it ended, such as `Failed`, and it gives no outputs, so a step that reads one is
    skipped. A step that could not run when its turn came does not run later.
    When its turn comes after the spec of the target changed, the Run fails all the same: that is
    no failure of the step.
  - `retry: {max, backoff}` runs a step that is Failed, Cancelled or Expired again with a new
    child Run, up to `max` times, each `backoff` after the one before finished. One with steps of
    its own starts from its first. A kernel that is asked to stop does not wait for a backoff: the
    next one goes on, as the time follows from `finishedAt`. An action that is not idempotent for
    this target, with what the action that holds the step says of it, fails the Run before its
    first step with the reason `RetryNotIdempotent`, whatever `continueOnError` says.
  - A step whose `when` gives `false` is skipped: it has no child Run, and its phase in
    `steps` is `Skipped`. So is one whose `when` or `with` reads an output of a step that
    was skipped, unless the expression gives a default, as in
    `steps.x.outputs.?value.orValue(0)`, or asks with `has()`. An output of the action that
    reads one is left out.
  - An error in an expression fails the step, and never skips it.
  - When the tree is judged, a step that the spec and the inputs already skip is no node, and
    a child that only such a step runs counts as one that is no node. A `when` that
    reads what an earlier step gives is not known yet, and its step is judged as one that runs.
    An error that is known by then, such as a target that does not exist, an empty slot, or a
    `timeout` longer than what fills the slot takes, fails the Run before its first step, also
    for a step with `continueOnError`, as it cannot be judged. Later it fails the step.
  - The child Run has the `timeout` of the step in `spec.timeoutMs`, and in `status.traits` the
    traits that the step was judged by, with what the action that holds it
    [says of it](package.md#steps). So a step that is idempotent only by that runs again by
    itself once its outcome is unknown.
  - An action whose steps lead back to it, on the same object, is refused: it would never end.
  - The steps read the spec that was judged. Once another one is effective, no further
    step runs, and the Run fails, after [`finally`](#finally).
  - The outputs read the spec that was judged too. When they read `self`, `status.judged`
    keeps that spec until the Run ends, and once all steps succeeded the Run succeeds with
    them, also when the target has another spec since, does not render, or is gone. So
    `status.outputs` after a converge is of the spec that it ran with, until the next
    converge.
  - A new child Run is a [retry](#runs-of-an-orchestrator) only of the same step: another one
    may run the same action of the same target after one that failed.
- **Failure.** A child Run that ends other than Succeeded fails the
  parent with the reason `CallFailed`. The message says why, such as
  `step tell failed: sh exited with exit code 7; the steps that succeeded: [build, test]`, and
  `error.details` holds `succeeded`, the ids of the steps that succeeded, and `failed`, the id
  of the first one that did not. Of an action with steps, both leave out those of
  [`finally`](#finally) that succeeded, and count a question that was answered. The steps after it never run, but for those of
  [`finally`](#finally), which wait for those still running beside it. A Composition that
  no longer renders, as with an output that a child just wrote, fails the
  parent in the same way, once the child Runs it made have ended.
- **Unknown.** A parent whose kernel stopped is resolved as an
  orchestrator: it runs again by itself, up to 3 attempts and without a
  backoff, and never asks an Input. It goes on from its first step: a
  child Run already there is found again by its key, whatever its phase,
  and not made twice; a child Run that was Unknown follows its own rules,
  and its parent waits for it.
- **Redrive.** In a redrive, a step that succeeded in an earlier Run counts
  as made: `status.calls` names the child Run of that one, its outputs are
  those the steps after it read, and its target is not invoked. The Run is
  judged for all of its tree again. Before it makes its first child Run, it is
  checked once more as the retry was, with its own inputs, which an
  orchestrator may have given it otherwise than the earlier Run: it fails
  then, with the reason of that refusal.
- A dry run of a Composition is refused with `-32016`, reason `NotSupported`, and makes no Run.

### finally

The steps under `finally` run once those under `steps` ended, in order, or as their own
`parallel` and `needs` say: all succeeded, one failed, or the Run was cancelled. They are judged and approved with the others, so nothing of
a Run that is denied, rejected, or cancelled before it starts runs. They read the phase of
each step in `steps`, which is `Skipped` for one that did not come to run.

- One that fails does not hold up the next. The Run ends as its `steps` did. When these
  succeeded and one of `finally` failed, it fails with that one. The message names each that
  failed, the first of `steps` first.
- **They go by what was judged.** `status.judged` keeps the effective spec that the target had
  as the Run started, with its labels, annotations and contributions through the API, until the
  Run ends. When the target has another spec since, does not render, or is gone, the steps left
  of `steps` do not run, and those of `finally` do as if nothing had changed. Once the target is
  gone, one on a child of it fails.
- **Cancel.** The steps that run are cancelled, those after them are skipped, none is retried,
  and `finally` runs. The Run is Cancelled then, but it Succeeded when all of `steps` had, and Failed when
  one of them failed. While `finally` runs, the first cancel changes nothing else. A second
  one cancels the steps that run, those below them too, and the Run is Cancelled at once. The
  cancel is in the Store: a kernel that starts goes on with it. A cancel of an orchestrator
  above reaches the Run as the first one does, and its `finally` runs though the orchestrator
  ended.
- A step whose outcome is unknown keeps `finally` waiting until a person says how it ended, a
  cancelled Run too.
- **Redrive.** Once a step of `finally` ran, a retry is refused with `-32018`, reason
  `StepChanged`, unless it is `--from-start`: what it cleaned up may be what the steps left
  need. That holds as well for a Run above it that would redrive it.

## Runs that resolve a Secret

A Secret whose `source` is `{ref: <kind>/<name>}` keeps its values in
that object, of a kind that implements `secretsource.up1x.dev/v1`
([`interfaces/`](interfaces/)). When the plugin of a Run calls
`secret/resolve` for a key of such a Secret, and the reference is one it
may resolve ([`secrets.md`](secrets.md)), the kernel resolves the key with
a child Run, while the call waits:

- **What it runs.** The action of the kind that implements `resolve`, on
  the source, with the inputs `secret` and `key`. Each call makes one
  child Run, for one key of one Secret; a call for the same key again
  makes another.
- **Who it is.** The child has the key
  `<parentRun>/secret/<secret>/<key>/<n>`, where `<n>` counts the child
  Runs that resolved values for the parent, this one included, so that no
  key ever replays an earlier child. It has the label
  `up1x.dev/resolves-for` with the name of its parent, `spec.parentRun`,
  the depth of its parent, its origin principal, surface and
  `onBehalfOf`, and `createdBy: kernel`. Its effect is `read`,
  so its key matches no other Run, and it takes no lease. It is recorded
  in the audit log as any Run is.
- **Not judged again.** It inherits the decision about its parent: no
  Policy judges it, and it asks for no approval. Since it is not judged,
  its action may not write: the kernel refuses the call with −32010
  `SecretSourceNotReadOnly`, and makes no child, when the effective traits
  of the action, made heavier by the root files, have the effect `write`,
  and with −32010 `SecretSourceNeedsRoot` when they need root. Both are
  permanent.
- **Before it is made.** The source must exist, be of a kind that
  implements the Interface, and have its condition `Ready` `True`; the
  Secret must declare the key. A source that would resolve a value for a
  Run that already resolves one from it, through the chain of Runs that
  resolve values one for another, is refused with −32010
  `SecretSourceCycle`, and so is a chain longer than 5.
- **Invoked at once.** The kernel invokes the child as soon as it is made,
  with the timeout of its action, on the instance of the plugin of the
  source, which may be the instance that waits. It cancels the child
  once the invoke that waits for the value has ended. A child that cannot
  start its plugin fails with `PluginNotStarted` or `PrivilegeDropFailed`; one that has not ended
  when the call returns is cancelled, and so is one that a stopped kernel
  left: it never runs again.
- **The value.** The output `value` goes only to the `secret/resolve` of
  the parent, whose mask takes it. The child never stores it: its
  `status.outputs` leave it out, its mask takes it before anything of the
  child is written, and its log is held until its invoke ends and then
  written masked, up to 1 MiB per stream. A child that gave no value
  writes no log of its own, only a line that says it was withheld, since
  what it held may hold a value the kernel never learned. Its progress is dropped.
- **Failure.** A child that does not succeed fails the call with
  `SecretSourceFailed`, the code of the error of the child (−32603 when it
  has none), and `details` with the `run`, its `phase` and the `reason`
  of its error.

## Privilege

A Run raises its privileges only when it is an executing Run whose
effective traits have `privilege: root`: not a dry run, not a Run on a
Composition, not a Run of an orchestrator, and not a Run that resolves a
Secret. Their privilege is derived, for display, Policies and `deny`
only; the child Run that executes asks for the password.

**Place.** The kernel finds where the Run raises its privileges without
reading what its kind is:

1. the object that the field of the spec of the target marked
   `x-up1x-privilege-scope` refers to, such as `host` of a Command;
2. else the target itself, when the spec schema of its kind marks a field
   `x-up1x-privilege-secret`, such as a Host;
3. else `local`, this machine.

A place is named `<kind>/<name>`, as a reference writes it, or `local`.
`local` and `host/local` are two places for the same machine: one apply
that runs actions in both asks for the password twice.

**No password asked.** The kernel asks for no password when the object of
the place holds a reference in a field marked `x-up1x-privilege-secret`
(the kernel gives that Secret), holds `true` in a field marked
`x-up1x-privilege-nopasswd`, when `sudo.nopasswd` in the configuration of
the user lists the place ([`config.schema.json`](config.schema.json);
`local` and `host/local` there each stand for both), when the kernel runs
as root and the place is `local` or `host/local`
([`kernel.md`](kernel.md#root)), or when the cache holds a password for
it. A place that claims no password
falsely only makes sudo ask for one, and the Run fails with
`SudoPasswordRequired`: no password is sent.

**Input.** Otherwise the kernel makes an Input of type `secret` with
`purpose: privilege`, in the same judgement as the approvals of the Run,
named after them, so that one screen asks for both: the approvals, then
the password. The Run is invoked once every Input is Satisfied. On a local
kernel only the owner answers it, and everywhere only from the CLI, at a hidden prompt (`-32010`
`SecretAnswerSurface` from any other surface); an agent never does
(`AgentAnswer`). The answer is kept only in the memory of the kernel:
the Input records the answer with no value, and no Secret, blob, log line
or audit entry holds it. A rejected or expired approval, or a rejected
password, makes the password Input Stale and drops what was typed.
`up1x approve` answers the approvals first and asks for the password only
when the Run still waits for it. On a server anyone with the verb `approve` on
the target of the Run answers it.

A Run that is Running and finds, before its invoke, no password the
kernel holds for it any more (the kernel restarted, or the cache expired
after it was judged) asks again: it goes to `AwaitingInput` with
`awaiting: Password` and a new Input. A kernel that starts makes each
Pending password Input of a Run that waits Stale and asks with a new one,
since it holds none of the answers of its predecessor.

**Cache.** Once sudo accepted a password, the plugin calls
`privilege/accepted` and the kernel keeps the password in memory for the
cache time of the Project, `spec.privilege.cache` (`5m` when not
written, `0` for none), keyed by the Project, the place, the UID and
digest of the effective spec of the object of the place, and the owner. A
server ([`server.md`](server.md)) keeps none, whatever the Project says: each Run
asks again.
Changing the spec of the object, such as the address of a Host with the
same UID, asks for a new password; another Run on an identical object uses
the cache. A password sudo refused is never cached, nor one that the Run
reports accepted without having been given it through `secret/resolve`:
`privilege/accepted` is then refused with `-32010` `PasswordNotResolved`.
`--no-sudo-cache` on
`up1x run` and `up1x apply` (`noSudoCache` of `api/run` and
`api/applyWorkspace`, and of the Run) keeps the Run out of the cache: it
neither takes a password from it nor puts one in it. The cache dies with
the kernel.

**Agents.** A Run of an agent that a Policy `allow` let through without
an approval never takes the password from the cache: it asks for the
password, and that answer confirms the Run. On a local kernel only the owner
gives it, and on a server whoever may answer the Input, [as above](#privilege).
A Run of an agent the owner approved may use the cache.
A password from `x-up1x-privilege-secret`, `x-up1x-privilege-nopasswd`
and `sudo.nopasswd` apply to agents too: the `allow` already names the
agent and `privilege: root`.

**Invoke.** `action/invoke` of such a Run carries `privilege: {password}`:
`true` when the kernel gives a password through `secret/resolve` with
`privilege: true`, `false` when the place takes none. Every Run that
raises its privileges is marked privileged in the audit log.

**Environment.** A program that runs as root gets `HOME`, `USER` and `PATH`
of root, never those of the user: through sudo, as its policy sets them;
in a kernel that runs as root, without sudo, the home of root in the user
database, `root`, and `PATH` of the system folders that only root can
change, as sudo with `secure_path` sets them, and no `TMPDIR`, as sudo
keeps none ([`plugins.md`](plugins.md#running-a-program-as-root)). A
system folder that someone other than root can change, such as a
`/usr/local/bin` that Homebrew gave to the user on macOS, is left out of
that `PATH` without a word; when a program named without a path is in no
folder left, `StartFailed` names each folder passed over and why.
So it reads no file of the home of the user, such as `~/.gitconfig`, and
a program that it names without a path is looked for only in folders
that only root can change, and passed over when it is a script whose
interpreter someone else can change. What such a folder holds, a symbolic link to
elsewhere included, is the choice of root; the folders of `PATH` are not
checked again for each program found there. A
program named with a path runs as it is: the approval holds for the
arguments, not for what that file holds. The inputs as
`UP1X_INPUT_<NAME>`, `spec.env` of a Command and what `env.allow` names
still reach it and may set any variable, `PATH` and `LD_*` included, as
sudo lets a rule for `ALL` do: `spec.env` is part of the digest that the
approval holds for, and `env.allow` is the configuration of the owner.

In a kernel that does not run as root, a program named without a path is
looked for in the `PATH` of the user's login shell, in its order, passing
over one that the user can change, as a rule of `up1x doctor --sudoers`
refuses it, and given to sudo by the absolute path of the first one left:
a program of the user in a `~/bin` before `/usr/bin` never runs as root.
When every one found is passed over, the Run fails with `StartFailed`
before sudo starts, so no password is sent
([`plugins.md`](plugins.md#running-a-program-as-root)).

In a kernel that runs as root, a program of an action with `privilege:
user` runs as `runAs` with the `PATH` of its plugin, which holds only
system folders that only root can change, never the `PATH` of the user's
login shell, and `env.allow` cannot set it
([`plugins.md`](plugins.md#environment)): a program that it names without
a path is never one that the user may change, as in a `~/bin` that
`runAs` can reach. `spec.env` of a Command may set `PATH`, as it is part
of the digest that the approval holds for.
