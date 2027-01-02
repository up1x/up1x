# How up1x works

This page explains the words that up1x uses, in the order in which you meet them. To try
them first, follow [the tutorial](getting-started.md).

| Word | In one line |
| --- | --- |
| Object | A thing that you declare, such as a command, a web server or a lamp |
| Workspace | A folder with an `up1x.yaml` |
| Package | What brings the kinds of Objects, and the plugin that does the work |
| Action | What can be done with an Object, such as `run` |
| Run | One time that an Action is done, with a log |
| Policy | A rule about which Runs are allowed, denied, or ask first |
| Secret | A value, such as a password, that is kept encrypted and hidden in logs |
| Composition | A kind that you make from other kinds |

## Objects

An Object is a thing that you declare in `up1x.yaml`. It has a kind and a name. These are
a Command called `hello` and a Service called `web`:

```yaml
commands:
  hello:
    argv: [echo, hello from up1x]
services:
  web:
    backend: docker
    image: nginx:1.27-alpine
```

On the command line it is `<kind>/<name>`, as in `up1x get service/web`.
`up1x explain service` lists what a Service may have.

`up1x apply` makes real what the file says: it starts `web`, and changes it when the file
changed. What you take out of the file, the next apply takes away.

If you know Kubernetes, write each Object as a manifest instead. `up1x.yaml` then only says
where they are:

```yaml
up1x: 1
project: { name: my-site }
include: ["manifests/*.yaml"]
```

This is `manifests/hello.yaml`:

```yaml
apiVersion: exec.up1x.dev/v1alpha1
kind: Command
metadata: { name: hello }
spec:
  argv: [echo, hello from up1x]
```

## Workspaces

A folder with an `up1x.yaml` is a workspace. A command uses the one of the folder where you
are, or the nearest one above it. For what belongs to no folder, up1x keeps two kinds of
workspaces in `~/.up1x`, which you use from anywhere:

| For | Make it with | Then |
| --- | --- | --- |
| commands that you want everywhere | `up1x -g init` | `up1x -g apply`, `up1x -g run hello` |
| a project such as your lamps | `up1x -p lamps init` | `up1x -p lamps apply`, `up1x -p lamps run hello` |

A command runs in the folder of its workspace. With `runIn: caller` it runs where you are, so
one `format` in the workspace of `-g` does for every folder.

`-p` finds every project on your machine by its name, also one in a folder of its own.
`up1x workspace list` shows them.

An object need not be in a file of the workspace. `up1x apply -f job.yaml` stores what the
manifests in `job.yaml` declare, also with `-g` or `-p`, and takes nothing away; `up1x delete`
does. It is then only in the store. You run a command among them as one of your files, but an
`allow` does not count for it. To keep it for good, name the file under `include`.

## Packages

Kinds come in Packages. Five are part of up1x, so their kinds are there in every workspace:
[`exec`](../plugins/exec/README.md) has the kind Command, [`runtime`](../plugins/runtime/README.md)
the kind Service, and [`events`](../plugins/events/README.md), [`flow`](workflows.md)
and [`http`](../plugins/http/README.md) have those for schedules, workflows and web APIs. Others you
list under `packages`: a folder of your own, such as [`./pkgs/lamp`](packages.md), or a git
repository.

A Package from a git repository may have a plugin, a program that does the work on your
machine. So up1x asks whether you trust it, and shows what it may do. `up1x.lock` keeps the
exact versions of those Packages; commit it with `up1x.yaml`. What is in the folder itself
needs no trust, as with `make`: you say yes by typing `up1x apply`. In a folder of somebody
else, look first with `up1x check` and `up1x apply --dry-run`, which run nothing of it.

## Actions and their traits

An Action is something that you can do with an Object. A Command has the Action `run`; a
Service has `apply` and `remove`, which `up1x apply` and `up1x delete` call for you.

Each Action has traits, which say what it does to the world. By them up1x decides when to
ask you:

| Trait | What it says |
| --- | --- |
| `effect` | whether it reads or writes |
| `reversibility` | whether it can be undone |
| `privilege` | whether it runs as root |
| `runsPrograms` | whether it runs a program that somebody chose |

The author of a Package writes the traits. One that is left out counts as the most
dangerous: `echo` is "irreversible" for up1x, because nobody can know what a command does.

## Runs

Whatever up1x does is a Run: a command, the start of a service, its removal. Each has an
id, a phase and a log.

```console
$ up1x get runs
RUN        TARGET          ACTION   PHASE       BY          WHEN     TOOK
bee03fb2   host/local      probe    Succeeded   user:dev    1s ago   0.0s
...
53a37448   command/hello   run      Succeeded   user:dev    1s ago   0.0s
...
a87744a4   command/reset   run      Succeeded   agent:dev   0s ago   0.0s
$ up1x logs 53a37448
hello from up1x
```

`BY` says who asked for it: you, an agent of yours, or a Trigger. A step of a Workflow is a Run
too, which `up1x get runs --all` also shows.

## Schedules and the kernel

The kernel is the program behind the commands. A command starts it, and it stops 10 minutes
after the last one. A schedule or a [Trigger](../plugins/events/README.md) works only while it
runs, so `up1x apply` offers to keep it running as a service of your user. `up1x kernel
install-service` does the same, and with `--uninstall` removes the service.

Each workspace has its own kernel. Put small schedules of your own in the workspace for
commands that you want everywhere (`up1x -g`): one service is then enough.

## Policies and approval

Without a Policy, up1x asks you before it does something that cannot be undone, such as
removing a Volume with its data, or something as root. It also asks before it runs a program
that an AI agent wrote. A command that you type yourself runs at once: you already decided.

A Policy changes that. It can ask (`approve`), refuse (`deny`), or let something go without
a question (`allow`):

```yaml
policies:
  - { name: ask-before-reset, kind: Command, action: run, when: "object.metadata.name == 'reset'", approve: owner }
  - { name: agents-never-deploy, kind: Command, action: run, by: "agent:dev", when: "object.metadata.name == 'deploy'", deny: only a person deploys }
```

When a Run asks, `up1x status` shows it and `up1x approve` answers it. The approval is for
exactly what up1x showed: when the Object changes meanwhile, the Run ends without doing
anything.

> [!NOTE]
> On your own machine, Policies protect you from mistakes, not from an attacker. A program
> that runs as you can do all that you can. That an Action does not become root is enforced on
> Linux only; macOS has no way to do so.

## Secrets

A Secret holds a value, such as a password. The file names it, and never has the value:

```yaml
commands:
  whoami:
    script: echo "token $TOKEN"
    secrets: { TOKEN: { secret: gh, key: value } }
---
apiVersion: up1x.dev/v1alpha1
kind: Secret
metadata: { name: gh }
spec: {}
```

After `up1x apply`, give it the value. `up1x secret set gh` asks for it, and up1x stores it
encrypted. In a log it shows as `***`, if it has at least six characters:

```console
$ up1x run whoami
token ***
✓ command/whoami succeeded in 0.0s
```

## Compositions

A Composition is a kind of your own, made of other kinds. This one, `Site`, makes a Service
from a port. It is the last part of a Definition that also has `shorthand: sites`, and a schema
with `port` and with `suspend`, which is `false` by default:

```yaml
compose:
  - id: web
    template:
      apiVersion: runtime.up1x.dev/v1alpha1
      kind: Service
      spec:
        backend: docker
        image: nginx:1.27-alpine
        ports: ["127.0.0.1:${self.spec.port}:80"]
        suspend: "${self.spec.suspend}"
```

With that Definition, `sites: { blog: { port: 8080 } }` is all that your `up1x.yaml` needs. The Service is
called `blog-web`, and belongs to `blog`: you stop `blog`, not the Service by itself.

```console
$ up1x stop site/blog
  ~ site/blog
      suspend: false -> true

  ✓ site/blog converge      0.3s

✓ 1 updated
```

That works because `Site` has a field `suspend` and passes it on in its last line. Do the
same in a kind that people should be able to stop.
[Turn a web API into a kind](packages.md) shows a whole one. What a kind does need not come from
other kinds: its actions are [steps](kinds.md), which run any program.

## Where to go next

- [Use up1x from an AI agent](ai-agent.md)
- [Make your own kind](kinds.md) out of a tool, or [out of a web API](packages.md)
- The exact rules are in [`spec`](../spec/README.md), those of Policies in
  [`runs.md`](../spec/runs.md#policies).
