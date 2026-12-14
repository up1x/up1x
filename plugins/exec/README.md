# exec

The Package `exec`: kinds `Host` and `Command` in the group
`exec.up1x.dev`, and the built-in object `host/local`, the machine of the
kernel, in the profile `local`.

- `Host` has the actions `exec`, which runs a program from `args`,
  `exec-root`, which runs it as root, and `probe`, its converge, which
  writes `os`, `arch`, `hostname` and `user` into `status.outputs`. Only
  `host/local` runs programs for now.
- `Command` names a program (`argv`) or a script with its `interpreter`,
  run in the live workspace folder, or in `workdir` under it. Its inputs
  reach the program as `UP1X_INPUT_<NAME>` (the name in capitals, `-` as
  `_`) and are never put into the command line: a string as it is, any
  other value as JSON. `spec.env` is added to the environment of the user
  and replaces variables of the same name. Exactly one of `argv` and
  `script` with `interpreter` is written. With `privileged: true` the
  command runs as root.
- `workdir` is relative to the workspace. An absolute `workdir`, one that
  leaves the workspace, or one that leads out of it through a symbolic
  link fails the Run with the reason `WorkdirOutsideWorkspace`; a missing
  one with `WorkdirNotFound`.
- A Host other than `host/local` fails the Run with the reason
  `UnsupportedHost`.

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
user.

- The program is found in the `PATH` of the user and given to sudo by its
  absolute path, so a rule of sudoers may name it with its exact
  arguments. One that is not there, such as a program of `/usr/sbin`, sudo
  looks for itself.
- `up1x doctor --sudoers` suggests a rule without a password for each
  privileged `Command` whose `argv` is all that sudo is given
  ([`cli.md`](../../spec/cli.md#sudoers)). `exec-root`, a `script`, a
  Command with `inputs` or `env`, and, while `env.allow` names a variable
  that is set, every Command get none, nor does a program that is not in the
  `PATH` of the user or whose path is relative.
- `UP1X_INPUT_<NAME>`, `spec.env` and the variables that `env.allow` names
  pass through `--preserve-env`, never in arguments. sudo takes them when
  the rule is for `ALL` or has the tag `SETENV`; else the Run fails with
  `SudoEnvDenied`. `HOME`, `USER`, `LANG` and `PATH` are as the policy of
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
privileged Commands run without sudo, after the same approval, and `exec`
and the other Commands run as the user `runAs`, `nobody` by default, so
the workspace and this program must be open to that user. `make
test-root` tests this, in a container.

`make build` writes the plugin program to `bin/up1x-exec`, where
`up1x-package.yaml` names it.
