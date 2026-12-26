# runtime

The Package `runtime`: the kinds `Network`, `Volume` and `Service` in the
group `runtime.up1x.dev`. Networks and Volumes are those of Docker 25 or
later, through the `docker` program. A Service runs in Docker, under
launchd or systemd, or as a process of the plugin.
The fields, the actions and their traits are in
[`spec/plugins.md`](../../spec/plugins.md#the-package-runtime).

```yaml
packages: [runtime@^0.1.0-alpha.1]
networks:
  shop: {}
volumes:
  db-data: {}
services:
  db:
    backend: docker
    image: mariadb:11
    env: { MARIADB_RANDOM_ROOT_PASSWORD: "1" }
    networks: [network/shop]
    volumes: [{ volume: volume/db-data, path: /var/lib/mysql }]
```

A daemon of the machine or the user is handed to its service manager, which
keeps it running without up1x:

```yaml
services:
  web:
    backend: systemd          # launchd on macOS
    command: [caddy, run, --config, "{config}"]
    config: { file: ./Caddyfile }
    restart: always
  nginx:
    backend: launchd
    scope: system             # as root, so it asks for approval
    command: [/opt/homebrew/bin/nginx, -g, "daemon off;", -c, "{config}"]
    config: { file: ./nginx.conf, path: /etc/up1x/nginx.conf }
    restart: always
  dev:
    backend: process          # for development: ends with the kernel
    command: [npm, run, dev]
```

- `launchd` and `systemd` services of the user live in
  `~/Library/LaunchAgents` and `~/.config/systemd/user`. Run `loginctl
  enable-linger` to keep those of systemd running after a logout.
- A `process` runs only while the kernel does, which stops when idle. It
  comes back when the kernel starts. Use a service manager, or `up1x
  kernel install-service`, for anything else.
- `suspend: true` stops the program of a Service until it is taken away
  again, and keeps its container or service, volumes and networks. It
  stays stopped when the kernel, Docker or the machine starts again.
- `env` is written where others can read it. With `docker` and `process`, what is secret
  goes in `secrets: { DB_PASSWORD: { secret: db, key: value } }`, whose values
  `up1x secret set db` writes. `docker inspect` shows them, and nothing hides them in what
  the program writes. After another value, `up1x run service/<name>` runs the program
  again.
- A Service that an agent wrote waits for your approval before its program runs outside a
  container, or in one that can write to a folder of the workspace
  ([`runs.md`](../../spec/runs.md#programs-from-an-agent)).
- `make test-systemd` at the top of the repository tests systemd in a
  container; the tests of launchd make one LaunchAgent of their own and
  remove it.

In Docker:

- Networks and Volumes converge before the Services that refer to them,
  and are removed after them.
- Removing a Service never removes a volume. Removing a Volume is
  irreversible, so up1x asks before it runs.
- A volume made outside up1x is written with `metadata.ownership:
  observed`; up1x mounts it and never removes it.
- What the plugin creates carries the label `dev.up1x.scope`; it never
  changes a network, volume or container of another Store, or one made
  outside up1x.
- A container run again keeps the anonymous volumes of the one before.
- The plugin reads what runs each Service and writes the condition
  `Ready`; a program that is gone, or stopped though its restart policy
  would run it again, is run again.
