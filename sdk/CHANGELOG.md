# Changelog

What changes in the Go SDK for up1x plugins, `github.com/up1x/up1x/sdk`, for those who
write one. [The changelog of up1x](https://github.com/up1x/up1x/blob/main/CHANGELOG.md)
has the rest.

## Unreleased

### Added

- `Request.CallerDir` is the absolute path of the folder that a Run was called from. It is set only when the object asks for it, or something that it calls as an orchestrator: mark a field of its schema with `x-up1x-caller-dir`, as [the format of a Package](https://github.com/up1x/up1x/blob/main/spec/package.md) says. Otherwise it is empty.
- `Ended` is the error of a handler that stopped its action as its context was done, and that knows that nothing of the action runs any more. A Run that ran out of time then fails with the reason `Timeout`, and its object is free at once. With the error of the context, as before, the outcome of the Run is unknown and a person is asked.

### Changed

- `Sudo` returns the error of `Ended` when the program ended as it was asked to. When it had to be killed, or may still run, the error is that of the context, as before.

## 0.1.0-alpha.1

The first version, for Go 1.27 and version 1 of the plugin protocol. It has no dependencies.
Start with [the documentation of the package](https://pkg.go.dev/github.com/up1x/up1x/sdk@v0.1.0-alpha.1).

### Added

- `NewServer` answers the handshake, health checks and shutdown of the kernel, and routes each action to its handler: `Action`, and `DryRun` for the plan of one.
- `Reconcile` keeps an object as its spec says, with `GetObject`, `ListObjects` and `WatchObjects` to read others.
- `Validate` finds mistakes in an object before it is stored, and `Calls` tells the kernel which actions an object calls.
- A handler writes the log, the progress and the status of its object, reads blobs, and starts other Runs with `CreateRun`.
- `ResolveSecret` gives the value of a Secret, and `Mask` hides a value in the log.
- `RequestInput` asks a person a question, and `SaveCheckpoint` keeps where a Run is while it waits.
- `EmitEvent`, `WatchEvents` and `Webhook` send and receive events.
- `Sudo` runs a program as root, for an action with the privilege `root`, and `PrivilegedArgv` tells the kernel which one that is.
- The package `template` splits a text into its `${...}` expressions and the rest.
