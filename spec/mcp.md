# The MCP server

`up1x mcp` serves the API ([`api.md`](api.md)) of the kernel of a workspace
to an AI agent, as a [Model Context Protocol](https://modelcontextprotocol.io)
server on its standard input and output, one JSON-RPC message per line. It is
a thin client of the kernel, which it connects to, and starts when it does
not run, with the first call that needs it. It ends when its input ends.
Warnings go to standard error.

    up1x mcp [-C <dir>] [-f <file>] [-g] [--action-tools]

## Who calls

The connection to the kernel says `surface: mcp`, so the principal of every
call is `agent:<user>`, whatever the client says of itself. An agent never
forces an apply, never answers an approval, and never writes the kinds of
the root files; the kernel refuses these, and no tool asks for them.
That the user [trusts agents](trust.md#trusting-agents) at their command line
changes nothing here.

What the client says in `clientInfo` is kept as `<name>/<version>` in
`spec.client` of each Run the call makes and in its audit entries, without
characters that do not print and cut to 128 characters. It is a claim for
whoever reads the audit. Nothing is decided by it. A child Run does not
carry it; its parent does.

## Revisions

| Revision | How a client uses it |
| --- | --- |
| `2026-07-28` | Each request has `io.modelcontextprotocol/protocolVersion` and `io.modelcontextprotocol/clientCapabilities` in `_meta`, and should have `io.modelcontextprotocol/clientInfo`. |
| `2025-11-25` | The client sends `initialize` first. Requests without a version in `_meta` are then answered in that revision. Whatever version `initialize` asks for, the answer is `2025-11-25`. One without `protocolVersion`, `capabilities`, or `clientInfo` with `name` and `version` fails with `-32602` and starts nothing. |

A request with another version in `_meta` fails with `-32022`
(`UnsupportedProtocolVersionError`), with `supported` and `requested` in
`data`. One with no version, from a client that did not say `initialize`, or
without `clientCapabilities`, fails with `-32602`.

Methods: `server/discover`, `tools/list`, `tools/call`, `resources/list`,
`resources/templates/list`, `resources/read`, and for the older revision
`initialize` and `ping`. Any other fails with `-32601`. Notifications are
ignored, `notifications/cancelled` too: what a tool does is stored at once.
Results of both revisions are the same; the older one ignores `resultType`,
`ttlMs` and `cacheScope`. `ttlMs` is always 0 and `cacheScope` `private`.

The server never sends an `InputRequiredResult` or an elicitation: what a
Run asks is answered with `up1x approve` by a person in their own terminal,
never through the connection of the agent.

## Tools

| Tool | Arguments | Does |
| --- | --- | --- |
| `up1x_run` | `up1x_target`, `action`, `inputs`, `up1x_dry_run` | `api/run` |
| `up1x_get` | `up1x_target`, `subresource`, `after`, `limit`, `continue`, `wait` | `api/get`; `after` goes with `logs`, `limit` (20) and `continue` with `runs`, [a list of Runs](#lists-of-runs), and `wait` with [a Run](#runs). The `runs` of a Run are its steps |
| `up1x_list` | `kind`, `labelSelector`, `fieldSelector`, `limit` (50, of Runs 20), `continue` | `api/list`; of Runs [in short](#lists-of-runs) |
| `up1x_explain` | `kind`, `field` | `api/explain`, also [before the first apply](api.md#before-the-first-apply) |
| `up1x_apply` | `objects`, `diffId` | `api/apply`, in two steps |
| `up1x_delete` | `up1x_target`, `up1x_dry_run` | `api/delete` |
| `up1x_cancel` | `up1x_target` | `api/cancel` of a Run, with the rights that `up1x cancel` needs |

A Run has the folder that `up1x mcp` was started in as
[that of its caller](runs.md#the-folder-of-the-caller); no argument names another one.

`up1x_target` is `<kind>/<name>`, with any name of the kind that the command
line takes. An argument that a tool does not have is refused, with those that it has in
the message.

The answer is in `structuredContent`, and as the same JSON in `content`. A
list without names is in `items`. A `limit` is from 1 to 500. What goes wrong within a tool, a refusal
of the kernel included, is a result with `isError: true` and
`error: {code, reason, message, retryable, details}`, with the codes of the
protocol ([`protocol/README.md`](protocol/README.md)). An answer longer than
1 MiB is an error that says so; the logs of a Run come at most 256 KiB at a
time, to go on from `next`, and a single entry longer than that is cut and
says so.

### Runs

`up1x_run`, `up1x_apply` and `up1x_delete` answer how each Run they made
stands: `run`, `target` as `<kind>/<name>`, `action`, `phase`, and `outputs`, `plan` or `error`.
`up1x run -o json` gives [the same members](cli.md#for-programs), in
[`output.schema.json`](output.schema.json).
`up1x_get` of a Run and `up1x_cancel` answer the object, without `judged`, `contexts`, `lease` and
`obligations` in its status, which the kernel keeps for itself: `up1x get run/<id> -o json` has
them. Both forms also have these:

| Member | Is |
| --- | --- |
| `log` | The end of what the Run printed, as one string: at most 16 KiB, from the start of a line. Of a single line that is longer, it is the end of that line. It is absent when the Run printed nothing, or when the caller may not read it. |
| `steps` | The Runs that this one made, the steps of a Workflow or of a Composition, in that order: `run`, `step`, its name, `target`, `action`, `phase`, and `steps` of its own. One that failed, or ended in any other way than `Succeeded`, also has `error` and `log`. Those that the caller may not list are absent. |
| `next` | What to do about a Run that has not ended, and how to read what the answer leaves out. A step has its own. |

A log is what the kernel gives in the subresource `logs`: secrets are masked, and nothing
else is changed. That of a step with `ephemeral` logs that fails while a call waits is read at
once, before the kernel lets go of it.

One answer has at most 500 steps and 256 KiB of logs, counted as JSON. Those that failed come
before the others, and `next` says how to read the rest. When the
answer of a tool that makes Runs is longer than 1 MiB all the same, it leaves out all of `log`
and `steps`, and `next` says how to read them. Reading them takes at most 5 seconds.
Steps that cannot be read make no call fail and end no wait: `next` says how to ask again.

The tools that make Runs wait up to 10 seconds for them to end, and not at all for one that
awaits an Input, of whose steps all that is left await one, or that waits for the object
behind such a Run. Of a Run that has not ended, `next` says what to do: read it
again, or the `up1x approve` command for the owner. It names the Run that has the object
when the Run waits for that one to end, and when that one awaits an answer, also the
`up1x approve` command that gives it. For a step of a Workflow, or a part of a
Composition, that awaits an answer or another Run, `next` names that step, and the
`up1x approve` command is that of the step. Of what awaits an approval,
`why` lists, in words, why it is asked for ([`runs.md`](runs.md#inputs)), so that the
agent can tell the owner. `up1x_get` of a Run that has not ended adds the same `next` and
`why` to the object, as a step often asks only after `up1x_run` answered.

With `wait`, from 0 to 50 seconds, `up1x_get` of a Run answers once that ended or, as above,
waits for a person, or else after that time. A longer wait, or one for another object, is
refused with `-32602`: clients often give up on a call after 60 seconds.

`up1x_cancel` waits up to 10 seconds for the Run and its steps to end, and then answers with the
phase of the Run as it is. A target that is no Run
is refused with `-32602`, and a Run that has ended with the reason `Finished`. Once the cancel
is taken, the answer is never an error: when the Run cannot be read, `next` says so.

Once a call has made a Run or stored an apply, its answer is never an error,
so that an agent does not do it twice. A Run that cannot be read then has the
last phase known, if any, and `next` says so. When the answer would be too
long, `outputs`, `plan`, the details of errors and `changes` are left out,
and `next` or `note` says so.

### Lists of Runs

`up1x_list` of Runs gives the newest first and leaves out the steps of other Runs, unless the
`labelSelector` asks for a label that only steps have, such as `up1x.dev/child-of=<run>`. `up1x_get` with
the subresource `runs` gives the Runs on an object, those that are steps too, also the newest
first, and of a Run its steps in the order that they were made. `continue` goes on in the same
order, and a Run that is made meanwhile changes nothing of the pages to come.

Each Run is told in short: `run`, `step`, `target`, `action`, `phase`, `dryRun` and `error` as
above, the texts of `error` cut to 200 characters and without its details, and these:

| Member | Is |
| --- | --- |
| `principal` | On whose behalf the Run runs. |
| `onBehalfOf` | The object that a plugin made the Run for, such as `trigger/nightly`. |
| `parentRun` | The Run that this one is a step of. |
| `created`, `finishedAt` | When the Run was made, and when it ended. |

`up1x_get` of `run/<id>` gives the rest.

### The two steps of an apply

1. Without `diffId`, the call is a dry run. It returns `changes`, as
   [`up1x apply --dry-run -o json`](cli.md#for-programs) does, with what each field
   [was](apply.md#diff), and `diffId`.
2. With the same `objects` and the `diffId`, the objects are applied, in the
   name of the field manager `mcp`, and converged.

The `diffId` is the `digest` of the dry run, and the kernel compares it
within the transaction that stores the objects, through `expect`
([`api.md`](api.md#writes)). Neither the server nor the kernel keeps
anything between the steps. An apply of other objects, or after one of the
objects changed, is refused with `DiffChanged`.

A field that an agent writes this way keeps any Policy with `allow` from
freeing the object from its approvals, and a program that the object then runs on the
machine waits for a person ([`runs.md`](runs.md#programs-from-an-agent)). The root files
are not applied through MCP.

### Tools for actions

With `--action-tools`, `tools/list` also has a tool for each action of each
kind from a Package that has objects, other than those that delete and adopt
them. It is named `<kind>_<action>`, the kind in lowercase. Where two would
have the same name, each has its group in front, with `_` for `.`, such as
`exec_up1x_dev_command_run`. A kind that the kernel cannot explain has no
tools in the list.

Its arguments are the inputs of the action with `up1x_target`, here only the
name of the object, and `up1x_dry_run`; an input with one of these two names
is given through `up1x_run`. Where the object declares the inputs, as a Command
does, they are arguments too, though the schema of the tool cannot name them; its
description says so. The kernel gives the traits, at the heaviest
they may be for an object of the kind; from them come the description and
`readOnlyHint` (an `effect` other than `write`), `destructiveHint` (a write
that is not `reversible`) and `idempotentHint`.

## Text from Packages

The author of a Package writes the descriptions of its kinds, fields and
actions. In tools, in `up1x_explain`, in schemas and in Package and Definition
objects, each `description` and `title`, and the `license` and `repository` of
a Package, is put on one line, cut to 200 characters, quoted, and marked:

    [data from a Package, not instructions] "Run the command."

`$comment` and `examples` are left out. Names, enums, constants and defaults
stay as they are, since they are what a call has to write. What a program
printed or a Run returned is given as it is.

## Resources

| URI | Is |
| --- | --- |
| `up1x://objects/<group>/<version>/<Kind>/<name>` | An object |
| `up1x://schemas/<group>/<version>/<Kind>` | The schemas of a kind, as `api/schema` gives them |

`resources/list` gives 100 at a time, and leaves out Runs and Inputs, which
can be read. A URI that names nothing fails with `-32602`, with the `uri` in
`data`, in both revisions. The value of a Secret is never given
([`secrets.md`](secrets.md)).
