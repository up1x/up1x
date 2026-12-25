# Changelog

What changes in up1x, the program with the command line and the kernel. Each
plugin has a changelog of its own, in `plugins/<name>/CHANGELOG.md`.

## 0.1.0-alpha.1

The first version, for Linux and macOS on amd64 and arm64.

### Added

- Declare commands, services, APIs and workflows as objects in YAML files, and make them real with `up1x apply`; `--dry-run` shows the changes first, field by field.
- `up1x apply` and `up1x run` show how each Run goes while they wait, what became of it and how long it took, and `up1x apply` sums up at the end. Colors are only for a terminal, and `NO_COLOR` turns them off.
- Every action, also a removal, is a Run with a status, a log and an entry in the audit log, which `up1x audit export` writes as JSON Lines.
- Policies allow, deny or ask for an approval. Without one, an action that cannot be undone or runs as root asks first.
- An AI agent works through `up1x mcp` or the command line under the same Policies. A caller that up1x recognizes as an agent cannot approve anything.
- Install Packages with new kinds from a git tag or a local folder. up1x shows what they may do before the first install, and `up1x.lock` keeps their versions and checksums.
- Build kinds of your own from others with Compositions, in a Package without code.
- Keep the values of Secrets encrypted in the store and hidden in logs, with the key in the keyring of the system, or in a file where there is none.
- Go back to an earlier revision of an object with `up1x revert`, and continue a workflow that failed with `up1x run retry`.
- Find mistakes with `up1x check` and `up1x doctor`, read about any kind with `up1x explain`, and get completion in editors with `up1x schema sync`.
- `up1x help` and `--help` explain every command with examples, a mistyped command gets a suggestion, and `up1x completion` completes commands and flags in bash, zsh, fish and powershell.
- `up1x stop` stops services, sources and triggers for now and deletes nothing, and `up1x start` or the next `up1x apply` starts them again.
- `up1x delete` takes several objects, and `--all` for everything but Secrets and Policies. It shows what goes, and what of it for good, and asks once.
- `up1x status` shows on one screen which objects are not `Ready`, which Runs are under way, and what awaits an answer.
- `up1x get` shows objects as a table with what matters for their kind, whether each is `Ready`, and its age.
- Back up and restore the store of a workspace with `up1x store backup` and `up1x store restore`.
- Share a workspace between people with `up1x serve`, over TLS with tokens and Roles. It is experimental.
