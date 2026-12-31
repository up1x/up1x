# Make a kind of your own

In this guide you make a kind `Lamp` out of the web API of a lamp. Then you read the lamp
and turn it on with the commands that you know from [the tutorial](getting-started.md), and
so can an AI agent. You write no program, only YAML.

You need up1x ([how to install it](install.md)), and an API to call. The one here
is of a lamp at `http://127.0.0.1:8000/kitchen`. A `GET` of it gives `{"lit": false}`, and a
`POST` to `/on` below it turns the lamp on. Put your own API in its place, or read along.

The finished files are in [`examples/lamp`](../examples/lamp/README.md).

## 1. Define the kind

Kinds come in a [Package](concepts.md#packages), a folder with a file `up1x-package.yaml`.
Make a folder `lamps` for your workspace, and in it `pkgs/lamp/up1x-package.yaml`:

```yaml
package: { name: lamp, version: 0.1.0 }
dependencies: ["http@>=0.1.0-alpha.1"]
---
apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: lamps.lamp.example.com }
spec:
  group: lamp.example.com
  names: { kind: Lamp, plural: lamps }
  shorthand: lamps
  owner: { compose: true }
  defaultAction: show
  versions:
    - name: v1
      schema:
        spec:
          type: object
          required: [url]
          properties:
            url: { type: string, description: The address of the lamp. }
  compose:
    - id: api
      template: { apiVersion: http.up1x.dev/v1alpha1, kind: HttpApi, spec: { baseURL: "${self.spec.url}" } }
  actions:
    - name: show
      description: Say whether the lamp is lit.
      calls: [{ id: ask, child: api, action: get }]
      outputs: { lit: "${calls.ask.outputs.body.lit}" }
    - name: on
      description: Turn the lamp on.
      calls: [{ id: turn, child: api, action: post, with: { path: /on } }]
      outputs: { lit: "${calls.turn.outputs.body.lit}" }
```

The first document is the Package. Its kind `Lamp` is made of a kind that comes with
up1x, the `HttpApi` of `http`, which calls web APIs. `dependencies` says from which version of
up1x on. After the line `---` comes the kind, as a Definition:

- `group` is a domain name of yours, so that your kind never clashes with that of another.
- `shorthand` is the key under which `up1x.yaml` lists the lamps.
- `schema` says what a lamp may have. up1x refuses anything else.
- `compose` lists the Objects that a `Lamp` is made of, here one `HttpApi`. `${self.spec.url}`
  is the `url` that you write for a lamp. Such an expression may cut text too, as in
  `${self.spec.url.split('/')[2]}`, and a whole number becomes text where a field takes text;
  [`expressions.md`](../spec/expressions.md#functions-on-text) lists the functions.
- `actions` is what one can do with a lamp. `show` calls the action `get` of the `HttpApi`,
  and `on` calls `post`. `defaultAction` is what runs when you name none.

up1x compares what you write in `compose` and `with` with the kinds that you use, so a
mistyped `baseURL` or `path` is an error with its line.

A second kind goes after another `---`. When the file gets long, put Definitions in files of
their own, and name those with `definitions: ["defs/*.yaml"]` in the first document.

## 2. Use it

In the folder `lamps`, write an `up1x.yaml` that lists the Package and two lamps:

```yaml
up1x: 1
project: { name: lamps }
packages: [./pkgs/lamp]
lamps:
  kitchen: { url: "http://127.0.0.1:8000/kitchen" }
  desk: { url: "http://127.0.0.1:8000/desk" }
```

Apply it, and ask the lamp in the kitchen:

```console
$ up1x apply
create Host/local (probe)
create Project/lamps
create Lamp/desk
create Lamp/kitchen
Host/local probe Succeeded in 100ms (run/…2f0c4b1e)
4 created
$ up1x run kitchen
Lamp/kitchen show Succeeded in 100ms (run/…188be99d)
lit: false
```

You never wrote that `show` only reads. up1x knows it from the `get` that it calls, and so it
runs without a question. A `post` may do anything, so `on` asks first:

```console
$ up1x run kitchen on
run/…7bf76d1c: on of Lamp/kitchen, asked by user:dev
  why: HttpApi/kitchen-api: it cannot be undone
  ...
Approve run/…7bf76d1c? [y = yes, n = reject, Enter = later] y
Lamp/kitchen on Succeeded in 100ms (run/…7bf76d1c)
lit: true
```

The lamps are now in `up1x get lamps` and `up1x status`, `up1x explain lamp` describes them,
and each time that one was turned on is in `up1x get runs`.

## 3. Say who needs no question

A lamp is harmless, so let people turn it on at once. Add a Policy to `up1x.yaml`, and apply
it. It names `HttpApi` and `post` too, as the call inside `on` counts as well, and so frees
every other `post` of an `HttpApi` in this workspace:

```yaml
policies:
  - { name: people-turn-lamps-on, kind: [Lamp, HttpApi], action: [on, post], allow: true }
```

```console
$ up1x run desk on
Lamp/desk on Succeeded in 100ms (run/…ecb16c94)
lit: true
```

An AI agent may read the lamps, and still waits for you to turn one on, because the Policy
does not name it:

```console
$ UP1X_AGENT=1 up1x run desk
Lamp/desk show Succeeded in 0s (run/…58decb08)
lit: true
$ UP1X_AGENT=1 up1x run desk on
Lamp/desk on awaits approval (run/…10cd8ec3); run: up1x approve 01a2b75e-5804-734a-8e65-1caf10cd8ec3
```

Over [`up1x mcp --action-tools`](ai-agent.md#without-a-shell), it gets the tools `lamp_show`
and `lamp_on`.

## Wrap a tool with a command line

A Command takes the place of the `HttpApi`. For a program `lampctl <lamp> on`, name `exec` in
place of `http` under `dependencies`, and give a lamp an `id` in place of the `url`.
Write `defaultAction: on`, and at the end:

```yaml
  compose:
    - id: cli
      template:
        apiVersion: exec.up1x.dev/v1alpha1
        kind: Command
        spec:
          inputs: { properties: { state: { type: string } } }
          env: { LAMP: "${self.spec.id}" }
          script: lampctl "$LAMP" "$UP1X_INPUT_STATE"
  actions:
    - name: on
      calls: [{ id: turn, child: cli, action: run, with: { state: "on" } }]
```

What the program prints is in the log of its own Run, which `up1x get runs` lists as one of
`kitchen-cli`.

> [!NOTE]
> A kind made of other kinds cannot be a [source of Secrets](../spec/secrets.md) yet.

## Share it

Put the Package at the top of a git repository of its own, check it there with
`up1x package build`, and push a tag with its version, such as `v0.1.0`. Others then list the
repository, with the versions that they accept:

```yaml
packages:
  - github.com/you/lamp@^0.1
```

A Package from elsewhere may bring programs, so up1x asks each of them once whether they
trust it, and shows what it may do.

For a new version, change `version` in `up1x-package.yaml`, and push the tag of that version.

## Where to go next

- [The README of `http`](../plugins/http/README.md) shows how to call an API that needs a
  password or a token.
- [How up1x works](concepts.md#compositions) shows a kind that people can stop.
- `up1x explain definition` lists everything that a Definition may have. The exact rules are in
  [`package.md`](../spec/package.md). A Package with a program of its own, a plugin, starts at
  [`plugins.md`](../spec/plugins.md).
