# hello

The smallest workspace that does something: one `Command` that the
`exec` Package from this working copy runs on this machine, and a Policy
that lets it run without asking.

```sh
make -C plugins/exec build
# add this working copy to dev.officialSources in ~/.config/up1x/config.yaml
cd examples/hello
up1x trust
up1x apply
up1x run command/hello
```

The test in `cmd/up1x` runs this workspace end to end.
