# User configuration and trust

up1x keeps all that belongs to a user, not to a workspace, in one folder,
the up1x folder of that user: `~/.up1x`, or the one that `UP1X_HOME` names,
on macOS too. An `UP1X_HOME` that is not an absolute path is an error, and
`XDG_CONFIG_HOME`, `XDG_STATE_HOME` and `XDG_CACHE_HOME` are not read. Only
the sockets of the kernels are elsewhere ([`kernel.md`](kernel.md#the-socket)).
Nothing in a workspace can write to this folder or point at it.

The folder is created with mode `0700`. Before any file in it is read,
the folder must belong to the user who runs up1x and must not be open to
other users, and every file read in it must belong to that user too.
Otherwise up1x stops with an error that names the path.

| File | Written by | Holds |
| --- | --- | --- |
| `config.yaml` | the user | Settings, described by [`config.schema.json`](config.schema.json). A missing file is an empty configuration. |
| `trust.yaml` | up1x only | The workspaces the user trusts on this machine. |
| `global/` | the user | The user workspace, a workspace like any other ([`workspace.md`](workspace.md)). |
| `projects/` | the user | The workspaces of Projects without a folder of their own, by name ([`workspace.md`](workspace.md#choosing-a-project-by-its-name)). |
| `stores/` | up1x only | The store of each workspace ([`workspace.md`](workspace.md#the-store-folder)). |
| `cache/` | up1x only | The Packages that were fetched ([`package.md`](package.md)), which may be removed at any time. |
| `.gitignore` | up1x | Leaves out `stores/`, `cache/` and `trust.yaml`, so that the rest can go into a repository of dotfiles. up1x writes it whenever it is missing, and never changes it. |

## `config.yaml`

The file holds one YAML document. A field that the schema does not
describe is an error at its line and column. Paths in
`dev.officialSources` must be absolute and must lead to an existing
folder; up1x keeps the path with every symbolic link resolved, and a
folder is inside an official source when its own resolved path is the
source or below it, compared one path element at a time.

`contexts` names the servers that the user reaches ([`server.md`](server.md)), each
with its `url` and, for a certificate that the system does not know, `caFile`.
`http://` is for a loopback address only. `workspaces` gives the context of a
workspace on this machine by the absolute path of its folder. A token is never
here ([`cli.md`](cli.md#choosing-a-server)).

`trust` lists the workspaces that the user trusts without being asked
([below](#trusting-by-a-rule)). Its names are DNS-1123 labels, each used once.

## `trust.yaml`

`trust.yaml` holds an entry for each workspace that its owner has applied or
trusted on this machine:

```yaml
workspaces:
  - path: /home/me/project
    lock: sha256:5f2b...
    sources: sha256:9c41...
    profile: local
    agents: true
    at: "2026-12-12T09:30:00Z"
```

| Field | Value |
| --- | --- |
| `path` | The path of the workspace folder, with every symbolic link resolved. One entry per path. |
| `lock` | `sha256:` and the lowercase hex SHA-256 of the bytes of `up1x.lock`, or an empty string when the workspace has no lock file, as one without a Package from git. |
| `sources` | The digest of the Package sources: the items of `packages` in the root files that are not local, sorted, as a JSON array of strings, hashed as its canonical JSON (RFC 8785) with SHA-256 and written `sha256:<hex>`. The order of `packages` does not change it. |
| `profile` | The security profile that the workspace had ([`runs.md`](runs.md#security-profiles)): `serve` on a server, and otherwise the one of the Project. |
| `agents` | `true` when the user [trusts agents](#trusting-agents) at their command line in the workspace. An entry without it, such as one from before up1x kept it, does not. |
| `at` | When the entry was written, in RFC 3339 UTC. |

Entries are sorted by `path`. up1x writes the file with mode `0600`
through a temporary file in the same folder that is then renamed, so a
reader never sees a partial file. `up1x workspace remove` takes the entry of its
workspace out ([`workspace.md`](workspace.md#removing-a-workspace)).

## Trusting a workspace

Who types `up1x apply` agrees to what the folder holds: the root files, the
Packages of up1x and the local ones are never asked about, also not once they
changed. Only a Package from outside, that is from git, needs trust. In a workspace that
is not trusted, nothing is fetched before the question. One added to a workspace that
is trusted is fetched, to show what it may do, and confirmed before it is installed and
its plugin runs. An apply in a workspace of somebody else
so runs what is in it, as `make` does. `up1x check`, `up1x expand` and `up1x apply
--dry-run` show it before that, and run no program of a local Package while
`trust.yaml` has no entry for the workspace. Neither do `up1x explain`, `up1x api-resources`
and `up1x schema sync`, which also answer without the Packages from git that are not trusted
([`cli.md`](cli.md#kinds-before-the-first-apply)).

The first apply by its owner writes that entry, also without a Package from git. An
agent is never the first: its apply to a workspace without an entry, but for a dry
run, is refused with `OwnerAppliesFirst`, unless a rule covers the workspace
([below](#trusting-by-a-rule)).

A workspace with a Package from git is trusted when `trust.yaml` has an entry for its
path whose `lock` is the digest of `up1x.lock` as it is now, or when a rule covers it.
Before that, an apply of the workspace is refused with `WorkspaceNotTrusted`, before
any Package is fetched or any plugin runs, and so are a check and an expand. A
`up1x.lock` changed outside up1x, such as by `git pull`, needs the trust again. The
details of the error say what to ask the user about:

| Field | Value |
| --- | --- |
| `workspace` | The folder of the workspace. |
| `lockChanged` | `true` when the user trusted the workspace with another `up1x.lock` than it has now, `false` when `trust.yaml` has no entry for it. |
| `packages` | The items of `packages` in its files that are not local, in their order. |
| `digest` | A digest of these items and of `up1x.lock`, for `expect` of `api/trust`. |

A workspace with an item in `packages` that is no source, such as a URL with a
password, is refused with `InvalidSpec` instead, which does not repeat the item.

At a terminal, `up1x apply` shows these and asks once. A yes is the same as
`up1x trust`, after which the apply goes on; after a no nothing is fetched or
written. The yes is only for what was shown: with the `digest` as `expect`,
`api/trust` refuses a workspace that changed since, before it fetches or records
anything, with the details of now, and `up1x apply` asks again. Without a
terminal, for an agent, with `--dry-run`, and with `--locked`, as a trust writes
`up1x.lock`, it asks nothing and is refused. No flag gives the trust.

The built-in objects of a Package may depend on the security profile, and only
those of the profile of the entry were shown. When the workspace has another one
now, as when a server opens it or `spec.profile` changed, and a Package from git brings
other built-in objects with it, an apply asks for a confirmation of the install
table, or for `up1x trust`, before it makes any Run. An apply records the new
profile. When the objects are the same, nothing is asked.

`up1x trust` returns the install table of the workspace, described by
[`install.schema.json`](install.schema.json), writes `up1x.lock` and
records the trust at once: running it is the consent, so it also runs
without a terminal. Each time up1x writes the lock, it records the trust
with the new digest.

The install table lists each Package from git with its source, version, commit,
digest, how it differs from the lock file, its permissions and tools, the
heaviest traits of each action of its kinds, and the built-in objects it
creates under the security profile of the Project. Its `digest` is
`sha256:` and the lowercase hex SHA-256 of the canonical JSON (RFC 8785)
of `packages`; a confirmation names it, so that what the user confirms
is what is installed.

An agent never trusts a workspace nor confirms its Packages, through any
surface: both are refused with `AgentCannotTrust`.

## Trusting by a rule

On a server, a CI runner or an image that is set up through files, a rule in
`config.yaml` answers the question before it is asked:

```yaml
trust:
  - { name: shop, path: /srv/shop, allow: true }
  - { name: work, path: ~/work/**, packages: ["github.com/up1x/up1x//**"], allow: true }
```

| Field | Value |
| --- | --- |
| `name` | The name that the audit log records. |
| `path` | A pattern of the folders of the workspaces, absolute or starting with `~/`; another one is an error at its line. `*` stands for one name and `**` for any number of folders, none included. Symbolic links before the first wildcard are resolved, as those of the path of the workspace are. |
| `packages` | Patterns of the addresses of Packages. Without it, any Package will do. |
| `allow` | Always `true`. |

With `packages`, a rule holds only while each Package of the workspace has an
address that one of the patterns matches. The address of a Package is its item in
`packages` without the `@` and what follows: `github.com/budi/webapp`,
`github.com/up1x/up1x//plugins/acme` or `git+https://example.com/tools`. That of
an official Package, such as `acme@^0.1`, is the one it is short for,
`github.com/up1x/up1x//plugins/acme`. A local Package is part of the workspace
and counts for nothing here, as do those of up1x.

What a rule trusts is applied without a question, new Packages included, and
whatever `up1x.lock` says; also for an agent. No entry is written to
`trust.yaml` for it, so the trust ends with the rule, or once a Package comes from
elsewhere. An apply that installs something by it records its name in the audit
log, in `trust.rule` ([`store.md`](store.md#audit-log)).

Rules are read from `config.yaml` alone. A workspace that could trust itself, or
an environment that could, would make the trust mean nothing: `trust` in a file
of the workspace is an error.

## Trusting agents

With `agents: true`, an agent that works at the command line of the user, such as Claude
Code, is judged as the user in that workspace: [`runs.md`](runs.md#an-agent-that-the-user-trusts)
says for what, and what still asks. `up1x trust --agents` turns it on, and
`up1x trust --agents=false` off. `up1x trust` without the flag and an apply that writes the
lock leave it as it is.

Only a person turns it on or off: an agent gets `AgentCannotTrust`, through any surface.
No file of the workspace can say it, so it is in no repository, and a workspace copied to
another path starts without it. Each change is in the audit log
([`store.md`](store.md#audit-log)), and `up1x status` and `up1x doctor` tell while it is on.
On a server and with `spec.profile: serve` it counts for nothing; `up1x trust` then warns.

It is no security boundary, as an agent with the shell of the user could write `trust.yaml`
itself. It takes away questions about an agent that the user lets work there anyway.
