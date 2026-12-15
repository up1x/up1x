# The local kernel

In local mode each workspace of a user has one kernel process, `up1x
kernel`. Only the kernel opens the store of the workspace
([`store.md`](store.md)); every command is a client that reaches it
through a unix socket.

## Files

The kernel keeps these files in the store folder
([`workspace.md`](workspace.md)), never in the workspace:

| File | Holds |
| --- | --- |
| `kernel.lock` | An exclusive `flock` that the kernel holds while it runs, so a store never has two kernels. |
| `kernel.json` | The discovery file: `socket` (the path of the socket), `pid` and `version` of the kernel. Written once the kernel listens, removed when it stops. |
| `kernel.log` | What a kernel started by a client writes. |
| `plugins/` | The state folders of the plugin instances. |

A kernel that cannot take the lock exits at once, without opening the
store: another kernel holds it.

## The socket

The socket is `<hash>.sock`, where `<hash>` is the first 16 hex digits of
the SHA-256 of the workspace id, in the first of these folders whose
socket path fits the system (103 bytes on macOS, 107 on Linux):

1. `up1x` under `$XDG_RUNTIME_DIR`;
2. `up1x-<uid>` under `$TMPDIR`;
3. `/tmp/up1x-<uid>`.

A variable that is not an absolute path is ignored. The folder is created
with mode `0700`; a folder that is a symbolic link, belongs to another
user, or is open to other users, is refused. The path of the workspace
plays no part in the path of the socket.

## Starting

A client finds the kernel through the store: it reads `store-path`, then
`kernel.json` in the store folder, whatever its own environment says. When
no kernel answers there, it starts `up1x kernel -C <workspace> -f
<entry>` in a session of its own, detached from the client, and waits for
it, at most 30s.

The environment of a kernel a client starts holds only `HOME`, `USER`,
`LOGNAME`, `SHELL`, `LANG`, `PATH`, `TMPDIR`, `XDG_CONFIG_HOME`,
`XDG_STATE_HOME`, `XDG_RUNTIME_DIR`, `UP1X_ALLOW_ROOT`, and the variables
`env.allow` in the user's configuration names ([`trust.md`](trust.md)). The kernel then
records, for plugins with the `host-env` permission
([`plugins.md`](plugins.md)), the `PATH` of the user's login shell:
`$SHELL -l -c 'printf %s "$PATH"'`, within 5s, keeping only the text after
the last line end. When that fails, its own `PATH` stands in, and the
kernel says so in its status.

## Root

The kernel refuses to run as root, and so does every command but `up1x
kernel` before it looks for the workspace, with the message `the kernel
does not run as root: run up1x without sudo; actions that need root ask
for it themselves`.

Only the user may let it, for a container or CI that has only root:
`UP1X_ALLOW_ROOT=1` in the environment of the command (no other value
counts), or `allowRoot: true` in the user's configuration
([`config.schema.json`](config.schema.json)). Nothing in a workspace
counts, and no plugin ever gets `UP1X_ALLOW_ROOT`, even when `env.allow`
names it. A workspace whose entry file belongs to another user is still
refused ([`workspace.md`](workspace.md)), so `sudo up1x` in the workspace
of a user fails either way.

A kernel that runs as root:

- takes root as the owner;
- runs actions with `privilege: root` without sudo, and asks for no
  password at `local` and `host/local` ([`runs.md`](runs.md#privilege)),
  yet they still need the approval that `privilege: root` asks for; their
  programs get the `HOME`, `USER` and `PATH` of root, as sudo would set
  them, never those of the user;
- runs every plugin as the user `runAs` of the configuration, `nobody`
  by default, by name or numeric id, except the instance of a plugin with
  the permission `privileged` that serves Runs with `privilege: root`
  ([`plugins.md`](plugins.md#instances)), which keeps root. The programs
  of actions with `privilege: user` run as `runAs` with it;
- logs a warning when it starts, and `up1x doctor` warns of it and names
  `runAs`.

`runAs` cannot be used when it names no user, names root or a user whose
primary group is root, or when the program of the plugin, its `HOME` or
`TMPDIR`, or a folder above them, is closed to it by its mode. Nothing then
starts, and a Run that needs the plugin fails with `PrivilegeDropFailed`.
A kernel that runs as root does not start when someone other than root may
change the `up1x` program itself, as it checks a plugin program
([`plugins.md`](plugins.md#starting-a-program)): every plugin program
starts through it, as root, before it drops root. The message names the
first file or folder that someone else may change, and why, such as a
`/usr/local` that its group `staff` may write, as on some Debian systems,
and says to install up1x in a folder that root owns and that only root
may change, with every folder above it, such as `/usr/bin` or
`/opt/up1x/bin`. Nothing in the store is touched.
A kernel that runs as root also starts only plugin programs that only root
may change ([`plugins.md`](plugins.md#starting-a-program)), and keeps the
instance that keeps root in a folder of state under its store, which it
and every folder above it must be one that only root may change. A store
in the home of a user, as when `sudo` keeps the `HOME` of the user (as
`sudo -E` does, and sudo on macOS may), or `XDG_STATE_HOME` or
`.up1x/store-path` leads there, so starts no instance that keeps root: a
Run with privilege root of a plugin with `privileged` fails with
`PluginNotStarted`, whose message names the folder and says to run the
kernel with the `HOME` of root (`sudo -H`), without the `XDG_STATE_HOME`
of a user and with no `.up1x/store-path` into a folder of a user.

## What is installed

Every stored apply of the workspace records, in the meta of the store,
the digest of the `up1x.lock` it gives ([`lock.md`](lock.md)). A kernel
that starts loads the workspace files as an apply does, trust check
included, without writing anything, and uses the catalog, Policies and
plugins they give only when the digest of their lock is the recorded
one. The Project is the Project object in the store.

When the digests differ, the files fail to load, the workspace is not
trusted, or nothing was ever applied, the kernel runs with nothing
installed. Its status says why, and Runs that need judging or invoking
wait with the condition `WorkspaceNotLoaded` ([`runs.md`](runs.md)).
The next apply installs what it gives.

## Methods

Besides the API, a kernel answers on its socket:

| Method | Result |
| --- | --- |
| `kernel/status` | `version`, `pid`, `workspace` (the real path of the workspace), `notLoaded` (why nothing is installed, when nothing is), `loginShell` (false when the `PATH` of the login shell could not be read), `shortSecrets` (the values of Secrets shorter than 6 characters, as `<secret>/<key>`, prefixed with `<namespace>/` outside the default namespace; never a value) |
| `kernel/shutdown` | `{}`. The kernel stops once no Run is Running. |

A client of another version than the kernel calls `kernel/shutdown`,
waits until the lock is free, and starts a kernel of its own version.
`up1x kernel restart` does the same for a kernel of any version, which
reads its environment again.

## Stopping

A kernel stops on its own after 10 minutes with no client connected and
no Run that keeps it alive: a Run Pending, Running or Unknown, or one
being invoked. A Run that waits only for a person, such as one
AwaitingInput or one Pending while nothing is installed, does not keep
it alive. When it stops, it stops every plugin instance and removes
`kernel.json` and the socket.
