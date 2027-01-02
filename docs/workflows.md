# Chain steps into a workflow

A `Workflow` runs actions of other objects one after the other or side by side, asks you in
between, and cleans up at the end. This page writes one that releases a small project.

You need [up1x](install.md) and a folder with an `up1x.yaml`, as in
[Get started](getting-started.md).

## Write the steps

```yaml
workflows:
  release:
    inputs: { required: [version], properties: { version: { type: string } } }
    steps:
      - { name: build, target: command/build, action: run, with: { version: "${inputs.version}" } }
      - parallel:
          - { name: test, target: command/test, action: run }
          - { name: lint, target: command/lint, action: run }
      - { name: notes, ask: { type: text, prompt: "Notes for ${inputs.version}?" } }
      - { name: deploy, target: command/deploy, action: run, with: { version: "${inputs.version}" } }
      - { name: tell, target: command/tell, action: run, with: { text: "${steps.notes.outputs.value}" }, continueOnError: true }
    finally:
      - { target: host/local, action: exec, with: { argv: [rm, -rf, build] } }
    outputs: { told: "${steps.tell.phase}" }
    timeout: 1h
```

The Commands that it names go in the same file. [`examples/flow`](../examples/flow/README.md) is
a whole workspace.

- A step runs an `action` of a `target`, as `up1x run command/build run` does, and gives it the
  inputs in `with`.
- A step reads what the steps before it gave, as `steps.<name>.outputs`, and how they ended, as
  `steps.<name>.phase`. [`exec` of `host/local`](../plugins/exec/README.md#a-value-from-a-program)
  runs a program and gives what it writes, as a number or an object too.
- `when` says whether a step runs: `when: steps.test.phase == 'Succeeded'`.
- `finally` runs once the others ended, also when one failed or you cancel the Run with
  `up1x cancel <name>`.
- `retry: { max: 2, backoff: 30s }` runs a step that failed again. Only an action that may run
  twice without harm takes it, which its kind says.
- `timeout` of a step replaces that of its action, up to 24h for a Command.

`up1x check` finds a name that is not there, in an input, an output or a step, and names its line.

## Run it

```sh
up1x apply
up1x run release --with version=1.2.0
```

At a terminal it asks its question in place. Elsewhere it prints the `up1x approve` command that
answers, and exits with 4. A line tells how each step ended, and of one that failed also why:

```console
$ up1x run release --with version=1.2.0
  ✓ build      command/build         0.1s
  ✗ test       command/test          0.1s   exit code 1
      1 test failed
  ✓ lint       command/lint          0.1s
  - notes                                   skipped
  - deploy     command/deploy               skipped
  - tell       command/tell                 skipped
  ✓ finally-1  host/local exec       0.0s

✗ workflow/release failed at test after 0.3s
  start over:     up1x run retry a13b790f --from-start
  the whole log:  up1x logs a13b790f
```

Without a `finally`, `up1x run retry <run>` goes on with the steps that did not succeed, and keeps
your answers.

## Approve a step first

An approval is a Policy on what the step runs, not a question:

```yaml
policies:
  - { name: ask-before-deploy, kind: Command, action: run, via: orchestrator, when: "object.metadata.name == 'deploy'", approve: owner }
```

The Workflow then waits at `deploy` until you say yes: for up to a day, or as long as its `timeout`
leaves it, here an hour for the whole Run.

## Where to go next

- [Run it on a schedule or an event](../plugins/events/README.md).
- [Make your own kind](kinds.md), whose actions are such steps.
- `up1x explain workflow` lists every field, and [`spec/official/flow.md`](../spec/official/flow.md)
  has every rule.
