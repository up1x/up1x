# hack

Tools to develop and release up1x. Nothing here is part of the product, and
the [Makefile](../Makefile) starts all of it, so use its targets.

- `release/` builds the archives, the licenses and the notes of a release:
  `make dist` and `make notes`.
- `test/` runs tests in containers, and builds every release without
  publishing it: `make test-linux`, `make test-dist` and the like.
