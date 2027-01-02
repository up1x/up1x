# events

The Package `events`: the kinds `Source` and `Trigger` in the group
`events.up1x.dev`. A Source is a source of events from outside up1x: of
type `cron` it emits on a schedule, `file` when a file changes, `poll`
when what a URL answers changes, and `webhook` when a request comes in at
`up1x serve`. A Trigger reads the events of a Source,
or of the kernel, and runs actions for those that match. Their contract,
the fields of each type and the events they emit are in
[`spec/official/events.md`](../../spec/official/events.md#the-package-events).

```yaml
commands:
  backup: { inputs: { properties: { at: { type: string } } }, script: echo "backup of $UP1X_INPUT_AT" }
  notify: { inputs: { properties: { text: { type: string } } }, script: echo "$UP1X_INPUT_TEXT" }
sources:
  nightly: { type: cron, schedule: "0 2 * * *", timezone: Europe/Amsterdam, missed: runOnce }
  hosts: { type: file, path: /etc/hosts }
  status: { type: poll, url: "https://status.example.com/api", interval: 5m }
triggers:
  backup:
    source: source/nightly
    run: [{ target: command/backup, action: run, with: { at: "${event.data.scheduledTime}" } }]
  hosts-changed:
    source: source/hosts
    when: event.data.op != 'deleted'
    throttle: { per: event.data.path, window: 10m }
    run: [{ target: command/notify, action: run, with: { text: "${event.data.path} changed" } }]
policies:
  - { name: unattended, kind: Command, action: run, via: event, when: "object.metadata.name in ['backup', 'notify']", allow: true }
```

Two things decide whether this backs up anything at night:

- **The kernel has to run.** It stops 10 minutes after the last command, unless it runs as a
  service of your user, or the workspace is on `up1x serve`. `up1x apply` offers that service,
  and `up1x kernel install-service` installs it too.
- **Nobody is there to approve.** What a Trigger runs waits for an approval when it cannot
  be undone or runs as root, and up1x takes a `Command` for such unless a Policy allows it,
  as `unattended` does above for the two that the Triggers run. Without its `when` it would
  let any event run any Command. `via: event` is what a Trigger itself runs; for the steps of
  a Workflow that it runs, it is `via: orchestrator`.

`up1x apply` and `up1x check` warn when either is missing.

The next morning `up1x logs backup` shows what it printed, and when it ran. `up1x get
command/backup --runs` lists every time that it did. When it failed, `up1x status` says so with
why, for 7 days or until it succeeds again:

```
  ✗ failed last time
      command/backup          trigger/backup, 6h ago     up1x logs ce3e1bb4
      exit code 1
```

## Tell me when something fails

This Trigger reads the events of the kernel, and runs `notify` once for each Run that failed
and is no step of another, whoever asked for it:

```yaml
commands:
  notify: { inputs: { properties: { text: { type: string } } }, script: echo "$UP1X_INPUT_TEXT" }
triggers:
  failed:
    system: true
    when: event.type == 'dev.up1x.run.phase' && event.data.phase == 'Failed' && !has(event.data.parentRun)
    run: [{ target: command/notify, action: run, with: { text: "${event.data.target.kind}/${event.data.target.name} failed: up1x logs ${event.data.run}" } }]
policies:
  - { name: notify-unattended, kind: Command, action: run, via: event, when: "object.metadata.name == 'notify'", allow: true }
```

Put the program that sends you a message in `notify`. A step that fails has a Run of its own,
with the Run above it in `parentRun`: without `!has(event.data.parentRun)` a Workflow would tell
of its failure once more for each step that failed. When `notify` itself fails, the Trigger does
not run it again for that.

## Good to know

- Times of a `cron` schedule that passed while the kernel did not run are handled as
  `missed` says.
- Each event has an id that is the same for the same happening, and the
  Source keeps its cursor in its status, so a restart adds no event twice.
- A Trigger makes its Runs on behalf of itself, as the one who applied it
  last: a Trigger an agent wrote makes the Runs of the agent. The same
  event read again makes no Run twice. `${...}` in `with` reads `event`;
  data from events is input, never a command.
- `suspend: true` stops a Source or a Trigger. The times of a `cron`
  schedule that pass meanwhile are handled as `missed` says once it goes
  on; a Trigger passes over the events that come meanwhile.
- `concurrency: replace` of `cron` and `batch` of a Trigger are not
  supported yet.
- `webhook` needs `up1x serve`, and a `verify` with the Secret that the
  sender signs with: `{ type: webhook, path: github, verify: { secret:
  { secret: github, key: value }, header: X-Hub-Signature-256, prefix:
  sha256= } }` takes requests at `/hooks/github`.
- `logtail`, `mqtt`, `chat` and `email` are not supported yet. An apply
  refuses them, and `webhook` on a local kernel.
