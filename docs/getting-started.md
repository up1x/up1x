# Get started with up1x

In this tutorial you run a command and a web server from one file, change them, and make
a dangerous command ask you first. At the end you remove everything again.

You need:

- up1x and `git` on Linux or macOS ([how to install up1x](install.md));
- Docker 25 or later, from step 2 on.

## 1. Run a command

Make a folder, and let up1x write a first file in it:

```console
$ mkdir my-site
$ cd my-site
$ up1x init
wrote /home/dev/my-site/up1x.yaml; in its folder, run next:
  up1x apply
  up1x run hello
```

The new `up1x.yaml` has one command:

```yaml
commands:
  hello:
    description: Say hello.
    argv: [echo, hello from up1x]
```

It also lists the Package `exec`, the plugin that runs commands. up1x runs no plugin
before you trust the folder, so the first `up1x apply` asks. Answer `y`: it fetches the
Package, shows what it may do on your machine, and makes real what the file says.

```console
$ up1x apply
you have not trusted the workspace /home/dev/my-site on this machine yet
its files install Packages, whose programs run on this machine:
  exec@^0.1.0-alpha.1
Trust it as it is now? [y/N] y
added exec 0.1.0-alpha.1 (exec@^0.1.0-alpha.1)
  ...
create Host/local (probe)
create Project/my-site
create Command/hello
Host/local probe Succeeded in 100ms (run/…bcb212d3)
3 created
```

Now run the command:

```console
$ up1x run hello
hello from up1x
Command/hello run Succeeded in 0s (run/…b251114b)
```

`Host/local` is your own machine. Whatever up1x does is a Run, with an id such as
`b251114b` and a log.

## 2. Start a web server

The end of `up1x.yaml` has a web server as a comment. Remove the `# ` in front of its
lines, and in front of `- runtime`, the Package that runs services. The file then has:

```yaml
packages:
  - exec@^0.1.0-alpha.1
  - runtime@^0.1.0-alpha.1
```

```yaml
services:
  web:
    backend: docker
    image: nginx:1.27-alpine
    ports: ["127.0.0.1:8080:80"]
```

Without Docker, use `backend: process`, and a `command` of yours in place of `image` and
`ports`.

Apply the file. It has a new Package, so up1x shows what that may do, and asks:

```console
$ up1x apply
...
Install these Packages? [y/N] y
update Project/my-site
  replace /packages ["exec@^0.1.0-alpha.1","runtime@^0.1.0-alpha.1"]
  add /services {"web":{"backend":"docker","image":"nginx:1.27-alpine","ports":["127.0.0.1:8080:80"]}}
create Service/web (apply)
Service/web apply Succeeded in 300ms (run/…24828f9b)
1 created, 1 updated
```

The first time takes longer, as Docker downloads the image. Now open
<http://127.0.0.1:8080>, which says "Welcome to nginx!".

## 3. Change the port, and change it back

Give the web server the port 8090:

```yaml
services:
  web:
    backend: docker
    image: nginx:1.27-alpine
    ports: ["127.0.0.1:8090:80"]
```

With `--dry-run`, `up1x apply` only shows what it would do. Without it, it does that:

```console
$ up1x apply --dry-run
update Project/my-site
  replace /services/web/ports ["127.0.0.1:8090:80"]
update Service/web (apply)
  replace /ports ["127.0.0.1:8090:80"]
$ up1x apply
...
Service/web apply Succeeded in 400ms (run/…107b7b13)
2 updated
```

The web server now answers at port 8090. To go back, change the file back to 8080, and
apply it again:

```console
$ up1x apply
...
Service/web apply Succeeded in 400ms (run/…39cd350b)
2 updated
```

## 4. Ask before a dangerous command

Add a command `reset`. Here it only prints a line, but think of one that empties your
database:

```yaml
commands:
  hello:
    description: Say hello.
    argv: [echo, hello from up1x]
  reset:
    description: Empty the database.
    argv: [echo, the database is empty]
```

At the end of the file, add a Policy, a rule about what may run. This one makes `reset`
wait for the approval of the owner, which is you:

```yaml
policies:
  - { name: ask-before-reset, kind: Command, action: run, if: "object.metadata.name == 'reset'", approve: owner }
```

Now up1x shows what will run, and why it asks:

```console
$ up1x apply
...
create Command/reset
1 created, 1 updated
$ up1x run reset
run/…c79705ee: run of Command/reset, asked by user:dev
  why: the Policy ask-before-reset asks first
  spec:
    argv: ["echo","the database is empty"]
    ...
Approve run/…c79705ee? [y/N] y
the database is empty
Command/reset run Succeeded in 0s (run/…c79705ee)
```

## 5. Let an agent ask, and approve it yourself

up1x recognizes AI agents such as Claude Code by a variable that they set. Set one
yourself to see what an agent sees. Its Run waits, and the command exits with code 4:

```console
$ UP1X_AGENT=1 up1x run reset
Command/reset run awaits approval (run/…d0b8a9b9); run: up1x approve 01a2b75a-d3f6-702b-9361-1b94d0b8a9b9
```

An agent cannot approve it. You can, with the id that your own command printed:

```console
$ UP1X_AGENT=1 up1x approve 01a2b75a-d3f6-702b-9361-1b94d0b8a9b9
...
up1x: Denied (-32010, AgentAnswer): an agent never answers an approval; the owner answers with up1x approve from their own terminal
$ up1x approve 01a2b75a-d3f6-702b-9361-1b94d0b8a9b9
run/…d0b8a9b9: run of Command/reset, asked by agent:dev
  why: it cannot be undone
  why: agent:dev asks for it
  why: the Policy ask-before-reset asks first
  ...
Approve run/…d0b8a9b9? [y/N] y
Command/reset run Succeeded in 0s (run/…d0b8a9b9)
```

An agent waits like this for every command, also for `hello`. After
`up1x trust --agents`, agents run `hello` at once in this folder, and `reset` still asks
you. [Look first](ai-agent.md#let-it-run-what-it-writes) at what an agent changed.

## 6. Remove everything

```console
$ up1x delete --all
KIND      NAME    REVERSIBLE   EFFECT
Command   hello   yes          up1x only forgets it and runs nothing
Command   reset   yes          up1x only forgets it and runs nothing
Host      local   yes          up1x only forgets it and runs nothing
Service   web     yes          Stop the program and remove its container or service. Volumes stay.

4 objects will be deleted. Delete them all? [y/N] y
Service/web remove Succeeded in 100ms (run/…eb39aae6)
still in the files, so the next up1x apply makes them again: Command/hello, Command/reset, Service/web
```

The web server is gone, and you can delete the folder. The log of what ran stays in
`~/.up1x`, and the image in Docker.

## When something goes wrong

- `up1x status` shows what is not ready and why, and what waits for your answer.
- `up1x logs <run>` shows the log of a Run, such as `up1x logs b251114b`.
- `up1x check` finds likely mistakes in your files.
- `up1x doctor` finds what may be wrong with the workspace and your machine.

## Where to go next

- [Make a kind of your own](packages.md) out of a web API or a tool that you use, such as
  a lamp, and run it with the same commands.
- [How up1x works](concepts.md) explains Policies, Secrets, and commands that you can run
  from any folder.
- `up1x explain command` and `up1x explain service` list what each may have.
- The finished file is in [`examples/runtime`](../examples/runtime/README.md), and the
  [README](../README.md#read-more) leads to schedules, workflows and more.
