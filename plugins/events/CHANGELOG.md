# Changelog

What changes in the Package `events`.

## 0.1.0-alpha.1

The first version.

### Added

- `Source` emits events on a cron schedule, when a file changes, when the answer of a URL changes, and for webhooks that reach `up1x serve`.
- `Trigger` runs actions for the events that match, with a filter, a throttle and inputs from the event.
- `suspend: true` stops a Source or a Trigger until it is taken away again.
- A restart of up1x neither repeats an event nor runs an action twice for one.

Sources and Triggers work only while the kernel of the workspace runs, and it stops after 10 minutes with no client and no Run. `up1x kernel install-service` keeps it running.
