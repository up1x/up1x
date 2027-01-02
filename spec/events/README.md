# Events

up1x events are CloudEvents 1.0 in the JSON format. The kernel keeps them
in the event log of the store ([`../store.md`](../store.md)) for 24 hours,
at most 100,000 of them and 512 MiB. Plugins add events with `event/emit` and read
them with `event/watch` ([`../protocol/README.md`](../protocol/README.md)).

## Attributes

Every event carries `specversion` `1.0`, `id`, `source` and `type`, all
strings that are not empty, and may carry `subject`, `time` (RFC 3339),
`datacontenttype` and `dataschema`. Attribute names are lowercase ASCII
letters and digits. `data` is JSON; up1x takes no `data_base64`.

`source` and `id` together name one happening: the log keeps an event
once per `source` and `id`, and `run/create` names the event that caused
a Run as `<source>/<id>`. The `source` of an event a plugin emits is the
name of an object of a kind that plugin owns, such as one of its Sources,
so it holds no slash and no plugin speaks for another: a name that is also
an object of a kind of another plugin is refused. A source gives the
same happening the same `id`, also after a restart.

The extension attribute `up1xrun` names the Run an event was born from.
Only the kernel sets it: on an event a plugin emits within a Run, on the
events of a Run and of a change made for a Run, and on
`dev.up1x.input.requested`. The log keeps with the event the depth that
Run had, so a Run caused by the event is one deeper than that Run even
once it is gone. A Run caused by an event born from no Run is at depth 0,
as a controller's is.

## System events

The kernel emits these with the source `system`, `datacontenttype`
`application/json`, and `subject` `<kind>/<name>` of the object, the kind
in lowercase. A Run adds `dev.up1x.run.phase` as it enters each phase,
with the change of its phase. The others are made from the change log of
the store, from the object as it stands when the change is handled, so a
condition that passed quickly may be left out, never the last one. Their
`id` is the same for the same happening, so none is logged twice.

The data of `dev.up1x.run.phase` has `parentRun`, the name of the Run above it, when the Run
has a `parentRun` in its spec, as a step has. With `!has(event.data.parentRun)` in
its `when`, a Trigger passes over each Run that another Run made.

| Type | When | `id` | `data` |
| --- | --- | --- | --- |
| `dev.up1x.object.changed` | an object is added, modified or deleted | `<uid>/<resourceVersion>` | [`object.changed.data`](object.changed.data.schema.json) |
| `dev.up1x.object.condition` | a condition of an object takes a status | `<uid>/<type>/<status>/<lastTransitionTime>` | [`object.condition.data`](object.condition.data.schema.json) |
| `dev.up1x.run.phase` | a Run enters a phase, each time | `<uid of the Run>/<phase>/<number of the audit entry of the change>` | [`run.phase.data`](run.phase.data.schema.json) |
| `dev.up1x.input.requested` | an Input is made | `<uid of the Input>` | [`input.requested.data`](input.requested.data.schema.json) |
| `dev.up1x.plugin.health` | the condition `Ready` of a Plugin takes a status | `health/` and the `id` of its `dev.up1x.object.condition` | [`plugin.health.data`](plugin.health.data.schema.json) |

## Sensitive data

A Definition declares the events of its kind as `events: [{type,
schema}]`. When a plugin emits an event of such a type for a kind it
owns, the fields its schema marks `x-up1x-sensitive` are masked. An event
emitted within a Run has the secrets that Run resolved masked in `data`
and in every attribute but `specversion` and `source`, `id` included.
