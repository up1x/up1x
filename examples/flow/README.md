# flow

A release in three steps, with the kind
[`Workflow`](../../docs/workflows.md): it builds, runs two checks side by side, and
deploys. A Policy makes the last step wait for your approval.

```sh
cd examples/flow
up1x apply
up1x run release --with version=1.2.0
```

At `deploy` the command shows what will run and why it asks, and waits for your answer:

```console
  ✓ build     command/build         0.0s
  ✓ test      command/test          0.0s
  ✓ lint      command/lint          0.0s
? deploy: command/deploy needs your approval    b2a9c26c
  because    the Policy ask-before-deploy asks first
  asked by   user:dev
  ...

Run it? [y = yes, n = reject, Enter = later] y
  ✓ deploy    command/deploy        0.0s

✓ workflow/release succeeded in 6.3s
```

In a script, where nobody can answer, it prints the `up1x approve` command for `deploy` and
exits with code 4. The release goes on once you ran that.
