# up1x.lock

`up1x.lock` sits at the root of a workspace, next to its entry file, and
is committed with it. It records what the workspace has installed, so a
machine that checks out the workspace installs the same thing, and so a
change to any Package is seen before it is used. up1x writes the file;
it is never edited by hand.

The file is YAML in the subset of [`yaml.md`](yaml.md), described by
[`lock.schema.json`](lock.schema.json):

```yaml
# up1x.lock is written by up1x. Do not edit it by hand.
schemaVersion: 1
policies: sha256:<hex>
interfaces:
  - name: connections.connection.up1x.dev
    schema: sha256:<hex>
  - name: notifiers.notify.up1x.dev
    schema: sha256:<hex>
  - name: secretsources.secretsource.up1x.dev
    schema: sha256:<hex>
  - name: statestores.statestore.up1x.dev
    schema: sha256:<hex>
packages:
  - name: exec
    source: ./plugins/exec
    version: 0.1.0-alpha.1
    digest: sha256:<hex>
    officialSource: true
    definitions:
      - name: tools.exec.example.com
        schema: sha256:<hex>
    proposals:
      - name: no-root
        digest: sha256:<hex>
  - name: webapp
    source: github.com/acme/webapp@^1.2
    version: 1.3.0
    commit: <40 hex>
    digest: sha256:<hex>
    binaries:
      - name: webapp_1.3.0_darwin_arm64.tar.gz
        digest: sha256:<hex>
      - name: webapp_1.3.0_linux_amd64.tar.gz
        digest: sha256:<hex>
```

- `schemaVersion` is the version of the format. A file with a version
  newer than the one an up1x reads is rejected with a message that asks
  for a newer up1x.
- `policies` is the digest of the Policies of the workspace: those the
  root files declare and the proposals they refer to, with what of the
  Project they read. Any change that might change a decision changes it.
  A server counts the profile that the files say, not the profile `serve`
  that it has, so it shares the lock with local kernels.
- `interfaces` are the Interfaces that the kernel brings to every
  Project ([`interfaces/`](interfaces/)), sorted by name. `schema` is
  `sha256:` followed by the lowercase hex SHA-256 of the canonical JSON of
  the `spec` of the Definition of the Interface, as written: its status
  schema and the inputs, outputs and traits of its actions. They come
  with up1x: a new up1x that changes one changes the lock, and `--locked`
  fails, but the install table asks no confirmation for it.
- `packages` are the installed Packages, sorted by name. `source` is the
  item of `packages` that names the Package, as written, `version` its
  version, and `digest` the digest of its content (see
  [`package.md`](package.md)).
- `commit` is the git commit of a Package that is not local. While the item
  stays as `source` says, up1x installs that commit and no newer one, until
  `up1x lock update` (see [`package.md`](package.md#versions)).
- `binaries` are the archives of the release of a Package from git that has
  a plugin, for every system, sorted by name. `digest` is the checksum that
  the release gave when the Package was locked or last updated, and the one
  its program must have from then on (see [`package.md`](package.md#plugins)).
- `officialSource: true` marks a Package that uses a group reserved for
  the official Packages of up1x, accepted because its folder is under an
  official source of the user configuration (`dev.officialSources`). On a
  machine whose user configuration does not cover that folder, the lock
  is rejected with a message that names `dev.officialSources`.
- `definitions` are the Definitions of a Package, sorted by name. `schema`
  is the digest of the schema of the version of a Definition: `sha256:`
  followed by the lowercase hex SHA-256 of the canonical JSON
  ([RFC 8785](https://www.rfc-editor.org/rfc/rfc8785)) of its `schema`,
  the object with `spec` and `status` as written, or `{}` when the
  Definition writes none.
- `proposals` are the policy proposals of a Package that the root files
  refer to (`package: <package>/<name>`), sorted by name. `digest` is
  `sha256:` followed by the lowercase hex SHA-256 of the canonical JSON of
  the proposal as written. A proposal that the root files do not refer
  to is not listed.

up1x writes the file the same way every time: the members in the order
above, lists sorted, two spaces of indentation, and the comment on the
first line. The same content always gives the same bytes, so a lock that
up1x reads and writes again is unchanged. The file is replaced as a
whole, never written in place.

The trust record of a workspace holds the digest of `up1x.lock`:
`sha256:` followed by the lowercase hex SHA-256 of the bytes of the file
(see [`trust.md`](trust.md)).
