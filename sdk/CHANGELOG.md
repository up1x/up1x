# Changelog

What changes in the Go SDK for up1x plugins, `github.com/up1x/up1x/sdk`, for those who
write one. [The changelog of up1x](https://github.com/up1x/up1x/blob/main/CHANGELOG.md)
has the rest.

## 0.1.0-alpha.4

An event about a Run names the Run that made it. The Go API is as it was.

### Added

- The data of the event `dev.up1x.run.phase` has `parentRun`, the Run that made this one, as a Workflow makes one for each step.

## 0.1.0-alpha.3

A plugin reads ownership from an annotation, and can take what a program under sudo writes.

### Upgrade notes

- Read whether up1x only reads an object from its annotation `up1x.dev/ownership`, in place of `Metadata["ownership"]`: [the values](https://github.com/up1x/up1x/blob/main/spec/kinds.md#ownership).

### Added

- `SudoCommand.Stdout` takes what the program writes on standard output, in place of the log.
- `StaticCall.TimeoutMs` tells the kernel the timeout that a step gives its action, and `StaticCall.Field` where the step is written, for an error about it.

### Changed

- `NewRun.Timeout` may be longer than the timeout of the action, up to its [`maxTimeout`](https://github.com/up1x/up1x/blob/main/spec/package.md). One that is longer is refused.

## 0.1.0-alpha.2

A handler can say that what it stopped has ended, and learn the folder that a Run was called from.

### Added

- `Ended` is the error of a handler that stopped its action at the deadline and left nothing running. The Run then fails with the reason `Timeout`.
- `Request.CallerDir` is the folder that a Run was called from, for an object whose schema asks for it with [`x-up1x-caller-dir`](https://github.com/up1x/up1x/blob/main/spec/package.md).

### Changed

- `Sudo` returns the error of `Ended` when the program ended as it was asked to.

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
