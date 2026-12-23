# spec

The contracts every up1x component shares: the kernel, the SDKs and the
plugins.

| File | What it defines |
| --- | --- |
| [`yaml.md`](yaml.md) | The subset of YAML that workspace and Package files use |
| [`schema.md`](schema.md) | The rules for JSON Schemas and how values are validated against them |
| [`expressions.md`](expressions.md) | CEL expressions and `${...}` templates: their types, values and cost |
| [`kinds.md`](kinds.md) | Manifests of the kernel kinds; the schemas of their specs are in [`kinds/`](kinds/) |
| [`interfaces/`](interfaces/) | The Interfaces the kernel brings to every Project, as abstract Definitions, and their contracts |
| [`examples/`](examples/) | Valid manifests of the kernel kinds |
| [`lock.md`](lock.md) | `up1x.lock`, described by [`lock.schema.json`](lock.schema.json) |
| [`package.md`](package.md) | Package sources, local Packages, Packages from git, building a release and the digest of their content |
| [`trust.md`](trust.md) | The configuration folder of a user: `config.yaml`, described by [`config.schema.json`](config.schema.json), the record of trusted workspaces, and the install table in [`install.schema.json`](install.schema.json) |
| [`cli.md`](cli.md) | The command line: choosing the workspace, questions, exit codes, output, messages, and the commands |
| [`api.md`](api.md) | The local API: the connection, `api/hello`, reading and watching objects, and the writes |
| [`rbac.md`](rbac.md) | The rights that Roles give on a server: subjects, verbs, what each method and an apply need |
| [`check.md`](check.md) | `up1x check`: what it looks for in the files and the store of a workspace |
| [`mcp.md`](mcp.md) | `up1x mcp`: the revisions of the Model Context Protocol it serves, its tools and resources |
| [`kernel.md`](kernel.md) | The local kernel: its files, socket, start, what it installs, its methods, and when it stops |
| [`server.md`](server.md) | `up1x serve`: where it listens, the upgrade to JSON-RPC, and tokens |
| [`workspace.md`](workspace.md) | How a command finds the entry file of a workspace, the folder `.up1x`, and the store folder |
| [`apply.md`](apply.md) | How an apply stores declared objects: owners of fields, what it may write, applying the workspace, its diff in [`diff.schema.json`](diff.schema.json) |
| [`store.md`](store.md) | What the kernel keeps in the store of a workspace, and for how long |
| [`secrets.md`](secrets.md) | The values of Secrets: their keys, how they are written and encrypted, and the key of the store in the keyring or its key file |
| [`events/`](events/) | CloudEvents: their attributes, the event log, the system events and the schemas of their data |
| [`runs.md`](runs.md) | Runs, Inputs and Policies: creation, idempotency keys, digest, judging and approval; plans of dry runs in [`plan.schema.json`](plan.schema.json) |
| [`plugins.md`](plugins.md) | How the kernel starts plugin programs and keeps their instances, the Plugin kind, and the official Packages |
| [`protocol/`](protocol/) | The plugin protocol: JSON-RPC messages, methods, payload schemas, errors |
| [`agent-markers.md`](agent-markers.md) | The environment variables that mark a caller as an agent |
| [`rendered.md`](rendered.md) | How the kernel renders an object: its effective spec, references, and `/rendered` |
