# spec

What each part of up1x promises the others, in full, for those who write a plugin, a
client, or a kernel. To use up1x, start with [the tutorial](../docs/getting-started.md)
instead; what a field or a command does is in `up1x explain` and `up1x help`.

## Writing a plugin

| File | What it defines |
| --- | --- |
| [`plugins.md`](plugins.md) | How the kernel starts plugin programs and keeps their instances, and the Plugin kind |
| [`protocol/`](protocol/) | The plugin protocol: JSON-RPC messages, methods, payload schemas, errors |
| [`package.md`](package.md) | Package sources, local Packages, Packages from git, building a release and the digest of their content |
| [`interfaces/`](interfaces/) | The Interfaces the kernel brings to every Project, as abstract Definitions, and their contracts |
| [`events/`](events/) | CloudEvents: their attributes, the event log, the system events and the schemas of their data |

## Writing a client

| File | What it defines |
| --- | --- |
| [`api.md`](api.md) | The local API: the connection, `api/hello`, reading and watching objects, and the writes |
| [`server.md`](server.md) | `up1x serve`: where it listens, the upgrade to JSON-RPC, and tokens |
| [`rbac.md`](rbac.md) | The rights that Roles give on a server: subjects, verbs, what each method and an apply need |
| [`mcp.md`](mcp.md) | `up1x mcp`: the revisions of the Model Context Protocol it serves, its tools and resources |
| [`agent-markers.md`](agent-markers.md) | The environment variables that mark a caller as an agent |
| [`cli.md`](cli.md) | The command line: choosing the workspace, questions, exit codes, output, messages, and the commands; what it prints with `-o` in [`output.schema.json`](output.schema.json) |

## What the kernel does

| File | What it defines |
| --- | --- |
| [`kernel.md`](kernel.md) | The local kernel: its files, socket, start, what it installs, its methods, and when it stops |
| [`apply.md`](apply.md) | How an apply stores declared objects: owners of fields, what it may write, applying the workspace, its diff in [`diff.schema.json`](diff.schema.json) |
| [`rendered.md`](rendered.md) | How the kernel renders an object: its effective spec, references, and `/rendered` |
| [`runs.md`](runs.md) | Runs, Inputs and Policies: creation, idempotency keys, digest, judging and approval; plans of dry runs in [`plan.schema.json`](plan.schema.json) |
| [`secrets.md`](secrets.md) | The values of Secrets: their keys, how they are written and encrypted, and the key of the store in the keyring or its key file |
| [`store.md`](store.md) | What the kernel keeps in the store of a workspace, and for how long |
| [`check.md`](check.md) | `up1x check`: what it looks for in the files and the store of a workspace |

## Formats of files

| File | What it defines |
| --- | --- |
| [`yaml.md`](yaml.md) | The subset of YAML that workspace and Package files use |
| [`schema.md`](schema.md) | The rules for JSON Schemas and how values are validated against them |
| [`expressions.md`](expressions.md) | CEL expressions and `${...}` templates: their types, values and cost |
| [`kinds.md`](kinds.md) | Manifests of the kernel kinds; the schemas of their specs are in [`kinds/`](kinds/) |
| [`examples/`](examples/) | Valid manifests of the kernel kinds |
| [`workspace.md`](workspace.md) | How a command finds the entry file of a workspace, the folder `.up1x`, and the store folder |
| [`lock.md`](lock.md) | `up1x.lock`, described by [`lock.schema.json`](lock.schema.json) |
| [`trust.md`](trust.md) | The up1x folder of a user, `~/.up1x`: `config.yaml`, described by [`config.schema.json`](config.schema.json), the record of trusted workspaces, and the install table in [`install.schema.json`](install.schema.json) |

## The official Packages

| File | What it defines |
| --- | --- |
| [`official/exec.md`](official/exec.md) | The Package `exec`: Commands and Hosts |
| [`official/http.md`](official/http.md) | The Package `http`: web APIs |
| [`official/events.md`](official/events.md) | The Package `events`: Sources of events, and Triggers |
| [`official/flow.md`](official/flow.md) | The Package `flow`: Workflows |
| [`official/runtime.md`](official/runtime.md) | The Package `runtime`: Services, Networks and Volumes |
