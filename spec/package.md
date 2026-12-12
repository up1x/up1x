# Packages

A Project lists the Packages it uses under `packages`, one source per
item. A Package brings kinds, a plugin, policy proposals and built-in
objects; its manifest is described in [`kinds.md`](kinds.md).

## Sources

| Form | Example | Source |
| --- | --- | --- |
| `./<path>` or `../<path>` | `./plugins/exec` | A local Package: a folder near the workspace |
| `<name>@<requirement>` | `runtime@^0.1.0-alpha.1` | An official Package |
| `<host>/<path>@<version>` | `github.com/acme/webapp@^1.2` | A Package in a git repository; `//<folder>` before the `@` names a folder in it |
| `git+<url>@<ref>` | `git+https://gitlab.com/x/y.git@main` | A Package in a git repository at a URL |

Only local Packages are supported yet. The other sources are rejected.

A local item is a path relative to the workspace folder, written in clean
form: it starts with `./` or `../` (or is `.` or `..`), and has no `//`,
no `.` or `..` after its leading `../` parts, and no trailing `/`. It has
no `@`, because a local Package declares its own version. An item listed
twice, or two items that lead to the same folder, are an error.

## Local Packages

The folder of a local Package must be inside the git repository that
holds the workspace, the folder `git rev-parse --show-toplevel` gives, or
inside the workspace itself when the workspace is in no git repository or
git is not installed. A path that leads out, through `..` or through a
symbolic link, is an error. Git runs without the `GIT_*` variables of the
environment, and a top that does not hold the workspace or has no `.git`
entry is not trusted: the workspace folder is used instead.

The folder holds exactly one `up1x-package.yaml` or `up1x-package.yml`,
with one document: the short form of a Package or a manifest of kind
`Package`. In the short form, `package.name` is the name of the Package,
the other fields of `package` (`version`, `description`, `license`,
`repository`) and the other root keys (`plugin`, `dependencies`, `tools`,
`definitions`, `policies`, `assets`, `objects`) are its spec:

```yaml
package: { name: exec, version: 0.1.0-alpha.1 }
plugin: { type: exec, entry: bin/up1x-exec, protocol: "1" }
definitions: ["defs/*.yaml"]
```

Every path a Package names is relative to its folder and stays inside it.
A pattern or an `entry` with `..` or a leading `/`, and a symbolic link
that leads out of the folder, are errors.

- `definitions`, `policies`, `assets` and the `path` of each item of
  `objects` are doublestar patterns: `*` matches within one folder and
  `**` matches any number of folders. The walk does not enter symbolic
  links to folders. Each pattern must match at least one file, and a file
  of built-in objects belongs to one item of `objects`.
- The files that `definitions` match hold Definition manifests only, and
  the files that `policies` match hold Policy manifests only, each with
  `decision` `deny` or `require`. The files that `objects` match hold
  manifests. A file holds one or more YAML documents, and a Package
  declares each object once.
- `plugin.entry` is a regular file with an execute permission bit set.
  up1x runs it as it is and never builds a local Package.

## Content digest

The content of a Package is its `up1x-package.yaml` (or `.yml`), the
files its patterns match and its `plugin.entry`. Other files in its folder,
such as a README or the source code of its plugin, do not count.

The digest of the content is `sha256:` followed by the lowercase hex
SHA-256 of the canonical JSON ([RFC 8785](https://www.rfc-editor.org/rfc/rfc8785))
of an array with one object per file of the content, sorted by path in
byte order:

```json
[{"path": "bin/up1x-exec", "sha256": "<hex>"}, {"path": "defs/service.yaml", "sha256": "<hex>"}]
```

- `path` is relative to the folder of the Package, with `/` between
  folders.
- `sha256` is the lowercase hex SHA-256 of the bytes of the file. For a
  symbolic link it is that of the file the link leads to.
