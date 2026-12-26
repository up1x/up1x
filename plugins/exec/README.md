# exec

The Package `exec`: kinds `Host` and `Command` in the group
`exec.up1x.dev`, and the built-in object `host/local`, the machine of the
kernel, in the profile `local`. A Host with `ssh` is another machine.

- `Host` has the actions `exec`, which runs a program from `args`,
  `exec-root`, which runs it as root, and `probe`, its converge, which
  writes `os`, `arch`, `hostname` and `user` into `status.outputs`, with
  the condition `Ready`.
- `Command` names a program (`argv`) or a `script`, which its `interpreter`
  reads from standard input, `[sh]` when none is written. It is
  run in the live workspace folder, or in `workdir` under it. Its inputs
  reach the program as `UP1X_INPUT_<NAME>` (the name in capitals, `-` as
  `_`) and are never put into the command line: a string as it is, any
  other value as JSON. `spec.env` is added to the environment of the user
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
- A Host other than `host/local` without `ssh` fails the Run with the
  reason `UnsupportedHost`; `host/local` with `ssh` with `InvalidHost`.

Programs never run through a shell. Their output goes to the log of the
Run as it comes. The outputs of `exec` and `run` are `{exitCode}`. An exit
code other than 0 fails the Run with the reason `ExitCode`; the error's
`details` carry `exitCode`, which the Run keeps in `status.error.details`.
A program that cannot start fails the Run with the reason `StartFailed`.
When the Run is cancelled or times out, the process group of the program
is killed. On Linux, programs run for actions with the privilege `user`
cannot gain privileges, as with sudo.

## Programs that run as root

`up1x run host/local exec-root -- id -u`, and a `Command` with
`privileged: true`, run their program through sudo. up1x asks for the
password of the user beside the approval of the Run, and keeps it for a
while ([`runs.md`](../../spec/runs.md#privilege)); a machine whose sudo
takes no password is named in `sudo.nopasswd` of the configuration of the
user, as `local` or `host/local`, which stand for the same machine.

- `sudo` itself is the one of the system: the first in `/run/wrappers/bin`,
  `/usr/local/sbin`, `/usr/local/bin`, `/usr/sbin`, `/usr/bin`, `/sbin` and `/bin` that only
  root can change, never one in the `PATH` of the user, where any program
  of the user could put one that takes the password. None there fails the
  Run with `SudoNotFound`, and no password is sent.
- A program named without a path is found in the `PATH` of the user, in
  its order, and given to sudo by its absolute path, so a rule of sudoers
  may name it with its exact arguments. One that the user can change is
  passed over, as `up1x doctor --sudoers` refuses it: the file, a folder
  above it, a symbolic link on the way or what it leads to belongs to the
  user or lets them write, or it is a script whose interpreter the user
  can change, is found through `env`, or is not named by an absolute
  path. So a `~/bin/tailscale` that a program of the user put before
  `/usr/bin/tailscale` never runs as root. When every one found is passed over, the Run fails with
  `StartFailed` before sudo starts, and no password is sent; the message
  names each one and why. Write the absolute path of the program then, or
  install it in a folder that only root can change. One that is in no
  folder of the `PATH`, such as a program of `/usr/sbin`, sudo looks for
  itself. A program named with a path is given as it is.
- `up1x doctor --sudoers` suggests a rule without a password for each
  privileged `Command` whose `argv` is all that sudo is given
  ([`cli.md`](../../spec/cli.md#sudoers)). `exec-root`, a `script`, a
  Command with `inputs`, `env` or `secrets`, and, while `env.allow` names a variable
  that is set, every Command get none, nor does a program that is not in the
  `PATH` of the user or whose path is relative.
- `UP1X_INPUT_<NAME>`, `spec.env`, `spec.secrets` and the variables that `env.allow` names
  pass through `--preserve-env`, never in arguments. sudo takes them when
  the rule is for `ALL` or has the tag `SETENV`; else the Run fails with
  `SudoEnvDenied`. The mark of a program that comes from an agent, `UP1X_AGENT=1`
  ([`plugins.md`](../../spec/plugins.md#programs-of-an-agent)), passes the same way, but where
  it is the only variable such a rule runs the program without it. `HOME`, `USER`, `LANG` and `PATH` are as the policy of
  sudo sets them. The environment of sudo has `LANGUAGE=en`, unless
  `LANGUAGE` is among the variables passed, so that sudo says in a known
  language why it fails. It is not named in `--preserve-env`, but the
  default policy of sudo passes it on, so the program gets it too.
- The approval of a Run holds for its arguments, not for what is in the
  files they name. Whoever can write a script or a program that runs as
  root, in the workspace or elsewhere, decides what runs.
- The reasons with which sudo fails a Run are in
  [`plugins.md`](../../spec/plugins.md#running-a-program-as-root).
- A cancelled program gets SIGTERM, and 2s to 4s later it is killed when the Run
  had a password and the process is surely still its own.

`make test-sudo` in the root of the repository tests this with the real
sudo, in a container.

In a container that has only root, where up1x runs as root because the
user allows it ([`kernel.md`](../../spec/kernel.md#root)), `exec-root` and
privileged Commands run without sudo, after the same approval, with the
`HOME`, `USER` and `PATH` of root as sudo would set them, and no
`TMPDIR`, never those of the user, so a program named without a path is looked for in the folders
of the system above; the variables of the Run still reach them. `exec`
and the other Commands run as the user `runAs`, `nobody` by default, so
the workspace and this program must be open to that user. `make
test-root` tests this, in a container.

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
of the user apply. That `ssh` is the first in `/run/wrappers/bin`, `/usr/local/sbin`,
`/usr/local/bin`, `/usr/sbin`, `/usr/bin`, `/sbin` and `/bin` that only
root can change, as for `sudo`, never one of the `PATH` of the user: it
gets the password of `become`, the values of the Run and the identity. An
`ssh` of Homebrew in `/opt/homebrew/bin`, or one in `~/.local/bin`, is not
used; `/usr/bin/ssh` of macOS and of Linux is. A `Command` with `host: host/server` runs there too,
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
  `setpriv`, `sudo` and `doas`, it looks for only in `/run/wrappers/bin`,
  `/usr/local/sbin`, `/usr/local/bin`, `/usr/sbin`, `/usr/bin`, `/sbin` and
  `/bin`, never in the `PATH` of the account, which an earlier Run with
  privilege user may have changed, for example in `.bashrc`. It passes
  over one that the account may write, or whose folder it may write, and
  tries the next folder; who owns it is not checked there. Its code drops the functions
  that a bash as `/bin/sh` takes from the variables in place of the
  builtins it uses; `/bin/sh` reads no file such as `ENV` or `BASH_ENV`.
  No `id` or `uname` in those folders fails the Run with
  `RemoteToolNotFound`, before anything runs.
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
  need no tag `SETENV`.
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

| Case | Code | Reason |
| --- | --- | --- |
| no `ssh` in the folders of the system that only root can change | -32019 | `SSHNotFound` |
| a host key that no `known_hosts` holds | -32010 | `HostKeyUnknown` |
| a host key other than the one `known_hosts` holds | -32010 | `HostKeyChanged` |
| `ssh` cannot log in | -32010 | `SSHAuthFailed` |
| `ssh` fails for another reason, which the message quotes | -32603 | `SSHFailed` |
| `ssh.identity` is no private key, or has a passphrase | -32016 | `InvalidIdentity` |
| the login shell is not a POSIX shell | -32016 | `LoginShellNotPOSIX` |
| privilege user, and the account is root | -32010 | `RemoteRoot` |
| privilege user on Linux without `setpriv` in the folders above | -32010 | `SetprivNotFound` |
| no `id` or `uname` in the folders above | -32019 | `RemoteToolNotFound` |
| an address or user that is not one, or doas without `nopasswd`, or with `password` | -32016 | `InvalidHost` |
| a Command with `workdir` | -32016 | `WorkdirOnRemoteHost` |
| a variable name a shell cannot export | -32016 | `InvalidEnvName` |
| no `sudo` or `doas` in the folders above on the Host | -32019 | `SudoNotFound` |
| a Run as root through doas with variables | -32010 | `SudoEnvDenied` |

The reasons of sudo are those of
[`plugins.md`](../../spec/plugins.md#running-a-program-as-root).

`make test-ssh` in the root of the repository tests all this with the
real `ssh` and `sshd`, in a container.

`make build` writes the plugin program to `bin/up1x-exec`, where
`up1x-package.yaml` names it.
