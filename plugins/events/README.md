# events

The Package `events`: the kind `Source` in the group `events.up1x.dev`, a
source of events from outside up1x. A Source of type `cron` emits on a
schedule, `file` when a file changes, and `poll` when what a URL answers
changes. Its contract, the fields of each type and the events they emit
are in [`spec/plugins.md`](../../spec/plugins.md#the-package-events).

```yaml
packages: [events@^0.1.0-alpha.1]
sources:
  nightly: { type: cron, schedule: "0 2 * * *", timezone: Europe/Amsterdam, missed: runOnce }
  hosts: { type: file, path: /etc/hosts }
  status: { type: poll, url: "https://status.example.com/api", interval: 5m }
```

- Sources run only while the kernel runs. Times of a `cron` schedule that
  passed while it did not are handled as `missed` says.
- Each event has an id that is the same for the same happening, and the
  Source keeps its cursor in its status, so a restart adds no event twice.
- `webhook` needs `up1x serve`; `logtail`, `mqtt`, `chat` and `email` are
  not supported yet. An apply refuses them.

Build the plugin with `make build`; it is written to `bin/up1x-events`.
