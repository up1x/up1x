# The Package runtime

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
networks:
  shop: {}
volumes:
  db-data: {}
  legacy: { name: compose_legacy, metadata: { annotations: { up1x.dev/ownership: observed } } }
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

## Network and Volume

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
  with the annotation `up1x.dev/ownership: observed` and `name`: a Service
  can mount it, and a prune only forgets it. A Network works the same way.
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

## Service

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
[Running a program as root](../plugins.md#running-a-program-as-root).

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
([`runs.md`](../runs.md#programs-from-an-agent)). `apply` with `suspend: true` runs nothing,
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

### launchd and systemd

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
  root](../plugins.md#running-a-program-as-root).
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

### process

The program runs in the process group of the plugin and never leaves it, so
it ends when the kernel does, which it never keeps alive
([Processes](../plugins.md#processes)). It starts in the workspace, with the environment
of the plugin, then `env` and [`secrets`](#secrets-in-the-environment), and on Linux with `no_new_privs`. `command`,
`env`, `config`, `restart` and `suspend` are as above; the plugin starts it again 1s
after it ended, doubled each time up to 1m. Its output goes to the file that
the output `log` names.

When the kernel starts, whatever started it, the reconcile finds no process,
writes `Ready` `False` `KernelRestarted` and asks for a Run of `apply`.
`remove`, and an `apply` of a changed spec, send SIGTERM to the program, and
SIGKILL 5s later; what it started itself goes on until the plugin ends, so a
shell should `exec` the program.

### Secrets in the environment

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

### Suspend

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

### Reconcile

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

Of a Service with the annotation `up1x.dev/ownership: observed` it only writes the status,
whatever its converge, and never asks for a Run. One that no `apply` ran
before is read only with `docker`, as the container of its name.

With `docker` it also writes the outputs of the container that is there, so
`container` follows one created again. While there is none, a `managed`
Service keeps its outputs and an `observed` one has none. So does a `managed`
one while a container without a mark, made outside up1x, has its name.

### Failures

Besides those of [marks](#marks), a Run fails with these reasons:

| Case | Code | Reason |
| --- | --- | --- |
| a bind leaves the workspace, cannot be read, or its path cannot be an argument of docker | -32016 | `InvalidBind` |
| the folder of `build.context` did not reach the plugin | -32603 | `NoBuildContext` |
| the plugin was not given the workspace, where a `process` runs | -32603 | `NoWorkspace` |
| the Run holds no lease, so it has no mark for what it makes | -32603 | `NoFencingScope` |
| a command of the service manager that ran as root failed | -32603 | `ExitCode` |
| launchd did not let go of the service in time | -32603 | `UnloadTimeout` |

## Marks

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
`<host>_up1x_next`. Without `--from-scope`, when this Store has none, it takes
that of the one other Store that has one of the object, as the label `dev.up1x.object` tells; several fail with `-32018`
`SeveralScopes`. It runs that one again under its own name, with its anonymous
volumes, also when an `apply` of this Store ran a container there meanwhile, which is
removed without its volumes. `apply` and `remove` look at their own name alone. A Volume has no adopt, as creating it again would lose its data: refer to
it with the annotation `up1x.dev/ownership: observed`.

A unit of systemd carries the mark as `X-Up1x-Scope`, a file of launchd as
the key `Up1xScope`. A file with the mark of another Store, or with none, at
the path of a Service fails as a container does. As its name holds the
Store, two Stores each run a Service of the same name side by side; `adopt`
looks for the units of the object's name under any `<scope8>`, removes the
one of another Store, or of that of `--from-scope`, and runs that of this
Store. Several fail with `-32018` `SeveralScopes`. A process carries no
mark, and its adopt does nothing.
