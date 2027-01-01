# The Package flow

The official Package `flow` brings the kind `Workflow` of the group
`flow.up1x.dev`: steps that run actions on other objects, each as a child
Run of the Run of the Workflow. It has no plugin. Its Definition takes the steps of
its one action, `run`, from the spec
([`package.md`](../package.md#steps-from-the-spec)), and the kernel runs them
([`runs.md`](../runs.md#steps-from-the-spec-of-an-object)), so only what the steps run on starts
a plugin. The Run of the Workflow is judged for a deny of a Policy only, and each step is judged by the
Policies and the security profile as any Run, for the origin principal of the Workflow,
on the surface `orchestrator`.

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
    finally:
      - { target: command/clean, action: run }
    outputs: { notes: "${steps.notes.outputs.value}" }
    timeout: 1h
```

- `inputs` is the JSON Schema of the inputs of a Run. One without it takes none.
- `steps`: the steps, in the order they run. An item `{parallel: [...]}`
  runs its steps side by side. A step runs once every step of the item
  before it ended, or those it names in `needs`, and the steps it reads
  in `${steps.<name>...}`. It reads and needs only steps written before it, so they never
  wait for each other in a cycle: the apply refuses any other.
- A step runs `action` on `target`, written literally `<kind>/<name>`
  without `${...}`, with the inputs `with`; or it asks a person with
  `ask: {type, prompt, options}`, of `type`
  `text` or `choice` (whose `options` are the choices), and its answer is
  `steps.<name>.outputs.value`. An approval is never asked with `ask`: a
  Policy requires it of the step, such as `{ name: release-needs-approval,
  kind: Command, action: run, via: orchestrator, approve: owner }`; the
  child Run waits for it while the Workflow waits with no process for it.
  A question is asked only while no step runs or waits to run again, and
  never after a step failed without `continueOnError`: an `ask` in a `parallel` item waits for the
  steps beside it to end. A `prompt` that gives no text, such as a list, fails the step.
- `name` is optional, and unique in the Workflow. Only a step with one is read by others.
- `when`: a bool, or a CEL expression that gives one; a step whose `when` is
  false is `Skipped`, with no Run. So is one that reads an output of a step that did not
  succeed, unless its expression gives a default or asks with `has()`. An error in an
  expression fails the step.
- `retry: {max, backoff}` runs a step that failed, was cancelled or
  expired again, up to `max` times, after `backoff`, with the key
  `<run>/<name>/<try>`, and only for an idempotent action: the apply refuses any other.
  `timeout` bounds each invoke of the
  child Run in place of the timeout of its action, and may be longer: up to the `maxTimeout` of the action,
  such as 24h for `exec` of a Host. A longer one refuses the apply. Each duration is of whole hours,
  minutes and seconds, such as `1h30m`.
- `continueOnError: true`: the Workflow goes on when the step fails, and
  `steps.<name>.phase` tells how it ended.
- `finally`: steps that run once the others ended: when all succeeded, when one failed, and, once a
  step ran or a question was answered, when the Run was cancelled, went past its `timeout`, had its spec changed or had a question
  rejected or expired ([`runs.md`](../runs.md#finally)). They ask nobody.
- `outputs` are the outputs of the Run of the Workflow, without those that read what a step did not
  give. `timeout` bounds the whole Run but for `finally`, and is at most 168h: a Run past it is
  Failed with the reason `Timeout`.
- `onFailure: stop`, the only value: a step
  that fails stops the Workflow once the steps already running end, and no step starts after it. The Run
  fails with the reason `CallFailed`, a message that says why each step that
  stopped it failed and which succeeded, such as
  `step test failed: sh exited with exit code 3; the steps that succeeded: [build, lint]`, and
  the details `{failed, succeeded}`. `onFailure: compensate` and `forEach` are
  not supported yet: the apply refuses them as a value and a field that it does not know.
- A Run whose Workflow has another effective spec than the one it was judged by is Stale, after
  `finally`, which goes by the spec that was judged. Neither that nor the `timeout` changes how a Run ends whose
  steps all succeeded.

Expressions in `with`, `when`, `ask.prompt` and `outputs` are CEL, kept as
written (`x-up1x-template: false`) and evaluated when the turn of the step comes
([`expressions.md`](../expressions.md)). They read
`inputs`, the inputs of the Run, `project`, and `steps.<name>.outputs` and
`steps.<name>.phase` of the steps before, with the name of the step
written literally, such as `steps.build.outputs.image` or
`steps['check-web'].phase`; the apply refuses any other read of `steps`
and any other variable, and names that are not there: of an input, of a step, and of an output of
an action that says which it gives. What `with` holds is compared with the inputs of the action too, also where
the target writes them in its own spec, as a Command and a Workflow do, once that target is there.
A Workflow has no loop, no variable to change and
no jump: its schema has no key for them. Workflows that run each other refuse the apply, and a chain
of them stops at the depth of Runs.

The steps are the calls of the Workflow
([`rendered.md`](../rendered.md#calls-of-an-orchestrator)). A step
has the key `<run>/<name>`, or `<run>/step-<n>` without a name, and how far a Run is is told from its child Runs and its
Inputs alone, so a kernel that starts again goes on there and asks nothing twice. A redrive, `up1x run retry`,
runs again only the steps that did not succeed, and keeps the answers; once `finally` ran it needs
`--from-start`.
