# flow

The Package `flow`: the kind `Workflow` in the group `flow.up1x.dev`. A
Workflow runs steps on other objects, each as a child Run that the
Policies judge as any Run: in the order they are written, side by side in
a `parallel` item, after a question to a person, and past a step that may
fail. Its contract is in
[`spec/official/flow.md`](../../spec/official/flow.md#the-package-flow).

```yaml
policies:
  - { name: release-needs-approval, kind: Command, action: run, via: orchestrator, when: "object.metadata.name == 'deploy'", approve: owner }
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
    outputs: { tell: "${steps.tell.phase}" }
    timeout: 1h
```

- The Commands `build`, `deploy`, `tell` and `check` have to be in the files too.
  [`examples/flow`](../../examples/flow/README.md) is a whole workspace.
- `up1x run workflow/release --with version=v1.2` runs it. At a terminal it asks
  the question, and later for the approval of `deploy`, in place. Elsewhere it
  prints the `up1x approve` command that answers, and exits with 4 once nothing
  else runs.
- `up1x approve <step>` at a terminal goes on with the whole workflow after a yes, and
  asks about its next steps in place.
- A line tells how each step ended. Of one that failed it also shows the end of the log and
  the error, and `next:` names the `up1x logs` of that step.
- `exec` of [`host/local`](../exec/README.md#a-value-from-a-program) runs a program and gives
  what it writes to the next steps, as a number or an object too.
- `timeout` of a step replaces that of its action, and may be longer: up to 24h for a
  Command and for `exec` of a Host.
- Before a step that is written as `irreversible`, in its Package or under `traits` in
  `up1x.yaml`, a line in the log warns that it cannot be undone.
- Approval is a Policy on the step, never an `ask`. A question is asked
  only while no other step runs: an `ask` in a `parallel` item waits for
  the steps beside it.
- `retry` is only for an idempotent action; the apply refuses it
  otherwise.
- `onFailure: compensate` and `forEach` are not supported yet.
- `up1x run retry <run>` runs again only the steps that did not succeed.
