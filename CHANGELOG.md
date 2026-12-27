# Changelog

What changes in up1x, the program with the command line and the kernel. Each
plugin has a changelog of its own, in `plugins/<name>/CHANGELOG.md`.

## 0.1.0-alpha.1

The first version, for Linux and macOS on amd64 and arm64.

### Added

- `up1x init` writes a first `up1x.yaml` with a command to try, and `up1x -g init` one for the commands that you want in every folder.
- `up1x -p shop` chooses the project `shop` by its name in any folder, for every command. `up1x -p lamps init` starts one that has no folder of its own, and up1x keeps it for you.
- All that up1x keeps for you is in one folder, `~/.up1x`, or the one that `UP1X_HOME` names. Its `.gitignore` leaves what you write there for a repository of dotfiles.
- Declare commands, services, APIs and workflows as objects in YAML files, and make them real with `up1x apply`; `--dry-run` shows the changes first, field by field.
- `up1x apply` and `up1x run` show how each Run goes while they wait, what became of it and how long it took, and `up1x apply` sums up at the end. Colors are only for a terminal, and `NO_COLOR` turns them off.
- `up1x run` prints what the program writes while it runs, and nothing else on standard output, so that its output can go to another program. When a Run of an apply fails, the end of its log is shown.
- `up1x run hello` runs the command or workflow `hello` by its name alone.
- `up1x run` prints what an action gave, such as the answer of a web API, when its program printed nothing itself.
- `up1x apply` asks at a terminal whether you trust a workspace that is new on your machine, or whose `up1x.lock` changed, before it fetches a Package. On a server or in CI, a rule under `trust` in `~/.up1x/config.yaml` answers that for the folders and the Packages it names.
- Every action, also a removal, is a Run with a status, a log and an entry in the audit log, which `up1x audit export` writes as JSON Lines.
- Policies allow, deny or ask for an approval. Without one, an action that cannot be undone or runs as root asks first. A command that you type yourself runs at once, unless its Package says that it cannot be undone or an agent changed it last.
- An approval shows what will run, such as the script of a command, and a Run asks once, however many Policies want it.
- An approval says why it is asked for: that it cannot be undone, which agent wrote it, which Policy asks, or what keeps an `allow` from counting. At a terminal, `up1x approve` shows all of that and then asks.
- An AI agent works through `up1x mcp` or the command line under the same Policies. A caller that up1x recognizes as an agent cannot approve anything.
- A program that an agent wrote or changed, such as a service that runs on your machine, asks first and shows what it will run, also when it can be undone. A Package says with the trait `runsPrograms` which of its actions run programs.
- `up1x trust --agents` lets an agent at your command line, such as Claude Code, apply and run what it writes in one workspace without asking you each time. What cannot be undone or runs as root still asks, and so does all that comes through `up1x mcp`.
- Install Packages with new kinds from a git tag or a local folder. up1x shows what they may do before the first install, and `up1x.lock` keeps their versions and checksums.
- Build kinds of your own from others with Compositions, in a Package without code.
- Keep the values of Secrets encrypted in the store and hidden in logs, with the key in the keyring of the system, or in a file where there is none.
- Go back to an earlier revision of an object with `up1x revert`, and continue a workflow that failed with `up1x run retry`.
- An error in a file names its line, and suggests the field, kind, action or value that was likely meant.
- A command about an object that is not there suggests the one with a similar name.
- A reference to an object that does not exist is warned of by `up1x check` and `up1x apply`, with the name that was likely meant.
- `up1x check` and `up1x apply` warn when a schedule or another trigger will not run by itself: as the kernel stops when nobody uses it, or as each run would wait for an approval. They say which command or Policy changes that.
- `up1x doctor` notes what only the store holds, and `up1x logs service/web` says where the program of a service writes.
- Find mistakes with `up1x check` and `up1x doctor`, read about any kind with `up1x explain`, and get completion in editors with `up1x schema sync`.
- `up1x help` and `--help` explain every command with examples, a mistyped command gets a suggestion, and `up1x completion` completes commands and flags in bash, zsh, fish and powershell.
- `up1x stop` stops services, sources and triggers for now and deletes nothing, and `up1x start` or the next `up1x apply` starts them again.
- `up1x delete` takes several objects, and `--all` for everything but Secrets and Policies. It shows what goes, and what of it for good, and asks once.
- `up1x status` shows on one screen which objects are not `Ready`, which Runs are under way, and what awaits an answer.
- When a Run is cut off, as by a power failure, and may not run again by itself, `up1x approve` asks what became of it: run it again, or take it as done or failed.
- `up1x get` shows objects as a table with what matters for their kind, whether each is `Ready`, and its age.
- Back up and restore the store of a workspace with `up1x store backup` and `up1x store restore`.
- Share a workspace between people with `up1x serve`, over TLS with tokens and Roles. It is experimental. A command that waits for a Run there outlasts a restart of the server.
