# Get started with up1x

In this tutorial you run a command and a web server from one file, change them, and make
a dangerous command ask you first. At the end you remove everything again.

You need:

- up1x on Linux or macOS ([how to install up1x](install.md));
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

`up1x apply` makes real what the file says:

```console
$ up1x apply
  + host/local
  + command/hello

  ✓ host/local probe        0.1s

✓ applied: 2 created
```

Now run the command:

```console
$ up1x run hello
hello from up1x
✓ command/hello succeeded in 0.0s
```

`Host/local` is your own machine. Whatever up1x does is a Run, with an id and
a log: `up1x get runs` lists them.

## 2. Start a web server

The end of `up1x.yaml` has a web server as a comment. Remove the `# ` in front of its
lines. The file then has:

```yaml
services:
  web:
    backend: docker
    image: nginx:1.27-alpine
    ports: ["127.0.0.1:8080:80"]
```

Without Docker, use `backend: process`, and a `command` of yours in place of `image` and
`ports`.

Apply the file:

```console
$ up1x apply
  + service/web

  ✓ service/web apply       0.3s

✓ applied: 1 created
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

With `--dry-run`, `up1x apply` only shows what it would do, also with the Project, which is the
file as a whole. Without it, it does that:

```console
$ up1x apply --dry-run
  ~ project/my-site
  ~ service/web              runs apply
      ports: ["127.0.0.1:8080:80"] -> ["127.0.0.1:8090:80"]

✓ dry run: 2 to update
$ up1x apply
  ~ service/web
      ports: ["127.0.0.1:8080:80"] -> ["127.0.0.1:8090:80"]

  ✓ service/web apply       0.4s

✓ applied: 1 updated
```

The web server now answers at port 8090. To go back, change the file back to 8080, and
apply it again:

```console
$ up1x apply
...
  ✓ service/web apply       0.4s

✓ applied: 1 updated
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
  - { name: ask-before-reset, kind: Command, action: run, when: "object.metadata.name == 'reset'", approve: owner }
```

Now up1x shows what will run, and why it asks:

```console
$ up1x apply
  + command/reset

✓ applied: 1 created
$ up1x run reset
? command/reset needs your approval             c79705ee
  because    the Policy ask-before-reset asks first
  asked by   user:dev
  runs       as you; cannot be undone
  spec       argv: echo 'the database is empty'
             ...

Run it? [y = yes, n = reject, Enter = later] y
the database is empty
✓ command/reset succeeded in 0.0s
```

`n` rejects the Run, and nothing runs. With Enter alone it goes on waiting, and up1x prints the
`up1x approve` command that answers it later.

## 5. Let an agent ask, and approve it yourself

up1x recognizes AI agents such as Claude Code by a variable that they set. Set one
yourself to see what an agent sees. Its Run waits, and the command exits with code 4:

```console
$ UP1X_AGENT=1 up1x run reset
? command/reset awaits approval; run: up1x approve d0b8a9b9
```

An agent cannot approve it. You can, with the id that your own command printed:

```console
$ UP1X_AGENT=1 up1x approve d0b8a9b9
...
✗ an agent never answers an approval; the owner answers with up1x approve from their own terminal (AgentAnswer)
$ up1x approve d0b8a9b9
? command/reset needs your approval             d0b8a9b9
  because    nothing says that it can be undone
  because    agent:dev asks for it
  because    the Policy ask-before-reset asks first
  asked by   agent:dev
  ...

Run it? [y = yes, n = reject, Enter = later] y
the database is empty
✓ command/reset succeeded in 0.0s
```

`up1x approve` without an id asks about all that waits, one Run after the other.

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
  ✓ service/web remove      0.1s

✓ 4 deleted
still in the files, so the next up1x apply makes them again: command/hello, command/reset, service/web
```

The web server is gone, and you can delete the folder. The log of what ran stays in
`~/.up1x`, and the image in Docker.

## When something goes wrong

- `up1x status` shows first what waits for your answer, what failed the last time, and what is not
  ready, each with why or with the command to run next. That also tells of what a schedule ran at night.
- `up1x logs <name>` shows what a command or a workflow printed the last time, such as
  `up1x logs hello`. For one before that, `up1x get command/hello --runs` lists them all, and
  `up1x logs <id>` shows the one with that id.
- `up1x check` finds likely mistakes in your files.
- `up1x doctor` finds what may be wrong with the workspace and your machine.

## Where to go next

- [Make your own kind](kinds.md) out of a tool that you use, or [out of a web API](packages.md), and
  run it with the same commands.
- [Chain steps into a workflow](workflows.md), which runs your commands in order and asks in between.
- [How up1x works](concepts.md) explains Policies, Secrets, and commands that you can run
  from any folder.
- `up1x explain command` and `up1x explain service` list what each may have.
- The finished file is in [`examples/runtime`](../examples/runtime/README.md), and the
  [README](../README.md#read-more) leads to schedules and more.
