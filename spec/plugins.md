# Plugins

How the kernel starts the program of a plugin, keeps its instances, and
records them. The messages they exchange are in [`protocol/`](protocol/).

## Starting a program

The kernel starts each plugin program as a local process in its own
process group, whose id is the PID of the program. The program starts
through a hidden command of the `up1x` program itself, which:

- sets the core dump limit to 0, since a plugin may hold secrets in
  memory;
- in a kernel that runs as root ([`kernel.md`](kernel.md#root)), unless
  it starts the instance that keeps root: clears the supplementary
  groups, then sets the group and the user to the primary group and the
  id of `runAs`, which leaves no capability, and checks that it cannot
  become root again;
- on Linux, sets `no_new_privs` unless the plugin has the permission
  `privileged` and keeps the user it starts as: a plugin that runs as
  `runAs` always gets it;
- then replaces itself with the program, which keeps its PID, start time
  and process group.

A kernel that runs as root checks, before it starts a program:

- that only root may change it: the real path of the program, with every
  symbolic link resolved, and every folder from it up to `/`, belong to
  root, and none may be written by group or others, except a folder with
  the sticky bit, such as `/tmp`, nor, on macOS, has an entry of an access
  control list that allows anything: so a folder that its group may
  write is refused, such as a `/usr/local` with mode `2775` and group
  `staff`, as on some Debian systems. The program then starts by that
  real path. When the program runs as root, as that of the instance that keeps
  root does, and it is a script, whose first line starts with `#!`, the same
  holds for its interpreter, which runs as the script does, followed one
  name at a time from `/`, as the system opens it by the path the script
  names; when that interpreter is `env`, the same holds for the program
  that `env` runs, the first file of that name in the folders of the
  `PATH` of the plugin ([Environment](#environment)) that `env` can
  execute, as `execvp` finds it: a regular file, once symbolic links are
  followed, with at least one execute bit. What `env` passes over before
  it, such as a folder, a file without an execute bit or a link that
  leads nowhere, must also be one that only root can change, as it may
  come to be what `env` runs. An absolute path given to `env` is taken as
  it is. `env` may be given the name or absolute path of a
  program alone, or `-S` (`--split-string=`) and a string, which is split
  at spaces and tabs, as `env` splits it, and whose first word that is
  neither an option nor `NAME=value` names the program, as in
  `#!/usr/bin/env -S python3 -u`. Any other option of `env`, such as `-i`
  or `-u`, is refused, and so is `PATH=value`, with `-S` or without, as
  `env` would look for the program in that `PATH`, and a string of `-S` with quotes, a
  backslash, `$`, a control byte other than a space or a tab, such as
  `\r`, `\v` or `\f`, at which `env` splits too, or a byte beyond ASCII,
  which `env` would read otherwise than as split here,
  and so are more than 4 scripts, one the interpreter of the next, as
  Linux allows. The interpreter of a program that runs as `runAs` is not
  checked, as it runs as `runAs` too.
  Otherwise nothing starts, and a Run that needs the plugin fails with
  `PluginNotStarted`;
- for a program that runs as `runAs`, that `runAs` is a user other than
  root whose primary group is not root, and that the program, its `HOME`
  and its `TMPDIR`, and every folder above them, let `runAs` execute or
  pass through them by their modes, since a plugin may run its own program
  again. Otherwise nothing starts, and a Run that needs the plugin fails
  with `PrivilegeDropFailed`.

When the hidden command cannot drop root, set `no_new_privs` for `runAs`,
or let `runAs` use its `HOME` and `TMPDIR`, the program never runs. The
hidden command says why on its standard error and on a pipe of its own,
which closes when the program starts, so that no exit code or output of
the program is taken for such a failure. The kernel takes that, too, as
`PrivilegeDropFailed`. Neither case is a fault of the plugin: a later call
tries again at once, without the wait after a fault.

The working folder of the program is the folder of its `plugin.entry`.

### Environment

A plugin without the permission `host-env` gets only:

| Variable | Value |
| --- | --- |
| `PATH` | `/usr/bin:/bin:/usr/sbin:/sbin` |
| `HOME` | `home` in a folder of state the kernel keeps for the plugin |
| `TMPDIR` | `tmp` in that folder |
| `LANG` | the `LANG` the kernel recorded, or `C.UTF-8` |

In a kernel that runs as root, that `PATH` holds only those of its folders
that only root can change, as for the instance that keeps root below.

A plugin with `host-env` gets, in addition, the variables that `env.allow`
of the user's configuration names, then `HOME` and `USER` of the user and
the `PATH` of the user's login shell, as the kernel recorded them when it
started. The names of these variables, not their values, are recorded in
each Run the plugin serves (`status.forwardedEnv`, see
[`runs.md`](runs.md)).

A plugin that runs as `runAs` cannot reach the folders of the kernel. Its
`HOME` and `TMPDIR` are `home` and `tmp`, which `runAs` owns, in a folder
of its own that root keeps with mode `0711`, made when the program starts
and removed with all it holds when the program exits. It is made in the
temporary folder of the kernel, or else in `/tmp`, the first that only
root may change, as for the program above, so that no other user can put
a folder of their own in its place, as the user whose `TMPDIR` `sudo -E`
keeps could; when neither is, the program never runs, and a Run that
needs the plugin fails with `PluginNotStarted`, with a message that names
each folder and why. With `host-env` it keeps that `HOME` and `TMPDIR`, its
`USER` is the name of `runAs`, and its `PATH` is that of the instance that
keeps root below, never the `PATH` of the user's login shell, even when
`env.allow` names `HOME`, `TMPDIR`, `USER` or `PATH`; none of them is
recorded as forwarded. So a program that it runs by name, such as that of
an action with `privilege: user`, is found only in folders that only root
can change, never in a folder of the user that `runAs` can reach, such as
`~/bin`. `spec.env` of a Command may still set `PATH`, as it is part of
the digest that the approval of the Run holds for
([`runs.md`](runs.md#privilege)).

The instance that keeps root in a kernel that runs as root gets, with
`host-env`, neither the `HOME` and `USER` of the user nor the `PATH` of the
user's login shell, as `sudo` with its `secure_path` would not: its `HOME`
is the home of root in the user database, its `USER` is `root`, and its
`PATH` is the system folders of [Running a program as
root](#running-a-program-as-root), less those that someone other than root
can change on this machine, as the instance starts, and its `TMPDIR` stays
`tmp` in its folder of state, even when `env.allow` names them; none of
them is recorded as forwarded. A folder left out of `PATH` is left out
without a word, such as a `/usr/local/bin` that Homebrew gave to the user
on macOS, or one under a `/usr/local` that its group may write, as with
mode `2775` and group `staff` on some Debian systems: a program there is
not found by name. That folder of state,
`root/home` and `root/tmp` in the folder of the plugin, is made one step at
a time: the folder of state of the kernel and every folder above it, and
every step, must be ones that only root may change, as for the program
above, and a step must not be a symbolic link; otherwise the start stops,
with a message that names the folder, and nothing runs. This is meant:
the instance that keeps root does not start when the store of the kernel
lies in a folder of another user, such as the home of the user that ran
`sudo -E`, or `sudo` on macOS that keeps `HOME`. The message says to run
the kernel with the `HOME` of root (`sudo -H`), without the
`XDG_STATE_HOME` of a user and with no `.up1x/store-path` into a folder
of a user ([`kernel.md`](kernel.md#root)).
The other variables that `env.allow` names reach it as they reach any
plugin.

## Running a program as root

A plugin raises its privileges only for an action whose effective traits
have `privilege: root`, whose `action/invoke` carries `privilege`
([`protocol/`](protocol/README.md#privilege)). The Go SDK does it with
`sdk.Sudo`, and a plugin in another language does the same:

1. It runs `sudo -k -S -p <prompt> [--preserve-env=<names>] -- <program>
   <args>` once, with a random prompt. `sudo` is the first that it finds in
   the system folders `/run/wrappers/bin` (where NixOS keeps it),
   `/usr/local/sbin`, `/usr/local/bin`, `/usr/sbin`, `/usr/bin`, `/sbin`
   and `/bin`, never in `PATH`, which any program of
   the user can change, and only one that root alone can change: the
   file, every folder above it up to `/`, and every symbolic link on the
   way to it, with the folders above each, belong to root, and none may
   be written by group or others, except a folder with the sticky bit,
   nor, on macOS, has an entry of an access control list that allows
   anything. The path is followed one name at a time, as the system
   opens it, so a `..` after a link leads to the folder above where the
   link leads. One that someone else can change is passed over, and the
   plugin runs the real path of the one it takes. So is a script whose
   interpreter someone else can change, checked in the same way, or, when
   that is `env`, whose program `env` finds first in those of these
   folders that only root can change, up to 4 scripts deep, as for a
   kernel that runs as root in [Starting a program](#starting-a-program).
   A program that the user may run but not read, such as the sudo of
   macOS, mode `4111`, is taken as it is, as what it holds cannot be told. A `/usr/local/bin` that
   Homebrew gave to the user on macOS is so passed over; when no sudo is
   left, `SudoNotFound` names each folder passed over and why. `-k` keeps sudo from using or
   filling its own cache of credentials, so that the cache of the kernel
   is the only one ([`runs.md`](runs.md#privilege)). A rule with
   `NOPASSWD` works as ever.
2. Only when the prompt comes on the standard error of sudo does it ask
   the kernel for the password and write it to the standard input of sudo.
   The password is never in arguments or the environment. The prompt is
   an argument of sudo, which the program could print, so before it
   writes the password the plugin looks at the processes under sudo:
   when the program runs, no password is sent, and the prompt is output
   of the program. When it cannot see them, it holds the password until
   it gives up telling, as in rule 3, and then never sends it: the Run fails
   with `SudoFailed`. A rule with `NOPASSWD`, or a user that `hidepid` lets see
   all processes (its option `gid`), avoids that.
3. The standard input of the program follows once the program runs, so
   that neither is read as the other. The plugin sees that in the
   processes under sudo: one with the arguments of the program, or the
   interpreter of the script it is. Any other process may be a helper that
   checks the password. When the plugin cannot tell for 15s, because the
   processes are hidden (`hidepid`) or the program is not recognized, it
   does not guess: a program with input, or one for which sudo asked for a
   password, is stopped with `SudoFailed`, and the standard input of any other is
   closed.
4. Then it reports `privilege/accepted`. When it never saw the program
   run, it does so only if sudo ends with the exit code 0.
5. Variables for the program go through the environment of sudo, and only
   their names are arguments. `HOME`, `USER` and `PATH` of the program are
   as the policy of sudo sets them.

The program is given to sudo by its absolute path, so that a rule of sudoers
can name it. With `action/privilegedArgv`
([`protocol/`](protocol/README.md#actionprivilegedargv)) the plugin tells
the kernel, outside a Run, what that program and its arguments are.

A program named without a path is looked for in the `PATH` of the user's
login shell ([Environment](#environment)), in its order, and the first one
found that the user cannot change is taken: one that the user can change
is passed over, as `up1x doctor --sudoers` refuses it
([`cli.md`](cli.md#sudoers)), since any program of the user could have put
it there, as in a `~/bin` before `/usr/bin`. The user can change it when
the file, a folder from it up to `/`, a symbolic link on the way, or what
the link leads to belongs to them or lets them write. A script is passed
over too when the user can change its interpreter, checked the same way,
when it finds its interpreter through `env`, or when it names one without
an absolute path. The Go SDK checks this with `sdk.CheckProgram`. When
every one found is passed over, the Run fails with `StartFailed` before
sudo is started, so no password is sent; the message names each one
passed over and why, and asks for the absolute path of the program or for
it to be installed in a folder that only root can change. One that is in no folder of that
`PATH`, such as a program of `/usr/sbin`, is given to sudo by its name,
and sudo looks for it. `action/privilegedArgv` answers with the same
path, or with that message, so that the rule of `up1x doctor --sudoers`
names what a Run runs. A program named with a path is given as it is,
and one named without a path keeps its name for a plugin that runs as
root, as below.

A plugin that runs as root itself, as the instance that keeps root in a
kernel that runs as root does, runs the program without sudo, with the
environment that sudo would give it: `HOME` is the home of root, `USER`
is `root`, and `PATH` the system folders of rule 1 that only root can
change; it gets no `TMPDIR`, so it uses the temporary folder of the
system. A program named without a path is looked for in those folders as
`sudo` is in rule 1, passing over one that someone else can change, and
runs by the path in that folder, which only root can make lead elsewhere;
when none is left, `StartFailed` names each folder passed over and why. A
folder left out of `PATH`, such as a `/usr/local/bin` of the user, is left
out without a word. One named with a path runs as it is, since the approval of a Run holds for its
arguments, not for what the file holds. The variables of the Run, the
inputs, `spec.env` and what `env.allow` names, follow and may replace any
of these, `PATH` and `LD_*` included, as sudo does for a rule for `ALL`,
which implies `SETENV`.

| Case | Code | Reason |
| --- | --- | --- |
| sudo asks for a password, and `privilege.password` is `false` | -32010 | `SudoPasswordRequired` |
| sudo refuses the password, or it holds a line break | -32010 | `SudoPasswordWrong` |
| no rule of sudoers lets the user run the program as root | -32010 | `SudoNotAllowed` |
| the rule of sudoers has no tag `SETENV`, and variables are passed | -32010 | `SudoEnvDenied` |
| the Run does not run with privilege root | -32010 | `PrivilegeNotGiven` |
| no program is named | -32016 | `NoProgram` |
| a variable has a name that is empty or holds `,` or `=` | -32016 | `InvalidEnvName` |
| no sudo in the system folders that root alone can change; no password is sent | -32019 | `SudoNotFound` |
| sudo cannot start the program | -32016 | `StartFailed` |
| sudo stops for another reason, which the message quotes | -32603 | `SudoFailed` |

In none of these cases does the program run, except that a program with
input that the plugin could not tell from a helper is stopped after 15s
without its input. A password sudo refused is
tried once, not again.

Only root can kill a program that runs as root. When the Run is cancelled
or times out, the plugin sends SIGTERM to sudo, which passes it on; after
1s to 2s it kills what is left of the process group through sudo, when the Run
was given a password. It does so only when a process that it saw in the
group before, by PID and start time, is still there, so that the group is
surely that of the Run. Otherwise, and without a password, a program that
ignores SIGTERM goes on, and the log of the Run says so. It kills through
`sudo -- /bin/kill`, with the password that sudo asked for when it ran the
program, so it kills nothing when sudo asked for none, as under a rule
with `NOPASSWD`, nor when sudoers does not let the user run `/bin/kill` as
root, as when it lets the user run only some programs. The log then says
which of these it was, with the process group that goes on. All this takes
at most 7s, each look at the processes bounded to half a second, so that the plugin answers before the kernel kills it, 10s
after `action/cancel`. When the kernel kills a plugin that still runs a
Run with privilege root, its program may go on, as only root can stop
it: the log of the Run says so, and so does the Input that asks what
happened, when one does.

That check runs before sudo starts `kill`, which takes as long as sudo
needs to check the password. If every process of the group ends in that
time, and the system gives the id of the group to a new process that makes
a group of its own, that group is killed instead. On Linux and macOS a
freed id comes back only after the ids have gone round, so this takes a
machine that starts processes faster than sudo checks a password. The
plugin does not check again in the process that kills, as that needs a
shell as root, which a rule of sudoers for `kill` alone does not allow.

### On another machine

A plugin that raises privileges on another machine, as the exec Package
does for a Host with `ssh`, keeps the same rules, over the standard input
of the connection:

1. The command it sends is `exec /bin/sh`, the same for every Run, with
   no character that a shell such as fish or csh reads otherwise than sh.
   That `sh` reads fixed code of the plugin from the standard input of the
   connection, with the nonce of the Run and the program and its
   arguments as words, each in single quotes with `'` written `'\''`, all
   in one compound command, so that it reads nothing after it. Values are
   never in it. The code refuses a login shell that is not a POSIX shell,
   as `SHELL` names it, before anything else runs.
2. Remotely it runs `sudo -k -S -p <prompt> -u <user> -- ...` with a
   random prompt, and looks for `sudo` and `doas` only in the system
   folders of [Running a program as root](#running-a-program-as-root),
   never in the `PATH` of the account. It follows the path one name at a
   time from `/`, reading each symbolic link with `ls`, as the system
   opens it, and takes a program only when `ls -ldn`, from `/bin` or
   `/usr/bin` and checked the same way, says that root owns the file,
   each folder on the way and each link, that neither group nor others
   may write a file or folder, except a folder with the sticky bit, and
   that none has an access control list (`+`). Otherwise it tries the
   next folder; what `ls` cannot tell so is passed over. That the account
   cannot write a file now is not enough, as its owner may change the
   mode back, as with a `/usr/local/bin` that Homebrew gave to the user
   on macOS. Unlike up1x on its own machine, which lets an entry of an
   access control list that only denies be, the code refuses every list,
   as no portable tool tells which entries deny. Two limits remain: an `ls`
   that root replaced is believed, as nothing in a shell can tell that it lies,
   and a machine with `ls` in neither folder, such as NixOS, refuses every
   program. The path of the folder,
   not where it leads, is run. Only once the prompt
   comes on the standard error of the connection, after the variables of rule 4
   and before what sudo runs reports, does it ask the kernel for the password
   and write it to the standard input. `doas` cannot read a password there, so it is used
   only as `doas -n`, for a rule `nopass`; it passes no variables by name,
   so a Run that has any fails with `SudoEnvDenied` before anything runs.
3. What sudo runs is fixed code that looks for the program with the
   variables in place, as `exec` does, and says on standard error, with the
   nonce, when it is about to start it; only then does the input of the program
   follow, and only then does the plugin report `privilege/accepted`. From then
   on standard error is the program's, also when it prints the prompt. What comes on
   standard error without the nonce, as from a file the login shell reads,
   counts for nothing.
4. Variables pass on standard input, never as arguments, before all else: the
   code says when it reads them. The account exports them and gives sudo their
   names with `--preserve-env`, as on this machine, so the sudoers of the Host
   judge them: under a rule without the tag `SETENV`, such as one with
   `NOPASSWD` for some programs, a Run that has any fails with `SudoEnvDenied`
   and its program does not run.

A Run with privilege user on another machine is checked there too: the
account must not be root, and on Linux the program runs under
`setpriv --no-new-privs`; `runAs` and `no_new_privs` of the local `ssh`
process count for nothing there.

The account may change its own `PATH` and its own files, and a Run with
privilege user may have done so. So the code looks for every program it
runs itself before the program of the Run, `id`, `uname` and `setpriv` as
`sudo` and `doas`, only in the folders of rule 2, and keeps their paths
where the variables of the Run cannot change them. It first drops the
functions named as the builtins it uses, which a bash as `/bin/sh` takes
from the variables it gets. `sh` reads its code from standard input and
no file: neither `ENV` nor `BASH_ENV` counts. No `id` or `uname` in those
folders fails the Run before anything runs.

`ssh` is found as `sudo` is in rule 1 of [Running a program as
root](#running-a-program-as-root): in the system folders only, never in
`PATH`, and only one that root alone can change, since it gets the
password of `become`, the variables and input of the Run, and the
identity. An `ssh` of `/opt/homebrew/bin` or `~/.local/bin` is not used;
`/usr/bin/ssh` of macOS and of Linux distributions is. The same holds for
the probe of a Host.

`ssh` reads the configuration and `known_hosts` of the user the plugin
runs as. The instance that runs as `runAs` in a kernel that runs as root
has a `HOME` of its own, and `ssh` the home of `runAs`, so the
`known_hosts` of root is not read: there a Run with privilege user on a
Host with `ssh` fails with `HostKeyUnknown`. The instance that keeps root
reads those of root, so Runs with privilege root on such a Host work as
anywhere. Making `runAs` trust a host key is a matter of its own
`known_hosts`; up1x never writes one, nor reads that of another user.

The exec Package fails a Run on a Host with `ssh` with the reasons of
sudo above, and these. In none of them does the program run.

| Case | Code | Reason |
| --- | --- | --- |
| no `ssh` in the system folders that root alone can change | -32019 | `SSHNotFound` |
| a host key that no `known_hosts` holds | -32010 | `HostKeyUnknown` |
| a host key other than the one `known_hosts` holds | -32010 | `HostKeyChanged` |
| `ssh` cannot log in | -32010 | `SSHAuthFailed` |
| `ssh` fails for another reason, which the message quotes | -32603 | `SSHFailed` |
| `ssh.identity` is no private key, or has a passphrase | -32016 | `InvalidIdentity` |
| the login shell of the account is not a POSIX shell | -32016 | `LoginShellNotPOSIX` |
| privilege user, and the account is root | -32010 | `RemoteRoot` |
| privilege user on Linux without `setpriv` in the folders of rule 2 | -32010 | `SetprivNotFound` |
| no `id` or `uname` in the folders of rule 2 | -32019 | `RemoteToolNotFound` |
| no `sudo` or `doas` in the folders of rule 2 | -32019 | `SudoNotFound` |
| a Run as root through `doas` with variables | -32010 | `SudoEnvDenied` |
| an address or user that is not one, `doas` without `nopasswd` or with `password`, or `host/local` with `ssh` | -32016 | `InvalidHost` |
| a Host other than `host/local` without `ssh` | -32016 | `UnsupportedHost` |
| a Command with `workdir` | -32016 | `WorkdirOnRemoteHost` |
| `object/get` of an object the target does not refer to directly | -32010 | `ObjectNotReferenced` |

## Programs of an agent

A person is asked first about a program that comes from an agent
([`runs.md`](runs.md#programs-from-an-agent)). Once it runs, it does all that the user can,
so it is marked: for an `action/invoke` with `fromAgent: true`, a program that the plugin
runs on a machine gets `UP1X_AGENT=1` in its environment, in place of what the spec, the
inputs and `env.allow` say of that variable. A client of up1x that it starts is then an
agent too ([`agent-markers.md`](agent-markers.md)), and cannot approve or trust. This is a
second fence, not a boundary: the program can take the variable away. The Go SDK has
`Request.FromAgent` and `AgentEnv`.

- `exec` marks the program of each Run, also as root and on another machine. Where what
  raises the privileges takes no variables, as a rule of sudoers without the tag `SETENV` or
  `doas`, a program with no other variable runs without the mark.
- `runtime` marks the program of a Service with each backend, in the file of a service of
  launchd or systemd too. Whether the mark is there never makes it run a program again: one
  that a person applied keeps running as it is when an agent converges it as it was, and
  the other way around.

## Processes

The kernel records each program it starts in the Store: PID, start time
as the OS counts it (clock ticks since boot on Linux, microseconds since
the Unix epoch on macOS), the name of the plugin and when it started.
The record goes when the program exits.

When the kernel starts, before it looks at Runs whose outcome is unknown,
it kills the process group of every recorded program that still runs
with the same PID and start time, and forgets every record. A PID that
now names another process, with another start time, is left alone.

## Instances

The kernel keeps at most one instance of a plugin, started when it is
first needed: the program, then `initialize` and `initialized`. One
instance serves many calls at once.

In a kernel that runs as root, a plugin with the permission `privileged`
may have a second instance, which keeps root and serves only executing
Runs with `privilege: root` ([`runs.md`](runs.md#privilege)). The instance
that runs as `runAs` serves every other call: calls outside a Run, and also
the dry runs of an action with `privilege: root` and the plan that its
approval is about, so that no code of the plugin runs as root before the
Run is let through. Each instance lives and stops as the table says; a
fault of either delays both. A plugin without `privileged` has no instance
that keeps root: a Run that needs one fails with `PluginNotStarted`, which
is no fault of the plugin.

| What | When |
| --- | --- |
| The roles in `initialize` go beyond those of the Package manifest | The instance is killed: a fault |
| No call, no Run, no active source and no object of a controller, also one whose deletion waits, held the instance for 5m | `shutdown` |
| The instance did not exit 10s after `shutdown` | Its process group is killed |
| Health check | `$/health` every 30s, each bounded by 30s |
| 3 health checks failed in a row | The instance is killed: a fault |
| The program exits without `shutdown` | A fault |
| The program closes its output and still runs | It gets no more calls, and the next one for the plugin kills it unless it exits within 1s: a fault |
| The Package is upgraded | New calls start a new instance; the old one gets `shutdown` once nothing holds it. Until then the kernel answers its calls with a live `runToken` only, and refuses any other with `-32010`, reason `InstanceReplaced` |
| What needed the plugin gives up before the handshake ends | The program is killed, which is no fault |
| The kernel stops | Every instance gets `shutdown`, and one that has not ended its handshake is killed |

Event sources and controllers run only while the kernel does: they keep
their instance alive, never the kernel. A controller reconciles each of
its objects once when the kernel starts, whenever the object changes, and
every minute
([`protocol/`](protocol/README.md#objectreconcile)).

Roles match the manifest when every kind, controller and source the
plugin announces is in the manifest, written as `Kind` or `group/Kind`,
and when the plugin announces `actions` only if the manifest does.

After a fault the plugin does not start again for 10s, doubled after
each fault in a row up to 5m. An instance that ran 10m before its fault
starts the wait again at 10s. Runs that were being invoked on an
instance that stopped for a fault become Unknown.

## The Plugin kind

The kernel writes one Plugin for each Package that has a plugin, named
like the Package and owned by it; clients only read it. Its spec, from
the manifest, and its status are described by
[`kinds/plugin.schema.json`](kinds/plugin.schema.json):

- `Installed` is `True`, with the reason `PackageInstalled`, once the Package
  is installed.
- `Ready` is `True` with the reason `Started` once an instance passed the
  handshake, and `False` with the reason `Stopped` after a fault, its
  message saying why.
- `restartCount` counts faults, including a handshake the kernel refused.
- `lastError` is why the last fault happened.
- `protocolVersion`, `grantedPermissions` and `roles` are those of the
  last instance that passed the handshake.

## The Package exec

The official Package `exec` runs programs, on this machine or on a Host with
`ssh`. Its Runs fail with these reasons, besides those of
[running a program as root](#running-a-program-as-root):

| Case | Code | Reason |
| --- | --- | --- |
| the program ended with an exit code other than 0, which is in `details.exitCode` | -32603 | `ExitCode` |
| `workdir` is absolute, or leads out of the workspace | -32016 | `WorkdirOutsideWorkspace` |
| `workdir` does not exist | -32016 | `WorkdirNotFound` |

A Host that its probe reached is `Ready` `True` with the reason `Probed`.

`run` of a Command, and `exec` and `exec-root` of a Host, have `runsPrograms: true`: a person
is asked first about what comes from an agent ([`runs.md`](runs.md#programs-from-an-agent)).
`probe` runs nothing that a spec chooses.

## The Package http

The official Package `http` calls web APIs without code: the kind
`HttpApi` of the group `http.up1x.dev`, with one action per HTTP method.
A kind that wraps one API is a Composition whose calls are actions of an
`HttpApi`, so that its traits are those of the methods it uses.

### HttpApi

- `baseURL`, required: an `http` or `https` URL with a host, and without a
  user, a query or a fragment.
- `auth`, optional: `{type, name, value}`. `value` is a reference
  `{secret, key}` to the credential, never the credential itself. `type`
  says how it is sent:
  - `bearer`: the header `Authorization: Bearer <value>`;
  - `basic`: the header `Authorization: Basic` with the base64 of the
    value, which is written `user:password`;
  - `header`: the header called `name`;
  - `query`: the query parameter called `name`;
  - `pathSegment`: a segment of the path right after the path of
    `baseURL`, escaped as one segment, as the bot token of the Telegram
    API.

  `name` is written for `header` and `query`, and only for them.

`HttpApi` has no lifecycle: apply only stores it. It implements
`connection.up1x.dev/v1` ([`interfaces/`](interfaces/)): `endpoint` is
`baseURL`, and `auth` is `{type, secret, key}` from `auth`, with `name` for
`header` and `query`.

### Actions

| Action | Method | effect | reversibility | idempotent |
| --- | --- | --- | --- | --- |
| `get` | GET | `read` | `reversible` | true |
| `head` | HEAD | `read` | `reversible` | true |
| `put` | PUT | `write` | `irreversible` | true |
| `delete` | DELETE | `write` | `irreversible` | true |
| `post` | POST | `write` | `irreversible` | false |
| `patch` | PATCH | `write` | `irreversible` | false |

All have `privilege: user`, `dryRun: false` and `runsPrograms: false`. `get` is
the default action.

Inputs, all optional:

- `path`: the path under `baseURL`, such as `/items/1` or `items/1`, with
  or without a query. Its `.` and `..` segments are resolved, and it is
  sent as it is escaped, so `%2F` stays within its segment; a segment
  that is not validly escaped is escaped. A path with a scheme and a host
  of its own, such as `https://example.com/x`, one that starts with `//`,
  or one that leads out of the path of `baseURL`, as written or once
  decoded (`..%2F..`), fails the Run with the code `-32016` and the reason
  `PathOutsideBaseURL`, before anything is sent. No path is `baseURL`
  itself.
- `query`: an object of strings. The query of `path` is kept as it is
  written, and these parameters are added after it.
- `headers`: an object of strings, the headers of the request. The
  credential of `auth` replaces a header of the same name; a credential
  of the query is added after the parameters of `query`.
- `body`, only for `put`, `post` and `patch`: a string is sent as it is;
  any other value as JSON, with `Content-Type: application/json` unless
  `headers` writes one.

The outputs are `{status, headers, body}`:

- `status`: the status code. Every response, whatever its status, makes
  the Run succeed; a Composition reads `status` to tell.
- `headers`: the headers of the response, by name in lower case; the
  values of a header given more than once are joined with `, `.
- `body`, absent when the response has none: when its `Content-Type` is
  `application/json` or ends with `+json` and it holds one JSON value,
  that value; otherwise its text. A number of that JSON that the outputs
  cannot hold exactly ([`schema.md`](schema.md)) becomes a string with the
  same text, and a line of the log of the Run on `stderr` names it and its
  JSON Pointer, each cut to 200 bytes. The log names the first 20 such
  numbers, and one more line counts the rest.

### Limits

- A request goes only to the origin of `baseURL`: the same scheme, port
  and host, the host compared without case only when it is ASCII. A redirect within that
  origin is followed, at most 10 times, with the same headers; one more
  fails the Run with `TooManyRedirects`. A redirect to another origin is
  not followed: its response, with its status and its `location` header,
  is the outputs.
- TLS certificates are always checked against the root CAs of the
  system; there is no way to turn that off. One that fails the check
  fails the Run with `TLSVerificationFailed`.
- A body of more than 1 MiB fails the Run with `ResponseTooLarge`, and the
  message says that the request was sent. A body is never cut.
- A request that gets no response fails the Run with `RequestFailed`; its
  message names the host, never the URL.
- Before anything is sent the Run fails with `InvalidBaseURL` when `baseURL`
  is no `http` or `https` URL with a host and nothing after its path,
  `InvalidAuth` when `auth.value` is no reference to a Secret, and
  `InvalidBody` when `body` cannot be written as JSON.

### Credentials

The plugin resolves `auth.value` with `secret/resolve`, so the kernel
masks the credential in all the Run writes. It also has the kernel mask
the forms it sends that the kernel would not find: the base64 of a `basic`
value and the password in it, and the value as it is escaped in a path or
a query.

## The Package events

The official Package `events` brings event sources from outside up1x,
the kind `Source` of the group `events.up1x.dev`, and the kind `Trigger`,
which runs actions for events ([Trigger](#trigger)). Its plugin serves
both as sources
([`protocol/`](protocol/README.md#sourcestart-and-sourcestop)): a Trigger
runs, as a Source does, from when its object is there until it is gone.
Its plugin holds the permissions `events:emit`, `events:watch`,
`runs:create:*`, `fs:read:/` and `net:*`.
A Source has no lifecycle: apply only stores it, and it runs only while
the kernel does. Its events go to the event log
([`events/`](events/README.md)) with the name of the Source as `source`
and an `id` that starts with the `uid` of the Source: it is the same for
the same happening, so that a source that starts again from the cursor in
its status, `status.cursor`, adds no event twice, and a Source deleted and
made again under the same name gives other ids. The plugin writes the
cursor after every event, with `status.cursorOf`, a digest of the
`type`, `path` and `url` of the spec; a Source whose spec no longer has
those of its cursor starts afresh, as a new Source does. Only the fields of its `type` apply to a
Source; any other field, or a value the plugin cannot use, refuses the
apply.

| `type` | |
| --- | --- |
| `cron` | Emits on a schedule. |
| `file` | Emits when a file changes. |
| `poll` | Emits when what a URL answers changes. |
| `webhook` | Emits when a request comes in. Only `up1x serve` takes it; a local kernel refuses the apply. |
| `logtail`, `mqtt`, `chat`, `email` | Refused: not supported yet. |

With `suspend: true`, which every `type` takes, a Source emits nothing and leaves its
cursor where it is. Once it goes on, `cron` handles the times that passed as `missed`
says, `file` and `poll` compare with what they saw last, and a request to a `webhook`
that came meanwhile was answered as one for a path that no Source has.

The objects of a Package that an apply installs are not validated by
that apply ([`apply.md`](apply.md)), so a Source of a refused type can be
stored then; its plugin does not run it.

### cron

- `schedule`, required: five fields, minute, hour, day of the month,
  month and day of the week, or six with the seconds first. A field is
  `*`, a number, a range `a-b`, any of them with a step `/n`, or a list
  of these split by commas. Day of the week `0` and `7` are both Sunday.
  When both day fields are other than `*`, a day matches either, as in
  cron.
- `timezone`: an IANA time zone, the time zone of the machine by default.
  The schedule is of its wall clock. A time in the hour that the change to
  summer time skips comes once, at the first instant after the gap (03:00
  for 02:30 in `America/New_York`); a time in the hour that the change back
  repeats comes once, the first time.
- `missed`: what happens to the times that passed while the kernel did
  not run, or the Source was suspended. `skip`, the default: none of them; `runOnce`: the last of
  them, once; `runAll`: each of them, the last 100 at most. A time less
  than a minute late is on time, not missed.
- `concurrency`: what a Trigger does with the event when the Run made for
  the previous time still runs. `forbid`, the default: no new Run;
  `allow`: a new Run beside it. `replace` is not supported yet: the apply
  refuses it.

The event has the `type` `dev.up1x.events.cron`, the `time` of the time
of the schedule, the `id` `<uid>/<time>`, the time in RFC 3339, UTC, to
the second, and the data `{scheduledTime, concurrency}`. The cursor is the
last time handled, emitted or skipped; the first start handles no time
before it.

### file

- `path`, required: the absolute path of the file.
- `interval`: how often the plugin looks at the file with `stat`, `1s` by
  default, `100ms` at least.

The event, `dev.up1x.events.file`, has the data `{path, op, size,
modTime}`, `op` being `created`, `modified` or `deleted`; a deleted file
has no `size` and `modTime`. The cursor is `<number of changes>/<state>`,
the state being `<modTime>/<size>`, the time in RFC 3339 with nanoseconds,
UTC, or `absent` for a file that is not there; the `id` of an event is
`<uid>/` and the cursor after the change. The first start only notes the
file. Changes between two looks make one event. A file that cannot be
read, for another reason than that it is not there, makes no event and
leaves the cursor.

### poll

- `url`, required: an `http` or `https` URL, which the plugin gets with
  `GET`, without credentials. A redirect is not followed: its answer is
  the one compared.
- `interval`: how often, `1m` by default, `1s` at least.

The event, `dev.up1x.events.poll`, comes when the status or the body of
the answer differs from the last one, with the data `{url, status,
body}`; `body` is the text of the answer, left out when it is not UTF-8
or longer than 64 KiB. An answer longer than 1 MiB, or none within the
interval or 30 seconds, makes no event and leaves the cursor. The cursor
is `<number of changes>/<sha256 of the status and the body>`, and the `id`
`<uid>/` and the cursor after the change. The first start only notes the
answer.

### webhook

- `path`, required: the path below `/hooks/` of the server
  ([`server.md`](server.md#webhooks)), such as `github`: letters, digits, `_`,
  `-`, `.` and `/`, with no part that is empty or starts with a dot. When another
  Source has it already, this one is `Ready=False`, reason `WebhookPathTaken`.
- `verify`: how a request is signed. `secret`, `{secret, key}`, is the key;
  `header` the header with the HMAC-SHA256 of the body; `prefix` what comes before
  it there; `encoding` is `hex`, the default, or `base64`. The Secret keeps its
  value in the store; while it has none, or the Source was not granted it, the Source
  is `Ready=False`, reason `WebhookRefused`.
- `insecure: true` in place of `verify`: any request is taken, from anyone who
  reaches the server. `up1x check` warns of it. Exactly one of the two is given.
- `idHeader`: the header that names the delivery. By default the digest of the
  body does.

```yaml
sources:
  github:
    type: webhook
    path: github
    verify: { secret: { secret: github-hook, key: value }, header: X-Hub-Signature-256, prefix: sha256= }
    idHeader: X-GitHub-Delivery
  orders:
    type: webhook
    path: shopify/orders
    verify: { secret: { secret: shopify, key: value }, header: X-Shopify-Hmac-Sha256, encoding: base64 }
```

The event, `dev.up1x.events.webhook`, has the data `{json}`, the body when it is
JSON, or `{text}`, when it is other text in UTF-8; for any other body it has
neither. In `json` a number that is beyond 2^53-1, or has more digits than a 64-bit
float keeps, is a string with its text. The `id` is `<uid>/` and the value of
`idHeader`, or `<uid>/sha256:<digest of the body>`. So the same body sent twice makes
one event, even when the sender meant two, unless `idHeader` tells them apart.

An `idHeader` that a request lacks, or that is not up to 80 visible ASCII characters,
counts as none.

That holds while the event is in the event log, for 24 hours or less
([`store.md`](store.md#event-log)). Whoever has recorded a signed request can send it
again after that, and it makes a new event. A Trigger then makes no new Run only as long
as the store keeps the one it made and that one did not fail
([`runs.md`](runs.md#idempotency-keys)). With `idHeader` they need not wait, as that
header is commonly not signed: under another name it is another event, with its own
Runs. Let a Trigger run only what may run again, or compare a time or a number in the
body.

No header of a request is in the event, as none is signed. A signature with a
timestamp, as that of Stripe or Slack, is not supported yet.

### Trigger

A Trigger reads events and runs actions for those that match. Apply only
stores it; it runs only while the kernel does.

- `source`: the Source whose events it reads, `source/<name>`; or
  `system: true` for the events of the kernel ([`events/`](events/README.md)).
  Exactly one of them is set.
- `when`: a CEL expression over `event`, the event with its attributes,
  that gives a bool. Only the events it is true for make Runs; every event
  without it. An expression that fails is false for that event.
- `throttle: {per, max, window}`: at most `max` (1 by default) events with
  the same key, the value of the CEL expression `per`, make Runs within
  `window`, a duration; the others make none.
- `debounce`: a duration. A matching event is held until that long passed
  without another, and only the last one held makes Runs.
- `batch` is not supported yet: the apply refuses it.
- `suspend: true`: the Trigger makes no Runs. It passes over the events that come
  meanwhile, one that `debounce` held and one whose Runs were not all made included:
  none waits for it to go on.
- `run`: the actions, in order, each `{target, action, with}`. `target` is
  `<kind>/<name>`, which `run/create` resolves. `with` gives the inputs;
  its strings are kept as written (`x-up1x-template: false`), and the
  plugin evaluates their `${...}` with `event` for each event, as the
  kernel does its templates ([`expressions.md`](expressions.md)).

The apply checks `when`, `per` and the templates of `with`: each compiles,
and each field of `event` they read is an attribute of an event, and each
field of `event.data` is in the data of an event that the Definition of
the kind of the Source declares, or in the data of an event of the kernel
for `system: true`. A field that `has()` tests may be missing. The plugin
checks no other type.

Each matching event makes one `run/create` per action, outside any Run,
with `onBehalfOf: trigger.events.up1x.dev/<name>`, `event: <source>/<id>`
and the idempotency key `<name>/<source>/<id>/<index of the action>`, so
an event read again makes no Run twice. A refusal that asking again
cannot change (`NotFound`, `InvalidParams`, `Denied`, `InvalidInput`) is
given up; any other error is asked again, after 1 second and then twice
as long each time up to 30 seconds, and the cursor does not move past the
event until its Runs are made.

`throttle` and `concurrency` judge an event when it would make Runs, after
`debounce`: an event held and then replaced by a later one takes no slot
of `throttle`, nor does one that `forbid` passes over.

A Trigger leaves out:

- the events that the Runs it made caused (by `up1xrun`, while it
  remembers the last 1000 of them);
- the events of the kernel about objects of the kind Trigger of
  `events.up1x.dev`, whose status the Triggers write;
- an event of its Source whose `id` does not start with the `uid` of the
  Source that runs in the plugin under that name, such as one that
  another plugin emitted under the same name. While no Source of that name
  runs, the Trigger waits before it judges the events.

A Run that changes what a Source of the Trigger watches, such as a file,
is not known as its own: `throttle` stops such a loop.

For an event of a `cron` Source with `concurrency: forbid`, the Trigger
makes no Run while the Run it made for the previous time has not ended,
as the `dev.up1x.run.phase` events of the kernel tell. When those events
left the log before it read them, or it restarted, it takes that Run as
ended.

The status of a Trigger holds `cursor`, the cursor of `event/watch` after
the last answer it handled, or, before its first event, of where it began, and
conditions:

| Condition | Status | Reason | When |
| --- | --- | --- | --- |
| `EventsLost` | `True` | `EventsLost` | events left the event log before the Trigger read them |
| `EventsLost` | `False` | `EventsRead` | the next answer lost none |
| `Degraded` | `True` | `QueueFull` | more than 1000 events waited; the oldest were dropped. While those that wait take more than 32 MiB of memory, the Trigger reads no more, and the rest stays in the event log. |
| `Degraded` | `True` | `TargetNotFound` | `run/create` found no target |
| `Degraded` | `True` | `RunFailed` | `run/create` failed, or the inputs did not evaluate |
| `Degraded` | `False` | `RunMade` | a Run was made after that |

A cursor that only events the Trigger leaves out moved is written at most
every 30 seconds, so that the status it writes, which is a change of its
own, does not loop. While `debounce` holds an event, the cursor written is
the one before it, so that a restart reads it again.

## The Package flow

The official Package `flow` brings the kind `Workflow` of the group
`flow.up1x.dev`: steps that run actions on other objects, each as a child
Run of the Run of the Workflow. Its action `run` orchestrates
([`runs.md`](runs.md#runs-of-an-orchestrator)): the Run of the Workflow is
judged for a deny of a Policy only, and each step is judged by the Policies
and the security profile as any Run, for the origin principal of the Workflow,
on the surface `orchestrator`. Its plugin holds the permission `runs:create:*`.

```yaml
workflows:
  release:
    inputs: { properties: { version: { type: string } } }
    steps:
      - { name: build, target: command/build, action: run, with: { tag: "${inputs.version}" } }
      - { name: notes, ask: { type: text, prompt: "Notes for ${inputs.version}?" } }
      - { name: deploy, target: command/deploy, action: run, with: { tag: "${inputs.version}" } }
      - parallel:
          - { name: tell, target: command/tell, action: run, with: { text: "${steps.notes.outputs.value}" }, continueOnError: true }
          - { name: check, target: command/check, action: run }
    outputs: { notes: "${steps.notes.outputs.value}" }
    timeout: 1h
```

- `steps`: the steps, in the order they run. An item `{parallel: [...]}`
  runs its steps side by side. A step runs once every step of the item
  before it ended, or those it names in `needs`, and the steps it reads
  in `${steps.<name>...}`. Steps that depend on each other in a cycle
  refuse the apply.
- A step runs `action` on `target`, written literally `<kind>/<name>`
  without `${...}`, with the inputs `with`; or it asks a person with
  `ask: {type, prompt, options}`, through `input/request`, of `type`
  `text` or `choice` (whose `options` are the choices), and its answer is
  `steps.<name>.outputs.value`. An approval is never asked with `ask`: a
  Policy requires it of the step, such as `{ name: release-needs-approval,
  kind: Command, action: run, via: orchestrator, approve: owner }`; the
  child Run waits for it while the Workflow waits with no invoke open.
  A question is asked only while no step runs or waits to run again, and
  never after a step failed: an `ask` in a `parallel` item waits for the
  steps beside it to end. `input/request` takes no idempotency key, so a
  plugin that stops between asking and keeping the Input in its
  checkpoint asks the same question again on its next invoke.
- `if`: a bool, or a CEL expression that gives one; a step whose `if` is
  false is `Skipped`, with no Run.
- `retry: {max, backoff}` runs a step that failed, was cancelled or
  expired again, up to `max` times, after `backoff`, with the key
  `<run>/<name>/<try>`; the kernel allows it only for an idempotent
  action. `timeout`, whole milliseconds up to 168 hours, bounds each
  invoke of the child Run more tightly than the timeout of its action
  (`timeoutMs` of `run/create`).
- `continueOnError: true`: the Workflow goes on when the step fails, and
  `steps.<name>.phase` tells how it ended.
- `outputs` are the outputs of the Run of the Workflow. `timeout` bounds
  the whole Run (`timeoutFrom`). `onFailure: stop`, the default: a step
  that fails stops the Workflow once the steps already running end; it
  fails with the reason `StepFailed`, and the details `{failed,
  succeeded}` name the steps. A step fails too when an expression of it
  fails, or `run/create` or `input/request` refuses it. Each invoke
  learns how the steps already started went before it starts another, so
  no step starts after a failure it could know of. `onFailure: compensate` and `forEach` are
  not supported yet: the apply refuses them.

Expressions in `with`, `if`, `ask.prompt` and `outputs` are CEL, kept as
written (`x-up1x-template: false`) and evaluated by the plugin as the
kernel evaluates its own ([`expressions.md`](expressions.md)). They read
only `inputs`, the inputs of the Run, and `steps.<name>.outputs` and
`steps.<name>.phase` of the steps that ended, with the name of the step
written literally, such as `steps.build.outputs.image` or
`steps['check-web'].phase`; the apply refuses any other read of `steps`
and any other variable. A Workflow has no loop, no variable to change and
no jump: its schema has no key for them. A Workflow never names itself
as a target, and Workflows that run each other stop at the depth of Runs.

The plugin names a call `{target, action, retry}` for each step that runs
an action ([`rendered.md`](rendered.md#calls-of-an-orchestrator)). A step
has the key `<run>/<name>`, and the checkpoint of the Run keeps the steps
started, the Inputs asked for and the tries, so that an invoke after a
wait or a restart learns how each step went from `run/create` with its
key. A redrive runs again only the steps that did not succeed; a step
that asks asks again.

## The Package runtime

The official Package `runtime` brings the kinds `Network`, `Volume` and
`Service` of the group `runtime.up1x.dev`. A Service runs in Docker,
under launchd or systemd, or, for development, as a process of the plugin.
For Docker the plugin runs the `docker`
program of the `PATH` of the user (permission `host-env`), which reaches
the daemon as the user's Docker configuration says, Docker 25 or later.
A machine without it fails only what needs Docker, with `-32603`
`DockerMissing`.
Every network, volume and container it creates carries the label
`dev.up1x.scope` with the `fencingScope` of the Store, and every network
and volume the label `dev.up1x.object` with `<Kind>/<name>` of its
object; labels under `dev.up1x.` are its own and a spec cannot write
them.

```yaml
packages: [runtime@^0.1.0-alpha.1]
networks:
  shop: {}
volumes:
  db-data: {}
  legacy: { name: compose_legacy, metadata: { ownership: observed } }
services:
  db:
    backend: docker
    image: mariadb:11
    env: { MARIADB_RANDOM_ROOT_PASSWORD: "1" }
    networks: [network/shop]
    volumes: [{ volume: volume/db-data, path: /var/lib/mysql }]
  web:
    backend: docker
    build: { context: ./web }
    ports: ["8080:80"]
    env: { DB_HOST: db }
    networks: [network/shop]
    volumes: [{ bind: ./site, path: /srv, readOnly: true }]
```

### Network and Volume

| Field | Network | Volume |
| --- | --- | --- |
| `name` | the name in Docker; the name of the object by default | the same |
| `driver` | `bridge` by default | `local` by default |
| `internal` | cut off from outside networks, `false` by default | |
| `driverOpts` | | options of the driver |
| `labels` | labels in Docker | labels in Docker |

Each has the lifecycle `{converge: apply, delete: remove}`, and a Network
also `adopt: adopt`.

- `apply` of a Network creates it, or removes it and creates it again
  when its driver, `internal` or labels changed: Docker refuses to remove
  a network a container is on, and the Run then fails. Its `remove` is
  `write`, `reversible` and idempotent.
- `apply` of a Volume creates it and never creates it again: a volume whose
  driver, options or labels differ from the spec fails the Run with `-32018`
  `VolumeChanged`. A driver of a plugin written without a tag, such as
  `vieux/sshfs`, matches the one Docker reports with `:latest`. Its `remove`
  is `write`, `irreversible` and not idempotent, so a prune or delete of a
  Volume shows `(irreversible)` and asks for approval under the default
  Policies.
- A Volume made outside up1x, such as by `docker compose`, is written
  with `metadata.ownership: observed` and `name`: a Service can mount it,
  and a prune only forgets it. A Network works the same way.
- Both outputs are `{name}`, the name in Docker. `apply` also writes them to
  `status.outputs`, with `Ready` `True` `Found`.
- The plugin is the controller of Networks and Volumes. Its reconcile writes
  `status.outputs` and `Ready` `True` `Found` while one is in Docker;
  otherwise `Ready` is `False` with `NetworkMissing`, `VolumeMissing` or
  `DockerMissing`. It never asks for a Run: running the action `apply` of a
  `managed` one that is missing creates it again. A `managed` one keeps its
  outputs while it is missing, and is left alone when a Service would be
  ([Reconcile](#reconcile)). An `observed` one, which gets no Run, has
  outputs only while it is there, and the converge of a Service that refers
  to it waits until it has them. One created in Docker later is seen at the
  next reconcile, within a minute.
- A Network or Volume that goes from `observed` to `managed` without a change
  of its spec is not converged again: when it is no longer in Docker, run its
  action `apply`.

### Service

A Service always writes `backend`, and `scope` when it is not `user`:

| `backend` | `scope` | What runs the program | Keeps running without the kernel |
| --- | --- | --- | --- |
| `docker` | `user` | Docker | yes |
| `systemd` | `user`, `system` | systemd of the user, or of the machine | yes |
| `launchd` | `user`, `system` | launchd of the user, or of the machine | yes |
| `process` | `user` | the plugin, for development only | no |

There is no backend that up1x chooses. Neither `backend` nor `scope` can
change while the Service exists: `apply` and `adopt` then fail with `-32018`
`BackendChanged`, and `remove` removes the program where it runs. With
`scope: system` every action has `privilege: root`, so it waits for
approval under the default Policies, and runs as in
[Running a program as root](#running-a-program-as-root).

An apply of a Service with a field that its backend does not take is
refused, or, when the same apply installs the Package, its Run fails with
`-32016` `InvalidSpec`: `image`, `build`, `entrypoint`, `ports`,
`healthcheck`, `labels`, `networks` and `volumes` are for `docker` alone,
which needs `image` or `build`; `config` is for the others, which need
`command`; `user` is for `docker` and for `scope: system`.

With `docker`, the container is named `<name>-<scope8>`, the name of the object
and the last 8 characters of the `fencingScope`, as every Store of the machine
shares the containers of a daemon. The output `host` holds that name, and the
output `container` its id. Containers on its Networks reach it by `host`, and by
the name of the object, which is an alias there; where two Stores share a Network
and each has a Service of that name, only `host` tells them apart. The networks
`bridge`, `host` and `none` that Docker has from the start take no alias. An
`observed` Service is the container of its name as it is, or, when up1x managed it
before, the one that `host` holds as long as that is there. A Service that joins no Network joins only the
default bridge of Docker, where no container reaches it by name.

| Field | Meaning |
| --- | --- |
| `image` | The image to run, or the tag of what `build` makes |
| `build` | `{context, dockerfile}`: `context` is a folder of the workspace (`up1x-dir`), built from the snapshot of the apply at each converge; the tag is `image`, or `up1x-<name>-<scope8>`, with the last 8 characters of the `fencingScope`, as the images of a daemon are shared by every Store |
| `command`, `entrypoint` | Arrays of strings, as Compose writes them: `entrypoint` replaces the program and its first arguments, `command` the arguments |
| `env` | Environment variables, for what is no secret |
| `secrets` | Environment variables by name, each `{secret, key}` of a Secret ([below](#secrets-in-the-environment)) |
| `ports` | Ports to publish in the short syntax of Compose, such as `"127.0.0.1:5432:5432"` |
| `healthcheck` | `{test, interval, timeout, startPeriod, retries}`; `test` is a shell command |
| `restart` | `always`, `on-failure` or `never` (the default), for Docker |
| `suspend` | `true` stops the program and keeps the rest ([below](#suspend)) |
| `user` | The user, and group, the program runs as |
| `labels` | Labels of the container |
| `networks` | References `network/<name>` |
| `volumes` | Items `{volume: volume/<name>, path, readOnly}`, or `{bind, path, readOnly}` whose `bind` is a path of the live workspace, which may not lead out of it, through a symbolic link as well |

The lifecycle is `{converge: apply, delete: remove, adopt: adopt}`, all
`write`, `reversible` and idempotent. The status holds in `status.outputs`
the outputs of the last `apply` or `adopt`, which other objects read, such
as `${db.status.outputs.host}` in a Composition. It also holds `backend` and
`scope` of the last apply, and for launchd and systemd `unit`, `state` as the
service manager names it, `pid` and `restarts`.

`apply` and `adopt` have `runsPrograms: true` with `launchd`, `systemd` and `process`, as
the program then does what the user can, and with `docker` when an item of `volumes` binds
a path of the workspace without `readOnly`, as the program can then change what runs from
there. A person is asked first when such a Service comes from an agent
([`runs.md`](runs.md#programs-from-an-agent)). `apply` with `suspend: true` runs nothing,
so it has `runsPrograms: false`, as have `remove` and the actions of a Network and a Volume.

With `docker`:

- `apply` runs the container, with the label `dev.up1x.config`, a digest
  of what it is run with and of the id of its image. A container with
  the same digest is started when it stopped and kept otherwise; one with
  another digest is removed and run again, so a build that gives another
  image or a tag moved on this daemon runs it again. A build of a folder that
  did not change gives the same image, while Docker has its steps in its cache:
  it is made without attestations, which tell when it was built. An image that is not on the
  daemon is pulled; one that is, is never pulled again. It writes the
  condition `Ready` `True` `Running`.
- A container run again keeps the anonymous volumes of the one before,
  such as those of a `VOLUME` of its image, at their paths, unless
  `volumes` mounts something there, as Compose does: changing `env` of a
  database without a Volume keeps its data. Its replacement is created as
  `<host>_up1x_next`, then the old one is removed, and the new one gets its
  name and starts. When that fails on the way, the next `apply` goes on from
  what is there, with the same volumes, and `remove` removes both.
- `remove` removes the container and never a volume, not even the
  anonymous volumes of its image.
- The References put Networks and Volumes before the Service in the
  graph: they converge before it and are removed after it.

#### launchd and systemd

| `backend`, `scope` | File | Name |
| --- | --- | --- |
| `systemd`, `user` | `~/.config/systemd/user/<name>` | `up1x-<scope8>-<object>.service` |
| `systemd`, `system` | `/etc/systemd/system/<name>` | the same |
| `launchd`, `user` | `~/Library/LaunchAgents/<name>.plist`, in the domain `gui/<uid>` | `dev.up1x.<scope8>.<object>` |
| `launchd`, `system` | `/Library/LaunchDaemons/<name>.plist`, in the domain `system` | the same |

`<scope8>` are the last 8 characters of the `fencingScope`. The output
`unit` is the name.

| Field | Meaning |
| --- | --- |
| `command` | The program and its arguments, without a shell. A program without a path is looked for in the `PATH` of the user when it is applied; `scope: system` needs an absolute path |
| `env` | Environment variables, written to the file: never a secret. `secrets` is refused for now |
| `config` | `{file, path}`: `file` is a file of the workspace (`up1x-file`), written where `{config}` in `command` and `env` stands for. `scope: system` needs `path`, as a daemon of the machine cannot read the folders of the user; `scope: user` takes none, and keeps the file in `services/<object>/config` in the folder of state of the plugin |
| `restart` | `always`, `on-failure` or `never` (the default): `Restart=`, 5s after the program ended, or `KeepAlive` |
| `suspend` | `true` stops the program and keeps the rest ([below](#suspend)) |
| `user` | With `scope: system`, the user the program runs as; root without it |

- With `scope: user` the program gets `HOME`, `USER` and `PATH` of the user,
  then `env`, and starts in `HOME`. With `scope: system` it gets what the
  service manager gives it, then `env`, and starts in `/`. Nothing else of
  the environment of the kernel reaches it.
- `apply` writes the file, and the service manager starts the program, now
  and when the user logs in or the machine starts. When the file or the
  content of the config file changed, it stops the program first; otherwise
  it leaves a program that runs alone and starts one that stopped.
- `remove` stops the program and removes the file and the config file.
- With `scope: system`, a file that `path` names and that was there before
  fails `apply` with `-32018` `NotCreatedByUp1x`, and one that the user may
  not look for, as its folder is closed, with `ConfigPathUnknown`.
- With `scope: system`, only `user` can read the config file (mode `0400`),
  or root without it (mode `0600`). Everyone can read the file of the
  service. With `scope: user`, both are for the user alone.
- `launchctl` and `systemctl` run from the `PATH` of the user for `scope:
  user`, and as root only from the system folders of [Running a program as
  root](#running-a-program-as-root).
- The output goes to the journal of systemd. With `launchd` and `scope:
  user` it goes to the file that the output `log` names, which up1x never
  cuts short; with `scope: system` it is dropped.
- systemd stops the services of a user who logs out, unless `loginctl
  enable-linger` was run.
- A machine without the service manager fails with `-32603`
  `ServiceManagerMissing`.
- In a kernel that runs as root, the plugin has no folder that lasts, so
  `scope: user` and the backend `process` fail there with `-32603`
  `NoStateFolder`.

#### process

The program runs in the process group of the plugin and never leaves it, so
it ends when the kernel does, which it never keeps alive
([Processes](#processes)). It starts in the workspace, with the environment
of the plugin, then `env` and [`secrets`](#secrets-in-the-environment), and on Linux with `no_new_privs`. `command`,
`env`, `config`, `restart` and `suspend` are as above; the plugin starts it again 1s
after it ended, doubled each time up to 1m. Its output goes to the file that
the output `log` names.

When the kernel starts, whatever started it, the reconcile finds no process,
writes `Ready` `False` `KernelRestarted` and asks for a Run of `apply`.
`remove`, and an `apply` of a changed spec, send SIGTERM to the program, and
SIGKILL 5s later; what it started itself goes on until the plugin ends, so a
shell should `exec` the program.

#### Secrets in the environment

With `docker` and `process`, `apply` resolves each reference in `secrets` and gives the
program the value as the variable of that name. A name is in `env` or in `secrets`, not
in both. When one has no value, or one with a NUL byte, the Run fails before anything runs
or is stopped.

- The docker program gets the values in its environment and only their names in its
  arguments, so `DOCKER_*`, `HOME` and `PATH`, which it reads itself, cannot be among
  them. Whoever may use the daemon reads the values with `docker inspect`.
- Another value of the Secret starts no Run. The next `apply`, as with
  `up1x run service/<name>`, sees that it differs and runs the program again.
- What the program writes goes to its log as it is: up1x masks only the logs of Runs.

#### Suspend

With `suspend: true`, `false` by default, `apply` only makes sure that the program does
not run. It writes `Ready` `False` `Suspended`, and keeps the outputs that other objects
read. It pulls and builds no image, and makes no container or service that is not there.
What else changes in the spec waits until `suspend` is gone: `apply` then does what it
does for any Service, and runs the same container on when nothing else changed. With
`scope: system` it has `privilege: root`, as every `apply` there.

| `backend` | What stops it, and keeps it stopped |
| --- | --- |
| `docker` | The restart policy of the container becomes `no`, so that the daemon does not start it again when it starts itself, and then the container is stopped. An `apply` without `suspend` gives it its restart policy back. |
| `systemd` | `systemctl disable --now` |
| `launchd` | Its file says `Disabled`, so that launchd does not load it when the user logs in or the machine starts, and then it is unloaded. |
| `process` | It is stopped, and not started when the kernel starts. |

Volumes and Networks stay as they are. `adopt` of a Service that is suspended takes over
its container or service without running it, and `remove` removes both as ever.

#### Reconcile

The plugin is the controller of Services. Its reconcile reads what runs
the program and writes the condition `Ready`. With `docker`:

| Container | `Ready` | Run of `apply` on behalf of the Service |
| --- | --- | --- |
| missing | `False` `ContainerMissing` | yes |
| stopped, with `restart: always`, or `on-failure` and an exit code other than 0 | `False` `ContainerStopped` | yes |
| stopped otherwise: it ended as its restart policy allows | `False` `ContainerExited` | no |
| restarting | `False` `Restarting` | no |
| running, its healthcheck `starting` or `unhealthy` | `False` `Starting` or `Unhealthy` | no |
| running | `True` `Running` | no |

With the other backends:

| Program | `Ready` | Run of `apply` on behalf of the Service |
| --- | --- | --- |
| runs | `True` `Running` | no |
| not known to the service manager | `False` `ServiceMissing` | yes |
| no process since the kernel started | `False` `KernelRestarted` | yes |
| ended without a failure | `False` `Exited` | with `systemd` and `restart: always`, as someone stopped it |
| failed | `False` `Failed` | with `systemd`, unless `restart: never` |
| about to be started | `False` `Restarting` or `Starting` | no |

launchd itself starts again what `restart` keeps running, as long as it
knows the service.

Of a Service with `suspend: true` it never asks for a Run. It writes `Ready` `False`
`Suspended`, or `RunningWhileSuspended` when the program runs all the same, as someone
started it outside up1x; it does not stop it.

It writes nothing and asks for nothing while the Service is being
deleted or pruned (`metadata.deletionTimestamp` or
`status.deletionRequested`), while `Ready` is `False` `RefsNotReady` or
`RenderFailed`, as its spec waits for what it reads or does not render,
while its generation is past `status.convergedGeneration`, and while `Ready` is `False`
`ConvergeFailed`: the next apply tries again. A program stopped
outside up1x is seen at the next reconcile, within a minute.

Of a Service with `metadata.ownership: observed` it only writes the status,
whatever its converge, and never asks for a Run. One that no `apply` ran
before is read only with `docker`, as the container of its name.

With `docker` it also writes the outputs of the container that is there, so
`container` follows one created again. While there is none, a `managed`
Service keeps its outputs and an `observed` one has none. So does a `managed`
one while a container without a mark, made outside up1x, has its name.

#### Failures

Besides those of [marks](#marks), a Run fails with these reasons:

| Case | Code | Reason |
| --- | --- | --- |
| a bind leaves the workspace, cannot be read, or its path cannot be an argument of docker | -32016 | `InvalidBind` |
| the folder of `build.context` did not reach the plugin | -32603 | `NoBuildContext` |
| the plugin was not given the workspace, where a `process` runs | -32603 | `NoWorkspace` |
| the Run holds no lease, so it has no mark for what it makes | -32603 | `NoFencingScope` |
| a command of the service manager that ran as root failed | -32603 | `ExitCode` |
| launchd did not let go of the service in time | -32603 | `UnloadTimeout` |

### Marks

A network, volume or container of the name of an object that carries the
mark of another Store fails `apply` and `remove` with `-32018`
`ScopeConflict`; one without a mark, made outside up1x, fails them, and
`adopt`, with `-32018` `NotCreatedByUp1x`; a network or volume created
for another object fails them with `-32018` `OtherObject`, so two objects
whose `name` is the same never share one. Docker cannot change the labels
of a network, volume or container, so `adopt` of a Network or a Service
creates it again with the mark of this Store, after `CheckAdopt`. As the
name of a container holds the Store, `adopt` of a Service looks for the one of the
Store of `--from-scope`, and for one that a failed `apply` there left as
`<host>_up1x_next`. Without `--from-scope`, when this Store has none, it takes one
named as the object alone, or else that of the one other Store that has one of the
object, as the label `dev.up1x.object` tells; several fail with `-32018`
`SeveralScopes`. It runs that one again under its own name, with its anonymous
volumes, also when an `apply` of this Store ran a container there meanwhile, which is
removed without its volumes. `apply` and `remove` look at their own name alone. A Volume has no adopt, as creating it again would lose its data: refer to
it with `ownership: observed`.

A unit of systemd carries the mark as `X-Up1x-Scope`, a file of launchd as
the key `Up1xScope`. A file with the mark of another Store, or with none, at
the path of a Service fails as a container does. As its name holds the
Store, two Stores each run a Service of the same name side by side; `adopt`
looks for the units of the object's name under any `<scope8>`, removes the
one of another Store, or of that of `--from-scope`, and runs that of this
Store. Several fail with `-32018` `SeveralScopes`. A process carries no
mark, and its adopt does nothing.