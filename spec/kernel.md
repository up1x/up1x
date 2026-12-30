# The local kernel

In local mode each workspace of a user has one kernel process, `up1x
kernel`. Only the kernel opens the store of the workspace
([`store.md`](store.md)); every command is a client that reaches it
through a unix socket. `up1x serve` runs the same kernel for many users
([`server.md`](server.md)).

## Files

The kernel keeps these files in the store folder
([`workspace.md`](workspace.md)), never in the workspace:

| File | Holds |
| --- | --- |
| `kernel.lock` | An exclusive `flock` that the kernel holds while it runs, so a store never has two kernels. |
| `kernel.json` | The discovery file: `socket` (the path of the socket), `pid` and `version` of the kernel, and of a server `server` and `address`. Written once the kernel listens, removed when it stops. |
| `kernel.log` | What a kernel started by a client writes. One of more than 10 MiB is moved to `kernel.log.1`, in place of the one there, as the next kernel is started. |
| `plugins/` | The state folders of the plugin instances. |
| `service-env.json` | The values of the variables that `env.allow` names, for the kernel service ([below](#the-kernel-service)), mode `0600`. |

A kernel that cannot take the lock exits at once, without opening the
store: another kernel holds it. A kernel service first tries again for up
to 2 seconds, as a client waiting for it takes the lock for a moment.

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
`LOGNAME`, `SHELL`, `LANG`, `PATH`, `TMPDIR`, `UP1X_HOME`,
`XDG_RUNTIME_DIR`, `UP1X_ALLOW_ROOT`, the variables `env.allow` in the
user's configuration names ([`trust.md`](trust.md)), and `XDG_CONFIG_HOME`,
`XDG_STATE_HOME` and `XDG_CACHE_HOME`, which only the login shell and git
read. The kernel then
records, for plugins with the `host-env` permission
([`plugins.md`](plugins.md)), the `PATH` of the user's login shell:
`$SHELL -l -c 'printf %s "$PATH"'`, within 5s, keeping only the text after
the last line end. When that fails, its own `PATH` stands in, and the
kernel says so in its status.

When a kernel service is installed for the workspace ([below](#the-kernel-service)),
a client never starts the kernel itself, as two ways of starting it would
race for the store. Until a kernel answers, at most 30s, it asks the
service manager to start the service whenever no kernel holds the store,
at most once a second; a kernel that holds the store but does not answer
yet is starting, as at login. A kernel service of another version is
replaced once: the client asks it to stop, waits until its process is
gone, and asks the manager to start it again. When the kernel that then
runs is still of another version, the client fails, saying to run `up1x
kernel install-service` again. Its errors name the log of the service:
`kernel.log` on macOS, `journalctl --user -u <unit>` on Linux.

## The kernel service

`up1x kernel install-service` installs a user service that runs the
kernel of the workspace, so that its Sources and Triggers run whether or
not a client is connected. It is named `up1x-kernel-<hash>`, with the
`<hash>` of the socket. It is never a LaunchDaemon or a unit of the
system.

| System | Service | File |
| --- | --- | --- |
| macOS | a LaunchAgent in the `gui/<uid>` domain | `~/Library/LaunchAgents/up1x-kernel-<hash>.plist` |
| Linux | a unit of `systemd --user`, enabled under `default.target` | `~/.config/systemd/user/up1x-kernel-<hash>.service` |

The service runs `<up1x> kernel --service -C <workspace> -f <entry>`. Its
file names no working folder, as a service manager tries again and again to
start a program in a folder that is gone; the kernel itself goes to the folder of the
workspace. `<up1x>` is the path the user called the program
by, a link included, so that an upgrade that moves the link is followed;
any other path that is not the running program gives way to the program.
The service file holds the base variables a client would start the kernel
with ([Starting](#starting)), taken from the command that installs it,
but no variable that `env.allow` names: any program of the user may read
the file, and such variables often hold tokens. Their values go to
`service-env.json` in the store folder, mode `0600`, and the kernel
service reads them from there when it starts, for the plugins with the
`host-env` permission; the leave to run as root is never kept. Install
prints the names it kept, never their values. Both the file and the
values stay as they are until the service is installed again.

The service is started at login, and again only when the kernel fails: a
kernel that stops cleanly was asked to. One whose program was replaced fails
for this ([below](#a-program-that-was-replaced)). A kernel service whose
workspace folder, or the entry file in it, is not there when it starts logs one
line and stops cleanly too, and so does one whose folder goes while it runs, once
no Run is Running: the folder may be on a disk that is not mounted. Once it is
back, the next command there has the manager start the service. On macOS what the kernel writes
goes to `kernel.log`; on Linux to the journal. A kernel service that
still finds the store held after 2 seconds fails, so that the manager
starts it again.

A kernel run with `--service` never stops for being idle
([Stopping](#stopping)), lest the manager start it again and again, and
says so in its status (`service`). It still stops when asked to:
`kernel/shutdown`, a client of another version, or `up1x kernel
restart`, after which the client asks the manager to start it again.

Installing first stops a kernel that is not the kernel service, such as
one a client started, and the kernel service when the kept values
changed, waiting each time until its process is gone. Then it writes the
service file only when it differs. A file that differs is written after
the kernel that runs is stopped, and then loaded and started:
`launchctl bootout`, waiting until `launchctl print` no longer finds the
job, then `launchctl bootstrap`; `systemctl --user daemon-reload`,
`enable`, `reset-failed` and `restart`. When the manager fails to load
it, the file is removed again. A file that is as it was is only started
when it does not run: `launchctl kickstart`, or `launchctl bootstrap`
when it is not loaded; `systemctl --user reset-failed`, so that a unit
that failed too often in a row starts again, then `start`. Install waits
for the kernel service to answer. On Linux it warns when linger is off
for the user (`loginctl show-user <uid> --property=Linger`): systemd then
runs the service only while the user is logged in, until `loginctl
enable-linger`.

`up1x kernel install-service --uninstall` stops the service (`launchctl
bootout`; `systemctl --user disable --now`), removes its file and
`service-env.json` even when the manager fails to stop it, then says why,
and asks any kernel that still runs to stop, waiting until it has. It does the
same for the service of every other store whose summary
([`workspace.md`](workspace.md#summaries-and-stores-left-behind)) names the same folder, as
when the workspace there was deleted and made anew. When the folder of `-C` is gone or
has no workspace, it finds the stores by those summaries alone; in a folder below a
workspace it goes on to that workspace when none of these stores has a service. It names each service
that it removes, and leaves the stores.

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
`sudo -E` does, and sudo on macOS may), or `UP1X_HOME` or
`.up1x/store-path` leads there, so starts no instance that keeps root: a
Run with privilege root of a plugin with `privileged` fails with
`PluginNotStarted`, whose message names the folder and says to run the
kernel with the `HOME` of root (`sudo -H`), without the `UP1X_HOME`
of a user and with no `.up1x/store-path` into a folder of a user.

## What is installed

Every stored apply of the workspace records, in the meta of the store,
the digest of what it installed and the entry file it read. The digest covers
every Package but those of up1x, also the local ones that `up1x.lock` leaves
out, by its name, its source and the digest of its content, and the Policies
with what of the Project they read. Beside it is which up1x installed it: its
version, that of the build, and the digest of its Packages. A kernel that starts loads the workspace files from that entry
file, whichever one it was started with, as an apply does, trust check
included, without writing anything unless up1x is [another one](#another-up1x). It uses the catalog, Policies and
plugins they give only when their digest is the recorded
one and their `traits` are those of the Project object in the store, which
is the Project it uses.

When either differs, the files fail to load, a Package from git is not
trusted, or nothing was ever applied, the kernel runs with nothing
installed. Its status says why, and Runs that need judging or invoking
wait with the condition `WorkspaceNotLoaded` ([`runs.md`](runs.md)).
The next apply installs what it gives. Before that, a call that needs what is
installed loads the files again first, so those that were fixed count at once.

### Another up1x

A kernel of another up1x than the one that installed what the store has installed, by
its version or by the digest of its Packages, checks first that the workspace fits it:
the kinds of the other Packages against those of up1x, as an install does, and every
stored object against its kind, as `up1x lock update` does. One that did not render
before either stays `RenderFailed`, and keeps nothing from going on.

- When all fits, it goes on without an apply. In one transaction it writes the Package,
  Definition and Plugin objects of up1x, renders every object, and records itself. It makes
  no Run: an object whose effective spec changed converges at the next apply. A Run that
  waits to be judged or for a lease goes on, unless what it is about changed, and so do
  orchestrators and Runs on a Composition that are under way. One that awaits an approval,
  or got one and has not started, becomes `Stale`, as with a new version of any Package:
  the approval was for the plugins of then, those of the children of a Composition
  included. So does one that would be invoked again after an attempt whose outcome was lost.
- When something does not fit, it has nothing installed and changes nothing, so that the
  up1x before goes on when it is installed again. Its status names each object and field,
  or the file and line, both versions, and the two ways out: correct the files and run
  `up1x apply`, or install the version before.
- When a plugin of up1x has permissions that it did not have, that is recorded in the
  audit log ([`store.md`](store.md#audit-log)). With the profile `serve` it counts as what
  does not fit, until an owner, and no agent, runs `up1x apply`.

### A program that was replaced

The file of up1x may be replaced while its kernel runs. A plugin of up1x answers
`initialize` with its version, which has to be that of the build of the kernel. When it is
not, that is no fault of the plugin: its program ends, and the kernel stops as when it is
asked to, once no Run is Running ([Stopping](#stopping)). This is found out before a Run is
judged and again before it is Running, so a Run that needs the plugin stays `Pending` and
the next kernel takes it up, as it does a Run on a Composition that waits for such a Run and
an orchestrator that would be invoked again. Any other Run that would be invoked again
becomes `Stale`. A kernel service and a server then exit with 7, a failure, so
that their manager starts the new program.

## Methods

Besides the API, a kernel answers on its socket:

| Method | Result |
| --- | --- |
| `kernel/status` | `version`, `pid`, `workspace` (the real path of the workspace), `service` (true for a kernel service), `server` (true for a server), `notLoaded` (why nothing is installed, when nothing is), `loginShell` (false when the `PATH` of the login shell could not be read), `shortSecrets` (the values of Secrets shorter than 6 characters, as `<secret>/<key>`, prefixed with `<namespace>/` outside the default namespace; never a value), `notReady` (the objects whose condition `Ready` is `False`, each with `object`, `reason` and `message`). With `{"reconciled": true}` it waits first, as [below](#after-a-start) |
| `kernel/toolProblems` | `problems`: the `tools` of the installed Packages that fail their check, each as `Package <name>: <message>` ([`package.md`](package.md#tools)). Only `up1x doctor` asks, as a check may run programs. |
| `kernel/shutdown` | `{}`. The kernel stops once no Run is Running ([Stopping](#stopping)). With `successor`, the version of the up1x whose kernel the caller wants next, a kernel service of another version then exits with 7, so that its manager starts the next one also when the caller waits no longer. |

A client of another version than the kernel calls `kernel/shutdown`,
waits until `kernel.json` is gone or is that of another kernel, and starts a
kernel of its own version when none runs. Another client may start one at the
same time: a client looks at the version of each kernel it finds, but takes the
one that it started whatever its version, as the `up1x` program may have been
upgraded since the client started. So does a command that waits for a Run when its
kernel goes away meanwhile: it goes on with whichever kernel runs then. `up1x kernel restart` does the same for a
kernel of any version, which reads its environment again. No client stops a
server that way.

## After a start

What a program did while no kernel ran, only its controller sees
([`plugins.md`](plugins.md)). So `api/get` and `api/list` of a kind that a
controller serves, or of a Composition with such a child, wait until the kernel
has reconciled every object of its controllers once since it loaded the
workspace. They wait 3 seconds from then at most, not for an object whose plugin
does not start, and then answer with what is stored. Any other call answers at
once.

## Stopping

A kernel, except a kernel service, stops on its own after 10 minutes with no client connected and
no Run that keeps it alive: a Run Pending, Running or Unknown, or one
being invoked. A Run that waits only for a person, such as one
AwaitingInput or one Pending while nothing is installed, does not keep
it alive.

A kernel that is to stop, on its own or as `kernel/shutdown` asks, first waits
until no Run is Running. An orchestrator with the condition `WaitingForChildren`
does not count, though its phase is Running: nothing of it is invoked
([`runs.md`](runs.md)). Nor does any Run while nothing is installed, as none can
go on before the next apply. Meanwhile:

- no other Run starts, and no orchestrator that waits is invoked again: the next
  kernel takes them up as they are. Only what a Run that is Running waits for, its
  child Runs and theirs, goes on;
- the calls of the API that ask for Runs are refused
  ([`api.md`](api.md#writes)), and a server answers webhooks with `503`
  ([`server.md`](server.md#webhooks)). The others are answered, so that a person
  can still see, approve or cancel what the kernel waits for. Once no Run is
  Running, an answer to an Input is refused too, as nothing would run its Run.

A signal, SIGINT or SIGTERM, stops a local kernel without waiting for its Runs:
the outcome of one that is being invoked is then unknown. It asks the kernel of a
server the same as `kernel/shutdown`, and another signal ends that server at once.

`up1x kernel stop` calls `kernel/shutdown` and waits, up to 30s, until the process of
the kernel is gone, and so its hold on the store. When a Run takes longer, the
command fails, and the kernel still stops once that ends. It refuses a kernel
service, which `up1x kernel install-service --uninstall` stops, and the kernel of
a server. The next command that needs a kernel starts one.

When it stops, a kernel ends its connections, stops every plugin instance
([`plugins.md`](plugins.md#instances)) and removes `kernel.json` and the socket.
