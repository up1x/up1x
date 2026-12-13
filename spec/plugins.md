# Plugins

How the kernel starts the program of a plugin, keeps its instances, and
records them. The messages they exchange are in [`protocol/`](protocol/).

## Starting a program

The kernel starts each plugin program as a local process in its own
process group, whose id is the PID of the program. The program starts
through a hidden command of the `up1x` program itself, which:

- sets the core dump limit to 0, since a plugin may hold secrets in
  memory;
- on Linux, sets `no_new_privs` unless the plugin has the permission
  `privileged`;
- then replaces itself with the program, which keeps its PID, start time
  and process group.

The working folder of the program is the folder of its `plugin.entry`.

### Environment

A plugin without the permission `host-env` gets only:

| Variable | Value |
| --- | --- |
| `PATH` | `/usr/bin:/bin:/usr/sbin:/sbin` |
| `HOME` | `home` in a folder of state the kernel keeps for the plugin |
| `TMPDIR` | `tmp` in that folder |
| `LANG` | the `LANG` the kernel recorded, or `C.UTF-8` |

A plugin with `host-env` gets, in addition, the variables that `env.allow`
of the user's configuration names, then `HOME` and `USER` of the user and
the `PATH` of the user's login shell, as the kernel recorded them when it
started. The names of these variables, not their values, are recorded in
each Run the plugin serves (`status.forwardedEnv`, see
[`runs.md`](runs.md)).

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

| What | When |
| --- | --- |
| The roles in `initialize` go beyond those of the Package manifest | The instance is killed: a fault |
| No call and no Run held the instance for 5m | `shutdown` |
| The instance did not exit 10s after `shutdown` | Its process group is killed |
| Health check | `$/health` every 30s, each bounded by 30s |
| 3 health checks failed in a row | The instance is killed: a fault |
| The program exits without `shutdown` | A fault |
| The Package is upgraded | New calls start a new instance; the old one gets `shutdown` once nothing holds it |
| The kernel stops | Every instance gets `shutdown` |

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

- `Installed` is `True` once the Package is installed.
- `Ready` is `True` with the reason `Started` once an instance passed the
  handshake, and `False` with the reason `Stopped` after a fault, its
  message saying why.
- `restartCount` counts faults, including a handshake the kernel refused.
- `lastError` is why the last fault happened.
- `protocolVersion`, `grantedPermissions` and `roles` are those of the
  last instance that passed the handshake.
