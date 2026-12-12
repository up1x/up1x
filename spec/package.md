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
environment, and a top other than the closest folder at or above the
workspace with a `.git` entry, as a `core.worktree` setting can make it,
is not trusted: the workspace folder is used instead.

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
A pattern or an `entry` with `..` or a leading `/` is an error, and so is
a file of the Package, one that a pattern matches or its `entry`, that is
a symbolic link leading out of the folder. Other files in the folder are
never read.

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

## Installing

Before any of them is used, the Packages of a workspace are checked
against each other and against its Project. Every problem is reported at
its line and column, all at once.

- **Names and groups.** A workspace uses one Package of each name. A
  group belongs to one Package, and a kind is declared once in it. The
  group `up1x.dev` belongs to the kernel. Groups that end in `.up1x.dev`
  are reserved for the official Packages; a local Package under one of
  the official sources of the user configuration may use them, and every
  command then warns of the development mode.
- **Definitions.** `group` is a DNS-1123 subdomain, `names.kind` is
  PascalCase, and `names.plural`, `names.singular` and each of
  `names.shortNames` are DNS-1123 labels. The name of a Definition is
  `<names.plural>.<group>`. Its one version is `v<N>`, `v<N>alpha<M>` or
  `v<N>beta<M>`.
- **Owners.** A Definition that is not abstract has exactly one of
  `owner.plugin`, `owner.compose` and `owner.data`. `owner.plugin` is the
  name of the Package that brings the Definition, and that Package has a
  `plugin`. A data Definition has no `actions`, `lifecycle`, `compose`,
  `events`, `defaultAction` or status schema.
- **Interfaces.** An abstract Definition holds only `group`, `names`,
  `versions` and `actions`, its version is a major version such as `v1`,
  and each of its actions holds only `name`, `description`, `inputs`,
  `outputs` and `traits`.
- **Actions.** Action names are DNS-1123 labels, unique in their kind.
  `defaultAction` and each action of `lifecycle` name an action of the
  kind. A compensable action names in `compensate` an action of the kind
  that is not irreversible.
- **Schemas.** Every schema of a Definition compiles under the rules of
  [`schema.md`](schema.md): the spec and status schemas of its version,
  the `inputs` and `outputs` of its actions and the schema of its events.
  The spec schema declares no top-level property `metadata`.
- **Plugins.** `plugin.roles.kinds` and `plugin.roles.controllers` name
  only kinds that the plugin owns, as `Kind` when no other kind the plugin
  owns has that Kind, or as `<group>/<Kind>`. A plugin that owns a kind
  with actions has `roles.actions: true`. A plugin that owns an action
  that can run as root, by its base traits, where an unwritten privilege
  counts as root, or by the `set` of any of its `traitsWhen`, holds the
  permission `privileged`.
- **Shorthand keys.** The keys of the short form of a workspace and of a
  manifest are never shorthand keys. A key that several kinds claim
  stands for none of them, with a warning; their objects are written as
  manifests.
- **Dependencies.** Each item of `dependencies`, written
  `<package>@<requirement>`, is met by a Package that the Project lists
  under `packages`, whose version matches the requirement. Dependencies
  are never fetched on their own.
- **Built-in objects** are of the kinds of the Package itself or of the
  Packages it depends on, in their installed version, never of a kernel
  kind or an Interface.
- **Traits of the root files** name a kind, as `Kind` or
  `<group>/<Kind>`, and one of its actions, and only make the action
  heavier: write over read over none, irreversible over compensable over
  reversible, root over user, false over true for `idempotent` and
  `dryRun`. They may add `agentic: true` and never set `agentic: false`
  for an action that says it is agentic.

Not supported yet: `tools`, orchestrating actions (`orchestrates: true`),
and the formats `up1x-file` and `up1x-dir`.
