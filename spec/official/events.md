# The Package events

The official Package `events` brings event sources from outside up1x,
the kind `Source` of the group `events.up1x.dev`, and the kind `Trigger`,
which runs actions for events ([Trigger](#trigger)). Its plugin serves
both as sources
([`protocol/`](../protocol/README.md#sourcestart-and-sourcestop)): a Trigger
runs, as a Source does, from when its object is there until it is gone.
Its plugin holds the permissions `events:emit`, `events:watch`,
`runs:create:*`, `fs:read:/` and `net:*`.
A Source has no lifecycle: apply only stores it, and it runs only while
the kernel does. Its events go to the event log
([`events/`](../events/README.md)) with the name of the Source as `source`
and an `id` that starts with the `uid` of the Source: it is the same for
the same happening, so that a source that starts again from the cursor in
its status, `status.cursor`, adds no event twice, and a Source deleted and
made again under the same name gives other ids. The plugin writes the
cursor after every event, with `status.cursorOf`, a digest of the
`type`, `path` and `url` of the spec; a Source whose spec no longer has
those of its cursor starts afresh, as a new Source does. Only the fields of its `type` apply to a
Source; any other field, or a value the plugin cannot use, refuses the
apply.

| `type` | |
| --- | --- |
| `cron` | Emits on a schedule. |
| `file` | Emits when a file changes. |
| `poll` | Emits when what a URL answers changes. |
| `webhook` | Emits when a request comes in. Only `up1x serve` takes it; a local kernel refuses the apply. |
| `logtail`, `mqtt`, `chat`, `email` | Refused: not supported yet. |

With `suspend: true`, which every `type` takes, a Source emits nothing and leaves its
cursor where it is. Once it goes on, `cron` handles the times that passed as `missed`
says, `file` and `poll` compare with what they saw last, and a request to a `webhook`
that came meanwhile was answered as one for a path that no Source has.

The objects of a Package that an apply installs are not validated by
that apply ([`apply.md`](../apply.md)), so a Source of a refused type can be
stored then; its plugin does not run it.

## cron

- `schedule`, required: five fields, minute, hour, day of the month,
  month and day of the week, or six with the seconds first. A field is
  `*`, a number, a range `a-b`, any of them with a step `/n`, or a list
  of these split by commas. Day of the week `0` and `7` are both Sunday.
  When both day fields are other than `*`, a day matches either, as in
  cron.
- `timezone`: an IANA time zone, the time zone of the machine by default.
  The schedule is of its wall clock. A time in the hour that the change to
  summer time skips comes once, at the first instant after the gap (03:00
  for 02:30 in `America/New_York`); a time in the hour that the change back
  repeats comes once, the first time.
- `missed`: what happens to the times that passed while the kernel did
  not run, or the Source was suspended. `skip`, the default: none of them; `runOnce`: the last of
  them, once; `runAll`: each of them, the last 100 at most. A time less
  than a minute late is on time, not missed.
- `concurrency`: what a Trigger does with the event when the Run made for
  the previous time still runs. `forbid`, the default: no new Run;
  `allow`: a new Run beside it. `replace` is not supported yet: the apply
  refuses it.

The event has the `type` `dev.up1x.events.cron`, the `time` of the time
of the schedule, the `id` `<uid>/<time>`, the time in RFC 3339, UTC, to
the second, and the data `{scheduledTime, concurrency}`. The cursor is the
last time handled, emitted or skipped; the first start handles no time
before it.

## file

- `path`, required: the absolute path of the file.
- `interval`: how often the plugin looks at the file with `stat`, `1s` by
  default, `100ms` at least.

The event, `dev.up1x.events.file`, has the data `{path, op, size,
modTime}`, `op` being `created`, `modified` or `deleted`; a deleted file
has no `size` and `modTime`. The cursor is `<number of changes>/<state>`,
the state being `<modTime>/<size>`, the time in RFC 3339 with nanoseconds,
UTC, or `absent` for a file that is not there; the `id` of an event is
`<uid>/` and the cursor after the change. The first start only notes the
file. Changes between two looks make one event. A file that cannot be
read, for another reason than that it is not there, makes no event and
leaves the cursor.

## poll

- `url`, required: an `http` or `https` URL, which the plugin gets with
  `GET`, without credentials. A redirect is not followed: its answer is
  the one compared.
- `interval`: how often, `1m` by default, `1s` at least.

The event, `dev.up1x.events.poll`, comes when the status or the body of
the answer differs from the last one, with the data `{url, status,
body}`; `body` is the text of the answer, left out when it is not UTF-8
or longer than 64 KiB. An answer longer than 1 MiB, or none within the
interval or 30 seconds, makes no event and leaves the cursor. The cursor
is `<number of changes>/<sha256 of the status and the body>`, and the `id`
`<uid>/` and the cursor after the change. The first start only notes the
answer.

## webhook

- `path`, required: the path below `/hooks/` of the server
  ([`server.md`](../server.md#webhooks)), such as `github`: letters, digits, `_`,
  `-`, `.` and `/`, with no part that is empty or starts with a dot. When another
  Source has it already, this one is `Ready=False`, reason `WebhookPathTaken`.
- `verify`: how a request is signed. `secret`, `{secret, key}`, is the key;
  `header` the header with the HMAC-SHA256 of the body; `prefix` what comes before
  it there; `encoding` is `hex`, the default, or `base64`. The Secret keeps its
  value in the store; while it has none, or the Source was not granted it, the Source
  is `Ready=False`, reason `WebhookRefused`.
- `insecure: true` in place of `verify`: any request is taken, from anyone who
  reaches the server. `up1x check` warns of it. Exactly one of the two is given.
- `idHeader`: the header that names the delivery. By default the digest of the
  body does.

```yaml
sources:
  github:
    type: webhook
    path: github
    verify: { secret: { secret: github-hook, key: value }, header: X-Hub-Signature-256, prefix: sha256= }
    idHeader: X-GitHub-Delivery
  orders:
    type: webhook
    path: shopify/orders
    verify: { secret: { secret: shopify, key: value }, header: X-Shopify-Hmac-Sha256, encoding: base64 }
```

The event, `dev.up1x.events.webhook`, has the data `{json}`, the body when it is
JSON, or `{text}`, when it is other text in UTF-8; for any other body it has
neither. In `json` a number that is beyond 2^53-1, or has more digits than a 64-bit
float keeps, is a string with its text. The `id` is `<uid>/` and the value of
`idHeader`, or `<uid>/sha256:<digest of the body>`. So the same body sent twice makes
one event, even when the sender meant two, unless `idHeader` tells them apart.

An `idHeader` that a request lacks, or that is not up to 80 visible ASCII characters,
counts as none.

That holds while the event is in the event log, for 24 hours or less
([`store.md`](../store.md#event-log)). Whoever has recorded a signed request can send it
again after that, and it makes a new event. A Trigger then makes no new Run only as long
as the store keeps the one it made and that one did not fail
([`runs.md`](../runs.md#idempotency-keys)). With `idHeader` they need not wait, as that
header is commonly not signed: under another name it is another event, with its own
Runs. Let a Trigger run only what may run again, or compare a time or a number in the
body.

No header of a request is in the event, as none is signed. A signature with a
timestamp, as that of Stripe or Slack, is not supported yet.

## Trigger

A Trigger reads events and runs actions for those that match. Apply only
stores it; it runs only while the kernel does.

- `source`: the Source whose events it reads, `source/<name>`; or
  `system: true` for the events of the kernel ([`events/`](../events/README.md)).
  Exactly one of them is set.
- `when`: a CEL expression over `event`, the event with its attributes,
  that gives a bool. Only the events it is true for make Runs; every event
  without it. An expression that fails is false for that event.
- `throttle: {per, max, window}`: at most `max` (1 by default) events with
  the same key, the value of the CEL expression `per`, make Runs within
  `window`, a duration; the others make none.
- `debounce`: a duration. A matching event is held until that long passed
  without another, and only the last one held makes Runs.
- `batch` is not supported yet: the apply refuses it.
- `suspend: true`: the Trigger makes no Runs. It passes over the events that come
  meanwhile, one that `debounce` held and one whose Runs were not all made included:
  none waits for it to go on.
- `run`: the actions, in order, each `{target, action, with}`. `target` is
  `<kind>/<name>`, which `run/create` resolves. `with` gives the inputs;
  its strings are kept as written (`x-up1x-template: false`), and the
  plugin evaluates their `${...}` with `event` for each event, as the
  kernel does its templates ([`expressions.md`](../expressions.md)).

The apply checks `when`, `per` and the templates of `with`: each compiles,
and each field of `event` they read is an attribute of an event, and each
field of `event.data` is in the data of an event that the Definition of
the kind of the Source declares, or in the data of an event of the kernel
for `system: true`. A field that `has()` tests may be missing. The plugin
checks no other type.

Each matching event makes one `run/create` per action, outside any Run,
with `onBehalfOf: trigger.events.up1x.dev/<name>`, `event: <source>/<id>`
and the idempotency key `<name>/<source>/<id>/<index of the action>`, so
an event read again makes no Run twice. A refusal that asking again
cannot change (`NotFound`, `InvalidParams`, `Denied`, `InvalidInput`) is
given up; any other error is asked again, after 1 second and then twice
as long each time up to 30 seconds, and the cursor does not move past the
event until its Runs are made.

`throttle` and `concurrency` judge an event when it would make Runs, after
`debounce`: an event held and then replaced by a later one takes no slot
of `throttle`, nor does one that `forbid` passes over.

A Trigger leaves out:

- the events that the Runs it made caused (by `up1xrun`, while it
  remembers the last 1000 of them);
- the events of the kernel about objects of the kind Trigger of
  `events.up1x.dev`, whose status the Triggers write;
- an event of its Source whose `id` does not start with the `uid` of the
  Source that runs in the plugin under that name, such as one that
  another plugin emitted under the same name. While no Source of that name
  runs, the Trigger waits before it judges the events.

A Run that changes what a Source of the Trigger watches, such as a file,
is not known as its own: `throttle` stops such a loop.

For an event of a `cron` Source with `concurrency: forbid`, the Trigger
makes no Run while the Run it made for the previous time has not ended,
as the `dev.up1x.run.phase` events of the kernel tell. When those events
left the log before it read them, or it restarted, it takes that Run as
ended.

The status of a Trigger holds `cursor`, the cursor of `event/watch` after
the last answer it handled, or, before its first event, of where it began, and
conditions:

| Condition | Status | Reason | When |
| --- | --- | --- | --- |
| `EventsLost` | `True` | `EventsLost` | events left the event log before the Trigger read them |
| `EventsLost` | `False` | `EventsRead` | the next answer lost none |
| `Degraded` | `True` | `QueueFull` | more than 1000 events waited; the oldest were dropped. While those that wait take more than 32 MiB of memory, the Trigger reads no more, and the rest stays in the event log. |
| `Degraded` | `True` | `TargetNotFound` | `run/create` found no target |
| `Degraded` | `True` | `RunFailed` | `run/create` failed, or the inputs did not evaluate |
| `Degraded` | `False` | `RunMade` | a Run was made after that |

A cursor that only events the Trigger leaves out moved is written at most
every 30 seconds, so that the status it writes, which is a change of its
own, does not loop. While `debounce` holds an event, the cursor written is
the one before it, so that a restart reads it again.
