# User configuration and trust

up1x keeps what belongs to a user, not to a workspace, in the
configuration folder of that user: `$XDG_CONFIG_HOME/up1x`, or
`~/.config/up1x` when `XDG_CONFIG_HOME` is not set or is not an absolute
path, on macOS too. Nothing in a workspace can write to this folder or
point at it.

The folder is created with mode `0700`. Before any file in it is read,
the folder must belong to the user who runs up1x and must not be open to
other users, and every file read in it must belong to that user too.
Otherwise up1x stops with an error that names the path.

| File | Written by | Holds |
| --- | --- | --- |
| `config.yaml` | the user | Settings, described by [`config.schema.json`](config.schema.json). A missing file is an empty configuration. |
| `trust.yaml` | up1x only | The workspaces the user trusts on this machine. |
| `workspace/` | the user | The user workspace, a workspace like any other. |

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

## `trust.yaml`

A workspace is trusted on a machine when `trust.yaml` holds an entry for
it whose digests match the workspace as it is now:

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
| `lock` | `sha256:` and the lowercase hex SHA-256 of the bytes of `up1x.lock`, or an empty string when the workspace has no lock file. |
| `sources` | The digest of the Package sources: the items of `packages` in the root files, sorted, as a JSON array of strings, hashed as its canonical JSON (RFC 8785) with SHA-256 and written `sha256:<hex>`. The order of `packages` does not change it. |
| `profile` | The security profile that the workspace had ([`runs.md`](runs.md#security-profiles)): `serve` on a server, and otherwise the one of the Project. An entry without it, from before up1x kept it, counts as `local`. |
| `agents` | `true` when the user [trusts agents](#trusting-agents) at their command line in the workspace. An entry without it, such as one from before up1x kept it, does not. |
| `at` | When the entry was written, in RFC 3339 UTC. |

Entries are sorted by `path`. up1x writes the file with mode `0600`
through a temporary file in the same folder that is then renamed, so a
reader never sees a partial file.

## Trusting a workspace

A workspace is trusted when `trust.yaml` has an entry for its path whose
`lock` is the digest of `up1x.lock` as it is now. Before that, an apply
of the workspace is refused, before any Package is fetched or any plugin
runs, with a message that asks for `up1x trust`. A `up1x.lock` changed
outside up1x, such as by `git pull`, needs `up1x trust` again.

The built-in objects of a Package may depend on the security profile, and only
those of the profile of the entry were shown. When the workspace has another one
now, as when a server opens it or `spec.profile` changed, and a Package brings
other built-in objects with it, an apply asks for a confirmation of the install
table, or for `up1x trust`, before it makes any Run. An apply records the new
profile. When the objects are the same, nothing is asked.

`up1x trust` returns the install table of the workspace, described by
[`install.schema.json`](install.schema.json), writes `up1x.lock` and
records the trust at once: running it is the consent, so it also runs
without a terminal. Each time up1x writes the lock, it records the trust
with the new digest.

The install table lists each Package with its source, version, commit,
digest, how it differs from the lock file, its permissions and tools, the
heaviest traits of each action of its kinds, and the built-in objects it
creates under the security profile of the Project. Its `digest` is
`sha256:` and the lowercase hex SHA-256 of the canonical JSON (RFC 8785)
of `packages`; a confirmation names it, so that what the user confirms
is what is installed.

An agent never trusts a workspace nor confirms its Packages, through any
surface: both are refused with `AgentCannotTrust`.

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
