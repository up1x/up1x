# sdk

The Go SDK for up1x plugins: `github.com/up1x/up1x/sdk`.

A plugin is a program the kernel starts and talks to over stdin and stdout
with the plugin protocol described in [`../spec/protocol`](../spec/protocol).
The SDK answers the handshake, health checks and shutdown, routes each
action to its handler, and gives handlers the calls a plugin makes to the
kernel: `run/log`, `run/progress` and `object/status`. `sdk.Sudo` runs a
program as root, for an action that runs with privilege root, and
`Server.PrivilegedArgv` registers what tells the kernel which program that
is.

The module has no dependencies. Its protocol types are written by hand and
tested against the schemas in `spec/protocol`.

The plugins in [`../plugins`](../plugins) use the SDK of the working copy. For one of your
own, [the changelog](CHANGELOG.md) names the versions and what changed in each.

`internal/testplugin` is the plugin the kernel's tests run.
