# Packages

A Project lists the Packages it uses under `packages`, one source per
item. A Package brings kinds, a plugin, policy proposals and built-in
objects; its manifest is described in [`kinds.md`](kinds.md).

## Sources

| Form | Example | Source |
| --- | --- | --- |
| `./<path>` or `../<path>` | `./pkgs/webapp` | A local Package: a folder near the workspace |
| `<name>@<requirement>` | `acme@^1.2` | An official Package that is not part of up1x |
| `<host>/<path>@<requirement>` | `github.com/acme/webapp@^1.2` | A Package in the git repository `https://<host>/<path>`; `//<folder>` before the `@` names a folder in it. `@v1.2.3` is the tag of that version alone |
| `git+<url>@<ref>` | `git+https://gitlab.com/x/y.git@main` | A Package in a git repository at a URL, at a branch or tag |

A local item is a path relative to the workspace folder, written in clean
form: it starts with `./` or `../` (or is `.` or `..`), and has no `//`,
no `.` or `..` after its leading `../` parts, and no trailing `/`. It has
no `@`, because a local Package declares its own version. An item listed
twice, or two items that lead to the same folder, are an error.

## The Packages of up1x

The Packages `events`, `exec`, `flow`, `http` and `runtime` are part of the up1x
program and installed in every workspace, without an item in `packages`: one that
names one of them, such as `exec@^0.1`, is an error. Each has the version of up1x,
and nothing is fetched for it. Its plugin is a process like any other
([`plugins.md`](plugins.md)), which starts when it is first needed; `flow` has none, as the
kernel runs the steps of a Workflow. `up1x get
packages` shows them with the source `built-in`.

The program of the plugin is up1x itself, so its manifest has no `plugin.entry`.
The digest of the content covers, in place of a program, the version of up1x, and
for a build that is no release the commit too.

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
whose first document is the short form of a Package or a manifest of kind
`Package`. Each document after it is a Definition. In the short form,
`package.name` is the name of the Package, the other fields of `package`
(`version`, `description`, `license`, `repository`) and the other root keys
(`plugin`, `dependencies`, `tools`, `definitions`, `policies`, `assets`,
`objects`) are its spec:

```yaml
package: { name: webapp, version: 1.2.0 }
plugin: { type: exec, entry: bin/webapp, protocol: "1" }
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
- The Definitions of a Package are those in the Package file and those in the files that
  `definitions` match. When a pattern matches the Package file too, it is read once.
- The files that `definitions` match hold Definition manifests only, and
  the files that `policies` match hold Policy manifests only, each with
  `decision` `deny` or `require`. The files that `objects` match hold
  manifests. A file holds one or more YAML documents, and a Package
  declares each object once.
- `plugin.entry` is a regular file with an execute permission bit set.
  up1x runs it as it is and never builds a local Package.

### Definitions in the short form

In the files of a Package, from any source, a Definition may leave out what follows from
the rest of it:

| Left out | Stands for |
| --- | --- |
| `apiVersion` | `up1x.dev/v1alpha1` |
| `spec.group` | what follows the first `.` of `metadata.name` |
| `spec.versions` | `[{name: v1, schema: {spec: <spec.schema>}}]`, where `type: object` is added to a `spec.schema` without a `type`; without `spec.schema`, `[{name: v1}]` |
| `spec.owner` | `{compose: true}`, when there is `compose` or an action has `steps` or `finally` |
| `spec.defaultAction` | the action, when there is only one and `lifecycle` does not name it |

Each may be left out by itself. This kind has all of them:

```yaml
kind: Definition
metadata: { name: backups.backup.example.com }
spec:
  names: { kind: Backup, plural: backups }
  schema:
    required: [folder]
    properties: { folder: { type: string } }
  actions:
    - name: make
      steps: [{ target: host/local, action: exec, with: { args: [tar, -czf, "${self.dir}/all.tgz", "${self.spec.folder}"] } }]
```

It is the same as this one, which up1x stores, checks and takes the digest of its schema from:

```yaml
apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: backups.backup.example.com }
spec:
  group: backup.example.com
  names: { kind: Backup, plural: backups }
  owner: { compose: true }
  defaultAction: make
  versions:
    - name: v1
      schema:
        spec:
          type: object
          required: [folder]
          properties: { folder: { type: string } }
  actions:
    - name: make
      steps: [{ target: host/local, action: exec, with: { args: [tar, -czf, "${self.dir}/all.tgz", "${self.spec.folder}"] } }]
```

- `spec.schema` stands only in the files of a Package. With `spec.versions` it is an error.
  A version of another name, a status schema and columns are written in `spec.versions`.
- A kind of a plugin and one that holds data write their `owner`. An Interface gets neither
  an `owner` nor a `defaultAction`.
- A problem in what is written is reported at its line and column, whatever the form.
- `up1x expand` prints the Definitions of the local Packages in full
  ([`api.md`](api.md#expanding-the-files)).

## Packages from git

Every source that is not local is a git repository, which up1x reads with
the `git` on the PATH, and so with the credential helpers and the ssh
configuration of the user. `git` is needed for these Packages only, in a
version that speaks version 2 of its protocol.

- An official Package `<name>` is in `https://github.com/up1x/up1x`, in the
  folder `plugins/<name>`, and has that name. A Package from a repository of
  `github.com/up1x` may use the groups reserved for the official Packages.
- A URL is `https`, `ssh` or `file`. It holds no password, no `?` and no
  `#`. The path of a repository and a folder in one are made of letters,
  digits and `. _ ~ + - /`, without `.` or `..` parts.
- A Project lists one folder of one repository once: one version of a
  Package.

### Versions

The versions of a Package are the tags `v<version>` of its repository, or
`<folder>/v<version>` for a Package in a folder, each a full SemVer version.
Other tags are not versions of it: a tag `v2.0.0` says nothing of the
Package in the folder `packages/api`, whose tag is `packages/api/v2.0.0`.

A requirement, written the way Cargo writes one, resolves to the highest
version that it matches. A requirement without a pre-release never matches
a pre-release. `package.version` of the Package must be the version of its
tag.

A `<ref>` is the tag of that name, or else the branch. One that is not
`v<version>` may move, so each command that reads the workspace warns of it.

`up1x.lock` records the version and the commit ([`lock.md`](lock.md)), and
they stay as they are while the item is written the same: a newer tag or a
branch that moved changes nothing. An item that is new, or whose
requirement the recorded version does not match, is resolved again.
`up1x lock update` resolves the items again as if nothing were recorded
([`apply.md`](apply.md#updating-the-lock)).

When the cache does not hold the recorded commit, up1x fetches it and
checks that the repository still stands for it:

- The tag of a version must still be at that commit. A tag that moved is
  used where it is now, with a warning, and the new commit changes the
  lock, which needs a confirmation.
- Any other ref may have moved, and the commit must be in its history.
  Otherwise it is an error: a host may serve any commit of a fork by its
  id.

The content must have the digest that the lock records for that commit.

### Fetching

Nothing is fetched for a workspace that the user does not trust
([`trust.md`](trust.md)), nor by a kernel that starts. In a workspace that
the user does trust, a source that is new in the root files is fetched and
read before the user is asked about it, as the install table shows what it
holds; it is installed only once the user confirms it. With `--offline`
nothing is fetched at all: an item that the lock does not record, or whose
commit the cache does not hold, is an error.

Nothing of the repository runs. up1x reads the files from the commit, not
from a checkout, so they are the bytes of the commit whatever attributes,
filters or line endings say, and it leaves out submodules. `git` runs
without hooks, a terminal or a program that asks for a password, so a
repository that needs a password the credential helpers do not give is an
error. Whatever URL the configuration of the user puts in place of the one
written, only the transports `https`, `ssh` and `file` are used. It
gets the variables that `env.allow` names ([`trust.md`](trust.md)), such as
`SSH_AUTH_SOCK` for the keys in an ssh agent, but no `GIT_*` one. Asking for the tags takes at most
one minute and fetching at most ten.

As the files are read before the user is asked, a repository can take only so much
of the disk by then. The folder of the Package may have at most 10,000 files that
take 256 MiB together, which is told before any of them is written, and git is
stopped once it has fetched more than 1 GiB; either is an error. What else the
repository holds, such as its other folders and its history, counts only for the
latter, and a version is fetched without its history.

The files are kept in the folder `cache` in the up1x folder of the user
([`trust.md`](trust.md)), `~/.up1x/cache` unless `UP1X_HOME` says otherwise.
For root they are in `/var/cache/up1x`, whatever `UP1X_HOME` says, as the up1x
folder is closed to the user `runAs` that a kernel running as root runs plugins
as ([`kernel.md`](kernel.md#root)).

    packages/<source>/<commit>/files/
    packages/<source>/<commit>/entry.json
    programs/<program>/files/<plugin.entry>
    programs/<program>/entry.json

`<source>` is the first 32 hex digits of the SHA-256 of
`<url>//<folder>`, and `<program>` those of the URL of the archive, its
digest as `up1x.lock` writes it and `plugin.entry`, joined by line feeds.
Whatever the umask, other users may pass through the folders that lead to a
program and run it, but list none of them, and the files of `packages` are
closed to them. An entry is made in a folder of its own and moves into place
once it is whole and checked. The folder may be removed at any time: the
next apply fetches again.

`entry.json` holds a digest of the files, so that files that changed are
never locked as the content of the commit, but fetched again. That of a
program covers the program alone, as a plugin runs in the folder of its
program and may write other files there.

A file whose name does not work on every system is left out: one whose path
is not UTF-8, and those whose paths, or the folders in them, differ from
each other only in upper and lower case or in equivalent letters. Paths are
compared after Unicode canonical decomposition (NFD) and full case folding,
so `é` as one character is the same as `e` with a combining accent, and `ß`
the same as `ss`. A Package whose patterns match such a file is an error, on
every system, so the same Package has the same digest on Linux and on macOS.

### Plugins

The program of the plugin of a Package from git comes from the GitHub
release of the tag of its version, never from the repository itself. The
release has these assets, named as GoReleaser names them:

    <name>_<version>_checksums.txt
    <name>_<version>_<os>_<arch>.tar.gz

`<name>` and `<version>` are those of the Package, and `<os>` and `<arch>`
are written as Go writes them, such as `linux_amd64` and `darwin_arm64`.
Each is downloaded from

    https://github.com/<owner>/<repository>/releases/download/<tag>/<asset>

where a `/` in the tag, as in `plugins/runtime/v0.1.0`, is written `%2F`.

- The checksum file has one line per asset: its SHA-256 in hex, spaces and
  its name, as `sha256sum` writes it. Lines of other assets are skipped.
- `up1x.lock` records the checksum of the archive of every system
  ([`lock.md`](lock.md)), so that a machine of another system installs the
  same release, and the checksum file is not read again for that commit but
  by `up1x lock update`. An
  archive whose checksum differs is an error, and nothing of it is used: so
  an archive that was replaced in the release after it was locked fails.
- A release without an archive for the system of the machine is an error
  that lists the archives it has.
- `plugin.entry` is the path in the archive of a regular file with an
  execute permission bit set. Only that file is kept, so a program that
  needs other files brings them inside itself. The archive may hold others,
  such as a license, but one with a path that is absolute or has a `..`
  part is an error.
- The checksum file is at most 1 MiB, an archive 256 MiB and its content
  1 GiB. Each download takes at most ten minutes.
- The certificate of each server is verified, and a redirect that leaves
  `https` is an error. The proxy is that of `HTTPS_PROXY` and `NO_PROXY`
  among the variables that `env.allow` names, or else in the environment of
  the kernel; of the former, `NO_PROXY` is a list of domains, or `*`, without
  ports or address ranges. No credentials are sent: a release of a private
  repository is not supported yet.
- A repository that is not on `github.com`, and a `<ref>` that is not the
  tag of a version, have no release: a Package from there that has a
  `plugin` is an error.

The program is downloaded with the files of the Package, before the user
confirms it, and first runs after that. With `--offline`, a program that the
cache does not hold is an error. up1x never builds a Package: `--build` is
refused.

### Building a release

`up1x package build` prepares a release of a Package. It needs no workspace,
runs nothing of the Package and publishes nothing: the author builds the
program, pushes the tag, and puts the files in the GitHub release of that
tag.

    GOOS=linux GOARCH=amd64 go build -o bin/up1x-tool .
    up1x package build --os linux --arch amd64

`-f` names the Package file, with the same documents, under any name; the
Package is then in the folder of that file.
Without it, the Package is in the current folder, or that of `-C`. An install
from git only reads `up1x-package.yaml` or `up1x-package.yml`, so a release
needs one of them in the repository; another name gets a warning, as the digest
printed is not the one that an install gives.

1. The Package is checked as an install does, without a Project, so that its
   dependencies are not looked for. What uses a kind or an Interface that the
   Package does not bring is not checked, and a warning names them. A missing
   kind of a group of its own, or of the kernel, is an error, and so is a
   built-in object of a kind of another Package when there are no
   `dependencies`. A Package in a group reserved for the official Packages
   must be in an official source, as for a local Package.
2. Each action whose traits are written without `privilege`, which counts as
   root, gets a warning. So does each action that writes without `reversibility`: it
   counts as irreversible, but a person who runs it on their own machine is asked first
   only when it is root ([`runs.md`](runs.md#security-profiles)). So does each action
   without `runsPrograms`: it counts as one that runs a program that its spec or its inputs
   choose on the machine of the plugin, of which a person is asked first when an agent wrote
   it ([`runs.md`](runs.md#programs-from-an-agent)). A dry run never runs such a program: an
   action that would has `dryRun: false`.
3. For a Package with a `plugin`, the program that `plugin.entry` names now
   is written into `<name>_<version>_<os>_<arch>.tar.gz`, alone, in the folder
   `-o`, by default `dist`. `--os` and `--arch` say which system the program
   was built for, by default this one; up1x does not check that it was. The
   same program always gives the same archive.
4. `<name>_<version>_checksums.txt` in that folder is written again, with
   every archive of this version there. So a release for several systems is
   built by building the program and running the command for each of them,
   into the same folder, one after the other; an archive of an older build of
   the version in that folder is listed too, until it is built again or removed.
5. The digest printed last is the one that `up1x.lock` records for the Package
   with the archives of the checksum file ([below](#content-digest)), when
   the repository holds every file that the patterns match here. The archives
   and checksum files that the command wrote to the folder `-o` before, of any
   version, do not count, even where a pattern matches them. A program that a
   pattern matches counts as a file of the repository too.

A Package without a `plugin` is only checked: its tag is its release.

## Content digest

The content of a Package, local or from git, is its `up1x-package.yaml`
(or `.yml`), the files its patterns match and its `plugin.entry`. For a
Package from git, the archives of its release for every system stand for
`plugin.entry`, so that the digest is the same on every system. Other files
in its folder, such as a README or the source code of its plugin, do not count.

The digest of the content is `sha256:` followed by the lowercase hex
SHA-256 of the canonical JSON ([RFC 8785](https://www.rfc-editor.org/rfc/rfc8785))
of an array with one object per file of the content, sorted by path in
byte order:

```json
[{"path": "bin/webapp", "sha256": "<hex>"}, {"path": "defs/service.yaml", "sha256": "<hex>"}]
```

- `path` is relative to the folder of the Package, with `/` between
  folders.
- `sha256` is the lowercase hex SHA-256 of the bytes of the file. For a
  symbolic link it is that of the file the link leads to.
- An archive of a release has the `path` `release://<asset>`, and its
  checksum as `sha256`. For a Package of up1x, `release://up1x` stands for the
  program.

## Tools

`tools` lists the programs a Package needs on the PATH. up1x checks
them and never installs them. Each item is written in one of three ways:

```yaml
tools:
  - git                       # only has to be there
  - docker@>=24               # name@requirement
  - { name: go, version: ">=1.27", versionArgs: [version] }
```

A name is the name of a program, without `/` or `@`, and a requirement is
written the way Cargo writes one, as for Packages; install
rejects any other. The kernel checks a tool this way:

1. It looks the name up in the absolute folders of the PATH it recorded
   from the login shell of the user, or its own PATH when the login shell
   could not give one. A relative folder is skipped. A program is a
   regular file with an execute bit set, after its symbolic links are
   followed. None found: `ToolMissing`.
2. A tool without a requirement is then fine, and is never run.
3. Otherwise the program runs by the path it was found at, so that a link
   such as `cargo` to `rustup` sees its own name, with `versionArgs`
   alone, `[--version]` by default: no shell, the folder `/`, the
   environment `PATH`, `HOME` and `LC_ALL=C` only, no input, and at most
   5 seconds. Its standard output and error are read together, up to
   64 KiB, whatever its exit status.
4. A kernel that runs as root never runs a tool as root: it runs it
   through the same wrapper as its plugins, as the `runAs` user, with
   `no_new_privs` on Linux and a `HOME` and `TMPDIR` of its own that go
   once it has run. When `runAs` cannot be used, or the program is closed
   to that user, nothing runs, and the result is `ToolVersionMismatch`
   with a message that says why.
5. The version is the first match of `\d+\.\d+(\.\d+)?` in that output,
   or, when there is none, its first number, completed with `.0` to three
   numbers. Only the numbers count: what
   follows them, such as a pre-release or a suffix of a distribution, is
   left out. `Docker version 27.3.1, build ce12230` gives 27.3.1,
   `go version go1.27.0 darwin/arm64` gives 1.27.0,
   `systemd 255 (255.4-1ubuntu8)` gives 255.4.0,
   `k3d version v5.6.0` gives 5.6.0, `less 668` gives 668.0.0,
   `gcc (Ubuntu 11.4.0-1ubuntu1~22.04) 11.4.0` gives 11.4.0 and
   `v1.29.0-eks-5e0fdde` gives 1.29.0. It must match the requirement. No
   version, no answer in time, or no match: `ToolVersionMismatch`, with a
   message that names the version, or quotes the output when it holds
   none. A check that ends because the Run or the kernel stops is not a
   problem of the tool.

What a program printed is kept while the kernel runs, by the path it was
found at, its real path, modification time, size and arguments, so a
program that is replaced is run again and an unchanged one is not, and one
program under several names is read by each of them. A version manager whose shim
stays the same file while the version behind it changes, such as mise,
asdf or pyenv, is read again only once the kernel restarts.

The tools of a Package are checked:

- before an action of its plugin is invoked, or its plan asked for: a
  tool that fails fails the Run with the reason `ToolMissing` or
  `ToolVersionMismatch`, before the plugin is asked for an instance;
- in the install table, as `toolProblems` of the row of the Package,
  only for a tool that is not there: nothing that a Package names runs
  before its install is confirmed. They warn only and are not part of the
  digest that a confirmation names;
- by `up1x doctor`, for each installed Package, while a kernel runs,
  through the kernel method `kernel/toolProblems`; the status that every
  client reads as it connects checks none.

A Package without `tools` checks nothing.

## Installing

Before any of them is used, the Packages of a workspace are checked
against each other and against its Project. Every problem is reported at
its line and column, all at once.

- **Names and groups.** A workspace uses one Package of each name. A
  group belongs to one Package, and a kind is declared once in it. The
  group `up1x.dev` belongs to the kernel, and so does the group of each
  Interface the kernel brings ([`interfaces/`](interfaces/)): a Package
  implements one of them without a dependency on any Package, and never
  declares it, not even from an official source. The kinds of those
  Interfaces, such as `Connection`, `Notifier`, `SecretSource` and
  `StateStore`, are installed in every Project, so a kind of a Package of
  the same name is written `<group>/<Kind>`. Other groups that end in
  `.up1x.dev` are reserved for the official Packages; a local Package
  under one of the official sources of the user configuration may use
  them, and every command then warns of the development mode.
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
  The spec schema declares no top-level property `metadata`. A version
  without a spec schema has the schema of an empty spec,
  `{"type": "object", "properties": {}}`: the objects of its kind have no
  fields.
- **Annotations.** The keywords that up1x adds to the schemas of a
  Definition:
  - `x-up1x-ref` is `{"kind": "<group>/<Kind>"}`, naming an installed kind
    that is not an Interface, or `{"interface": "<group>/v<N>", "many":
    <bool>}`, naming an installed Interface, with `many` optional. A field
    that refers to several objects of a kind is an array whose `items`
    have `x-up1x-ref`.
  - `x-up1x-sensitive`, `x-up1x-args`, `x-up1x-privilege-scope`,
    `x-up1x-privilege-secret` and `x-up1x-privilege-nopasswd` are `true`
    or `false`.
  - `x-up1x-privilege-scope` marks a schema that has `x-up1x-ref`, and
    `x-up1x-privilege-secret` one whose `x-up1x-ref` is
    `{"kind": "up1x.dev/Secret"}`. In the spec schema, so does
    `x-up1x-sensitive`. "Has" counts the schema itself and those it
    reaches through `$ref` and `allOf`.
  - `x-up1x-template` is `true` or `false`. `false` marks a field of the
    spec whose strings the kernel keeps as they are written: it neither
    compiles nor renders the `${...}` in them, nor turns `$${` into `${`.
    The plugin that owns the kind checks them in `object/validate` and
    evaluates them with the variables of their own context, such as the
    `with` of a Trigger, whose expressions read `event`. It is written where
    it applies to every value of a field, as the keywords below are.
  - `x-up1x-privilege-nopasswd` marks a field of the spec whose `type` is
    `boolean` and only that. The value `true` in the object where an action
    raises its privileges says that raising them there takes no password
    ([`runs.md`](runs.md)).
  - `x-up1x-caller-dir` is a text that a field of the spec may hold, such as
    `caller`. The Runs of an object that holds it there carry the folder that they
    are called from ([`runs.md`](runs.md#the-folder-of-the-caller)).
  - `x-up1x-type-from` marks an output at the top of the `outputs` of an action, and
    is the name of an input of that action, in which the caller writes the type of the
    output: the name of a JSON type, such as `integer`, or a JSON Schema. A value there
    that is neither refuses the Run (`InvalidInputs`). With the input, the action gives
    the output, and the kernel checks it against that type before the Run is Succeeded
    ([`runs.md`](runs.md)). Without the input there is no such output.
  - `x-up1x-ref`, `x-up1x-sensitive`, `x-up1x-privilege-scope`,
    `x-up1x-privilege-secret`, `x-up1x-privilege-nopasswd` and
    `x-up1x-caller-dir` apply to
    every value of a field, so they are
    written in the schema of a field or in one that it reaches through
    `properties`, `patternProperties`, `additionalProperties`, `items`,
    `prefixItems`, `$ref` or `allOf`: never under `anyOf`, `oneOf`, `not`,
    `if`, `then`, `else`, `dependentSchemas`, `contains`, `propertyNames`,
    `unevaluatedItems` or `unevaluatedProperties`, nor in a `$defs` entry
    that only those reach.
  - A `default` has no member named `up1x.dev/unknown`, which the kernel
    keeps for values not known yet.
  - `x-up1x-args` marks at most one input of an action, at the top of the
    schema of its `inputs`, and that input is an array of strings (`type`
    `array` with `items` of `type` `string`).
- **Fields of the spec that actions read.** `timeoutFrom.path`,
  `logsFrom.path` and `inputsFrom.path` are written `spec.<field>`, with
  more fields after dots, and name a field of the spec schema. An action
  with `inputsFrom` has no `inputs`. So are those of `stepsFrom`, `finallyFrom` and
  `outputsFrom` ([below](#steps-from-the-spec)).
- **maxTimeout.** The longest timeout that a step, or a plugin with `run/create`, may
  give a Run of the action in place of the timeout that the action has. It is not
  shorter than `timeout`. When it is not written, it is `timeoutFrom.max`, or
  `timeout` for an action without that.
- **traitsWhen.** Each `when` is a CEL expression over `self`, the object
  with its effective spec (see [`expressions.md`](expressions.md)), that
  gives a bool, and each `set` only makes the traits of the action
  heavier.
- **Plugins.** `plugin.roles.kinds`, `plugin.roles.controllers` and
  `plugin.roles.sources`, the kinds whose objects are its event sources
  ([`protocol/`](protocol/README.md#sourcestart-and-sourcestop)), name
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
  are never fetched on their own. One on a Package of up1x is only the lowest
  version of up1x that will do, `http@>=0.1.0`: a requirement with an upper
  bound would refuse a later up1x in which nothing that the Package uses is
  different. The kinds of up1x may be used without it.
- **Built-in objects** are of the kinds of the Package itself, of those of
  up1x or of the Packages it depends on, in their installed version, never
  of a kernel kind or an Interface.
- **Compositions.** A kind whose owner is `compose`:
  - writes the `apiVersion` and `kind` of each template of `compose`
    literally, naming an installed kind that is not an Interface, and an
    `id` that no other child has;
  - writes in each template a `spec` that the schema of the kind of the child takes. A value
    whose template reads something
    is not known yet: only the type of its expression counts, when it has one. What such a
    value decides, as in `if`, `anyOf` or `oneOf`, is checked when an object is rendered,
    as everything is then;
  - writes what each action does as `steps`, and maybe `finally`, as [below](#steps);
  - nests at most 10 Compositions deep, its own included, in no cycle;
  - renders at most 1000 objects with its children, to any depth, its own
    object included.
- **Interfaces that a kind implements.** Each item of `implements` names
  an installed Interface, written `<group>/v<N>`, once. Each key of its
  `map` is `status.outputs.<output>`, an output of the Interface, and its
  value a CEL expression over `self`, the object with its status, whose
  JSON type the output takes. Each output that the status schema of the
  Interface requires is mapped, or is a required output of the kind of a
  type the Interface takes. Each action of the Interface is implemented by
  the action that `actions` maps it to, or by the action of the same name.
  That action:
  - takes each input of the Interface, with a schema that allows every
    value the Interface allows, as far as `type`, `enum` and `const` say;
  - requires no input that the Interface does not require;
  - takes its inputs schema from its Definition, not from `inputsFrom`;
  - gives each output that the Interface requires, as a required output
    of a type the Interface takes;
  - has traits no lighter than those of the Interface.

  The traits of an action of a Composition that implements an action of
  an Interface are the least that its steps give: the traits that the
  Definition of the target of each writes for the action it runs, or that a
  Composition derives in turn, and of a step on a slot those of the Interface
  action, the heaviest of each, with [what they leave open](#steps) as the action says,
  and made heavier by the traits that the action writes.

  The action `resolve` of an implementation of the Interface
  `secretsource.up1x.dev/v1` has effect `read`: its traits are no lighter
  than those of the Interface, and a Run that resolves a Secret is not
  judged by Policy, so it may not write either.
- **Traits of the root files** name a kind, as `Kind` or
  `<group>/<Kind>`, and one of its actions, and only make the action
  heavier: write over read over none, irreversible over compensable over
  reversible, root over user, false over true for `idempotent` and
  `dryRun`, and true over false for `runsPrograms`. They may add `agentic: true` and never set `agentic: false`
  for an action that says it is agentic.

An action with `orchestrates: true` runs other actions as child Runs; only
a kind of a plugin has one, never a Composition, whose actions with `stepsFrom` do the same. Its traits come from the
calls that the plugin names for each object, not from the Definition
alone (see [`runs.md`](runs.md#runs-of-an-orchestrator)), so it needs no
permission `privileged` for them.

Not supported yet: the formats `up1x-file` and `up1x-dir`
outside the spec schema of a kind (see
[`rendered.md`](rendered.md#files-and-folders)).

### Steps

An action of a kind whose owner is `compose`, which may have no `compose`, is
written as steps. They are checked when the kind is installed, and by
`up1x check`. How they run is in [`runs.md`](runs.md#runs-on-a-composition). An apply
runs those that [`lifecycle`](#a-lifecycle-by-steps) names.

```yaml
actions:
  - name: publish
    steps:
      - name: size
        target: host/local
        action: exec
        with: { args: [sh, -c, "cat ${self.spec.folder}/* | wc -c"], output: integer }
      - target: "${self.spec.host}"
        action: exec
        when: self.spec.compress && steps.size.outputs.value > 1000
        with: { args: [gzip, -kf, "${self.dir}/index.html"] }
        timeout: 30m
    finally:
      - { target: host/local, action: exec, with: { args: [rm, -rf, "${self.dir}/tmp"] } }
    outputs: { size: "${steps.size.outputs.value}" }
```

- **target** names one object, in one of three forms: `<kind>/<name>`, with the kind
  written as a key of `refs` writes it; `compose/<id>`, a child of `compose` (a kind
  whose singular name is `compose` is written with its group); and
  `${self.spec.<field>}`, the object that a field at the top of the spec refers to, one
  with `x-up1x-ref` to a kind, or to an Interface without `many`. **action** is an action
  of that kind or Interface.
- **with** gives the inputs, and nothing else does: those of the action that holds the step
  are not passed on by name. They are checked as the `spec` of a template is. An input that
  the action requires is written, and an action without `inputs` takes no `with`. One with
  `inputsFrom` is not checked here. A Secret of the spec or a sensitive input goes only to an
  input marked `x-up1x-sensitive` ([`secrets.md`](secrets.md#secrets-of-steps)).
- **when** is a CEL expression that gives a bool, without `${...}`, or `true` or `false`.
- **timeout** takes the place of the timeout of the action, and is at most its
  `maxTimeout`. For a slot that is checked when a Run is judged, of the action that fills it. The action that holds the steps has no
  `timeout`, `timeoutFrom` or `maxTimeout`.
- **parallel**, alone in an item, holds steps that run side by side. The next item waits for all
  of them. They have no `parallel` of their own.
- **needs** names the steps that the step runs after, in place of those of the item before it:
  only steps written before it in the action, and `[]` runs it at once. Without `needs` too, a step waits for
  each one that it reads.
- **continueOnError: true** lets the others go on when the step fails, and the action succeed.
- **retry: `{max, backoff}`** runs the step again when it fails, `max` times at most, 1 to 10, each
  `backoff` after the last try ended, such as `30s`, or at once. Only an idempotent action takes
  it: one that is never idempotent, also by the `traits` below, is refused when the kind is
  installed, and one that is not for its target when a Run is judged. How these four
  work is in [`runs.md`](runs.md#runs-on-a-composition).
- **traits** of the action that holds the steps make it heavier, as everywhere. Its
  `reversibility` and `idempotent` also hold for each of its steps whose own action does not say
  them, such as `exec` of a Host: who writes the kind knows what the program does. What that
  action, its Interface, a `traitsWhen` that holds or the root files say stays, and so do the
  `effect`, `privilege` and `runsPrograms` of the step. They do not reach the steps of what a
  step runs in turn, of which that kind says it. A `traitsWhen` and the root files make what the
  action says heavier here too. Of an `effect`, a `privilege` or `runsPrograms` that is written
  lighter than a step has, `up1x check` warns ([`check.md`](check.md#objects)).
- **name** is unique in the action, `finally` included. A step without one is named after its
  place among the steps of its list, those in `parallel` counted one by one: `step-2` or
  `finally-1`, which no other step may be named, and which no expression or `needs` reads.
- **finally** is a second list of steps, which run once those of `steps` ended, however they
  did ([`runs.md`](runs.md#finally)).
- **Expressions** read `inputs`, `steps`, `self`, with `self.dir`, and `project`
  ([`expressions.md`](expressions.md#variables-and-their-types)). A step reads the steps
  written before it. One of `finally` reads all of `steps`, and `outputs` reads every step.
- **outputs** maps names to templates. Each output has the type of its expression, for the
  steps that run the action and, for the action that `lifecycle.converge` names, for
  `refs["<kind>/<name>"].status.outputs` of its objects, unless `schema.status` is written:
  that schema then takes them. What it never takes is refused when the kind is installed, and a
  whole number or a bool becomes text where it takes only text. One that gives a secret is
  kept in a Secret ([`secrets.md`](secrets.md#secrets-the-kernel-keeps)).

A kind is checked after the kinds that its steps run. Of kinds whose steps run each other, one
takes the outputs of the other as anything. An object depends on each `<kind>/<name>` that a step
of its kind names, so objects whose steps lead back to them are refused as a cycle.

### Steps from the spec

An action of a kind whose owner is `compose` may take its steps from the spec of each object, so
that who writes the object writes the steps:

```yaml
actions:
  - name: run
    inputsFrom: { path: spec.inputs }
    stepsFrom: { path: spec.steps }
    finallyFrom: { path: spec.finally }
    outputsFrom: { path: spec.outputs }
    timeoutFrom: { path: spec.timeout, max: 168h }
```

- Each of `stepsFrom`, `finallyFrom` and `outputsFrom` names a field that the schema of the spec
  marks `x-up1x-template: false`, and the last two go with `stepsFrom`. Such an action has no
  `steps`, `finally`, `outputs`, `timeout` or `maxTimeout`. `timeoutFrom` bounds a whole Run.
- The steps have the form [above](#steps), and are checked as the object is rendered, by
  `up1x check` and by an apply, which name the line of a mistake. Their `target` is
  `<kind>/<name>` alone, and their expressions read `inputs`, `steps` and `project`, not `self`. The
  outputs of a step that runs such an action may be anything. The `with` of a step is compared with
  the inputs of its action also where the target has `inputsFrom`, once that target is there; an apply that
  gives the target other inputs than such a step gives it is refused.
- Where the schema does not say what the items of those fields are, they are steps for
  `up1x explain` and for the schema of `up1x schema sync`. The names in its `$defs` that begin with
  `up1x.` are for those, in any kind.
- **ask**, in place of `target`, `action`, `with`, `timeout` and `retry`, asks a person:
  `{type, prompt, options}`, with `type` `text` or `choice`, and `options` for a choice. The answer is
  `steps.<name>.outputs.value`. An approval is never asked so: it is a Policy on what the step
  runs. Only these steps ask, and not those of `finally`.
- The action orchestrates: each step is judged as it comes, not with the Run above it, whose
  traits are the heaviest of its steps
  ([`runs.md`](runs.md#steps-from-the-spec-of-an-object)).

Not supported yet: such an action in `lifecycle`.

### A lifecycle by steps

`lifecycle.converge` and `lifecycle.delete` of a kind whose owner is `compose` may each name an
action with steps, in place of what the children derive. An apply then runs them as those of any
kind ([`apply.md`](apply.md#converge)), a converge once the objects that its steps run on converged. The kernel writes the status: once the converge succeeded,
`Ready=True` and, as `status.outputs`, the outputs of that action. So there is no `composeStatus`
beside `lifecycle.converge`.

Not supported yet: such a `lifecycle` together with a child in `compose` whose kind has a converge
or a delete, and `lifecycle.adopt`.
