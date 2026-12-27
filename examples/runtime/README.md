# runtime

The workspace at the end of [the tutorial](../../docs/getting-started.md): the
commands `hello` and `reset`, a web server that Docker keeps running, and a Policy
that asks you before `reset` runs. It needs Docker 25 or later.

```sh
cd examples/runtime
up1x apply
up1x run reset
```

The web server answers at <http://127.0.0.1:8080>. `up1x delete --all` removes it.
