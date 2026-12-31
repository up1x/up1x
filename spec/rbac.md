# Rights

A server, which many users share, judges what each of them may do by the
Roles of the workspace. A local kernel serves one user and judges no rights:
Role and RoleBinding objects may be in its files, so that the same files work
on a server, and change nothing there ([`check.md`](check.md)). A server also
has the security profile `serve` ([`runs.md`](runs.md#security-profiles)), and is
started with `up1x serve` ([`server.md`](server.md)).

## Roles and RoleBindings

Both are kinds that only the root files declare. What counts are the objects
that the last apply of the workspace stored, not the files.

A Role has `rules`. A rule grants its `verbs` on the objects of its `kinds`,
each written `<group>/<Kind>`:

- `actions` limits the verb `run` to those actions, by the name that the kind
  gives them. A Run asked for by the name of an action of an Interface is
  judged by the action of the kind that implements it. Without `actions` the
  rule grants every action.
- `when` is a CEL expression ([`expressions.md`](expressions.md)); the rule
  grants only where it is true. It reads `object`, the object with its
  effective spec, labels and annotations; `oldObject`, for an apply the object
  before it, or `null` for a new one, and for any other verb the same as
  `object`; `principal`; `project`; and `now()`.

For the verb `apply` the `when` must be true of the object as the apply leaves
it and, unless the object is new, of the object before the apply, then read as
both `object` and `oldObject`. So nobody changes the label that a `when` reads
to get at an object that it leaves out.

A RoleBinding gives the Role named `role` to its `subjects`:

| Subject | Is |
| --- | --- |
| `user:<name>` | That user, and not the agents of that user |
| `agent:<user>` | The agents of that user, and not the user. They have a right only where the user has it too. |
| `group:<name>` | Each principal that `groups` of the Project lists under that name, written `user:` or `agent:` |

An agent never has more rights than its user, as anyone can mark their own
call as that of an agent: what an agent asks for is granted only when Roles
grant it to `agent:<user>` and to `user:<user>`. The rights that an apply
needs count the same way. A side that is an owner has every right, and the
other side decides; the agent itself is an owner only when both are.

Rights only add up: a principal has what any rule of any of its Roles grants.
There is no rule that takes a right away; a Policy with `deny` does.

`owner` is a built-in Role with every right. A Role of that name in the files
changes nothing of it. The user that the server runs as has it without a
RoleBinding ([`server.md`](server.md#who-may-do-what)). `group:owner` holds the principals that a RoleBinding
gives this Role, for Policies and for `principal.groups`; an agent counts there
as its user does. As a subject it gives nothing.

## What is refused

Whatever cannot be judged is refused. A rule with a `when` grants nothing
when the expression:

- does not compile for the kind of the object, fails, or costs too much;
- gives something else than `true`;
- depends on a value that is not known yet.

It grants nothing either on an object that does not exist, that is gone, or
that waits for the outputs of others (`RefsNotReady`) or does not render
(`RenderFailed`), as nobody knows what that object is. An apply is the
exception: it judges a waiting object as it is declared, with what templates read from other objects not known. A rule
without a `when` grants on all of these.

Whether an object waits is what the kernel keeps with its rendering
([`rendered.md`](rendered.md#rendered)), not its condition `Ready`, which its
plugin may write.

A refusal has the code `-32010` and the reason `Forbidden`. It says the same of
an object that does not exist as of one that the caller may not reach.

## Verbs and methods

A caller whom no RoleBinding names is refused every method, before anything is
said of what it asks for.

| Method | Needs |
| --- | --- |
| `api/get` | `get` on the object, for each subresource too |
| `api/list` | `list` on some object of the kind. The pages leave out the objects that a `when` does not grant, and `continue` names none of them. |
| `api/watch` | `watch` on some object of the kind, when the call names one. The change of an object that the caller may not watch is not sent; for a deletion that takes a rule without a `when`. Rights are judged for each change as they are when it is sent, like the object that it carries. |
| `api/apply`, `api/revert` | `apply` on each object sent, as the apply leaves it, and the rights [below](#applying). |
| `api/delete` | `delete` on each target, and for an Overlay `apply` besides ([below](#overlays)). That a target does not render, so that it cannot be deleted, is said to anyone who may delete it, and why only with `get` on it. |
| `api/adopt` | `adopt` on each target; an owner, for a whole scope without targets |
| `api/run` | `run` on the target with the action, also for a dry run and for a retry. An idempotency key that names an earlier Run needs `get` on that Run. That the target does not render is said to anyone who may run it, and why only with `get` on it. |
| `api/answer` | `approve` on the target of the Run. An approval counts `from`, `quorum` and `selfApprove` besides ([`runs.md`](runs.md#inputs)): being an owner does not stand for them. Whom an approval asks is said only with `get` on the target. |
| `api/cancel` | `cancel` on the target of the Run |
| `api/discover`, `api/schema`, `api/explain` | A RoleBinding that names the caller, whatever its Role grants, and for an agent one that names its user too. They tell of kinds, not of objects. |
| `api/applyWorkspace`, `api/updateLock`, `api/trust`, `api/filesSchema`, `api/expand`, `api/check`, `api/setSecretValue`, `api/sudoRules`, `api/backup`, `api/audit` | An owner. No verb stands for them. |
| `kernel/status` | Nothing. Someone who is no owner is told the version alone. |
| Any other method, those of the kernel process among them | An owner, and those of the process on the socket of the server only ([`server.md`](server.md)) |

What is done with a Run or an Input is judged by the target of the Run: `run`,
`approve` and `cancel`, and reading them and the log with `get`, `list` and
`watch`. A Role that names the kinds Run and Input grants nothing by that. When
the target is gone, or another object has its name, a rule without a `when` on
its kind grants still. Of a Run that is gone itself nobody knows the target, so
only an owner sees its deletion in a watch.

A retry, a cancel and an answer give only the name of the Run or the Input to a
caller that may not `get` it.

## Applying

Besides `apply` on the object, an apply needs:

- `use` on each Secret that it makes an object refer to: a reference to a
  Secret that is new, in another field, or to another key;
- `use` on each Secret that an object refers to itself, when the apply changes
  anything in the spec of that object, as another `image` or `run` could give
  the value away;
- `use` on each Secret that an object refers to, when the apply adds a
  reference with `x-up1x-ref` to that object, such as a Command on a Host with
  an ssh key. A Run on the one may resolve the Secrets of the other
  ([`secrets.md`](secrets.md));
- the same for a Secret whose `source` is an object: `use` on each Secret that
  the object refers to, when the apply sets another `source` or other `keys`;
- `get` on each object that the templates of an object it sends
  read through `refs`.

This covers what the apply adds to other objects too, through an Overlay, and
the children that a Composition renders. Of an object that the apply does not
send, only what it did not read or refer to before counts.

An Overlay counts though no object it patches exists yet, by what its patch
itself writes; the children that a Composition would render with it do not count
until there is one. A reference to a Secret with only `secret` counts as one to
that Secret, and one with only `key` as one to a Secret that is not known. A key
of `refs` without a kind that names no object now takes an owner.

When the Secret is not known, the apply needs `use` by a rule without a `when`.
That is so for a reference that a template gives as a whole or in part, also
to a child of a Composition, and for a reference to an object that does not
exist or waits for others.

So someone who may not use the Secrets of a Service cannot change its image, but
may still run its actions: the rights are judged when an object is applied, not
when it runs. A reference to an object that holds Secrets, once there, needs
nothing more: someone may change what a Command runs on a Host whose key they may
not use.

### The Secrets granted to an object

For each object the kernel keeps which Secrets passed, those of its children
and those of the objects it refers to included, and `secret/resolve` gives the
values of no other: it is refused with `-32010`, reason `SecretNotGranted`, and
the value is not read. So a Secret that an object comes to refer to in another
way than by an apply of that object is not given at once:

- When a rendering outside an apply, as after new outputs of an object that it
  reads, makes it refer to another Secret, or to another object with Secrets,
  the origin principal of that change ([`runs.md`](runs.md)) is judged, and the
  audit log records either answer. One refused stays refused, whatever else
  changes.
- When an object that it refers to gets another Secret, nobody is judged. The
  Secret is given through that object only once the one that refers to it is
  applied again.

A Run is given the Secrets granted when it was invoked, whatever is applied while
it runs. A Composition keeps the ones that its children use as they are stored until
it converges, for the Runs on them and for its delete. Of an object that does not
render, an apply judges what is written in it, and what its templates give later is
judged as above.

Whoever may use a Secret grants it by applying the object again, also as it is.
An apply of the workspace, which an owner makes, grants every Secret of the
objects of its files. What a local kernel applied has nothing granted, so the
first apply of the workspace on a server is needed before its Runs get a Secret,
and an object written through the API before that is applied again.

### Files of the server

A field that names a file or a folder of the workspace is read from the folder
of the server. Only an owner makes an object name another one than it named
before, itself, through an Overlay or through a template of its parent: any
other apply is refused before the file is looked for, so the refusal does not
tell whether it is there. What an object names already is read again as it is now
in every apply that renders the object.

### What an apply tells

The result of an apply leaves out each other object that it changes and that the
caller may not `get`, with the Run it made of it; so its `digest` does not cover
these. A revert by someone who may not `get` the object tells that it changed, not
how. An Overlay that does not patch an object, and an object that refers to one
that is deleted, are named only to someone who may `get` them.

The audit log records each `use` and `get` that an apply, or the deletion of an
Overlay, was judged by ([`store.md`](store.md#audit-log)). A refused one is
recorded though the apply stores nothing. A dry run records only a refusal.

The right to apply an object is the right to its converge: that Run needs no
`run`.

An object that is there is refused as it is, before the apply says who owns its
fields, and a revert before it says whether there is such a revision. The `get`
comes before the rendering, whose errors quote the outputs that it reads. An
error or a refusal about an object that the apply does not send names it, and
the Secrets that it refers to, only to a caller that may `get` it. The audit log
names them in full.

### Overlays

An Overlay changes the objects that it patches, so to add, change, revert or
delete one takes `apply` on the Overlay and on each object that it patched
before or patches after. The `when` is judged by each of these objects before
and after, as when it is applied itself. An Overlay with a `labelSelector`, or
one that names an object that does not exist, may come to patch an object made
later: that takes `apply` on the kind it targets by a rule without a `when`. An
object that changes only since it reads or refers to one that is patched does
not count.

A change of an Overlay may also bring back what it took out of an object: to
delete it, to revert it or to give it another target takes the `use` and `get`
[above](#applying) on what each of these objects comes to use by that. Only an
owner deletes an Overlay without which an object no longer renders.

## Runs that a plugin or the kernel makes

A Run that a plugin makes with `run/create` is judged by its origin principal
([`runs.md`](runs.md)), which needs `run` on the target; refused, the plugin
gets `-32010`, reason `Forbidden`. Besides:

- a controller that acts on the object of `onBehalfOf` itself needs only
  `apply` on it, or for a child of a Composition `apply` on the Composition at
  the top;
- a Run caused by an event needs `get` on the object that the event is about:
  the object that `data.object` or the subject of a system event names, or for
  an event of a plugin the objects with the name of its source. When that
  object is gone, a rule without a `when` grants for a system event, and
  otherwise only an owner has such a Run made.

A Run on a Composition needs `run` on each object that a step finds through a field of the
spec, `target: "${self.spec.<field>}"`, a slot too, as whoever wrote the spec chose it; otherwise the
Run is Denied. So does the same of a kind that a step runs in turn. The children of the
Composition, and an object that a step names as `<kind>/<name>`, need nothing more: the right to
run the action holds for what its Definition says it does.

## Sources read from the server

The types `file` and `poll` of a Source ([`plugins.md`](official/events.md#the-package-events))
read files and URLs from the server, and what they read goes to the event log
without a Run that a Policy could judge. So whoever may `apply` a Source may read
what the user of the server can, an address of its own network among it. No rule
of the kernel limits that, as it knows no kind of a Package; a `when` does:

```yaml
kind: Role
metadata: { name: hooks }
spec:
  rules:
    - kinds: [events.up1x.dev/Source]
      verbs: [get, list, watch, apply, delete]
      when: "object.spec.type == 'webhook'"
```

As the `when` has to be true before and after an apply, nobody with this Role turns
a webhook into a `file`, nor the other way round. `up1x check` warns of a Role that
grants `apply` on Sources without a `when`.

## Plugins

A plugin may `get`, `list` and `watch` the objects of the kinds it owns, and
write their status, without any Role. No Role gives it more, and none has a
verb for a status.
