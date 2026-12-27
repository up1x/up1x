# up1x

**One interface for all your tools.** Describe a command, a container, a schedule, a web API or a tool of your own as an object in YAML. You, your team and your AI agents then use them all in the same way: see what a change will do, run it, approve it and read its log.

By default, up1x asks you first before it deletes data, runs as root, or runs what an AI agent
wrote.

It is for developers on Linux and macOS, alone or with an AI agent.

> [!NOTE]
> up1x is in alpha. Its file format, `v1alpha1`, may change in any version, so do not
> use it in production yet. `up1x serve`, which shares a workspace between people, is
> experimental.

## Example

This `up1x.yaml` has a command, a web server in a container, and a lamp with a web API:

```yaml
up1x: 1
project: { name: home }
packages: [exec@^0.1.0-alpha.1, runtime@^0.1.0-alpha.1, http@^0.1.0-alpha.1, ./pkgs/lamp]

commands:
  disk: { argv: [df, -h, /] }

services:
  web: { backend: docker, image: nginx:1.27-alpine, ports: ["127.0.0.1:8080:80"] }

lamps:
  kitchen: { url: "http://127.0.0.1:8000/kitchen" }
```

up1x knows no lamps. `Lamp` is a kind of your own, which
[a few lines of YAML](docs/packages.md) make out of the web API of the lamp. Here they are in
`./pkgs/lamp`, a copy of [`examples/lamp/pkgs/lamp`](examples/lamp/pkgs/lamp/). From there on it
is used like the rest:

```sh
up1x apply            # starts the web server, after you said yes to the Packages
up1x run disk         # runs the command
up1x run kitchen      # asks the lamp whether it is lit
up1x run kitchen on   # turns it on, once you approved it
up1x status           # shows them all, and what waits for your answer
up1x get runs         # shows what ran, and who asked for it
up1x apply --dry-run  # after a change of the file, only shows what it would do
```

An AI agent uses the same commands, or gets them as tools over MCP. It may read the lamp, and
waits for you before it turns it on.

## Install

```sh
curl -fsSL https://raw.githubusercontent.com/up1x/up1x/main/install.sh | UP1X_VERSION=0.1.0-alpha.1 sh
```

This puts the program into `~/.local/bin`. [Install up1x](docs/install.md) has what you
need first, other ways, and how to update and remove it.

[Releases](https://github.com/up1x/up1x/releases) has a release for up1x and one for each
plugin. You only need the one of up1x: it fetches a plugin when your file names it.

## Read more

| I want to ... | Read ... |
| --- | --- |
| try up1x step by step | [Get started](docs/getting-started.md) |
| use a web API or a tool of my own with it | [Make a kind of your own](docs/packages.md) |
| install, update or remove up1x | [Install](docs/install.md) |
| understand its words, such as Object, Run and Policy | [How up1x works](docs/concepts.md) |
| use it from an AI agent | [Use up1x from an AI agent](docs/ai-agent.md) |
| copy an example | [`examples`](examples/) |
| look up a command or a field | `up1x help`, or `up1x explain service` |
| run commands, here or on another machine | [`exec`](plugins/exec/README.md) |
| run services, with Docker or without | [`runtime`](plugins/runtime/README.md) |
| call a web API | [`http`](plugins/http/README.md) |
| run something on a schedule or an event | [`events`](plugins/events/README.md) |
| chain steps into a workflow | [`flow`](plugins/flow/README.md) |
| share a workspace with other people | [Running a server](docs/serve.md) |
| write a plugin or a client | [`spec`](spec/README.md) |
| work on up1x itself | [Contributing](CONTRIBUTING.md) |
| report a vulnerability | [Security policy](SECURITY.md) |

## License

Apache License 2.0. See [LICENSE](LICENSE).
