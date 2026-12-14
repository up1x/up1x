# The command line

`up1x` is a thin client of the kernel ([`kernel.md`](kernel.md)): every
command other than `up1x kernel` and `up1x doctor` connects to the kernel
of its workspace, starting it when it does not run, and calls the API
([`api.md`](api.md)) with the surface `cli`.

## Choosing the workspace

`-C <dir>`, `-f <file>`, `UP1X_FILE` and `-g` choose the entry file as
[`workspace.md`](workspace.md) says. They are accepted by every command.

## Agents

The command sends `api/hello` the agent markers it finds in its
environment. A command with a marker never asks a question, even on a
terminal.

## Questions

A command asks `[y/N]` only when standard input and standard output are
both terminals and it carries no agent marker. Otherwise:

- `up1x apply` of Packages that need confirming prints their table and
  exits with 4;
- a Run that awaits approval prints its name and the `up1x approve`
  command, and exits with 4. `--wait <duration>` waits that long for an
  answer from elsewhere first.
- an Input that a plugin asked for is answered only at a terminal: a
  `text` or `choice` at a prompt on standard output, read from standard
  input, and a `secret` at a hidden prompt on standard error. Without a
  terminal, `up1x approve` prints the command to run in one and exits with
  4, without reading standard input; `up1x approve --reject` rejects it
  anywhere.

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

A command that makes many Runs, such as `up1x apply`, exits with the code
of one of them, the first in the order 2, 1, 5, 3, 6, 4, 0. An apply
without Runs exits with 0.

## Output

`-o json` and `-o yaml` print what the API answers, exactly; JSON keeps
the canonical form the API sends. Without `-o`, a list is a table of
`NAME` and the `columns` of the kind. Run names are shown short: the last
8 hex digits, longer when that is ambiguous. Every command accepts a full
id, its last 6 or more hex digits, or a unique beginning.

## Messages

Every message has an id, such as `DevMode` or `AwaitingApproval`, and an
English text. While `dev.officialSources` is set, every command warns
`DevMode` on standard error, and `up1x doctor` reports it.

## Commands

| Command | Does |
| --- | --- |
| `up1x trust` | Prints the install table, writes `up1x.lock`, and records the trust. An agent cannot. |
| `up1x apply [--dry-run] [--save-only] [--prune=false] [--retry-prune] [--layer <l> \| --no-layer] [--locked] [--force]` | `api/applyWorkspace`. `UP1X_LAYER` stands for `--layer`; `--layer` is given at most once. |
| `up1x get <kind>[/<name>] [-o json\|yaml]` | `api/get` or `api/list`. |
| `up1x delete <kind>/<name> [--dry-run]` | `api/delete`. |
| `up1x run <kind>/<name> [<action>] [--with k=v]... [--inputs file] [--dry-run] [-- args...]` | `api/run`. Without an action, the `defaultAction` of the kind. The arguments after `--` go to the input that `x-up1x-args` marks. |
| `up1x logs <run>` | Prints the log of the Run, following it until it ends. |
| `up1x approve <run> [--reject]`, `up1x approve --apply <id>` | Answers the pending approvals of a Run, or of every Run of an apply, and the Inputs its plugin asked for (`text`, `choice`, `secret`). |
| `up1x cancel <run>` | `api/cancel`. |
| `up1x secret set <name> [--key K]` | `api/setSecretValue` ([`secrets.md`](secrets.md)). Without `--key`, the key `value`. The value never comes from an argument: when standard input is a terminal, the command prompts for it on standard error without echo; otherwise it reads standard input to its end and drops one line end (`\n` or `\r\n`) at the end. An agent is never prompted and gives the value on standard input. An empty value, or one that is not UTF-8, is refused. |
| `up1x kernel`, `up1x kernel restart` | Runs the kernel, or replaces it. |
| `up1x doctor` | Reports that up1x runs as root, with the user `runAs` that plugins run as or why it cannot be used ([`kernel.md`](kernel.md#root)), the development mode, a store path that the environment no longer gives, the kernel and its version, why it has nothing installed, a login shell it could not read, Packages required with `^` at `0.0.x`, a key of the store in its key file rather than the keyring, or a key file others may read, and values of Secrets shorter than 6 characters, by Secret and key ([`secrets.md`](secrets.md)). It never starts a kernel. |
