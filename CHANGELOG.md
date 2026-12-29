# Changelog

What changes in up1x: the command line, the kernel and the plugins. A line about
one plugin starts with its name.

## Unreleased

### Upgrade notes

- `exec`, `runtime`, `events`, `flow` and `http` are part of up1x now. Take them out of `packages` in each `up1x.yaml`, and run `up1x apply`, which writes `up1x.lock` anew or removes it. A Package that names one of them under `dependencies` writes the lowest version it needs, such as `http@>=0.1.0`.
- Until that `up1x apply`, a workspace of 0.1.0-alpha.1 starts no new Run and `up1x status` names the lines to correct. Afterwards its schedules and services go on, with the Runs, logs and values of Secrets that were there. A Run of a Command that still awaited an approval becomes `Stale`: start it again.
- A kind of your own with the name or the short form of one that comes with up1x, such as `Service` and `services`, clashes with it now also where you did not list that Package. Write its objects as manifests with `apiVersion` and `kind`, and name them with their group: `up1x get services.svc.example.com/web`.
- up1x 0.1.0-alpha.1 cannot open a store that this version has opened, nor apply an `up1x.yaml` without those Packages. Update every machine that shares the files of a workspace.
- The first time that this version opens a store, it keeps a copy of it as it was, `before-upgrade.db` in the folder that `.up1x/store-path` names. To go back, install 0.1.0-alpha.1, put back your old `up1x.yaml` and `up1x.lock`, and put the copy in the place of `store.db`, as [the install page](https://github.com/up1x/up1x/blob/main/docs/install.md#go-back-to-the-version-before) says. What happened since is lost then.
- Run `up1x kernel install-service` again where you installed the kernel service. Until then a service whose folder is gone is started again and again.

### Added

- A Package with a small kind is one file: write its Definitions in `up1x-package.yaml` after the Package, each after a line `---`. `definitions` still names files for more. A Definition in `up1x.yaml` is refused with where it goes.
- `events`: at a terminal, `up1x apply` offers to keep a schedule or Trigger that you add, or start again, going: with a yes it installs the kernel service, so that it runs after your last command and after a login too. When the last one goes, `up1x apply` says how to remove the service.
- `up1x apply -f job.yaml` stores the objects of a file of manifests without a Project in the workspace, next to what its files declare and without removing anything, also with `-g` or `-p`. `-f -` reads them from standard input. A command or workflow that you apply so runs without a question when you type it, as one of your files does; one that an agent applied asks. An entry file after `-f` works as before.
- `up1x init` in a folder that has files of manifests, such as the `job.yaml` that you applied with `-f`, writes an `up1x.yaml` that includes them by name, rather than the example. It leaves out the YAML files of other tools, and says when a Package is missing.
- Tab completes the names of your objects: `up1x run h` becomes `up1x run hello`, and `up1x get`, `logs`, `delete`, `stop`, `start` and `history` complete `service/web`. The names come from the files of the workspace, so no kernel is started. It needs the script of `up1x completion`.
- `exec`: a Command with `runIn: caller` runs in the folder where you call it, or that of `-C`, rather than in its workspace, so a command that you keep in the workspace of `-g` works everywhere: `up1x -g run format`. `workdir` is then relative to that folder. The approval and the audit log show the folder, the steps of a Workflow have that of the Workflow, and an AI agent has the one that `up1x mcp` was started in. For authors of Packages: `x-up1x-caller-dir` marks a field that asks for the folder, and the plugin gets it as `CallerDir`.
- `up1x logs backup` shows what a command, a workflow or any other object printed the last time that it ran, and says which Run that was. Before, you had to find its Run in `up1x get runs` first. Of a workflow it also shows the log of each step, as `up1x logs <run>` does now.
- `up1x get command/backup --runs` lists the Runs of one object, and `up1x get run/<id> --runs` the steps of a Run.
- `up1x workspace list` shows the kernel service of each workspace, `running` or `stopped`, and marks a workspace whose folder is missing.
- `up1x kernel install-service --uninstall -C <path>` removes the service also when the folder is gone.

### Changed

- The five plugins of up1x come with the program and have its version. Their kinds are there in every workspace, without a line under `packages`, a download or `git`, and `up1x apply` works offline. Each still runs as a process of its own.
- up1x asks for trust only for Packages from git, before it fetches them. Your own files and the Packages in the folder of a workspace are applied without a question, as you type `up1x apply` yourself. In a folder of somebody else, look first with `up1x check` and `up1x apply --dry-run`, which run nothing of it.
- An AI agent cannot be the first to apply a workspace: you run `up1x apply` there once.
- `up1x.lock` holds only Packages from git, and there is none without them.
- After an update of up1x, schedules and services go on without an `up1x apply`. A workspace that does not fit the new version waits instead: `up1x status` says which object or line, and how to go on, and `up1x workspace list` marks it.
- A kernel service or `up1x serve` whose program was updated takes the new version up by itself, once no Run is running.
- `host/local`, this machine, is there in every local workspace, also in one that runs no command.
- `up1x approve <run>` prints what the program prints, as `up1x run` does. Before, you had to ask `up1x logs` for it. What up1x itself says there, such as what you approve, now goes to standard error.
- `exec`: a program that runs longer than its timeout fails its Run with `Timeout`, which names the timeout and `spec.timeout`, and you can run it again at once. Before, up1x asked what became of it, without a word about a timeout, and the Command was held until you answered. It still asks about a program on another machine, one that left a process running, such as a daemon, and one that runs as root and had to be killed, and says which timeout passed.
- A command whose Run waits for another one on the same object says which: `Command/build run waits for run/…4f5e859d, which runs on the same object`. An AI agent is told too. Before, nothing was printed until its turn came, or until it failed with `Locked` after 5 minutes.
- `flow`: when a step of a Workflow waits for your approval, a question or a password, `up1x run` asks you in place, at any depth, and so does an action of a kind that you built from others. Without a terminal, or for an AI agent, it prints the `up1x approve` command of that step, and exits with code 4 once nothing else runs; `--wait` waits longer. Before, it went on without a word until the approval expired, after 24 hours. Over MCP, `up1x_run` and `up1x_get` say it in `next`.
- `flow`: `up1x run` prints a line for each step of a Workflow as it ends, and for each part of a kind that you built from others: `Command/test run Succeeded in 100ms (run/…41bc7056)`. Of a step that failed it shows the end of the log and the error, `next:` names the log of that step, and the error of the whole says why, which `up1x apply`, `up1x get` and an AI agent show too: `step test failed: sh exited with exit code 3`. Before, all that you saw was that a step failed.
- `flow`: the warning that a step cannot be undone comes only when its Package or `traits` in `up1x.yaml` says so. Before, it came before every Command, `echo` too.
- The download of up1x is half as large, without what only a debugger reads.
- `up1x check` and `up1x apply` compare the parts and the calls of a kind that you built from others with the kinds that they use: a field that is not there, a value or an expression of another type, and a required field that is left out are told with their line. Before, you found out when you used the kind.

### Fixed

- `up1x apply` and `--dry-run` print a change of a service, command or another object once, under that object. Before, the same change was also under `Project`.
- `exec`: a Command whose script starts a program in the background with `&` ends about a second after the script itself. Before, `up1x run` waited until that program ended, or until the timeout. The program goes on, but what it writes from then on is not in the log: send its output to a file.
- The kernel service of a workspace whose folder is gone stops, and is not started again every few seconds. Once the folder is back, the next command there starts it.
- A schedule in a Composition whose children all have nothing to converge, such as only a Source and a Trigger, runs after `up1x apply`. Before, its children were never stored, without a word. For a workspace that has one already, run `up1x apply` once.
- `up1x delete` deletes a part of a kind that you built from others also when a new version of that kind no longer has it, or when the whole is gone, with the values that it was made with. Before, it was refused with `RenderFailed`, and the part stayed for good.
- A part that you take out of a kind that you built from others, such as a Trigger, does not come back when something else of the workspace changes at the moment that `up1x apply` stores that. Before, its schedule could go on until the next `up1x apply`.
- `events`: `up1x apply` warns of a new Trigger that stops with the kernel also when its Source was there before.
- A template can read the facts about this machine, such as `${refs['host/local'].status.outputs.os}`.
- `--wait` counts the time from when a Run asks. Before, a Run that asked later than that ended the command at once, with exit code 4.
- A command that waits for a Run while you update up1x goes on with the kernel of the new version. Before, it could end that kernel, and another command then failed with `connection closed`.
- `up1x run` of a command to which an Overlay in `up1x.yaml` adds a field, such as `env`, asks for no approval because of that, and an `allow` counts for it. Before, up1x took such a field for one written through the API.
- A Trigger that is a part of a kind that you built from others runs for whoever wrote the whole. Before, once someone else, or an agent, ran an action that changed an output which the Trigger reads, it ran for them and with their rights.
- `up1x apply`, `stop` and `delete` that you repeat wait for the Run of the first time while it awaits an approval or runs, ask for the same approval, and exit as it does. Before, they exited with 0 at once, as if all was done.
- Taking a service out of `up1x.yaml` together with the Overlay that patches it deletes it as it runs. Before, up1x first started it once without the Overlay, with a program that had maybe never run. An Overlay or a layer that you change while a delete waits for your approval no longer starts the service again, and the approved delete goes on. When an agent wrote that Overlay and the delete runs a program, it asks first, as it does while the Overlay is still there.
- An answer counts only with Enter. A `y` that Ctrl+D ended was taken as a yes.
- A schema whose default holds itself no longer ends the kernel.
- `up1x get` knows a kind whose Definition does not say `storage: true` also while the workspace file does not load.
- Ctrl+C ends a command that asks you something, such as whether you trust a workspace or for the value of a Secret. It did nothing there. A second Ctrl+C ends any command at once.

## 0.1.0-alpha.1

The first version, for Linux and macOS on amd64 and arm64. Start with
[the tutorial](https://github.com/up1x/up1x/blob/main/docs/getting-started.md).

### Added

- `install.sh` installs up1x and replaces an older version, without sudo.
- `up1x init` writes a first `up1x.yaml` with a command to try, and `up1x -g init` one for the commands that you want in every folder.
- `up1x -p shop` chooses the project `shop` by its name in any folder, for every command. `up1x -p lamps init` starts one that has no folder of its own, and up1x keeps it for you.
- All that up1x keeps for you is in one folder, `~/.up1x`, or the one that `UP1X_HOME` names. Its `.gitignore` leaves what you write there for a repository of dotfiles.
- Declare commands, services, APIs and workflows as objects in YAML files, and make them real with `up1x apply`; `--dry-run` shows the changes first, field by field.
- `up1x run hello` runs the command or workflow `hello` by its name alone. It prints what the program writes while it runs, and nothing else on standard output, so that its output can go to another program. When the program prints nothing, it prints what the action gave, such as the answer of a web API.
- `up1x apply` and `up1x run` show how each Run goes while they wait, what became of it and how long it took, and the end of its log when it failed, and `up1x apply` sums up at the end. Colors are only for a terminal, and `NO_COLOR` turns them off.
- `up1x apply` asks at a terminal whether you trust a workspace that is new on your machine, or whose `up1x.lock` changed, before it fetches a Package. On a server or in CI, a rule under `trust` in `~/.up1x/config.yaml` answers that for the folders and the Packages it names.
- Every action, also a removal, is a Run with a status, a log and an entry in the audit log, which `up1x audit export` writes as JSON Lines.
- Policies allow, deny or ask for an approval. Without one, an action that cannot be undone or runs as root asks first. A command that you type yourself runs at once, unless its Package says that it cannot be undone or an agent changed it last.
- An approval shows what will run, such as the script of a command, and why it is asked for: that it cannot be undone, which agent wrote it, which Policy asks, or what keeps an `allow` from counting. A Run asks once, however many Policies want it, and at a terminal `up1x approve` shows all of that and then asks.
- An AI agent works through `up1x mcp` or the command line under the same Policies. A caller that up1x recognizes as an agent cannot approve anything.
- A program that an agent wrote or changed, such as a service that runs on your machine, asks first and shows what it will run, also when it can be undone. A Package says with the trait `runsPrograms` which of its actions run programs.
- `up1x trust --agents` lets an agent at your command line, such as Claude Code, apply and run what it writes in one workspace without asking you each time. What cannot be undone or runs as root still asks. An agent that works through `up1x mcp` is judged as before.
- Install Packages with new kinds from a git tag or a local folder. up1x shows what they may do before the first install, and `up1x.lock` keeps their versions and checksums.
- Build kinds of your own from others with Compositions, in a Package without code.
- Keep the values of Secrets encrypted in the store and hidden in logs, with the key in the keyring of the system, or in a file where there is none.
- `up1x status` shows on one screen which objects are not `Ready`, which Runs are under way, and what awaits an answer. `up1x get` shows objects as a table with what matters for their kind, whether each is `Ready`, and its age.
- `up1x stop` stops services, sources and triggers for now and deletes nothing, and `up1x start` or the next `up1x apply` starts them again.
- `up1x delete` takes several objects, and with `--all` every object of the kinds from Packages; Secrets and Policies stay. It shows what goes, and what of it for good, and asks once.
- Continue a workflow that failed with `up1x run retry`.
- `up1x history` lists the revisions of an object, and `up1x revert` goes back to one, for what your files do not declare. What they do is changed there.
- When a Run is cut off, as by a power failure, and may not run again by itself, `up1x approve` asks what became of it: run it again, or take it as done or failed.
- Find mistakes with `up1x check` and `up1x doctor`. An error in a file names its line, and an error about a field, kind, action, value or object suggests the one that was likely meant.
- `up1x check` and `up1x apply` warn of a reference to an object that does not exist, and of a schedule or another trigger that will not run by itself: as the kernel stops when nobody uses it, or as each run would wait for an approval. They say which command or Policy changes that.
- `up1x doctor` notes what only the store holds, and `up1x logs service/web` says where the program of a service writes.
- Read about any kind with `up1x explain`, and get completion in editors with `up1x schema sync`.
- `up1x help` and `--help` explain every command with examples, a mistyped command gets a suggestion, and `up1x completion` completes commands and flags in bash, zsh, fish and powershell.
- Back up and restore the store of a workspace with `up1x store backup` and `up1x store restore`.
- Share a workspace between people with `up1x serve`, over TLS with tokens and Roles. It is experimental. A command that waits for a Run there outlasts a restart of the server.
- `exec`: `Command` runs a program or a script in the folder of the workspace, with typed inputs that reach it as environment variables, never through a shell.
- `exec`: `up1x run <name>` runs a Command by its name alone, and `cmd` is short for its kind.
- `exec`: The `script` of a Command belongs to the shell: `${NAME}` in it is a variable of the shell, and values of other objects reach it through `env`. `sh` reads it, unless you write another `interpreter`.
- `exec`: `secrets` gives a Command values that Secrets hold, as environment variables, also as root and over `ssh`.
- `exec`: `Host` stands for this machine, or for another one over `ssh`, where programs and Commands run too.
- `exec`: Run as root through `sudo`, after an approval. up1x asks for the password and gives it to `sudo` alone.
- `exec`: A program that an agent has it run gets `UP1X_AGENT=1`, so that up1x takes no approval from it.
- `runtime`: `Service` keeps a program running in Docker, under launchd or systemd, or as a process while you develop.
- `runtime`: `svc` is short for `service`, as in `up1x stop svc/web`.
- `runtime`: `secrets` gives the program of a Service, in Docker or as a process, values that Secrets hold.
- `runtime`: `Network` and `Volume` make those of Docker, before the Services that use them.
- `runtime`: A Service that is gone, or stopped against its restart policy, runs again, and its condition `Ready` says how it is.
- `runtime`: Removing a Service keeps its volumes; removing a Volume asks first.
- `runtime`: `suspend: true` stops a Service and keeps all that it has, until it is taken away again.
- `runtime`: A Service that an agent wrote or changed runs its program outside a container, or in one that can write to your workspace, only once you approved it. The program gets `UP1X_AGENT=1`, so that up1x takes no approval from it.
- `events`: `Source` emits events on a cron schedule, when a file changes, when the answer of a URL changes, and for webhooks that reach `up1x serve`.
- `events`: `Trigger` runs actions for the events that match, with a filter, a throttle and inputs from the event.
- `events`: `suspend: true` stops a Source or a Trigger until it is taken away again.
- `events`: A restart of up1x neither repeats an event nor runs an action twice for one.
- `flow`: `Workflow` runs steps on other objects, one after the other or in parallel, and passes the outputs of a step to later ones.
- `flow`: Ask a person a question between steps, retry a step, and go on past one that may fail.
- `flow`: `up1x run retry` continues a Workflow that failed, without the steps that succeeded.
- `http`: `HttpApi` calls a web API with the methods GET, HEAD, POST, PUT, PATCH and DELETE, without code.
- `http`: Send the credential from a Secret as a bearer token, basic authentication, a header, a query parameter or a part of the path. It never reaches another host.
- `http`: GET and HEAD run freely; the other methods ask first unless a Policy allows them.
- `events` and `runtime`: Sources, Triggers and Services with the backend `process` work only while the kernel of the workspace runs, and it stops after 10 minutes with no client and no Run. `up1x kernel install-service` keeps it running.
