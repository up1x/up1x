# flow

A release in three steps, with the kind `Workflow` of the Package
[`flow`](../../plugins/flow/README.md): it builds, runs two checks side by side, and
deploys. A Policy makes the last step wait for your approval.

```sh
cd examples/flow
up1x apply
up1x run release --with version=1.2.0
```

At `deploy` the command shows what will run and why it asks, and waits for your answer:

```console
build: Command/build run Succeeded in 0s (run/…1f88f091)
test: Command/test run Succeeded in 0s (run/…7663a2b1)
lint: Command/lint run Succeeded in 0s (run/…4e6f107c)
run/…b2a9c26c: deploy: run of Command/deploy, asked by user:dev
  why: the Policy ask-before-deploy asks first
...
Approve run/…b2a9c26c? [y = yes, n = reject, Enter = later] y
deploy: Command/deploy run Succeeded in 0s (run/…b2a9c26c)
Workflow/release run Succeeded in 6.3s (run/…eb041965)
```

In a script, where nobody can answer, it prints the `up1x approve` command for `deploy` and
exits with code 4. The release goes on once you ran that.
