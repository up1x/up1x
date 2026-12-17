# runtime

The Package `runtime`: the kinds `Network`, `Volume` and `Service` in the
group `runtime.up1x.dev`, run in Docker 25 or later through the `docker`
program.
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
- The plugin reads each container and writes the condition `Ready`; a
  container that is gone, or stopped though its restart policy would run
  it again, is run again.
