# Changelog

What changes in up1x: the command line, the kernel and the plugins. A line about
one plugin starts with its name.

## Unreleased

### Upgrade notes

- The store of a workspace from 0.1.0-alpha.2 or before is refused: [make it anew](https://github.com/up1x/up1x/blob/main/docs/install.md#update) with `up1x workspace remove --force`, then `up1x apply`. Its Runs, logs and values of Secrets are lost.
- A backup from 0.1.0-alpha.2 or before cannot be restored any more.
- Write `when` in place of `if` in `policies`, in the steps of a Workflow and in `traitsWhen` of a Definition.
- In `policies`, write `effect: write` in place of `when: write`, also for `none` and `read`, and `reversibility: irreversible` in place of `when: irreversible`.
- In an action of a kind that you compose, write `steps` in place of `calls`: `{ name: up, target: compose/<child>, action: up }`. Give the inputs of a step in its `with`.
- In a Workflow, a step reads and `needs` only steps written before it, and Workflows that run each other refuse the apply.
- A Workflow that fails has the reason `CallFailed` in place of `StepFailed`, and its steps have `run.createdBy == 'kernel'` in place of `plugin:flow` in a Policy.
- A `backoff` or `timeout` of a step is of whole hours, minutes and seconds: write `1s` in place of `500ms`.
- Write `metadata: { annotations: { up1x.dev/ownership: observed } }` in place of `metadata: { ownership: observed }`, for what up1x only reads.

### Added

- `up1x approve` without an id asks in a terminal about all that waits, one Run after the other.
- An agent over MCP gets the end of the log of a Run with the answer, and its steps with why each failed.
- MCP: `up1x_get` of a Run waits up to 50 seconds for its end with `wait`, and lists its steps with the subresource `runs`.
- MCP: `up1x_cancel` cancels a Run.
- `up1x kernel stop` stops the kernel of the workspace once no Run is Running.
- `up1x workspace remove` forgets one workspace, with its store, and leaves your own files.
- Expressions have functions on text, such as `split`, `trim`, `replace` and `lowerAscii`: [the list](https://github.com/up1x/up1x/blob/main/spec/expressions.md#functions-on-text).
- A whole number or a bool from `${...}` becomes text where only text fits, as in `argv`. In the `with` of a Trigger, write `string(...)`.
- An item of `policies` matches one or more values of `effect` and `reversibility`, also both at once.
- `exec`: with `output: integer`, or another type, `exec` of a Host gives what the program writes to the next steps of a Workflow, as the output `value`.
- `exec`: `exec` and `exec-root` of a Host take `env`, `secrets`, `stdin` and `dir`, and `write` writes a file.
- [Make your own kind](https://github.com/up1x/up1x/blob/main/docs/kinds.md) out of any tool: its actions are `steps`, which run programs and actions of other objects, and read what the steps before gave.
- A step is skipped when its `when` does not hold, and the steps under `finally` clean up, also when one failed or you cancel the Run.
- Steps of a kind run side by side with `parallel`, wait for others with `needs`, run again with `retry`, and may fail with `continueOnError`, as those of a Workflow do.
- A kind that you compose may take its steps from the spec of each object, as a Workflow does, with [`stepsFrom`](https://github.com/up1x/up1x/blob/main/spec/package.md#steps-from-the-spec).
- A Workflow has `finally` too, and passes on its secret inputs to its steps.
- `lifecycle` of such a kind may name actions with steps, which `up1x apply` and `up1x delete` run, and `refs` reads the outputs of the converge.
- A step passes on Secrets, secret inputs and secret outputs to inputs marked `x-up1x-sensitive`, and what an action gives of them stays in a Secret.
- Steps keep files, such as the state of a tool, in `self.dir`, a folder that outlives the object. No backup has it, and `up1x workspace remove` deletes it only with `--force`: [the rules](https://github.com/up1x/up1x/blob/main/spec/store.md#folders-of-objects).
- The `traits` of an action with steps say whether they can be undone, where nobody else does; `up1x check` warns of a converge that asks at each apply without it.
- One `allow` of an action of a kind frees its steps too, but for those of root, and an approval shows each step with its inputs and its `when`.
- On a server, the right to run an action of a kind covers the objects that its steps name.
- A Definition may leave out `apiVersion`, `group`, `versions`, `owner` and `defaultAction` where they follow from the rest: [the short form](https://github.com/up1x/up1x/blob/main/spec/package.md#definitions-in-the-short-form), which `up1x expand` prints in full.
- `up1x schema sync` gives completion in the steps of a Workflow, and in the files of a Package: the targets of a step, their actions with what they give, and their inputs.
- An action with `maxTimeout` lets a step of a Workflow give it more time than it has by itself: 24h for a Command and for `exec` of a Host.
- An output marked `x-up1x-type-from` has the type that the caller writes in an input of the action.
- `exec`: a Command with an input marked `x-up1x-args: true` takes arguments, such as `up1x run test -- -run TestX`.

### Changed

- The kernel runs the steps of a Workflow itself, without a plugin.
- `up1x check` and `up1x apply` name the line of a mistake in the steps of a Workflow: an input, an output or a step that is not there, or a value of the wrong type.
- A step of a Workflow that reads an output of one that did not succeed is skipped, in place of failing. The name of a step is optional.
- `up1x run retry` of a Workflow keeps your answers to its questions.
- A Workflow that you cancel ends once the step that runs stopped.
- `up1x apply` also waits for the objects that read the outputs of what it applied, and its exit code tells how these ended.
- What up1x prints of a step, also in `up1x logs`, `up1x get <run> --runs` and over MCP, begins with its name: `build: Command/build run Succeeded`.
- `up1x approve` of a step of a Workflow then stays with that Workflow in a terminal, and asks about its next steps in place.
- `y` approves, `n` rejects and Enter leaves an approval for later, in every command that asks. In `up1x approve`, `n` left the Run waiting until now.
- Enter leaves a question of a Workflow for later, and up1x asks again after a mistyped choice.
- A command whose Run waits for one that awaits an answer names the `up1x approve` for it and exits with 4; MCP also answers at once.
- An approval tells a program that an agent wrote from one whose inputs it chose, and says when nobody wrote whether an action can be undone.
- `up1x workspace list` shows in the column KERNEL whether each kernel runs, in place of STATE, and in PROBLEM what does not load or whose folder is missing.
- MCP names the arguments that a tool takes when it gets a wrong one.
- `up1x run --with tag=1.0` gives an input that takes only text what you typed, without quotes for YAML.
- `up1x run` without a required input, or with an action that is not there, prints the command that gives the input.
- `exec`: up1x no longer asks about `up1x run host/local -- <program>` that you type yourself, only about that of an agent or a Trigger.
- `exec`: programs on one Host run side by side, in place of one after the other.
- A `timeout` of a step that is longer than the `maxTimeout` of its action, by default its `timeout`, refuses the apply. It had no effect until now.
- The annotation `up1x.dev/ownership` is refused on a child of a Composition. One that still has it from before keeps the Composition from being applied or deleted.
- After a rejection up1x tells how to go on, and `up1x approve --reject` prints how the Run ended.
- An error about a field that an expression reads and that is not there names the one that was likely meant, or those that are.

### Fixed

- `up1x apply` is no longer refused with `ValidationStale` when a Run gives a new output at that moment.
- A converge no longer waits forever for an object that it refers to and that never has outputs, such as a Command.
- One `up1x apply` is enough when an object refers to one that itself reads the outputs of a third. It exited with 1 although all succeeded in the end.
- `exec`: a Command gets the value of an input marked `x-up1x-sensitive`, in place of the name of the Secret that keeps it.
- A converge that waits for an approval, or for its turn, no longer starts once up1x only reads its object.
- A Run that goes on in a workspace opened again after 90 days does not repeat what it did already.
- `up1x run retry` keeps the timeout that a plugin gave the Run.
- A Workflow that reads an output which one of its steps changes goes on, in place of ending as Stale.

## 0.1.0-alpha.2

The five plugins now come with up1x, up1x no longer asks for trust in your own files, and a Run that waits or fails says why.

### Upgrade notes

- Take `exec`, `runtime`, `events`, `flow` and `http` out of `packages` in each `up1x.yaml`, then run `up1x apply`. Until then the workspace starts no new Run.
- Update every machine that shares the files of a workspace: 0.1.0-alpha.1 cannot apply an `up1x.yaml` without those Packages.
- The store of a workspace is upgraded, and 0.1.0-alpha.1 cannot open it any more. A copy is kept for you to [go back](https://github.com/up1x/up1x/blob/v0.1.0-alpha.2/docs/install.md#go-back-to-the-version-before).
- Start each Run of a Command again that awaited an approval during the update: it becomes `Stale`.
- Run `up1x kernel install-service` again where you installed the kernel service.
- A kind of your own may now clash with one of up1x, such as `Service`. Write its objects as manifests, and name them with their group: `up1x get services.svc.example.com/web`.
- In a Package that names one of the five plugins under `dependencies`, write the lowest version that it needs, such as `http@>=0.1.0-alpha.2`.

### Added

- `up1x apply -f job.yaml` applies manifests without a Project, and `-f -` reads them from standard input.
- `up1x logs backup` shows the last log of an object by its name, with the steps of a workflow.
- `up1x get command/backup --runs` lists the Runs of one object, and `up1x get run/<id> --runs` the steps of a Run.
- `up1x init` includes the manifests that are already in the folder.
- `up1x apply` offers to install the kernel service when you add or start a schedule or Trigger.
- `up1x workspace list` shows the kernel service of each workspace, and marks one whose folder is missing.
- `up1x kernel install-service --uninstall -C <path>` removes the service also when the folder is gone.
- Tab completes the names of your objects, with the script of `up1x completion`.
- A Package can be one file: write its Definitions in `up1x-package.yaml`, each after a line `---`.
- `exec`: a Command with `runIn: caller` runs in the folder where you call it.

### Changed

- The plugins have the version of up1x, and need no line under `packages`, no download and no `git`.
- up1x asks for trust only for Packages from git, and `up1x.lock` holds only those. Look at a folder of somebody else first with `up1x check`.
- An AI agent cannot be the first to apply a workspace: run `up1x apply` there once.
- After an update, schedules and services go on without an `up1x apply`. If a workspace does not fit the new version, `up1x status` says why.
- The kernel service and `up1x serve` take up a new version by themselves, once no Run is running.
- `up1x approve` prints the output of the program, and its own messages on standard error.
- A command that waits for another Run on the same object says which one.
- `up1x check` and `up1x apply` find wrong and missing fields in the parts of a [Composition](https://github.com/up1x/up1x/blob/main/docs/concepts.md#compositions).
- `host/local`, this machine, is there in every local workspace.
- The download is half as large.
- `exec`: a program that runs out of time fails its Run with `Timeout`. up1x asks what became of it only when it may still run.
- `flow`: `up1x run` asks you in place when a step needs an answer. Without a terminal it prints the `up1x approve` command and exits with code 4.
- `flow`: `up1x run` prints how each step went, and why one failed.
- `flow`: up1x warns only of steps that a Package or `traits` marks as impossible to undo.

### Fixed

- `up1x apply`, `stop` and `delete` that you repeat wait for the Run that is still open, instead of exiting with 0.
- `up1x apply` prints each change once, no longer also under `Project`.
- `up1x run` asks for no approval because of a field that an Overlay in `up1x.yaml` adds.
- `up1x delete` deletes a part that its Composition no longer has.
- `up1x get` knows a kind without `storage: true` also while the workspace file does not load.
- Ctrl+C ends a command that asks you something, and a second one ends any command at once.
- An answer counts only with Enter, no longer when Ctrl+D ends it.
- `--wait` counts from when a Run asks, not from the start of the command.
- A command that waits for a Run goes on while you update up1x.
- A service that you remove together with its Overlay is no longer started once more before it is deleted.
- A schedule runs also in a Composition whose parts have nothing to converge.
- A Trigger in a Composition keeps the rights of whoever wrote the Composition, also after somebody else runs an action.
- A Trigger that you take out of a Composition does not come back.
- The kernel service stops when the folder of its workspace is gone.
- A template can read the facts about this machine, such as `${refs['host/local'].status.outputs.os}`.
- A schema whose default holds itself no longer ends the kernel.
- `exec`: a Command no longer waits for a program that its script starts with `&`. What that program prints later is not in the log.
- `events`: `up1x apply` warns of a new Trigger that stops with the kernel also when its Source is not new.

## 0.1.0-alpha.1

The first version, for Linux and macOS on amd64 and arm64. Start with
[the tutorial](https://github.com/up1x/up1x/blob/main/docs/getting-started.md).

### Added

- Declare commands, services, APIs and workflows as objects in YAML files, and make them real with `up1x apply`. `--dry-run` shows the changes first.
- `up1x run hello` runs a command or workflow by its name, with only its output on standard output.
- `up1x status` shows what is not `Ready`, what runs and what awaits an answer, and `up1x get` lists objects as a table.
- `up1x stop` stops services, sources and triggers for now, and `up1x start` starts them again.
- `up1x delete` shows what goes, and asks once. With `--all` it takes every object of the kinds from Packages.
- `up1x history` lists the revisions of an object, and `up1x revert` goes back to one, for what your files do not declare.
- `up1x init` writes a first `up1x.yaml`, and `up1x -g init` one for the commands that you want in every folder.
- `up1x -p shop` chooses a project by its name in any folder.
- Every action is a Run with a status, a log and an entry in the audit log, which `up1x audit export` writes as JSON Lines.
- When a Run is cut off, as by a power failure, `up1x approve` asks what became of it.
- Policies allow, deny or ask for an approval. Without one, what cannot be undone or runs as root asks first.
- An approval shows what will run, such as the script of a command, and why it is asked for.
- An AI agent works through `up1x mcp` or the command line under the same Policies, and cannot approve anything.
- A program that an agent wrote or changed asks before it runs.
- `up1x trust --agents` lets an agent at your command line run what it writes in one workspace. What cannot be undone or runs as root still asks.
- Packages bring new kinds from a git tag or a local folder, and `up1x.lock` keeps their versions and checksums.
- `up1x apply` asks whether you trust a new workspace, and shows what its Packages may do. In CI, a rule under `trust` in `~/.up1x/config.yaml` answers.
- Compositions build kinds of your own from others, without code.
- Secrets are encrypted in the store and hidden in logs, with the key in the keyring of the system, or in a file where there is none.
- `up1x check` and `up1x doctor` find mistakes, name the line in the file, and suggest what was likely meant.
- `up1x explain` describes any kind, and `up1x schema sync` gives completion in editors.
- `up1x help` explains every command with examples, and `up1x completion` completes them in bash, zsh, fish and powershell.
- `up1x store backup` and `up1x store restore` save the store of a workspace and bring it back.
- `up1x kernel install-service` keeps schedules, triggers and processes going. Without it they stop 10 minutes after the last command or Run.
- `up1x serve` shares a workspace between people, over TLS with tokens and Roles. It is experimental.
- `install.sh` installs up1x and replaces an older version, without sudo.
- All that up1x keeps for you is in one folder, `~/.up1x`, or the one that `UP1X_HOME` names.
- `exec`: `Command` runs a program or a script, with typed inputs that reach it as environment variables, never through a shell.
- `exec`: `Host` stands for this machine, or for another one over `ssh`, where Commands run too.
- `exec`: Commands run as root through `sudo`, after an approval. Only `sudo` gets the password.
- `exec` and `runtime`: `secrets` gives a program the values of Secrets.
- `runtime`: `Service` keeps a program running in Docker, under launchd or systemd, or as a process while you develop.
- `runtime`: `Network` and `Volume` make those of Docker. Removing a Service keeps its volumes, and removing a Volume asks first.
- `events`: `Source` emits events on a cron schedule, when a file or the answer of a URL changes, and for webhooks that reach `up1x serve`.
- `events`: `Trigger` runs actions for the events that match, with a filter, a throttle and inputs from the event.
- `flow`: `Workflow` runs steps one after the other or in parallel, passes on their outputs, and can ask a person or retry a step.
- `flow`: `up1x run retry` continues a Workflow that failed, without the steps that succeeded.
- `http`: `HttpApi` calls a web API without code. GET and HEAD run freely; the other methods ask first unless a Policy allows them.
- `http`: The credential comes from a Secret, and never reaches another host.
