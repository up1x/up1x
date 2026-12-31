# lamp

The workspace at the end of [the guide to a kind for a web API](../../docs/packages.md):
the local Package `lamp` makes the kind `Lamp` from the web API of a lamp, without a
program. Its action `show` reads, so it never asks; `on` runs at once for you, by the
Policy, and an AI agent waits for your approval.

```sh
cd examples/lamp
up1x apply
up1x run kitchen
up1x run kitchen on
```

A lamp has to answer at the `url` of each. A `GET` there gives `{"lit": false}`, and a
`POST` to `/on` below it turns the lamp on and gives `{"lit": true}`.
