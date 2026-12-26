# Changelog

What changes in the Package `exec`.

## 0.1.0-alpha.1

The first version.

### Added

- `Command` runs a program or a script in the folder of the workspace, with typed inputs that reach it as environment variables, never through a shell.
- `up1x run <name>` runs a Command by its name alone, and `cmd` is short for its kind.
- The `script` of a Command belongs to the shell: `${NAME}` in it is a variable of the shell, and values of other objects reach it through `env`. `sh` reads it, unless you write another `interpreter`.
- `secrets` gives a Command values that Secrets hold, as environment variables, also as root and over `ssh`.
- `Host` stands for this machine, or for another one over `ssh`, where programs and Commands run too.
- Run as root through `sudo`, after an approval. up1x asks for the password and gives it to `sudo` alone.
- A program that an agent has it run gets `UP1X_AGENT=1`, so that up1x takes no approval from it.
