# chain

Two kinds of the local Package `web`, of which `up1x apply` runs one after the other. `Bundle` packs
a folder into a file, and `Site` unpacks that file into `public/<name>`. A `Site` reads the name of the
file from the outputs of the `Bundle`, so it follows by itself.

```sh
cd examples/chain
up1x apply
cat public/blog/index.html
```

Change a page, and the next `up1x apply` runs both again. Take `blog` out of `up1x.yaml`, and it runs the
action `remove`, which takes `public/blog` away.
[The guide to your own kind](../../docs/kinds.md#5-let-up1x-apply-run-it) says more.
