# The command line

`up1x` is a thin client of the kernel ([`kernel.md`](kernel.md)): every
command other than `up1x init`, `up1x help`, `up1x completion`, `up1x version`, `up1x package`, `up1x kernel`, `up1x store restore`, `up1x store relink`, `up1x store fork`, `up1x workspace list`, `up1x workspace remove` and `up1x doctor` without `--sudoers` connects to the kernel
of its workspace, starting it when it does not run, or a server ([below](#choosing-a-server)), and calls the API
([`api.md`](api.md)) with the surface `cli`, or `mcp` for `up1x mcp`.
What a local kernel that is stopping refuses (`KernelStopping`) goes to the next
one. The command waits up to 30s for each such kernel to stop. A command that waits for
a Run on a server and loses the connection, as when the server starts again, says so on
standard error and tries for 30s in all to get an answer from it before it fails. The Run
goes on all the same.

## Flags and help

Flags may come after the name of the command, before its arguments or after them.
Those that every command takes, `-C`, `-f`, `-g`, `-p` and `--context`, may come before
the name too. A flag of one letter has one dash, and every other two: `-o json`,
`-ojson` and `--output json` are the same, and `-dry-run` is an error. `--` ends the
flags, and only `up1x run` takes what follows. A flag that a command does not
have, a command that is not there, and arguments that are too many or too few are
usage errors; for a name that is mistyped the error says which command it may
stand for. So does the error about an object that is not there, `<kind>/<name>`, name the
one of that kind whose name is close.

`up1x help [<command>]`, and `-h` or `--help` with any command, print what it does,
its flags and examples on standard output, and exit with 0. They need no workspace,
start no kernel and write nothing. `up1x` alone prints the help too. A command that
only holds others, such as `up1x store`, is a usage error without one of them.

## Choosing the workspace

`-C <dir>` (`--directory`), `-f <file>` (`--file`), `-g` (`--global`),
`-p <name>` (`--project`) and `UP1X_FILE` choose the entry file as
[`workspace.md`](workspace.md) says. They are accepted by every command, and
giving more than one of `-f`, `-g` and `-p` is a usage error, unless `-f` is a file of
manifests ([below](#applying-manifests)).
`up1x package` uses no workspace: there `-f` names a Package file.

## Choosing a server

A command goes to a server ([`server.md`](server.md)) instead of the kernel of a
workspace on this machine when a context is named: with `--context <name>`, else
with `UP1X_CONTEXT`, else in `workspaces` of the configuration of the user for the
folder of the workspace. The contexts are in `contexts` there
([`trust.md`](trust.md)); nothing in a workspace names one. As the workspace is
then that of the server, `-C`, `-f`, `-g` and `-p` cannot be given with a context, but for
`-f` with a file of manifests.

The token for it is `UP1X_TOKEN`, or the one that `up1x login` keeps in the
keyring as the service `up1x.dev/context/<name>` with the `url` as the account: a
context whose `url` changed has none, and the old one goes nowhere. `up1x apply`
says which folder of the server it applies. `up1x doctor`, `up1x store` and `up1x
schema sync` work on this machine alone, and refuse a context. `up1x kernel` and
`up1x serve` refuse `--context`, and do not look at the others.

## Agents

The command sends `api/hello` the agent markers it finds in its
environment. A command with a marker never asks a question, even on a
terminal.

## Questions

A command asks only when standard input and standard output are
both terminals, it carries no agent marker and it has no `-o`; `up1x run`, which asks on standard
error, only when that is one too. Before the first question about
the approvals of a Run it prints, once, [what they are about](#what-an-approval-shows). `up1x approve`
prints it too (on standard error, unless an apply made the Run, or the command asks and
that is no terminal: then all of it is on standard output, with what the Run asks later
and what its program prints there), and then asks once for each Run, also with `--apply`.
Without a terminal the command is itself the answer, and approves at once.
An answer is only to the Input as the command showed it: when that changed or takes none any more (`Answered`), a command that waits for the Run
says so, looks at the Run again, and asks again if it still waits. When the connection
breaks before the server says whether an answer counts, it looks at the Input first, and
gives the answer again only if the same one still waits. An answer that a server does not count
([`runs.md`](runs.md#inputs): `NotAsked`, `SelfApproval`, `AlreadyApproved`) is
told on standard error, and the command goes on with the next Input and Run; it
fails with the first of these refusals when no answer counted and none was left for
later. A Run that waits
only for others is one without a question. On a server a command that waits for a
Run first asks whether an answer of the caller would count (`api/answer` with
`dryRun`), and asks nothing about an Input that is someone else's to answer.

### What an approval shows

```
? deploy/prod ship needs your approval          c735434c
  because    the Policy ask-prod asks first
  asked by   user:dev
  inputs     version: "1.2"
  runs       on host/local, as you; can be undone
    test     sh -c 'cd app && python3 -m unittest -q'
    pack     tar -czf /srv/app-1.2.tgz app
    send     sh send.sh /srv/app-1.2.tgz prod
             secrets:
               TOKEN: from secret/server, key token

Run it? [y = yes, n = reject, Enter = later]
```

- A line `because` for each reason to ask ([`runs.md`](runs.md#inputs)), who asks, the inputs of
  the Run, and, of a target that asks for it, the folder where it runs (`runs from`).
- `runs` says on which Host, as whom, and whether it can be undone. `without sudo` stands where the
  user is not known, and in place of `as you` is the user [`runAs`](kernel.md#root), such as `as nobody`,
  when the kernel runs as root. What only reads, changes nothing, is safe to repeat (idempotent), or runs a program that the
  approval does not show, says so. Below it is a line for each step, or for each part of a
  Composition, also for those that no reason is about. A step on a Host is the command that it
  runs, and any other its target and action. What differs between the steps, each of them says itself.
  Then come its `when`, which steps may run beside it, how often it runs again, and its other inputs.
- `spec` is the effective spec of the target. It is left out when the inputs of the steps have
  every text in it, as a value or a whole word of one, and nothing else is in it. A part of a path is
  no word.
- The arguments of a command are the words of a POSIX shell, never shortened: copied with their
  indent, they are the same arguments. They are the input that `x-up1x-args` marks, and in a spec
  the fields `argv`, `command`, `entrypoint` and `interpreter`. An argument of many lines, or with characters that a
  line cannot show, such as an escape of the terminal or one that turns the direction of the text, is written with
  `printf`. What is known only once the Run is under way is `<known only ...>`.
- Any other text is in double quotes, as JSON with such characters escaped, and one of many lines,
  such as a `script`, is printed line by line, each behind a `|`, with such characters replaced.
  What has no quotes is no text of the plan: a number, or `from secret/<name>, key <key>` for a reference,
  where the schema of the kind says that there is one.
- In place of the spec and the steps, or after them, is the plan of the plugin. A member of the plan that the
  command does not know is printed as it is.
- Of a spec that is too large to show whole it names the `up1x get <kind>/<name> --rendered`
  that does, and of the inputs of a step also the `up1x get run/<id> -o yaml` that has those of the Run. UIDs, digests, and whether the action has a dry run are only in the Input itself
  (`up1x get input/<name> -o yaml`).

### The answers

The question about an approval is the same in every command, also about a step of a
Workflow, and names its three answers:

```
Run it? [y = yes, n = reject, Enter = later]
```

| Typed | Effect | Exit code |
| --- | --- | --- |
| `y` or `yes` | Approves the Run. | That of the Run |
| `n` or `no` | Rejects it, as `up1x approve --reject` does: the Run is `Denied` (`Rejected`), and nothing more is asked about it. | 3 |
| An empty line, or the end of the input (Ctrl+D), whatever was typed before it | Leaves it waiting. | 4 |
| Anything else | The question comes again. | - |

The letters may be upper case. What is left waiting the command does not ask about again. It goes
on as if the answer were someone else's: it prints the `up1x approve` command, waits for
`--wait`, and exits with 4. A `text` or `choice` that a plugin asked for, and the question what
became of a Run, are left in the same way, and a line that is none of the choices is asked
for again. An interrupt (Ctrl+C) answers nothing and ends the command with 1.

After a rejection the command also tells what follows from it. The object of a prune stays,
and `up1x apply --retry-prune` asks again. A Workflow whose step was rejected fails, unless
that step may fail (`continueOnError`), and `up1x run retry <run>` asks again. The exit code of
`up1x run` is then that of the Workflow. `up1x approve --reject` prints the same
as a no does, and exits with 0.

At a terminal, `up1x approve <run>` of a step of a Workflow, or of a part of a Composition,
waits for that Run and prints its output, and then waits for the whole, the Run at the top,
as `up1x run` does: it tells how each further step ended, asks about the next one in place,
and exits with the code of the whole. The steps that ended, and what the whole wrote to its
log, before the command began are not printed. The command does not go on to the whole after a
no to its first question, when the step still awaits an answer, or when the whole has
ended or the caller may not read it. Enter and Ctrl+C stop none of the Runs.

`up1x approve` alone, at a terminal, asks about all that awaits an answer in the workspace,
the oldest first, each as when its Run is named. On a server it leaves out what is someone
else's to answer. Enter leaves that one Run and goes on to the next. After the last question
it waits for the Runs as `up1x approve <run>` does, one after the other, and once for several
steps of one whole. With more than one it prints how each Run and step ended, but not their
output, and exits as [a command with many Runs](#exit-codes). When nothing awaits an answer it
says so and exits with 0. Without a terminal, for an agent, or with `--reject`, a Run or an
apply has to be named: the command lists what awaits an answer, exits with 2, and answers
nothing. Without a terminal, `up1x approve <run>` waits for that Run alone.

Every other question, such as that of a delete, of trust or of a Package, is asked with `[y/N]`. There
anything but `y` or `yes` is a no: nothing happens, and nothing is left waiting.

When a command does not ask:

- `up1x apply` of a workspace with a Package from git that the user does not trust as it is now is refused with
  `WorkspaceNotTrusted`, and exits with 3 ([`trust.md`](trust.md#trusting-a-workspace));
- `up1x apply` of Packages that need confirming prints their table and
  exits with 2, as no Input or Run awaits the answer;
- `up1x lock update` that needs confirming prints what it would change and
  exits with 2, without changing it;
- a Run that awaits approval prints its target, its action and the
  `up1x approve` command, such as `? command/reset awaits approval; run: up1x approve d0b8a9b9`,
  and exits with 4. One that awaits the answer to a question of a
  plugin says `awaits an answer`. `--wait <duration>` waits that long for an
  answer from elsewhere first. The time begins when the command first sees the Run await an
  answer that it cannot ask for itself, however long the Run ran before, and begins again with
  each Input that is new. A command with many Runs waits for one after the other;
- a step of a Workflow, or a part of a Composition, however deep, that awaits an answer is
  told in the same words as soon as the command that waits for the whole sees it, and asked
  about in place at a terminal, as `up1x approve` of that step asks. The command goes on
  while anything else of the whole runs, waits for another Run that goes on, or is to be tried again.
  Once all that is left awaits an answer, and `--wait` is over, it prints the phase of the
  whole, such as `● workflow/release is running (1a2b3c4d)`, and exits with 4; the whole
  goes on when the step is answered. On a server, a step whose target the caller may not
  `list` is not told, and the command waits for it; of one that they may not `get`,
  only that it awaits an answer;
- an Input that a plugin asked for is answered only at a terminal: a
  `text` or `choice` at a prompt on standard output, read from standard
  input, and a `secret` at a hidden prompt on standard error. Without a
  terminal, `up1x approve` prints the command to run in one and exits with
  4, without reading standard input; `up1x approve --reject` rejects it
  anywhere;
- the Input about a Run whose outcome is unknown ([`runs.md`](runs.md)), as when the
  kernel was killed while a program ran, is answered as a `choice` that a plugin asked
  for: `retry`, `assume-succeeded` or `assume-failed`, with no default. The command
  that waits for the Run says that its outcome is not known, and which timeout passed when
  that is why. It is no question to
  reject: `up1x approve --reject` is a usage error for it that names `up1x cancel`.

## Exit codes

| Code | Meaning |
| --- | --- |
| 0 | Succeeded |
| 1 | Failed, or `up1x doctor` warned |
| 2 | A usage or validation error |
| 3 | Denied |
| 4 | Awaiting an Input |
| 5 | Unknown |
| 6 | Stale, Expired or Cancelled |
| 7 | `up1x kernel --service` or `up1x serve` whose program was replaced by another version ([`kernel.md`](kernel.md#a-program-that-was-replaced)) |

A command that makes many Runs, such as `up1x apply`, exits with the code
of one of them, the first in the order 2, 1, 5, 3, 6, 4, 0. An apply
without Runs exits with 0.

`up1x apply` waits for more than the Runs that the API names. When a Run that it waited
for ended, and that Run or one below it changed an output that other objects read, it
waits for [the converges of these](runs.md#target-and-labels) too, and so on until
nothing follows. They count like the others for the exit code, for `--wait`, for the
questions of approvals, and when the command is interrupted. A converge that a later
one on the same object replaced before it did anything (`Superseded`) does not count: the
later one does.

## Output

### For programs

With `-o json` or `-o yaml` (`--output`) a command prints exactly one document on standard
output and nothing on standard error, also when it fails, so that what both hold together can
be parsed. It asks nothing, also at a terminal, and exits with the same code as without `-o`
where nobody can be asked. JSON is on one line, in the canonical form, and indented when
standard output is a terminal. `up1x get -w` alone prints a document for each change, and one
more for the error that ends it, if any, each on one line in JSON and after a `---` in YAML.

`up1x get`, `up1x history`, `up1x expand`, `up1x explain` and `up1x api-resources` print what
the API answers, exactly, and no warning. What is wrong with the files before the first apply
is the `fileError` [of that answer](api.md#before-the-first-apply). Any other command has what it would warn of in
`warnings`, as a list of texts.

An error is a document too, as [`output.schema.json`](output.schema.json) has it, also one
about the command line and one from before the kernel was reached:

```
$ up1x get command/helo -o json
{"error":{"code":-32019,"message":"get Command helo (exec.up1x.dev/v1alpha1): not found; did you mean command/hello?","reason":"NotFound"}}
```

| Member of `error` | Is |
| --- | --- |
| `code` | The [code](protocol/README.md) of the error, unless neither the kernel nor the command line gave it. |
| `reason` | The reason that the kernel gave, or the name of the code. The command line itself gives `Usage`, for what exits with 2, `Denied`, for what it does not let an agent do, and `Interrupted`. |
| `message` | What is wrong, in words. |
| `details` | What the kernel tells besides. Of a command that needs a confirmation of a person, it is what they would be shown. |

`up1x run` and `up1x run retry` wait for the Run, also for a dry run, and then print how it
stands, with the members that [`up1x mcp`](mcp.md#runs) gives a Run too:

```
$ up1x run deploy/test ship --with version=2.0 -o json
{
  "action": "ship",
  "error": { "message": "step send failed: sh exited with exit code 1", "reason": "CallFailed" },
  "phase": "Failed",
  "run": "01a2d1ae-398c-7a9a-bc46-ee2dfd1dba1f",
  "steps": [
    { "action": "exec", "phase": "Succeeded", "run": "...", "step": "test", "target": "host/local" },
    { "action": "exec", "error": { "message": "sh exited with exit code 1", "reason": "ExitCode" },
      "log": "server test refuses: disk full\n", "phase": "Failed", "run": "...", "step": "send", "target": "host/local" }
  ],
  "target": "deploy/test"
}
```

| Member | Is |
| --- | --- |
| `run`, `target`, `action`, `phase` | The name of the Run, its object as `<kind>/<name>`, its action, and its phase when the command stopped waiting. |
| `outputs`, `error` | What it gave, or why it did not succeed. |
| `dryRun`, `plan` | Of a dry run, `true` and what it would do. |
| `log` | The end of what it printed, at most 16 KiB, from the start of a line. |
| `steps` | The Runs that it made, with `step`, the name of each, and `steps` of their own. Only one that did not succeed has `error` and `log`. |
| `next`, `why` | Of a Run that has not ended, what to do, such as the `up1x approve` that answers it, and why it asks. `next` also says how to read the rest of a `log` that is cut. |

The Run as the API has it is `up1x get run/<id> -o json`.

`up1x apply`, `up1x delete`, `up1x lock update` and `up1x revert` print what they changed, and
how each Run stands that they waited for, `up1x apply` also [those that followed](#exit-codes):

```
$ up1x apply -o json
{
  "applyId": "01a2d1ae-398c-7a9a-bc46-ee2dfd1dba1f",
  "changes": [ { "diff": [ { "op": "replace", "path": "/replicas", "value": 2, "was": 1 } ], "op": "update", "target": "service/web" } ],
  "runs": [ { "action": "apply", "phase": "Succeeded", "run": "...", "target": "service/web" } ],
  "summary": { "created": 0, "deleted": 0, "failed": 0, "updated": 1, "waiting": 0 }
}
```

`changes` leaves out the objects that stay as they are, unless there is a warning about one.
With `--dry-run` the document has `dryRun: true` and no `runs`, and a change has `converge` or
`prune`, the action that would run with its traits, also where nothing else of the object
changes. `summary` counts the objects, and of `runs` those that did not succeed (`failed`) or
await an answer (`waiting`). `held`, `prunePostponed` and `lockChanges` are there when there is
something to tell: the objects that stay though no file declares them, how many were not
removed as the command was told, and how `up1x.lock` changes.

A command that was interrupted, or that could not wait for its Runs, prints how they stand next
to the `error`: they go on.

The other commands that make, answer or stop something print the same two documents:

| Command | Prints |
| --- | --- |
| `up1x approve <run>`, `up1x cancel` | How that Run stands, as `up1x run` does. `up1x approve` shows and asks nothing, also at a terminal: it approves the Run that it names, and without one it is a usage error. An answer that only a person at a terminal gives is left to them: the command exits with 4, and `next` says how. `up1x cancel` does not wait for the end, so `phase` may still be `Running`. |
| `up1x approve --apply <id>`, `up1x adopt` | `runs` and `summary`, as `up1x apply` does, with no `changes`. |
| `up1x stop`, `up1x start` | What `up1x apply` does. An object that goes on all the same is the `error`. |

What `--all` and `--from-scope` skip is in `warnings`, and so is what follows from a rejection,
such as the `up1x run retry` that asks again.

`up1x logs` prints how the Run stands too, but with the whole `log`, and that of each of
`steps`, also of one that succeeded. Of a Run that has not ended, that is what there is so far;
`--follow` is a usage error with `-o`.

These commands only read, and a time in them is one of RFC 3339:

| Command | Prints |
| --- | --- |
| `up1x status` | `workspace`, `project` and `kernel`; `waiting`, what awaits an answer, with the command that gives it as `next`; `failed`, [what failed the last time](#the-standing-of-a-workspace), with its `error` and the command that prints its log as `next`; `notReady`, `stopped` and `objects`, the objects of the kinds from Packages with their condition `Ready`; `running`, the Runs that have not ended; `notLoaded`, why the kernel has nothing installed; and `trustsAgents`. A list is there also when it is empty. |
| `up1x workspace list` | `items`, one for each workspace, with the `id` of its store. |
| `up1x doctor` | `findings`, each with its `level`, `ok`, `note` or `warning`, a `message`, and `next`, what to do, unless the message says so. It exits with 1 when there is a warning, which is no `error`. |
| `up1x schema sync` | `schema` and `packageSchema`, the paths of the files that it wrote. |
| `up1x check` | `findings`, each [as `api/check` gives it](check.md). |
| `up1x version`, `up1x --version` | `version`, `os`, `arch` and, when it is known, `commit`. |

```
$ up1x status -o json
{
  "failed": [ { "action": "ship", "created": "...", "error": { "message": "...", "reason": "CallFailed" }, "next": "up1x logs ...", "onBehalfOf": "trigger/nightly", "phase": "Failed", "principal": "user:dev", "run": "...", "target": "deploy/test" } ],
  "kernel": "running",
  "notReady": [],
  "objects": [ { "created": "2027-01-01T08:00:00Z", "ready": "True", "reason": "Running", "target": "service/web" } ],
  "project": "shop",
  "running": [ { "action": "ship", "created": "...", "phase": "AwaitingInput", "principal": "user:dev", "run": "...", "target": "deploy/prod" } ],
  "stopped": [],
  "waiting": [ { "action": "ship", "created": "...", "next": "up1x approve ...", "phase": "AwaitingInput", "principal": "user:dev", "run": "...", "target": "deploy/prod", "type": "approval" } ],
  "workspace": "/home/dev/shop"
}
```

Each of these documents is in [`output.schema.json`](output.schema.json). The commands that print what
the API answers, `up1x doctor --sudoers`, `up1x trust` and `up1x serve token` have none there. A command that has
nothing to print so, such as `up1x init`, `up1x secret set`, `up1x login` and `up1x completion`,
refuses `-o`.

### For people

Without `-o`, `up1x get` prints a table: `NAME`; the `columns` of the kind, which the kernel kinds have
too; `READY`, the status of the condition `Ready`, unless no object in the table has
it; and `CREATED`, how long ago the object was made, as its `uid` tells. Every table tells a time
this way, in the largest unit that it fills, such as `3m ago`, `5h ago` or `12d ago`, and one that
is still to come as `in 12d`; `-o` has the exact time. The elements of an array have commas
between them, an object is JSON, and `-` stands for what is not there. Characters
that would control the terminal are replaced. Run names are shown short: the last
8 hex digits, longer when that is ambiguous. Every command accepts a full
id, its last 6 or more hex digits, or a unique beginning.

`up1x get runs` has columns of its own, the oldest Run first:

```
RUN        TARGET             ACTION   PHASE           BY                WHEN     TOOK
c735434c   workflow/release   run      Succeeded       user:dev          5m ago   3.6s
7b7474c3   deploy/prod        ship     AwaitingInput   agent:dev         2m ago   -
ce3e1bb4   deploy/test        ship     Failed          trigger/nightly   2s ago   0.3s
14 steps are not shown; --all shows them
```

`BY` is the object that a plugin made the Run on behalf of, such as a Trigger or a Service that
its controller starts again, and otherwise the principal. `WHEN` is when the Run was made, and
`TOOK` how long one that ended ran. The Runs that another Run made are left out, and a line on
standard error says how many there are, of those that the caller may list. `--all` shows them, and
`-o` always has every Run.

A command that changes objects, such as `up1x apply`, lists [what changes](#lines-about-changes),
then its Runs, and ends with the counts.

`up1x run` and `up1x run retry` print the log of the Run while it runs, whatever its
`logs` say: what the program wrote to its standard output on standard output, and
what it wrote to its standard error there. Nothing is added to it, before a line
or after it, so that `up1x run command/x | jq` works, and only the values of Secrets are
replaced, as in every log: escapes for the terminal go through, as when the program is
run by itself. All that these two commands say themselves goes to standard error. When the
Run succeeded and wrote nothing to its standard output, they print its `outputs` there as
YAML, each line behind two spaces, such as the answer of an `HttpApi`, unless there is no more than an `exitCode`. A
sensitive output is the reference `{secret, key}` to its value.

While they wait for the Run of a Workflow or of a Composition, `up1x run`, `up1x run retry` and
`up1x approve <run>` print a line for each step of it once it ended, and then
[how the whole ended](#lines-about-runs):

```
  ✓ test      command/test          0.1s
  ✗ staging   deploy/test ship      0.4s
      ✗ send  host/local exec       0.1s   exit code 1
          server test refuses: disk full
  - tell      command/tell                 skipped

✗ workflow/release failed at staging after 0.6s
  go on from staging:  up1x run retry fd1dba1f
  the whole log:       up1x logs fd1dba1f
```

What a step that succeeded wrote is not printed, and neither are its own steps. Below one that
did not are those of its steps that did not either, down to the one that failed, and below that the
end of its log. A question that was answered has a line too, with its prompt and the answer, and a
step that did not run has one with `-`. A step that a retry reuses has no line, as it did not run, and neither has a question
that a retry skips, unless it is `--from-start`.
`up1x approve` alone prints these lines too when it waits for more than one Run. Any other command
that waits for Runs prints only the steps that did not succeed, below the line of a Run that did not
succeed either. On a server, a step that the caller may not `list`
has no line, and the log of one that they may not `get` is left out; the error of the whole
says why its step failed to all who may read that.

Of any other command that waits for Runs, only the log of a Run with `ephemeral` logs,
which is gone soon after, and of one of an orchestrator is printed so. Of any other Run
that failed, a step too, the command prints the last 20 lines of the log, 16 KiB of them at most,
on standard error, each indented below the line of the Run, with the characters that would control
the terminal replaced.

A command whose standard output takes no more of a log, as on a full disk, fails and says
so. The Run goes on.

Any other command that waits for Runs prints a line for each when it ends, such as
`  ✓ service/web apply       0.4s`, or for one that did not succeed
`  ✗ service/web apply       0.3s   start ./web: no such file (StartFailed)`, with the command that
prints its whole log below it. What the kernel tells about an error of a
command (`data.details`) follows it as YAML, unless the message holds all of it.

When a Run that a command waits for has waited a second for another Run to let go of the
object, the command says once, on standard error, for which:
`command/build waits for 4f5e859d, which runs on the same object`. It says the same
of a step below that Run.

When that other Run awaits an answer, or all that is left of its steps does, the command says
which `up1x approve` gives it, also when that begins only later:
`workflow/release waits for 4f5e859d, which awaits an answer; run: up1x approve 86242ffc`.
It then waits no longer than `--wait`, as for a step that awaits an answer, prints the phase of
its own Run, such as `● workflow/release is pending (1a2b3c4d)`, and exits with 4. That Run
goes on by itself when the answer comes before it has [waited 5m](runs.md#moving-a-run-on) for the object. On a server, a
caller who may not read the other Run, or `list` its step that asks, is told only which Run it is.

To interrupt a command that waits for Runs stops none of them. The command says that
they go on, and exits with 1.

To interrupt a command at a question, with Ctrl+C or `SIGTERM`, answers nothing: the
command changes nothing after that and exits with 1. A Run whose approval was asked for
still awaits it. A second signal ends any command at once.

On a terminal, a command that waits for Runs also has a line at the end of the screen
for each of the first 10 that have not ended, such as `  ● service/web apply       2s`, with for how
long. Below the Run that it waits for first are those of its steps that have not
ended, each indented below the one that runs it, within the same 10. `up1x run` and the others that
list all steps have only the lines of the steps, once there are some. They are written again in
place, cut to the width of the screen, and cleared before anything else is
printed. Such lines and colors are the only escapes that up1x writes. It writes none,
and so neither of them, when standard output is not a terminal, `NO_COLOR` has a
value, `TERM` is `dumb`, or the environment holds an agent marker, and none with `-o`.
A color never tells more than the text.

In all that is not the log of a Run or asked for with `-o`, characters of an object or
a plugin that would control the terminal are replaced.

### Lines about Runs

A line about a Run begins with a sign. Where `LC_ALL`, or else `LC_CTYPE`, or else `LANG`, names `C`,
`POSIX` or an encoding other than UTF-8, a word stands for it, and all that up1x itself writes is ASCII:

| Sign | Word | The Run |
| --- | --- | --- |
| `✓` | `ok` | Succeeded. |
| `✗` | `failed` | Ended otherwise. |
| `●` | `run` | Goes on. |
| `?` | `waits` | Waits for a person. |
| `-` | `-` | Is a step that did not run. |

Then come:

- of a step, its name, or the id of the child of a Composition;
- the target and the action, as `up1x run` takes them: `deploy/test ship`, without the action `run`.
  The steps of a kind that all run on one Host have only their names;
- how long the Run took: `0.4s`, or `1m5s` from a minute on;
- why it did not succeed: `exit code 1` of a program, or else the message and the reason in
  parentheses. An end that is no failure is named, such as `cancelled`.

The columns are as wide as the longest name of a step, up to 24 characters; a longer one moves the
rest of its own line.

`up1x run`, `up1x run retry` and `up1x approve <run>` end with one line about the Run as a whole,
such as `✓ workflow/release succeeded in 3.6s`, or `✗ workflow/release failed at staging after 0.6s`,
which names the first step that failed. Below one that did not succeed are the commands to run
next: `up1x run retry` when a step failed, with `--from-start` once steps of `finally` ran, and
`up1x logs`. Of a Run that is a step itself, as after its `up1x approve`, the retry is that of the
Run at the top. A Run has an id in these lines only where a command needs it: its last 8 hex digits,
which each command takes.

A command that waits for many Runs, such as `up1x apply`, has a line for one that awaits an
answer too, with the command that gives it: `  ? cache/shop apply               up1x approve 86242ffc`.
Of one whose outcome is not known the line says so first.

### Lines about changes

```
$ up1x apply
  + deploy/new
  ~ command/tell
      description: "Tell the team." -> "Tell everyone."
  ~ service/web
      ports: ["127.0.0.1:8080:80"] -> ["127.0.0.1:8090:80"]
  - volume/cache

  ✓ service/web apply       0.4s
  ✓ volume/cache remove     0.1s

✓ applied: 1 created, 2 updated, 1 deleted
```

`up1x apply`, `up1x delete`, `up1x revert`, `up1x lock update`, `up1x stop` and `up1x start` print
what changes in this form. Each object has a line with its sign, which is the same in every locale
but for the last:

| Sign | The object |
| --- | --- |
| `+`, `~`, `-` | Is new, is changed, or goes. They come in this order. |
| `●` (`run`) | Stays as it is, and a dry run would converge it. |
| `!` (`warn`) | Stays as it is, with a warning. Or no file declares it any more, and it stays because a Policy denies its delete or a person rejected it ([`apply.md`](apply.md#prune)): the line says which. |

Below one that changes is a line `<field>: <old> -> <new>` for each field of its effective spec that
does, with the values as JSON:

- A field in an object is written with dots, such as `env.MODE`, and as a JSON Pointer when a name
  in it is empty or has a dot or a slash.
- `(not set)` stands for a field that is not there, before or now.
- `(not shown)` stands for what a field was that is [sensitive now](apply.md#diff). The value of a
  Secret is never in a spec, so a field that holds one shows where it comes from.
- When the line would be longer than 100 characters, or a value is a text of many lines, the old
  value is behind `-` and the new one behind `+`, each on lines of its own. Each line of such a text
  is behind a `|`.

Of a new object only `up1x lock update` tells the fields. Below an object are also its warnings, the
labels that it loses, and the Policies that no longer apply to it for that, as when a layer is
changed. `was stopped, starts again` is behind one that no longer has the `suspend: true` it was
stopped with.

Each change of `up1x.yaml` changes the Project too. `up1x apply` prints it only when a field of its own
changes, such as `policies` or `packages`, when no other object changes, or when there is a warning
about it, and a dry run always. What the kernel writes of an object without a change of what it is, such as
of a Workflow that runs a Command that changed, is no change, and is not counted.

The last line counts the objects that were created, updated and deleted, as listed, and the Runs that
did not succeed (`failed`) or await an answer, without those that are zero. Its sign is `✗` when a Run did
not succeed, and `?` when one awaits an answer. When there was nothing to do it is
`✓ nothing to change in 11 objects`.

A dry run has no Runs, so behind each object is the action that would run, for a delete with its
reversibility: `  - volume/cache             runs remove (irreversible)`. Its last line is
`✓ dry run: 1 to create, 3 to update, 1 to delete`.

At a terminal, and never for an agent, `up1x trust` says on standard error what to run next:
`next: up1x apply`.

### The standing of a workspace

```
$ up1x status
shop  /home/dev/shop, kernel running

  ? waits for you
      deploy/prod ship        agent:dev, 2m ago          up1x approve 7b7474c3
  ✗ failed last time
      deploy/test ship        trigger/nightly, 2s ago    up1x logs ce3e1bb4
      send: exit code 1
  ✗ not ready
      service/web             the port 8080 is in use
  ● running
      command/slow            user:dev, 18s ago
  - stopped
      service/cache

  commands    changelog  tell  test
  deploys     prod  test
  hosts       local
  services    cache  web
  sources     nightly
  triggers    nightly
  workflows   release
```

`up1x status` begins with what needs a person. A part with nothing in it is left out, and so is on a
server what the caller may not list. Where [the locale is not UTF-8](#lines-about-runs) the titles of
the parts have no sign.

| Part | What it has |
| --- | --- |
| `waits for you` | Each Run that awaits an answer, with the `up1x approve` that gives it. |
| `failed last time` | The Runs that Failed, Expired or went Stale, with why and the `up1x logs` of each: at most 10, the newest first, and then how many more there are. |
| `not ready` | Each object whose condition `Ready` is not `True`, with its message. |
| `running` | The other Runs that have not ended. Steps are left out when the Run that made them is there. |
| `stopped` | What is stopped as its `suspend` says. |

Last come the names of all objects of the kinds from Packages, at most 20 of a kind and then how many
more there are. Behind a Run is who or what asked for it, as in `up1x get runs`, and when it was made.

`failed last time` looks at the last Run that ended of each action on each target, among those made in
the last 7 days. So a Run that failed is gone from it once a later one of that action succeeds. It
leaves out:

- the steps of another Run: that one is there, and says at which step it failed;
- dry runs;
- the Runs of a `lifecycle`, such as those of `up1x apply`: what came of them is in `Ready`;
- what a person cancelled or rejected;
- the Runs on an object that is gone, as nothing can succeed on it any more. They are still in
  `up1x get runs`. One that is made again with the same name counts as the same object.

### Errors and findings

An error is written to standard error, with its reason behind it and without its code, which only
the document of `-o` has:

```
✗ get Command helo (exec.up1x.dev/v1alpha1): not found; did you mean command/hello? (NotFound)
```

The command line itself gives no reason. A problem in a file begins with its place and has the line
below it, with a mark at the column. Each problem of the answer is told so, at most 20 of them, and
the last line says that the command did nothing, with the reason:

```
✗ up1x.yaml:6:44  command/changelog: /spec/argv/3: got number, want string

     6 |   changelog: { argv: [git, log, --oneline, -5] }
       |                                            ^^

  nothing was applied (InvalidSpec)
```

The command line reads the line from the file on this machine. Of a line of more than 100
characters it shows the part around the column. It shows none:

- for a file on a server, one that it cannot read, and one that changed since the command started;
- when the line has a field that the schema of its kind marks `x-up1x-sensitive`, whatever is in it;
- when it cannot tell whether the line has one: YAML does not read the file, the kind is not
  known, as its Package does not load or comes from git, or the schema does not describe what is there, such as a field
  whose name is mistyped, the inputs of a step and the patch of an Overlay;
- for a Secret, and for the addresses under `packages`, which may hold a password.

`up1x check` writes what it finds in the same form to standard output, with `!` for a warning, lines broken at 80
characters, and its code in place of the reason. What to do is below it. An error has its line of the
file. The last line has the counts, also when there is nothing to tell (`✓ no errors`):

```
! up1x.yaml:22:3  source/nightly works only while the kernel runs, which stops
  10 minutes after the last command (StopsWithKernel)
  keep it running:  up1x kernel install-service

✓ no errors, 1 warning
```

`up1x doctor` begins what is in order with `✓`, a note with `-` and a warning with `!`. Where
[the locale is not UTF-8](#lines-about-runs) these are `ok`, `note`, `warn` and `failed`.

## Messages

Every message has an id, such as `DevMode` or `AwaitingApproval`, and an
English text. While `dev.officialSources` is set, every command warns
`DevMode` on standard error, and `up1x doctor` reports it.

## Commands

| Command | Does |
| --- | --- |
| `up1x init` | Writes the first `up1x.yaml` of a workspace, in the current folder, that of `-C`, or with `-g` or `-p <name>` the one that they choose, which it makes in the up1x folder of the user ([`workspace.md`](workspace.md#the-entry-file)): the Project, named after the folder, a Command `hello`, and a Service of `runtime` as a comment. Where the folder has files that `include` could load, it writes the Project and `include` alone, with a pattern for each file that matches only it. These are the `.yaml` and `.yml` files directly in the folder that hold nothing but manifests, Policies and Roles too, at least one of them of a group of up1x: `up1x.dev`, or that of a plugin that comes with it. It warns of the other groups in them, whose Packages have to be added to `packages`. Any other file, also one that cannot be read, is left out without a word, and a layer or an `up1x-package.yaml` never counts. It writes nothing else, starts no kernel, fetches nothing and trusts nothing, and prints the commands to run next. An agent may use it. A folder with an `up1x.yaml` or `up1x.yml` is a usage error, and the file stays as it is. In a folder within another workspace it warns that the commands there no longer use that one. The name is the letters from `a` to `z` and digits of that of the folder, in lowercase, with a dash for what is between them, or `workspace` when it has none. It takes no `-f` and `--context`. |
| `up1x trust [--offline] [--agents[=false]]` | Prints the install table of the Packages from git, writes `up1x.lock`, and records the trust. With `--agents`, an agent at the command line counts as the user in the workspace from then on, and with `--agents=false` no longer ([`trust.md`](trust.md#trusting-agents)); without either that stays as it is. An agent cannot. |
| `up1x apply [--dry-run] [--save-only] [--prune=false] [--retry-prune] [--layer <l> \| --no-layer] [--locked] [--offline] [--force]` | `api/applyWorkspace`. `--offline` fetches no Package ([`package.md`](package.md#fetching)). `UP1X_LAYER` stands for `--layer`; `--layer` is given at most once. At a terminal, without `--dry-run` and `--locked`, it first asks about a workspace that the user does not trust as it is now, and a yes does what `up1x trust` does ([`trust.md`](trust.md#trusting-a-workspace)). It prints each object that changes, or that does not render and stays as it was, with how its spec changes and its warnings below it ([above](#output)). Then it warns of what will not go on by itself in the objects that it makes or changes, as `up1x check` does ([`check.md`](check.md#objects)). At the end it may offer the kernel service ([below](#offering-the-kernel-service)). |
| `up1x apply -f <file> [--dry-run] [--save-only] [--force]` | With a file of manifests without a Project, `api/apply` of its objects ([below](#applying-manifests)). |
| `up1x lock update [<package>] [--dry-run] [--save-only] [--no-sudo-cache]` | `api/updateLock` ([`apply.md`](apply.md#updating-the-lock)): resolves the Packages from git again, or only the one named. It first prints, from a dry run, how `up1x.lock` changes, the install table with the traits and permissions each Package had, how the effective spec of each object changes, and the Run of each converge with its traits. It then asks, when a Package changes, and only after that writes the lock and waits for the Runs. `--dry-run` stops before the question; `--save-only` makes no Run. An agent cannot. |
| `up1x get <kind>[/<name>] [--all] [-o json\|yaml]` | `api/get` or `api/list`. Of Runs the table [leaves out the steps](#for-people) without `--all`. |
| `up1x status [-o json\|yaml]` | Shows [how the workspace is](#the-standing-of-a-workspace), from `api/discover`, `api/list` and `api/get`: what awaits an answer, what failed the last time, what is not `Ready`, what runs, what is stopped, and the names of all objects. While the user [trusts agents](trust.md#trusting-agents) there, a line above it all says so. It only reads, and an agent may run it. It exits with 0 whatever the state is, also for a workspace that is not trusted or applied yet, of which it says what to run. |
| `up1x get <kind>/<name> --rendered [-o json\|yaml]` | `api/get` of `rendered` ([`rendered.md`](rendered.md#rendered)), as YAML unless `-o json`: the effective spec, the effective traits and the timeout of each action, and the calls of an orchestrator. It never holds the value of a Secret. |
| `up1x get <kind>/<name> --runs [-o json\|yaml]` | `api/list` of the Runs on the object, dry runs too, or, for a Run, of its steps, oldest first: the table of `up1x get runs`, for steps with their names in the column STEP. |
| `up1x get <kind>[/<name>] -w [-o json\|yaml]` | `api/watch` from now on, until interrupted, which exits with 0: a line for each change with its type, `ADDED`, `MODIFIED` or `DELETED`, and the columns of the table that `up1x get` prints, as the object is when the line is written. `READY` is there when an object has the condition or the kind has a converge. It does not list what is there already. Of Runs it leaves out the steps, as the table does, without `--all`. With `-o`, each event as the API sends it: one line of JSON, or a YAML document. When the kernel stops, the command fails. |
| `up1x history <kind>/<name> [--revision <n>] [-o json\|yaml]` | `api/get` of `history`: the revisions of the declared spec, oldest first, with who wrote each, the field manager and how long ago. With `--revision`, that revision with its spec, as YAML unless `-o json`. |
| `up1x revert <kind>/<name> --to <n> [--save-only]` | `api/revert` ([`apply.md`](apply.md#reverting-an-object)): applies the spec of that revision and waits for the converge; `--save-only` makes no Run. A field that the files of the workspace own is not reverted: the command exits with 2 and says to change the file or git revert it. So it does for a Project, Policy, Role or RoleBinding, which only the files declare, but exits with 3. |
| `up1x expand [-f <file>] [-o json\|yaml]` | `api/expand` ([`api.md`](api.md#expanding-the-files)): prints the objects that the files of the workspace declare, each in full, as the YAML documents of one file, and after them the Definitions of its local Packages; it writes no file. The result, without those Definitions, may stand as the entry file in place of the files it was made from. With `-o`, what the API answers. |
| `up1x check [-f <file>] [--layer <l> \| --no-layer] [-o json\|yaml]` | `api/check` ([`check.md`](check.md)): prints what is likely not what you want in the files of the workspace and its store, sorted by file and line, each [as below](#errors-and-findings), and then how many errors and warnings there are. It exits with 2 when a finding has the level `error`, and otherwise with 0. It changes nothing, and an agent may run it. The layer is chosen as for `up1x apply`. With `-o`, what the API answers. |
| `up1x api-resources [-o json\|yaml]` | `api/discover`: lists the installed kinds with their short names, group, version, shorthand key, the Package that brings each, and its type: `kernel`, `plugin`, `composition`, `data` or `interface`. [Before the first apply](#kinds-before-the-first-apply) it lists those of the files. |
| `up1x explain <kind>[.<field>...] [-o json\|yaml]` | `api/explain` ([`api.md`](api.md#explaining-a-kind)): the fields of the spec of a kind with their types and descriptions, its actions with the heaviest traits each may have, its lifecycle, the Interfaces it implements and its events; or, with the path of a field, such as `command.spec.host`, that field, with its `x-up1x-*` keywords, and the fields in it. What a plugin writes for other objects to read is at `status.outputs`, as in `service.status.outputs.host`, with how a `${...}` reads it; `service.status` shows the same. Characters that would control the terminal are replaced. A kind that is not installed, or a field it does not have, is a usage error. It answers [before the first apply](#kinds-before-the-first-apply) too. |
| `up1x schema sync [-o json\|yaml]` | `api/filesSchema`: writes the schema of the files of the workspace, with the kinds installed now, to `.up1x/schema.json`, and that of the files of a Package to `.up1x/package-schema.json`. It prints the lines [below](#completion-in-editors), which it writes to no file: one for the workspace, and one for each local Package. Run it again after the Packages change. [Before the first apply](#kinds-before-the-first-apply) the kinds are those of the files, and the lines for local Packages are left out. |
| `up1x stop <kind>/<name>... [-o json\|yaml]`, `up1x stop --all` | `api/apply` of `suspend: true` alone ([`apply.md`](apply.md#stopping)), as the field manager `suspend`, so that nothing else of the objects changes, and no file does. It waits for the Runs that stop them. `--all` is every object of the kinds from Packages whose spec has `suspend`, and tells what it skips. An object that is stopped already is no change. With `--all` one that does not render (`RenderFailed`) is skipped. The command fails for an object that goes on all the same: with 2 when an Overlay sets its `suspend`, and with 1 while its spec does not render, as then it keeps the one it had. A kind without a boolean `suspend`, a child of a Composition, whose parent gives its spec, an object that is only observed and one that is about to be deleted are usage errors. So is one whose `suspend` something else writes, as a file of the workspace: the error is the `FieldConflict` of the kernel, and says where to change it. An agent may stop and start. |
| `up1x start <kind>/<name>... [-o json\|yaml]`, `up1x start --all` | Takes back the `suspend` of `up1x stop`, and refuses what that does. `--all` is every object that has `suspend: true` of those. `up1x apply` starts what the files of the workspace declare too. |
| `up1x delete <kind>/<name>... [--dry-run]`, `up1x delete --all [--dry-run]` | `api/delete` of the objects named, or of every object of the kinds from Packages. `--all` leaves out Secrets, Policies and the other kernel kinds, and the children of Compositions, which go with their parents; an agent may not use it (exit code 3). One object whose delete is not irreversible goes at once, as does one other than a Secret that is only forgotten; the command then prints each change like `up1x apply`, with its warnings below it. For any other delete it asks once first ([below](#confirming-a-delete)). At the end it names the objects that the files of the workspace still declare, which the next `up1x apply` makes again. |
| `up1x adopt <kind>/<name>... [--from-scope <fencingScope>] [--no-sudo-cache] [-o json\|yaml]` | `api/adopt` ([`runs.md`](runs.md#adopting)): one Run of the adopt per object, each waited for. `--from-scope` without objects adopts every object whose kind has an adopt, and prints each object it skips. |
| `up1x run retry <run> [--from-start] [--no-sudo-cache]` | `api/run` with `retryOf` ([`runs.md`](runs.md#retrying-a-run)): a new Run of the action and inputs of a Run that ended other than Succeeded. A Run of an orchestrator, or on a Composition, is redriven, reusing the steps that succeeded; `--from-start` runs every step. |
| `up1x run [<kind>/]<name> [<action>] [--with k=v]... [--inputs file] [--dry-run] [-- args...]` | `api/run`. Without an action, the `defaultAction` of the kind. The name alone stands for the object of that name whose kind has a `defaultAction` other than the converge of its lifecycle, such as a Command, a Workflow, a Host, an `HttpApi`, or a Composition that names one. When there are several, or only one of another kind, such as `service/db`, the command is a usage error that names each in full. An object named `retry` needs its kind. A value of `--with` is read as YAML, so `n=3` gives a number. When YAML reads something else than a string and the schema of the action takes no other value than a string (or null) for that input, the text is given as it was typed, such as `1.0`, `007` or `true`; a reference `{secret, key}` stays one. The schema is that of `api/explain`, or of `/rendered` for an action with `inputsFrom`; a caller who may not `get` the object, or who names the action as an Interface does, gets the value as YAML reads it. The arguments after `--` go to the input that `x-up1x-args` marks. When a required input is missing, or the kind has no such action, the error also has the command that gives the input, and for the latter the actions that `up1x run` takes; it never repeats the value of another `--with`, and of a name that is no input it gives the one that was likely meant, or leaves it out. It prints the log of the Run while it runs ([above](#output)): of an orchestrator, that is where the kernel warns of each step that is written as `irreversible` ([`runs.md`](runs.md#runs-of-an-orchestrator)). Of a dry run it prints the `warnings` in the plan. |
| `up1x logs <run> [--follow \| -o json\|yaml]`, `up1x logs [<kind>/]<name> [--follow \| -o json\|yaml]` | Prints the log of the Run; with `--follow`, until it ends, also when a step of it goes on or awaits an answer. After the log of a Run that has steps come those of its steps, in the order they were made and at any depth, each after [its line](#lines-about-runs) on standard error, indented by how deep the step is. A step that the Run reused from an earlier one is not among them, and the log of one that the caller may not `get` on a server is left out. An object stands for the last Run on it that was no dry run, which a line on standard error names first, such as `✓ command/backup succeeded 3h ago (1a2b3c4d)`. The name alone is that of an object as for `up1x run`, unless it is the id of a Run. An object without such a Run is a usage error, and so is a Service whose program writes elsewhere; the error says where. |
| `up1x audit export [--since <time>] [--until <time>] [--run <run>] [--privileged]` | `api/audit`: writes the entries of the audit log ([`store.md`](store.md#audit-log)) to standard output as JSON Lines, one entry per line, oldest first. `--since` keeps those added at that time or later and `--until` those added before it; both take an RFC 3339 time, such as `2026-01-31T08:00:00Z`, as `at` of an entry is. Exports that each start at the `--until` of the one before repeat no entry. They miss none only when each `--until` had passed, with some time for the writes under way, when its export ran, and the clock never went back: the `at` of an entry is when its write began, and the entry can be read only once the write ended. `--run` keeps those of one Run; a Run that is no longer kept is named by its full id. `--privileged` keeps those of Runs with `privilege: root`. It takes no `-o`. An agent may export. When the output cannot be written, the command fails. |
| `up1x approve [<run>] [--reject] [-o json\|yaml]`, `up1x approve --apply <id>` | Answers the pending approvals of a Run, of every Run of an apply, or at a terminal, when none is named, [of all that waits](#questions), the Inputs its plugin asked for (`text`, `choice`, `secret`), and what became of a Run whose outcome is unknown ([above](#questions)). `up1x approve <run>` then waits for the Run and prints what `up1x run` would: its log, or else its outputs, with all that the command itself says on standard error, where [it asks](#questions) too. Of a Run that an apply made, and with `--apply`, it prints what `up1x apply` would say of its Runs, on standard output. After a no, or with `--reject`, it prints nothing of the Run. |
| `up1x cancel <run> [-o json\|yaml]`, `up1x cancel [<kind>/]<name> [-o json\|yaml]` | `api/cancel`. An object, named as for `up1x logs`, stands for the only Run on it that has not ended, one that awaits an answer or its turn too. It is a usage error when there are more, which lists their ids; when only steps of other Runs are on it, which names the Run at the top of those; and when there is none, which tells how the last one ended. Prints `<run> cancelled` when the Run is Cancelled, where `<run>` is such as `deploy/test ship (fd1dba1f)`, or the id alone when the caller may not read it, and `cancel of <run> requested` when it is not yet or the caller may not read it: a Run being invoked is asked to stop, and may still end otherwise. Of a Run whose [`finally`](runs.md#finally) runs first, it says so, and that a second `up1x cancel` ends it at once. It exits 0 for all, without waiting for the Run to end. |
| `up1x package build [-f <manifest>] [--os <os>] [--arch <arch>] [-o <folder>]` | Checks a Package for its author and writes the files of its release ([`package.md`](package.md#building-a-release)). It uses no workspace and starts no kernel. |
| `up1x secret set <name> [--key K]` | `api/setSecretValue` ([`secrets.md`](secrets.md)). Without `--key`, the key `value`. The value never comes from an argument: when standard input is a terminal, the command prompts for it on standard error without echo; otherwise it reads standard input to its end and drops one line end (`\n` or `\r\n`) at the end. An agent is never prompted and gives the value on standard input. An empty value, or one that is not UTF-8, is refused. |
| `up1x store backup <file> [--with-key]` | `api/backup` ([`store.md`](store.md#backup-and-restore)): writes a new file, mode 0600, with a copy of the store. It warns of the [folders of objects](store.md#folders-of-objects) that hold something, which the backup does not have. Without `--with-key` it warns that the values of Secrets and the sensitive blobs in the backup cannot be opened. With it, the passphrase that seals the key comes from a hidden prompt on standard error, asked twice, when standard input is a terminal, and otherwise from standard input to its end, without one line end. An agent cannot back up the store: `-32010`, reason `AgentCannotBackUp`. |
| `up1x store restore <file> [--fork]` | Restores a backup into a workspace without a store, without a kernel ([`store.md`](store.md#backup-and-restore)); a workspace with a store, a store folder with what a store left, a file that is not a backup, or a backup of another schema version, is a usage error. Without `--fork` the store keeps the fencing scope of the store backed up, so the command asks to confirm that the store backed up is no longer used; without a terminal it exits with 2, writing nothing, and a no exits with 1. With `--fork` it prints the `up1x adopt --from-scope` that takes over the resources of the store backed up. The passphrase of a backup with the key is read as for `up1x store backup`, once; a wrong one exits with 1, writing nothing. A backup without the key warns that the values of Secrets did not come with it. |
| `up1x store relink <id>` | Makes the store `<id>` the store of this workspace, without a kernel ([`workspace.md`](workspace.md#moved-and-copied-workspaces)). A store that is not there, or a kernel that holds it or the store the workspace has until then, is a usage error. An agent cannot relink: it exits with 3, reason `AgentCannotLinkStore`. |
| `up1x store fork` | Gives this workspace a new id and a new, empty store, and prints the `up1x adopt --from-scope` that takes over the resources of the store it had ([`workspace.md`](workspace.md#moved-and-copied-workspaces)). A kernel that runs on that store for this workspace is a usage error; one that runs on it for the workspace this one was copied from is not. An agent cannot fork: it exits with 3, reason `AgentCannotLinkStore`. |
| `up1x workspace list [-o json\|yaml]` | Lists the workspaces of the user from the summaries in the up1x folder: Project, path, last activity, Pending Inputs, Runs that have not ended, whether its kernel is `running` or `stopped`, its kernel service: `running`, `stopped`, or nothing when none is installed, and as its problem `folder missing` when its folder is not there, or `does not load` when nothing of it was installed as its kernel last looked ([`workspace.md`](workspace.md#summaries-and-stores-left-behind)). It needs no workspace, opens no store and starts no kernel. |
| `up1x workspace remove [--force]` | Forgets the workspace, without a kernel ([`workspace.md`](workspace.md#removing-a-workspace)). It stops the kernel as `up1x kernel stop` does, prints the path, the Project, the store and how many Runs and Secrets go, asks once, and prints which files stay. It works also with the `-C` of a folder that is gone. While objects are left whose delete runs an action, it names them and exits with 2; `--force` leaves behind what they made. It does the same with the [folders of objects](store.md#folders-of-objects) that hold something, which `--force` deletes. A store that cannot be opened or read, as when another up1x wrote it, needs `--force` too, and the command then prints the `up1x adopt --from-scope` that takes over what it made. A kernel service, a server that runs and the store of the original of a copied workspace are refused. Without a terminal it exits with 2 after what it prints, and a no exits with 1; both remove nothing. An agent cannot remove a workspace: it exits with 3, reason `AgentCannotRemoveWorkspace`. |
| `up1x kernel [--service]`, `up1x kernel restart` | Runs the kernel, or replaces it. With `--service`, as a kernel service runs it, the kernel never stops for being idle ([`kernel.md`](kernel.md#the-kernel-service)). |
| `up1x kernel stop` | Stops the kernel of the workspace once no Run is Running, waits up to 30s until its process is gone, and starts no other ([`kernel.md`](kernel.md#stopping)). It works also with the `-C` of a folder that is gone, and in one that lost its `.up1x`, as after `git clean`. That no kernel runs is no error. A kernel service, the kernel of a server, and in a copied workspace the kernel of the original are refused. |
| `up1x kernel install-service [--uninstall]` | Installs the kernel service of the workspace, a LaunchAgent or a unit of `systemd --user`, and waits for its kernel; installing twice changes nothing. Prints the names of the variables of `env.allow` it keeps for the service, never their values. Warns when linger is off. With `--uninstall`, removes it and stops the kernel, also with the `-C` of a folder that is gone ([`kernel.md`](kernel.md#the-kernel-service)). |
| `up1x serve [--listen <host>:<port>] [--tls-cert <file> --tls-key <file>]` | Runs the kernel of the workspace as that of a server, in the foreground ([`server.md`](server.md)). What no flag gives comes from `serve` of the configuration of the user. |
| `up1x serve token create <user:name \| agent:name> [--expires <duration>]`, `up1x serve token list`, `up1x serve token revoke <id>` | Manages the tokens of the server of the workspace, through its socket ([`server.md`](server.md#tokens)). `create` prints the token alone on standard output, this once, and the rest on standard error; a duration is written `30d` or `720h`. An agent cannot. |
| `up1x login <context>` | Reads the token of a context, at a hidden prompt when standard input is a terminal and otherwise from standard input, and keeps it in the keyring once the server took it ([above](#choosing-a-server)). |
| `up1x mcp [--action-tools]` | Serves the workspace to an AI agent over the Model Context Protocol on standard input and output, with the surface `mcp` ([`mcp.md`](mcp.md)). It takes no `-o` and no `--wait`. |
| `up1x help [<command>]` | Prints the help of up1x, or of a command ([above](#flags-and-help)). |
| `up1x completion <shell>` | Prints the script that completes the commands and flags of up1x in `bash`, `zsh`, `fish` or `powershell`. It starts no kernel, and neither does the script. The script also completes the objects that the files of the workspace declare: `up1x run` the names of what it runs by its name alone, and `up1x get`, `logs`, `delete`, `stop`, `start` and `history`, as `up1x run` after a `/`, `<kind>/<name>`. It knows the kinds of the kernel and of the plugins that come with up1x. `-C`, `-f`, `-g` and `-p` choose the workspace. For that it reads files alone: it uses no network, asks nothing and writes nothing, and offers nothing for a workspace that does not load or with a context. |
| `up1x version [-o json\|yaml]`, `up1x --version` | Prints the version of up1x, the system it was built for and, when it is known, the commit it was built from, with `-dirty` after it when the working copy had other changes; with `-o`, as `version`, `os`, `arch` and `commit`. The version is that of the release, or the one given to `go install`, without its `v`; any other build is `0.1.0-dev`. It uses no workspace and starts no kernel. |
| `up1x doctor [-o json\|yaml]` | Reports that up1x runs as root, with the user `runAs` that plugins run as or why it cannot be used ([`kernel.md`](kernel.md#root)), the development mode, a store path that the environment no longer gives, the kernel and its version, the kernel service when it is installed, with linger off on Linux or no kernel running as warnings, why it has nothing installed, a login shell it could not read, Packages required with `^` at `0.0.x`, a key of the store in its key file rather than the keyring, or a key file others may read, and values of Secrets shorter than 6 characters, by Secret and key ([`secrets.md`](secrets.md)), keys of Secrets in the store that have no value, a key of the store that no backup holds ([`store.md`](store.md#backup-and-restore)), a store left behind by this workspace, as after `git clean`, with the `up1x store relink` that links it again ([`workspace.md`](workspace.md#summaries-and-stores-left-behind)), objects whose condition `Ready` is `False`, with its reason and message, such as a Host whose login shell is not a POSIX shell or whose host key is not known, and rules of sudoers that let the user run everything without a password ([below](#sudoers)). Stores left behind by other workspaces, such as one removed on purpose, are printed as notes, with the sign `-`, with the folder to remove to forget them; they are no warning. So is, when a kernel runs, each object that only the store holds, as no file of the workspace declares it: it is lost with the store. So is that the user [trusts agents](trust.md#trusting-agents) in the workspace. It never starts a kernel. |
| `up1x doctor --sudoers [-o json\|yaml]` | `api/sudoRules`: suggests rules of sudoers ([below](#sudoers)). It starts the kernel when it does not run. |

## Applying manifests

`up1x apply -f <file>` reads the file first, relative to the working folder or the one of
`-C`. When it holds the short form or a manifest of a Project, it is an entry file, as for every
other command. When each of its documents is a manifest and none is a Project, the command
sends the objects to the workspace that it finds as without `-f`, also with `-g`, `-p` or
a context. `-f -` reads manifests from standard input.

- The objects are written as those of the surface `cli` ([`apply.md`](apply.md)): a field that the files of the
  workspace set to another value is a conflict, which `--force` takes over, but not for an
  agent. An `allow` does not count for such an object. A Command or a Workflow that a person
  applied so asks for no more than one of the files when a person
  [types](runs.md#what-a-person-types) its Run.
- Nothing is pruned. An object that is no longer in the file stays until `up1x delete`, and an
  apply of the workspace leaves it alone.
- The workspace has to be applied once before: until then the kernel knows no kinds, and refuses the
  objects with a hint to `up1x apply`, also for its owner.
- Paths in the manifests, such as those of `up1x-file`, are relative to the workspace.
- Policy, Role, RoleBinding, Definition, Package, Plugin, Run and Input are refused, and nothing
  of the file is stored then. So are a file that cannot be read and one without an object.
- `--dry-run`, `--save-only`, `--force`, `--no-sudo-cache`, `--wait` and `-o` do what they do for
  the workspace. `--prune`, `--retry-prune`, `--layer`, `--no-layer`, `--locked` and `--offline`
  are usage errors.
- It prints, warns, waits, offers the kernel service and exits as an apply of the workspace. When
  something changed, and it is no dry run, it also names, in one line, the objects of the file that no file of the workspace declares.

## Offering the kernel service

`up1x apply` that makes an object that stops with the kernel
([`check.md`](check.md#objects), `StopsWithKernel`), or takes its `suspend` back, asks once for
all of them, after the Runs it waits for and its summary: `Keep the kernel running as a
service of your user, so that Source/nightly goes on? [y/N]`. The object may be one of those
that the finding has as `related`, as a new Trigger of a Source that does not change.

- A yes does what `up1x kernel install-service` does
  ([`kernel.md`](kernel.md#the-kernel-service)). When that fails, the command says why, and how to try
  again or to remove what there is of the service. The exit code is that of the apply in any case.
- A no installs nothing, and prints the command.
- Without a terminal, for an agent, with `-o` and for a dry run it asks nothing. An object
  that only changes is no reason to ask, and neither is a Composition that is there and gets
  a Source or a Trigger as a new child. The warning with the command is there each time.

An apply that deletes or suspends the last active object of such a kind, `noneActive`
([`apply.md`](apply.md#prune)), while the kernel service is installed, says on standard error
that the service is still there, and how to remove it if nothing else needs it. It tells
this for each kind by itself: after the last Source, a Trigger with `system: true` may still
need the service. It never removes it.

## Confirming a delete

A delete of more than one object, or of one that cannot be brought back, prints one
table, from a dry run, in the order in which the objects go, and asks once for all of
it:

```
KIND      NAME        REVERSIBLE   EFFECT
Service   web         yes          Stop the program and remove its container or service. Volumes stay.
Network   shop        yes          Remove the network. It can be created again.
Volume    shop-data   NO           Remove the volume and the data it holds.

3 objects will be deleted, 1 of them for good. Delete them all? [y/N]
```

When an Overlay is among them, the changes of what it patches follow the table.
`REVERSIBLE` is `NO` for a delete whose traits, as they are for that object, say
`irreversible`, and for a Secret, whose values go with it. `EFFECT` is the `description`
of the action that deletes, the parts of a Composition, or that the object is only
forgotten.

- After a no nothing is deleted, and the command exits with 1.
- Without a terminal, or for an agent, it prints the table and exits with 2. There is no
  flag that answers the question. `-o` goes with `--dry-run` alone.
- After a yes it deletes only what the dry run said (`expect`,
  [`api.md`](api.md#writes)). When an object, its action or its traits changed since,
  nothing is deleted, and it asks again with the new table. So it is for one object
  that goes without a question: when it cannot be brought back by then, the command
  asks after all.
- The yes also approves the Runs of the delete, one `api/answer` for each approval, so
  that the audit log has each. It approves a Run only while its target, by UID, its action
  and its traits are those of the table. At the first Run that differs the command
  approves nothing more, prints the table of what is left, and exits with 4.
- It answers nothing else: a password and what a plugin asks for are asked for as ever,
  and on a server an approval that is someone else's to give waits for them.

## Kinds before the first apply

`up1x explain`, `up1x api-resources` and `up1x schema sync` answer for a workspace that was
never applied from its files, which they read as `up1x check` does: nothing is stored or
fetched, and no program of a Package runs. When an apply of the files would be refused, one
line on standard error says why, with the place in the file:

```
warning: up1x.yaml:6:5  command/job: /spec/dir: unknown field "dir"
```

When the files do not load at all, the answer has only the kinds that are part of up1x, and
the line says so. A Package from outside that you do not trust yet is left out. Every other
command that needs what is installed is refused with `WorkspaceNotLoaded`. After an apply
the answer is what that installed.

## Completion in editors

An editor with the YAML language server completes and checks a document of
`up1x.yaml` that starts with the line `up1x schema sync` prints:

```yaml
# yaml-language-server: $schema=.up1x/schema.json
```

The path is relative to the file, so an included file in a folder `app`
writes `../.up1x/schema.json`.

The Package file of a local Package, such as `pkgs/lamp/up1x-package.yaml`, and the files of its
`definitions` have a schema of their own ([`api.md`](api.md#the-schema-of-the-files)):

```yaml
# yaml-language-server: $schema=../../.up1x/package-schema.json
```

Each document needs the line, also those after a `---`.

## Sudoers

up1x never changes sudoers.

`up1x doctor` reads the rules of the user with `sudo -n -l` and warns when
the last one for every command, as root, has `NOPASSWD: ALL`: any program
that the user runs is then as good as root. It takes the sudo that only
root can change from the folders of the system, never one from the `PATH`
of the user. When sudo does not list the rules
without a password, or there is no such sudo, it says so in a line that starts
with `note:`, which is no warning. As root it does not look.

`up1x doctor --sudoers` prints, for every action with `privilege: root` of
the objects of the workspace, the rule that lets it run as root without a
password, or why it has none. All it prints is a file that sudoers takes:
a rule stands on a line of its own, and every other line is a comment.
The user installs it, as with `visudo -f /etc/sudoers.d/up1x`, after their
other rules, since the last one that matches counts. A rule is

    <owner> ALL=(root) NOPASSWD: <program> <arguments>

with the absolute path and the exact arguments that the action gives to
sudo, as its plugin tells ([`protocol/`](protocol/README.md#actionprivilegedargv)).
It never has `SETENV`. Actions with the same program and arguments share one.

- A program without arguments gets `""`, without which the rule would hold
  for any.
- `,`, `:`, `=`, `#`, `*`, `?`, `[` and `]` are written with a backslash
  before them, and a backslash as four: sudo takes one away when it reads
  the rule, and reads a pattern in what is left. `!` and `"` stay as they
  are: in arguments sudo reads them as themselves.
- An owner whose name is more than lowercase letters, digits, `.`, `_` and
  `-` is written as `#<uid>`.

An action gets no rule, and needs the password, when:

- its program, arguments or environment are not the same for every Run: for
  the Package `exec`, the arguments of `exec-root`, a `script`, `inputs`,
  `env`, `secrets`, and any variable that `env.allow` passes, as a rule without
  `SETENV` refuses variables;
- the user can change the program: the file or a folder from it up to `/`
  belongs to them or lets them write, also where a symbolic link is on the
  way, for the link and for what it leads to;
- the program is a script, whose first line starts with `#!`, and the user
  can change its interpreter, checked as the program is, through at most 4
  scripts; or the interpreter is found through `env`, which looks in the
  `PATH` that sudo sets; or is not an absolute path; or up1x cannot read
  the first line, or that line is longer than 256 bytes or names no
  interpreter;
- an argument names an absolute path that the user can change, checked as the
  program is; for one that is not there, the nearest folder above it is checked, as
  the user could make it there. A path is looked for in the whole argument, in what
  begins at its first `/`, in each part between `:`, `,`, `=` and `@`, and right
  after a flag of one letter: `-c/home/me/x.conf`, `-v /home/me/app:/app`,
  `-d@/home/me/x`;
- an argument, or one of those parts, names a relative path, whoever can change it
  now, as a rule holds in any folder: it holds a `/`, also where it is the name of
  something else, such as an image `ghcr.io/x/y`, or something of that name, or of
  what follows a flag of one letter at once, is in the
  folder the action runs in, as its plugin tells. Of `cp`, `mv`, `ln`, `tee`,
  `install`, `cat`, `tar` and `rsync`, also when another program such as `nice` runs
  them, every argument that is neither absolute nor a flag counts as relative;
- the program runs what it is given, and its first argument is not the absolute
  path of a file that only root can change, checked as the program is: `sh`,
  `ash`, `bash`, `dash`, `ksh`, `mksh`, `zsh`, `fish`, `csh`, `tcsh`, `busybox`,
  `python`, `perl`, `awk`, `gawk`, `mawk`, `ruby`, `node`, `nodejs`, `php`, `lua`, `tclsh`, `expect`,
  `env`, `nice`, `ionice`, `nohup`, `setsid`, `stdbuf` and `timeout`, also with a
  version at the end, such as `python3.11`. What is given to it is judged by this
  list, the next and the rule for `cp` and the like in turn;
- the program does what it finds in the folder it starts in, or reads from its
  input, as a rule holds in any folder: `make`, `gmake`, `cmake`, `ninja`,
  `just`, `rake`, `npm`, `npx`, `pnpm`, `yarn`, `bun`, `deno`, `cargo`, `go`,
  `mvn`, `gradle`, `ant`, `composer`, `bundle`, `docker-compose`, `vagrant`,
  `terraform`, `tofu`, `ansible-playbook`, `git` and `xargs`, and `docker` and
  `podman` with the argument `compose`;
- sudoers cannot name the command exactly: an argument is empty, or holds a
  space (sudo compares the arguments as one text, joined by spaces) or a
  character that cannot be printed; the first argument starts with `^` or is
  `""`; or the path of the program holds `*`, `?`, `[`, `]` or a backslash;
- it raises its privileges at a place that is not this machine;
- its plugin does not answer `action/privilegedArgv`, or not in time: each
  answer within 5 seconds, and all answers, with the starts of their
  plugins, within 30 seconds;
- its object has not been rendered yet, so which of its actions run as
  root is not known. The object is listed once, without an action.

As sudo compares the arguments as one text, a rule for `a` and `b` holds
for the one argument `a b` too; no rule of sudoers can keep them apart.

up1x does not check the shared libraries that a program loads, nor where
the dynamic linker finds them: its `RUNPATH`, and the settings of `ld.so`.

A rule holds for every program that the user runs, in any folder, and says
nothing of the files that the command reads. up1x knows only what the arguments
name and the programs listed above: one for another program that reads its
configuration, or what to run, from a place that the user can change is as good
as `NOPASSWD: ALL`. up1x itself still asks for the password until
`sudo.nopasswd` names the place ([`runs.md`](runs.md#privilege)); an action
there that has no rule then fails with `SudoPasswordRequired`.

A kernel that runs as root uses no sudo, so there `up1x doctor --sudoers`
says so and prints no rules.
