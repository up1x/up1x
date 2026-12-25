# Changelog

What changes in up1x, the program with the command line and the kernel. Each
plugin has a changelog of its own, in `plugins/<name>/CHANGELOG.md`.

## 0.1.0-alpha.1

The first version, for Linux and macOS on amd64 and arm64.

### Added

- Declare commands, services, APIs and workflows as objects in YAML files, and make them real with `up1x apply`; `--dry-run` shows the changes first.
- Every action, also a removal, is a Run with a status, a log and an entry in the audit log, which `up1x audit export` writes as JSON Lines.
- Policies allow, deny or ask for an approval. Without one, an action that cannot be undone or runs as root asks first.
- An AI agent works through `up1x mcp` or the command line under the same Policies. A caller that up1x recognizes as an agent cannot approve anything.
- Install Packages with new kinds from a git tag or a local folder. up1x shows what they may do before the first install, and `up1x.lock` keeps their versions and checksums.
- Build kinds of your own from others with Compositions, in a Package without code.
- Keep the values of Secrets encrypted in the store and hidden in logs, with the key in the keyring of the system, or in a file where there is none.
- Go back to an earlier revision of an object with `up1x revert`, and continue a workflow that failed with `up1x run retry`.
- Find mistakes with `up1x check` and `up1x doctor`, read about any kind with `up1x explain`, and get completion in editors with `up1x schema sync`.
- Back up and restore the store of a workspace with `up1x store backup` and `up1x store restore`.
- Share a workspace between people with `up1x serve`, over TLS with tokens and Roles. It is experimental.
