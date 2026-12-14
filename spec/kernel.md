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
`XDG_STATE_HOME`, `XDG_RUNTIME_DIR`, and the variables `env.allow` in the
user's configuration names ([`trust.md`](trust.md)). The kernel then
records, for plugins with the `host-env` permission
([`plugins.md`](plugins.md)), the `PATH` of the user's login shell:
`$SHELL -l -c 'printf %s "$PATH"'`, within 5s, keeping only the text after
the last line end. When that fails, its own `PATH` stands in, and the
kernel says so in its status.

The kernel refuses to run as root.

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
