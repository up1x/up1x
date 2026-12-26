# Changelog

What changes in the Package `exec`.

## 0.1.0-alpha.1

The first version.

### Added

- `Command` runs a program or a script in the folder of the workspace, with typed inputs that reach it as environment variables, never through a shell.
- `Host` stands for this machine, or for another one over `ssh`, where programs and Commands run too.
- Run as root through `sudo`, after an approval. up1x asks for the password and gives it to `sudo` alone.
- A program that an agent has it run gets `UP1X_AGENT=1`, so that up1x takes no approval from it.
