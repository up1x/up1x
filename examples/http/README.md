# http

A shop whose web API is wrapped by a Composition. The kind `Shop` of the
local Package `shop` makes one `HttpApi` from its `url`, and its action
`item` calls `get` on it with the path `/items/<id>`. Its traits come from
that call, so reading an item is `read` and runs without asking.

```sh
make -C plugins/http build
# add this working copy to dev.officialSources in ~/.config/up1x/config.yaml
cd examples/http
up1x trust
up1x apply
up1x run shop/demo item --with id=1
```

The API must answer at the `url` of `shops.demo`, `http://127.0.0.1:8080`
here. The test in `cmd/up1x` runs this workspace end to end against an
API of its own.
