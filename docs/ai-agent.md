# Use up1x from an AI agent

An AI agent can work with your workspace, and you keep the last word: it can ask for an
approval, but never give one.

There are two ways. An agent with a shell, such as Claude Code, uses the command line as
you do. An agent without one uses `up1x mcp`.

## With a shell

Nothing needs to be set up for Claude Code, Gemini CLI and Cursor: up1x recognizes them by
a variable that they set. For another agent, set `UP1X_AGENT=1` in its environment;
[this list](../spec/agent-markers.md) shows how for Codex.

The agent may read everything, change `up1x.yaml` and apply it, once you applied the workspace
yourself for the first time. An Action that only reads,
such as asking [a lamp](packages.md) whether it is lit, runs at once. When it runs a command,
or a service of its own outside a container, the Run waits, and `up1x` exits with code 4:

```console
$ UP1X_AGENT=1 up1x run reset
Command/reset run awaits approval (run/…d0b8a9b9); run: up1x approve 01a2b75a-d3f6-702b-9361-1b94d0b8a9b9
```

You run that `up1x approve` in your own terminal. It shows what will run and why it asks, and
then you answer: `y` runs it, `n` rejects it, and Enter leaves it waiting. After a yes it prints
what the command prints. `up1x status` lists all that waits, and `up1x approve` without an id
asks you about each of these, the oldest first.
When a step of a Workflow waits, the agent gets the `up1x approve` of that step. After your
yes the command stays with the Workflow and asks you about its next steps too. If you leave
it, the Workflow goes on by itself until a step waits again.

### Let it run what it writes

Answering every question of an agent that you sit next to is tiresome. In your own terminal,
in the folder of the workspace, say that you trust it. That trusts the Packages that it has
from git as they are too, so look first at what the agent changed:

```console
$ up1x trust --agents
...
the workspace /home/dev/my-site is trusted
an agent at the command line counts as you in this workspace; up1x trust --agents=false stops that
```

From then on it applies and runs what is in the files without a question. It still has to ask
for:

- what a Policy with `approve` guards;
- what is known to be impossible to undo, such as removing a Volume with its data;
- what runs as root;
- a new Package from git.

## Without a shell

`up1x mcp` offers the workspace over the
[Model Context Protocol](https://modelcontextprotocol.io). Most agents take a
configuration like this one:

```json
{ "mcpServers": { "up1x": { "command": "up1x", "args": ["mcp", "-C", "/home/dev/my-site"] } } }
```

For a project that you [use by its name](concepts.md#workspaces), write `"-p", "lamps"` in
place of `"-C"` and the folder. The agent then has these tools:

| Tool | What it does |
| --- | --- |
| `up1x_list`, `up1x_get`, `up1x_explain` | Read Objects, Runs, logs and kinds |
| `up1x_run` | Run an Action, such as a Command |
| `up1x_cancel` | Stop a Run |
| `up1x_apply` | Add or change an Object, after it saw the difference |
| `up1x_delete` | Delete an Object |

With `up1x mcp --action-tools` it also gets a tool for each Action, such as
`command_run`, or `archive_make` for [a kind of your own](kinds.md).

The agent gets what a command printed with the answer. Of a Workflow it gets each step, and what
a step that failed printed. For a Run that takes long it calls `up1x_get` with `wait`, which
answers once the Run ends or needs you.

An Object that the agent adds is only in the store, not in your files. What a file says of an
Object, the agent cannot change. It can add to it, or delete the Object until your next
`up1x apply`. It cannot touch a Policy.

### Let it run some commands

Over MCP, `up1x trust --agents` changes nothing. Allow what the agent may do with a Policy
that names it, `agent:` and your user name:

```yaml
policies:
  - { name: agents-run-test, kind: Command, action: run, by: "agent:dev", when: "object.metadata.name == 'test'", allow: true }
```

`up1x_run` on `command/test` then answers at once. For another command, here `reset` of
[the tutorial](getting-started.md#4-ask-before-a-dangerous-command), it tells the agent to
ask you:

```json
{
  "action": "run",
  "next": "A person answers this in their own terminal: up1x approve 01a2b76d-6cbb-7a39-a497-be5c7c174f8f. You cannot approve it. Read it again with up1x_get run/01a2b76d-6cbb-7a39-a497-be5c7c174f8f.",
  "phase": "AwaitingInput",
  "run": "01a2b76d-6cbb-7a39-a497-be5c7c174f8f",
  "target": "Command/reset",
  "why": [
    "nothing says that it can be undone",
    "agent:dev asks for it",
    "the Policy ask-before-reset asks first"
  ]
}
```

When the agent gives a command of yours an input, `why` also says `agent:dev chose its inputs`:
check the inputs. When it says `it runs a program that comes from agent:dev`, the agent wrote
the command itself, or a workflow that runs it: read all of it.

Such a Policy covers only what your files declare. A command that the agent wrote itself asks
first, also when you are the one who runs it.

### Give it one action of a kind

What you allow need not be a command. When you [make a kind](kinds.md) for a tool, one Policy lets
the agent run one action of it, with all of its steps and with inputs that the agent chooses:

```yaml
policies:
  - { name: agents-deploy, kind: Deploy, action: ship, by: "agent:dev", allow: true }
```

It frees nothing else: `exec` of your machine, which the steps run, still asks when the agent runs
it by itself. So does a step that runs as root.

> [!WARNING]
> Look at what the action does with its `inputs` first. When a step passes an input on as a program or
> as a script, as in `args: [sh, -c, "${inputs.command}"]`, this Policy gives the agent a shell.
> Give an input a list of values, as in `inputs: { properties: { to: { enum: [test, prod] } } }`, or
> pass it on as one argument of a program that you chose.

## What an agent never does

| It tries to | up1x answers |
| --- | --- |
| approve a Run | `an agent never answers an approval; the owner answers with up1x approve from their own terminal` |
| trust a workspace, or itself | `an agent cannot trust a workspace or confirm its Packages; ask the owner to run up1x trust in their own terminal` |
| run what a Policy denies | `denied by Policy agents-never-deploy: only a person deploys` |

> [!NOTE]
> This stops an agent that makes a mistake, not one that wants to get around it. An agent with
> your shell can do all that you can: it could take the variable away that marks it, and
> approve its own Run. Use `up1x mcp`, and give it no shell, for an agent that you do not trust.
> Once you approve a program that it wrote, that program too can do all that you can.

`up1x get runs` shows afterwards what the agent asked for, as `agent:` and your user name.

## Where to go next

- [How up1x works](concepts.md#policies-and-approval) has more about Policies.
- The exact rules are in [`runs.md`](../spec/runs.md#security-profiles), and those of MCP in
  [`mcp.md`](../spec/mcp.md).
