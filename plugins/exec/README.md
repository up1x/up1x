# exec

The Package `exec`: kinds `Host` and `Command` in the group
`exec.up1x.dev`, and the built-in object `host/local`, the machine of the
kernel, in the profile `local`.

- `Host` has the actions `exec`, which runs a program from `args`, and
  `probe`, its converge, which writes `os`, `arch`, `hostname` and `user`
  into `status.outputs`. Only `host/local` runs programs for now.
- `Command` names a program (`argv`) or a script with its `interpreter`,
  run in the live workspace folder, or in `workdir` under it. Its inputs
  reach the program as `UP1X_INPUT_<NAME>` (the name in capitals, `-` as
  `_`) and are never put into the command line: a string as it is, any
  other value as JSON. `spec.env` is added to the environment of the user
  and replaces variables of the same name. Exactly one of `argv` and
  `script` with `interpreter` is written.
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

`make build` writes the plugin program to `bin/up1x-exec`, where
`up1x-package.yaml` names it.
