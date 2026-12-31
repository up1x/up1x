# The Package exec

The official Package `exec` runs programs, on this machine or on a Host with
`ssh`. It has the kinds `Host` and `Command` of the group `exec.up1x.dev`, and the
built-in object `host/local`, the machine of the kernel, in the profile `local`. Its
Runs fail with these reasons, besides those of
[running a program as root](../plugins.md#running-a-program-as-root):

| Case | Code | Reason |
| --- | --- | --- |
| the program ended with an exit code other than 0, which is in `details.exitCode` | -32603 | `ExitCode` |
| the program ran longer than its timeout, that of the step that started it, or else `spec.timeout` for a Command, or else 5m, and was stopped | -32017 | `Timeout` |
| `workdir` is absolute, or leads out of the workspace | -32016 | `WorkdirOutsideWorkspace` |
| `workdir` does not exist | -32016 | `WorkdirNotFound` |
| with `runIn: caller`, `workdir` is absolute, or leads out of the folder of the caller | -32016 | `WorkdirOutsideCallerDir` |
| `runIn: caller` on a Host with `ssh` | -32016 | `CallerDirOnRemoteHost` |
| the folder of the caller is another one since the Run was made, through a symbolic link | -32016 | `FolderChanged` |
| the folder that it runs in is gone | -32016 | `FolderNotFound` |
| `dir` of a Host is absolute, or leads out of the workspace | -32016 | `WorkdirOutsideWorkspace` |
| `dir` of a Host does not exist | -32016 | `WorkdirNotFound` |
| `dir` for a Host with `ssh`, which has no folder of the workspace | -32016 | `WorkdirOnRemoteHost` |
| the program wrote more than the 1 MiB that `output` takes | -32603 | `InvalidOutput` |
| what the program wrote is not of the type that `output` says | -32016 | `InvalidOutput` |
| `write` could not write the file | -32603 | `WriteFailed` |
| `write` on a Host with `ssh` | -32016 | `NotSupported` |
| a variable has a name that a shell cannot export, on a Host with `ssh` | -32016 | `InvalidEnvName` |

A Host that its probe reached is `Ready` `True` with the reason `Probed`.

`run` of a Command, and `exec` and `exec-root` of a Host, have `runsPrograms: true`: a person
is asked first about what comes from an agent ([`runs.md`](../runs.md#programs-from-an-agent)).
`probe` and `write` run nothing that a spec chooses. `exec` and `write` do not say whether they
can be undone, as a Command does not, so a person who types one in a local workspace is not
asked ([`runs.md`](../runs.md)); `exec-root` is written `irreversible`.

## Host and Command

- `Host` has the actions `exec`, which runs a program from `args`,
  `exec-root`, which runs it as root, `write`, which writes a file, and
  `probe`, its converge, which
  writes `os`, `arch`, `hostname` and `user` into `status.outputs`, with
  the condition `Ready`.
- `exec` and `exec-root` also take:
  - `output`, the type of what the program writes: `string`, `integer`, `number`,
    `boolean`, `object`, `array` or a JSON Schema. What comes on standard output is then the
    output `value`, and not in the log. For `string`, or a schema whose `type` is that, it is
    the text without the line breaks at its end. For any other, `type: [string, "null"]`
    included, it is read as JSON; what is no JSON stays a text, which only fits a schema that
    takes one. The kernel checks `value` against the
    type, and the error shows its first 200 characters, with the secrets of the Run masked.
    The program may write 1 MiB; more fails the Run once the program has ended. When the
    program fails, what it wrote goes to the log, unless it is more than that;
  - `env`, variables added to those of the user;
  - `secrets`, variables whose values are secret, by name:
    `secrets: { PGPASSWORD: "${self.spec.password}" }`. Each is a reference `{secret, key}` that a
    step passes on ([`secrets.md`](../secrets.md#secrets-of-steps)); any other fails the Run with
    `SecretNotReferenced`, as does the key that up1x logs in to the Host with, before the program
    starts. A name that `env` has too fails it with `InvalidInput`. The program gets them as it gets
    `env`, also as root and over `ssh`, and the log and `value` have `***` in their place;
  - `stdin`, what the program reads: a text as it is, any other value as JSON;
  - `dir`, a folder of the workspace to run in, by the rules of `workdir` below. A Host with
    `ssh` takes none.
- `exec`, `exec-root` and `write` have `concurrency: none`, so those of one Host run side by
  side. Each fails with `Locked` while the Host is being probed ([`runs.md`](../runs.md)).
- `exec` and `exec-root` last 5m, and with the `timeout` of a step up to 24h (`maxTimeout`).
- `write` writes `content`, a text as it is and any other value as JSON, to `path`, relative
  to the workspace or absolute, and gives the absolute `path`. It makes the folders on the way,
  for the user alone, and a new file with the mode 0600; one that is there keeps its mode.
  A Host with `ssh` does not take it yet.
- `Command` names a program (`argv`) or a `script`, which its `interpreter`
  reads from standard input, `[sh]` when none is written. It is
  run in the live workspace folder, or in `workdir` under it. Its inputs
  reach the program as `UP1X_INPUT_<NAME>` (the name in capitals, `-` as
  `_`): a string as it is, any
  other value as JSON. Only the input for arguments (below) is put into the command line. `spec.env` is added to the environment of the user
  and replaces variables of the same name. Exactly one of `argv` and
  `script` is written. With `privileged: true` the
  command runs as root.
- A `script` is kept as it is written: `${NAME}` in it is a variable of the
  shell, never a template of up1x. What the Project or another object gives
  reaches it through `env`:

  ```yaml
  commands:
    greet:
      env: { WHO: "${project.name}" }
      script: |
        for f in *.yaml; do echo "${f%.yaml} of ${WHO}"; done
  ```

  In `argv` and `env`, `${...}` is a template, and `$${NAME}` stands for the
  text `${NAME}`.
- **Arguments.** The input that the schema `inputs` marks `x-up1x-args: true` right in its
  `properties`, not through `$ref` or `allOf`, a list of strings, holds arguments of the
  program, which `up1x run <name> -- <arguments>` gives. They come
  after those of `argv`, one for each string, and no shell reads them. Its variable is
  there too. Without such an input `--` is refused, and more than one refuses the apply. An empty
  list, or none, leaves the command line as it is.

  Those of a `script` come after `interpreter`. When that is not written, or is `sh`, `bash`,
  `dash`, `ksh` or `zsh` alone, also by its path, the shell runs as `sh -s -- <arguments>`, so
  the script has them in `$1` and `$@`. Any other interpreter says itself that it reads the script
  from standard input, or it takes the first argument for the name of a file:
  `[bash, -e, -s, --]`, or `[python3, "-"]`, which has them in `sys.argv`.
- **Secret inputs.** The program gets the value of an input that the schema marks
  `x-up1x-sensitive: true` ([`runs.md`](../runs.md#sensitive-inputs)), also of one inside an
  object or a list, there always as text. The Run and its log do not show it. A reference
  `{secret, key}` in place of the value works for one that `spec.secrets` of the Command holds
  too, and for one that a step of a kind passes on
  ([`secrets.md`](../secrets.md#secrets-of-steps)); any other, also one of its Host, fails the Run with `SecretNotReferenced` before the program starts. So does
  a retry of a Run that was given the value itself, which is not kept, and a step of a Workflow that
  passes on a secret input of the Workflow. An input for arguments never holds a secret: the Run
  fails with `InvalidInput` before the program starts.
- `secrets` are variables whose values Secrets hold:
  `secrets: { TOKEN: { secret: gh, key: value } }`, with the value written by
  `up1x secret set gh`. The program gets them as it gets `env`, on this machine, as root
  and over `ssh`, and the log of the Run has `***` in their place. A name is in `env` or
  in `secrets`, not in both, and in `secrets` it does not start with `UP1X_INPUT_`, as
  those of inputs do. A Run whose Secret has no value fails before the
  program starts.
- `cmd` is short for the kind, as in `up1x get cmd`, and `up1x run <name>` runs a Command
  by its name alone.
- `workdir` is relative to the workspace. An absolute `workdir`, one that
  leaves the workspace, or one that leads out of it through a symbolic
  link fails the Run with the reason `WorkdirOutsideWorkspace`; a missing
  one with `WorkdirNotFound`.
- With `runIn: caller` a Command runs in the folder that it is called from
  ([`runs.md`](../runs.md#the-folder-of-the-caller)) rather than in the workspace, and `workdir` is
  relative to that and may not leave it: `WorkdirOutsideCallerDir`. On a Host with `ssh` it fails with
  `CallerDirOnRemoteHost` before the program starts, and for a Trigger or on a server with `NoCallerDir`.
- A Host other than `host/local` without `ssh` fails the Run with the
  reason `UnsupportedHost`; `host/local` with `ssh` with `InvalidHost`.

Programs never run through a shell. Their output goes to the log of the
Run as it comes. The outputs of `exec` and `run` are `{exitCode}`, and `value` for `exec` with `output`. An exit
code other than 0 fails the Run with the reason `ExitCode`; the error's
`details` carry `exitCode`, which the Run keeps in `status.error.details`.
A program that cannot start fails the Run with the reason `StartFailed`.
The Run ends with its program: a process that this left in the background goes on, and the
Run waits at most a second for the rest of the output. What such a process writes later is not in
the log, which says so on `stderr`, and fails with `EPIPE` or `SIGPIPE`, so its output belongs in
a file. When the Run is cancelled or times out while the program runs, the process group of
the program is killed. A Run that timed out so is Failed with the reason `Timeout`, and the object
is free at once. Its outcome is unknown instead, and a person is asked, when the program ran on
a Host with `ssh`, where it may go on, or as root and had to be killed, or when a process that it
started left the group, as a daemon does, and still holds its output, which the log then says. On Linux, programs run for actions with the privilege `user`
cannot gain privileges, as with sudo.

## Programs that run as root

`up1x run host/local exec-root -- id -u`, and a `Command` with
`privileged: true`, run their program through sudo. up1x asks for the
password of the user beside the approval of the Run, and keeps it for a
while ([`runs.md`](../runs.md#privilege)); a machine whose sudo
takes no password is named in `sudo.nopasswd` of the configuration of the
user, as `local` or `host/local`, which stand for the same machine.

- Which `sudo` is taken, how a program named without a path is found, and which of them
  are passed over, is in
  [Running a program as root](../plugins.md#running-a-program-as-root). So a
  `~/bin/tailscale` that a program of the user put before `/usr/bin/tailscale` never runs
  as root.
- `up1x doctor --sudoers` suggests a rule without a password for each
  privileged `Command` whose `argv` is all that sudo is given
  ([`cli.md`](../cli.md#sudoers)). `exec-root`, a `script`, a
  Command with `inputs`, `env` or `secrets`, and, while `env.allow` names a variable
  that is set, every Command get none, nor does a program that is not in the
  `PATH` of the user or whose path is relative.
- `UP1X_INPUT_<NAME>`, `spec.env`, `spec.secrets` and the variables that `env.allow` names
  pass through `--preserve-env`, never in arguments. sudo takes them when
  the rule is for `ALL` or has the tag `SETENV`; else the Run fails with
  `SudoEnvDenied`. The mark of a program that comes from an agent, `UP1X_AGENT=1`
  ([`plugins.md`](../plugins.md#programs-of-an-agent)), passes the same way, but where
  it is the only variable such a rule runs the program without it. `HOME`, `USER`, `LANG` and `PATH` are as the policy of
  sudo sets them. The environment of sudo has `LANGUAGE=en`, unless
  `LANGUAGE` is among the variables passed, so that sudo says in a known
  language why it fails. It is not named in `--preserve-env`, but the
  default policy of sudo passes it on, so the program gets it too.
- The approval of a Run holds for its arguments, not for what is in the
  files they name. Whoever can write a script or a program that runs as
  root, in the workspace or elsewhere, decides what runs.
- A cancelled program gets SIGTERM, and 2s to 4s later it is killed when the Run
  had a password and the process is surely still its own.

In a container that has only root, where up1x runs as root because the
user allows it ([`kernel.md`](../kernel.md#root)), `exec-root` and
privileged Commands run without sudo, after the same approval, with the
`HOME`, `USER` and `PATH` of root as sudo would set them, and no
`TMPDIR`, never those of the user, so a program named without a path is looked for in the folders
of the system above; the variables of the Run still reach them. `exec`
and the other Commands run as the user `runAs`, `nobody` by default, so
the workspace and the plugin program must be open to that user.

## Other machines

```yaml
apiVersion: exec.up1x.dev/v1alpha1
kind: Host
metadata: { name: server }
spec:
  ssh: { address: server.example.com, user: deploy, port: 22, identity: { secret: deploy-key, key: value } }
  become: { method: sudo, user: root, password: { secret: server-sudo, key: value } }
```

`up1x run host/server -- uname -a` runs `uname -a` on the Host, through
the `ssh` program of the system, so the configuration and `known_hosts`
of the user apply. Which `ssh` that is, how sudo runs there, and the reasons with which
a Run on such a Host fails are in
[On another machine](../plugins.md#on-another-machine). A `Command` with `host: host/server` runs there too,
in the home of the user; it may not have `workdir`.

- **Host keys.** `ssh` runs with `BatchMode=yes`,
  `StrictHostKeyChecking=yes` and `UpdateHostKeys=no`. A host key that no
  `known_hosts` holds fails the Run with `HostKeyUnknown`, and one that
  changed with `HostKeyChanged`; nothing runs. up1x never adds a host
  key: log in with `ssh` once yourself.
- **Keys.** `ssh.identity` names a Secret that holds a private key
  without a passphrase. The plugin serves it to `ssh` from memory, through
  an agent on a socket with mode `0600` in a folder of its own, which it
  removes when the Run ends, and `ssh` offers that key alone. The key never
  touches the disk. Without `identity`, `ssh` uses the keys and the
  configuration of the user, and the agent of the user when `env.allow`
  names `SSH_AUTH_SOCK`. A Command may use the `identity` of its Host.
- **Arguments.** ssh carries the same command for every Run,
  `exec /bin/sh`. The program and its arguments follow on standard input,
  each in single quotes, never joined with spaces, read by fixed code of
  the plugin, so the login shell of the account never reads them. That
  login shell must still be a POSIX shell (sh, bash, dash, ksh, zsh and
  the like), as `SHELL` there names it: another, such as fish or csh,
  fails `probe`, and every action, with `LoginShellNotPOSIX` before
  anything runs, and makes the Host not `Ready`, which `up1x doctor`
  reports.
- **Values.** Inputs, `spec.env` and what `env.allow` names go to the Host
  on standard input, read by fixed code of the plugin, never in an
  argument; the input of a script follows them. `ps` there shows none of
  them. The program is looked for with these variables in place, so a
  `PATH` among them counts as it does when the program starts.
- **Privilege user.** `exec`, and a Command that is not privileged, never
  run as root there: an account with the user id 0 fails the Run with
  `RemoteRoot`. On Linux they run under `setpriv --no-new-privs`, so they
  cannot use sudo; without `setpriv` (util-linux) the Run fails with
  `SetprivNotFound`. Nothing runs in either case.
- **Tools.** What the plugin runs there before the program, `id`, `uname`,
  `setpriv`, `sudo` and `doas`, it looks for only in the folders of the system, never in
  the `PATH` of the account, which an earlier Run with privilege user may have changed,
  for example in `.bashrc`.
- **Root.** `exec-root` and privileged Commands run through
  `sudo -k -S` there, as `become` says, `root` by default. The password is
  `become.password`, or else up1x asks for it and keeps it for the Host
  for a while; changing the spec of the Host, such as its address, asks
  again. `become.nopasswd: true` says that sudo there takes none, as on
  many cloud machines; a sudo that asks anyway fails the Run with
  `SudoPasswordRequired`, and no password is sent. `sudo` and `doas` are
  looked for only in those folders, as the tools are, never in the `PATH`
  of the account. The
  password goes only to the prompt that sudo prints for this Run, never to
  one that a file of the login shell prints. The variables of the program
  need the tag `SETENV` there as on this machine.
- **doas.** `become.method: doas` runs `doas -n`, which cannot read a
  password, so it needs `become.nopasswd: true`, no `become.password` and
  a rule `permit nopass` in `doas.conf`. Another Host with doas fails
  every Run with `InvalidHost`, before anything runs; a doas that asks for
  a password fails it with `SudoPasswordRequired`. doas passes no
  variables by name, so a Run as root through doas that has any, from
  inputs, `spec.env` or `env.allow`, fails with `SudoEnvDenied` before
  anything runs. The mark of a program that comes from an agent is left out there.
- **Cancel.** A cancelled Run, or one that times out, closes the
  connection, and leaves no `ssh` and no agent here. A program there that
  ignores the end of its connection may go on, which the log says.
- `up1x doctor --sudoers` suggests no rules for Hosts with `ssh`: sudoers
  of another machine is its own.
