# Make your own kind

In this guide you make a kind `Archive`: one line in `up1x.yaml` for each folder that you want
packed, measured and sent to your storage. You write no program, only which programs to run.
Any tool with a command line becomes a kind in the same way, and from then on you, your team
and your AI agents run it with the commands that you know from
[the tutorial](getting-started.md).

You need up1x ([how to install it](install.md)) and `tar`, which your machine has. To wrap a web
API in place of a program, read [this guide](packages.md) next.

## 1. Define a kind with one step

Make a folder with something to pack:

```console
$ mkdir -p my-notes/notes my-notes/pkgs/archive
$ cd my-notes
$ echo "Water the plants." > notes/monday.txt
```

A kind comes in a [Package](concepts.md#packages), a folder with a file `up1x-package.yaml`. Write
this as `pkgs/archive/up1x-package.yaml`:

```yaml
package: { name: archive, version: 0.1.0 }
---
kind: Definition
metadata: { name: archives.archive.example.com }
spec:
  names: { kind: Archive, plural: archives }
  shorthand: archives
  schema:
    required: [folder]
    properties:
      folder: { type: string, description: The folder to pack. }
  actions:
    - name: make
      steps:
        - target: host/local
          action: exec
          with: { args: [tar, -czf, notes.tgz, "${self.spec.folder}"] }
```

- The `name` is the plural, and after it a domain name of yours, so that your kind never clashes
  with that of another.
- `shorthand` is the key under which `up1x.yaml` lists the archives.
- `schema` says what an archive may have, as a JSON Schema. up1x refuses anything else.
- `actions` is what one can do with an archive. A step runs one action of one Object, as
  `up1x run host/local exec` does: `host/local` is your machine, and its `exec` runs a program.
  `${self.spec.folder}` is the folder that you write for the archive.

List the Package and an archive in `up1x.yaml`:

```yaml
up1x: 1
project: { name: notes }
packages: [./pkgs/archive]
archives:
  notes: { folder: notes }
```

```console
$ up1x apply
create Host/local (probe)
create Project/notes
create Archive/notes
Host/local probe Succeeded in 0s (run/…5bcbd2de)
3 created
$ up1x run notes
step-1: Host/local exec Succeeded in 0s (run/…bbe68b37)
Archive/notes make Succeeded in 100ms (run/…6a1f0c52)
```

A kind with one action runs that one when you name none.

## 2. Let your editor complete it

```console
$ up1x schema sync
...
# yaml-language-server: $schema=../../.up1x/package-schema.json
```

Put that line at the start of the Package file, and again after each `---`. An editor with the
YAML language server, such as VS Code with the extension YAML of Red Hat, then offers the
targets, the actions of each with what they give, and their inputs. It marks what is wrong as
you type. Run `up1x schema sync` again after you add a kind. `up1x check` finds more, such as a
mistyped `${self.spec.foldr}`.

## 3. Read what a step gives

Replace the `actions`. The archive now goes to a folder that up1x keeps for each Object,
`${self.dir}`, and a second step measures it:

```yaml
  actions:
    - name: make
      steps:
        - target: host/local
          action: exec
          with: { args: [tar, -czf, "${self.dir}/new.tgz", "${self.spec.folder}"] }
        - name: size
          target: host/local
          action: exec
          with: { args: [sh, -c, 'wc -c < "$0"', "${self.dir}/new.tgz"], output: integer }
      outputs: { bytes: "${steps.size.outputs.value}" }
```

With `output`, `exec` gives what the program writes, here as a whole number. Later steps and the
`outputs` of the action read it by the `name` of the step. up1x knows its type, and refuses the
Run when the program writes something else.

`up1x apply` takes the new version of the kind. No Object changed, so it says nothing more:

```console
$ up1x apply
no changes
$ up1x run notes
step-1: Host/local exec Succeeded in 0s (run/…0c1f93aa)
size: Host/local exec Succeeded in 0s (run/…21fcb796)
Archive/notes make Succeeded in 200ms (run/…b6c7d2e0)
bytes: 172
```

## 4. Skip a step, pass on a password, and clean up

This is the rest of the finished file, from `schema` on. An archive may now name a token, and
goes to your storage only then:

```yaml
  schema:
    required: [folder]
    properties:
      folder: { type: string, description: The folder to pack. }
      token: { type: object, x-up1x-ref: { kind: up1x.dev/Secret }, description: The token that send.sh needs. }
  actions:
    - name: make
      description: Pack the folder, and send the archive when there is a token.
      traits: { reversibility: reversible, idempotent: true }
      steps:
        - target: host/local
          action: exec
          with: { args: [tar, -czf, "${self.dir}/new.tgz", "${self.spec.folder}"] }
        - name: size
          target: host/local
          action: exec
          with: { args: [sh, -c, 'wc -c < "$0"', "${self.dir}/new.tgz"], output: integer }
        - name: send
          when: has(self.spec.token) && steps.size.outputs.value < 1000000
          target: host/local
          action: exec
          with: { args: [sh, send.sh, "${self.dir}/new.tgz"], secrets: { TOKEN: "${self.spec.token}" } }
      finally:
        - { target: host/local, action: exec, with: { args: [rm, -f, "${self.dir}/new.tgz"] } }
      outputs: { bytes: "${steps.size.outputs.value}" }
```

- A step whose `when` does not hold is skipped, and so is one that reads what a skipped step did
  not give. The first step that fails ends the action.
- The steps of `finally` run last, also when a step failed or you cancelled the Run.
- `secrets` gives the program the value as a variable. Never put it in `args`, `env` or `stdin`. In
  the log and the outputs, `***` takes its place, if it has at least six characters.
- `traits` says what up1x cannot know of a program: that you can undo what it does, and that it
  may run again. [Below](#6-say-who-is-asked) is what that changes.

Steps run one after the other. Three keys change that, and a fourth lets one fail:

- `parallel: [...]`, as an item of its own, holds steps that run side by side.
- `needs: [size]` runs a step after `size`, in place of the item before it.
- `retry: { max: 3, backoff: 30s }` runs a step that failed again, when `traits` say
  `idempotent: true`.
- `continueOnError: true` goes on when the step fails.

`send.sh` stands for the program of your storage:

```sh
# Stands for the program that sends a file to your storage, which needs a token.
echo "sending $(basename "$1") with the token $TOKEN"
```

The file `up1x.yaml` names the Secret, and never holds its value:

```yaml
up1x: 1
project: { name: notes }
packages: [./pkgs/archive]
archives:
  notes: { folder: notes, token: { secret: storage, key: value } }
---
apiVersion: up1x.dev/v1alpha1
kind: Secret
metadata: { name: storage }
spec: {}
```

```console
$ up1x apply
...
$ up1x secret set storage
Value of secret/storage key value:
secret/storage key value set
$ up1x run notes
step-1: Host/local exec Succeeded in 0s (run/…e1720bd4)
size: Host/local exec Succeeded in 0s (run/…f05ce6b8)
send: Host/local exec Succeeded in 0s (run/…3d9a4c17)
finally-1: Host/local exec Succeeded in 0s (run/…a86e52f3)
Archive/notes make Succeeded in 300ms (run/…1f359a35)
bytes: 172
$ up1x logs notes
...
sending new.tgz with the token ***
...
```

For a password that you type at each Run, declare the input
`password: { type: string, x-up1x-sensitive: true }` under `inputs` of the action, and pass on
`"${inputs.password}"`. What a program writes for `output` is no secret: up1x stores it as it is.

## 5. Let `up1x apply` run it

An archive is made when you ask for it. Something that should be there, such as a server or a
site, is made by `up1x apply`. `lifecycle` names the action that makes it, and the one that takes
it away. These are the last lines of a kind `Site`, which unpacks a file into `public`:

```yaml
  lifecycle: { converge: publish, delete: remove }
  schema:
    required: [bundle]
    properties:
      bundle: { type: string, description: The file of a Bundle. }
  actions:
    - name: publish
      description: Unpack the bundle into public/<name>.
      traits: { reversibility: reversible, idempotent: true }
      steps:
        - { target: host/local, action: exec, with: { args: [mkdir, -p, "public/${self.metadata.name}"] } }
        - { target: host/local, action: exec, with: { args: [tar, -xf, "${self.spec.bundle}", -C, "public/${self.metadata.name}"] } }
      outputs: { folder: "public/${self.metadata.name}" }
    - name: remove
      description: Take public/<name> away.
      traits: { reversibility: reversible, idempotent: true }
      steps:
        - { target: host/local, action: exec, with: { args: [rm, -rf, "public/${self.metadata.name}"] } }
```

The file comes from a second kind, `Bundle`, whose converge packs a folder. An Object reads the
`outputs` of the converge of another through `refs`:

```yaml
up1x: 1
project: { name: my-pages }
packages: [./pkgs/web]
bundles:
  pages: { folder: pages }
sites:
  blog: { bundle: "${refs['bundle/pages'].status.outputs.file}" }
```

One `up1x apply` runs both, in that order. When you change a page, the next one runs both again, and
once you take `blog` out of the file, the next one runs `remove`:

```console
$ up1x apply
...
Bundle/pages pack Succeeded in 0s (run/…4028951e)
Site/blog publish Succeeded in 100ms (run/…d9d401a6)
4 created
```

The `folder` of a `Bundle` has `format: up1x-dir` next to its `type`, so `up1x apply` also looks at the
files in it. Its steps read `${self.spec.folder.path}`, and `${self.spec.folder.digest}`, which changes
with the files. For one file, write `format: up1x-file`.

A converge runs again at each change, so write steps that may: `mkdir -p`, not `mkdir`. The folder
`${self.dir}` is the place for the state of a tool, such as OpenTofu. It outlives the Object, and
[no backup has it](../spec/store.md#folders-of-objects).

## 6. Say who is asked

You are not asked about an action that you type yourself. You are asked when `up1x apply` runs an
action whose `traits` do not say `reversibility: reversible`; `up1x check` names such a kind. A step
that says itself that it cannot be undone, or that runs as root, asks whatever the `traits` of your
action say.

An AI agent waits for your approval in the same cases, also of what it types, and when it chose an
input of the action. `make` has no `inputs` and says that it can be undone, so an agent runs it at
once. To free another action, [allow that one](ai-agent.md#give-it-one-action-of-a-kind).

## When a step fails

`up1x logs` of the Run shows what each step wrote. `up1x run retry <run>` goes on from the step that
failed. Once `finally` ran, only `up1x run retry <run> --from-start` tries again. A second
`up1x cancel` ends a Run at once, whatever `finally` has left to do.

## Where to go next

- The finished files are in [`examples/archive`](../examples/archive/README.md) and
  [`examples/chain`](../examples/chain/README.md).
- [Turn a web API into a kind](packages.md), and share a kind with others.
- `up1x explain definition` lists everything that a Definition may have, and `up1x explain host` what
  the steps on your machine take. The exact rules are in
  [`package.md`](../spec/package.md#steps).
