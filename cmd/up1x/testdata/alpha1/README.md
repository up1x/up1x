# What up1x 0.1.0-alpha.1 left

The workspace `shop` and its store, as the released up1x 0.1.0-alpha.1 made them, for the
tests of an upgrade. Nothing in it is real: `store/key` is the key of this store alone, and
the Secret `api-token` holds `not-a-real-token`. The user is `dev` on the machine `devbox`, in
a container.

The store has Runs with their logs, one of them a Workflow that failed, a Secret, a schedule
that ran, and `command/from-the-api`, which no file declares.

`make.sh` makes `store/` and `shop/up1x.lock` anew, and says how to run it. For a later
version, copy the folder, set the versions in `shop/up1x.yaml`, or leave `packages` with
`./pkgs/lamp` alone from 0.1.0-alpha.2 on, and run it with that version. Before you commit
it, look at what `strings store/store.db` prints, and at its size.
