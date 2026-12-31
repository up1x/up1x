# archive

The workspace at the end of [the guide to your own kind](../../docs/kinds.md): the local Package
`archive` makes the kind `Archive`, whose action `make` runs `tar`, measures the result, sends it when
there is a token, and cleans up. `send.sh` stands for the program of your storage.

```sh
cd examples/archive
up1x apply
up1x secret set storage
up1x run notes
```

It prints how many bytes the archive has. `up1x logs notes` shows what each step wrote, with `***` in
place of the token.
