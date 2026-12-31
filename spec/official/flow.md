# The Package flow

The official Package `flow` brings the kind `Workflow` of the group
`flow.up1x.dev`: steps that run actions on other objects, each as a child
Run of the Run of the Workflow. Its action `run` orchestrates
([`runs.md`](../runs.md#runs-of-an-orchestrator)): the Run of the Workflow is
judged for a deny of a Policy only, and each step is judged by the Policies
and the security profile as any Run, for the origin principal of the Workflow,
on the surface `orchestrator`. Its plugin holds the permission `runs:create:*`.

```yaml
workflows:
  release:
    inputs: { properties: { version: { type: string } } }
    steps:
      - { name: build, target: command/build, action: run, with: { tag: "${inputs.version}" } }
      - { name: notes, ask: { type: text, prompt: "Notes for ${inputs.version}?" } }
      - { name: deploy, target: command/deploy, action: run, with: { tag: "${inputs.version}" } }
      - parallel:
          - { name: tell, target: command/tell, action: run, with: { text: "${steps.notes.outputs.value}" }, continueOnError: true }
          - { name: check, target: command/check, action: run }
    outputs: { notes: "${steps.notes.outputs.value}" }
    timeout: 1h
```

- `steps`: the steps, in the order they run. An item `{parallel: [...]}`
  runs its steps side by side. A step runs once every step of the item
  before it ended, or those it names in `needs`, and the steps it reads
  in `${steps.<name>...}`. Steps that depend on each other in a cycle
  refuse the apply.
- A step runs `action` on `target`, written literally `<kind>/<name>`
  without `${...}`, with the inputs `with`; or it asks a person with
  `ask: {type, prompt, options}`, through `input/request`, of `type`
  `text` or `choice` (whose `options` are the choices), and its answer is
  `steps.<name>.outputs.value`. An approval is never asked with `ask`: a
  Policy requires it of the step, such as `{ name: release-needs-approval,
  kind: Command, action: run, via: orchestrator, approve: owner }`; the
  child Run waits for it while the Workflow waits with no invoke open.
  A question is asked only while no step runs or waits to run again, and
  never after a step failed: an `ask` in a `parallel` item waits for the
  steps beside it to end. `input/request` takes no idempotency key, so a
  plugin that stops between asking and keeping the Input in its
  checkpoint asks the same question again on its next invoke.
- `when`: a bool, or a CEL expression that gives one; a step whose `when` is
  false is `Skipped`, with no Run.
- `retry: {max, backoff}` runs a step that failed, was cancelled or
  expired again, up to `max` times, after `backoff`, with the key
  `<run>/<name>/<try>`; the kernel allows it only for an idempotent
  action. `timeout`, in whole milliseconds, bounds each invoke of the
  child Run in place of the timeout of its action (`timeoutMs` of
  `run/create`), and may be longer: up to the `maxTimeout` of the action,
  such as 24h for `exec` of a Host. A longer one refuses the apply.
- `continueOnError: true`: the Workflow goes on when the step fails, and
  `steps.<name>.phase` tells how it ended.
- `outputs` are the outputs of the Run of the Workflow. `timeout` bounds
  the whole Run (`timeoutFrom`). `onFailure: stop`, the default: a step
  that fails stops the Workflow once the steps already running end; it
  fails with the reason `StepFailed`, a message that says why each step that
  stopped it failed, such as `step test failed: sh exited with exit code 3`, and the
  details `{failed, succeeded}` that name the steps. A step fails too when an expression of it
  fails, or `run/create` or `input/request` refuses it. Each invoke
  learns how the steps already started went before it starts another, so
  no step starts after a failure it could know of. `onFailure: compensate` and `forEach` are
  not supported yet: the apply refuses them.

Expressions in `with`, `when`, `ask.prompt` and `outputs` are CEL, kept as
written (`x-up1x-template: false`) and evaluated by the plugin as the
kernel evaluates its own ([`expressions.md`](../expressions.md)). They read
only `inputs`, the inputs of the Run, and `steps.<name>.outputs` and
`steps.<name>.phase` of the steps that ended, with the name of the step
written literally, such as `steps.build.outputs.image` or
`steps['check-web'].phase`; the apply refuses any other read of `steps`
and any other variable. A Workflow has no loop, no variable to change and
no jump: its schema has no key for them. A Workflow never names itself
as a target, and Workflows that run each other stop at the depth of Runs.

The plugin names a call `{target, action, retry}` for each step that runs
an action ([`rendered.md`](../rendered.md#calls-of-an-orchestrator)). A step
has the key `<run>/<name>`, and the checkpoint of the Run keeps the steps
started, the Inputs asked for and the tries, so that an invoke after a
wait or a restart learns how each step went from `run/create` with its
key. A redrive runs again only the steps that did not succeed; a step
that asks asks again.
