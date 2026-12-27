# flow

A release in three steps, with the kind `Workflow` of the Package
[`flow`](../../plugins/flow/README.md): it builds, runs two checks side by side, and
deploys. A Policy makes the last step wait for your approval.

```sh
cd examples/flow
up1x apply
up1x run release --with version=1.2.0
```

The command waits at `deploy`. In another terminal, `up1x status` shows how to approve it:

```console
$ up1x status
...
Awaiting an answer:
TARGET           ACTION   TYPE       ANSWER WITH
Command/deploy   run      approval   up1x approve 01a2b75c-c757-706d-8977-f3565ff98c1f
```

Once you did, the first one ends:

```console
Workflow/release run Succeeded in 6.3s (run/…00fa47cc)
```
