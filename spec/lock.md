# up1x.lock

`up1x.lock` sits at the root of a workspace, next to its entry file, and
is committed with it. It records the Packages that the workspace has
installed from outside, that is from git, so a machine that checks out the
workspace installs the same ones, and so a change to any of them is seen
before it is used. up1x writes the file; it is never edited by hand.

What is part of up1x goes with its version, and what is in the folder of the
workspace, its local Packages and its Policies, is there already, so neither is
in the file. A workspace without a Package from git has no `up1x.lock`: up1x
writes none, and removes the one that is there once its last Package is gone.

The file is YAML in the subset of [`yaml.md`](yaml.md), described by
[`lock.schema.json`](lock.schema.json):

```yaml
# up1x.lock is written by up1x. Do not edit it by hand.
schemaVersion: 1
packages:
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
    definitions:
      - name: webapps.webapp.example.com
        schema: sha256:<hex>
    proposals:
      - name: no-root
        digest: sha256:<hex>
```

- `schemaVersion` is the version of the format. A file with a version
  newer than the one an up1x reads is rejected with a message that asks
  for a newer up1x.
- `packages` are the installed Packages from git, sorted by name. `source` is the
  item of `packages` that names the Package, as written, `version` its
  version, and `digest` the digest of its content (see
  [`package.md`](package.md)).
- `commit` is the git commit of the Package. While the item
  stays as `source` says, up1x installs that commit and no newer one, until
  `up1x lock update` (see [`package.md`](package.md#versions)).
- `binaries` are the archives of the release of a Package from git that has
  a plugin, for every system, sorted by name. `digest` is the checksum that
  the release gave when the Package was locked or last updated, and the one
  its program must have from then on (see [`package.md`](package.md#plugins)).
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

A file that up1x 0.1.0-alpha.1 wrote is read too. It has besides `policies`, the
digest of the Policies, `interfaces`, those that the kernel brings, local Packages,
which have no `commit`, `officialSource`, and Packages that are part of up1x now.
None of them counts any more, and the next apply writes the file without them.

up1x writes the file the same way every time: the members in the order
above, lists sorted, two spaces of indentation, and the comment on the
first line. The same content always gives the same bytes, so a lock that
up1x reads and writes again is unchanged. The file is replaced as a
whole, never written in place.

The trust record of a workspace holds the digest of `up1x.lock`:
`sha256:` followed by the lowercase hex SHA-256 of the bytes of the file
(see [`trust.md`](trust.md)).
