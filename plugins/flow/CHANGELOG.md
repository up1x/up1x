# Changelog

What changes in the Package `flow`.

## 0.1.0-alpha.1

The first version.

### Added

- `Workflow` runs steps on other objects, one after the other or in parallel, and passes the outputs of a step to later ones.
- Ask a person a question between steps, retry a step, and go on past one that may fail.
- `up1x run retry` continues a Workflow that failed, without the steps that succeeded.
