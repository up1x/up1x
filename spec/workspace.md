# Finding a workspace and its store

Every `up1x` command first finds the entry file of a workspace, then the
store of that workspace. It finds the same store whether it runs from a
terminal, cron, an IDE or a non-login shell over ssh.

## The entry file

The first of these that is given selects the entry file:

1. one of these flags, of which only one may be given:
   - `-f` (`--file`): that file, relative to the working folder unless
     absolute;
   - `-g` (`--global`): `up1x.yaml` or `up1x.yml` in the user workspace,
     the folder `global` in the up1x folder of the user
     ([`trust.md`](trust.md)), apart from `config.yaml` and `trust.yaml`;
   - `-p <name>` (`--project`): `up1x.yaml` or `up1x.yml` in the workspace
     whose Project has that name ([below](#choosing-a-project-by-its-name));
2. the file named by the environment variable `UP1X_FILE`, as with `-f`;
3. `up1x.yaml` or `up1x.yml` in the working folder or the nearest folder
   above it.

The exception is `up1x apply -f` with a file of manifests without a Project: it selects no
entry file, and the workspace is chosen as without `-f`
([`cli.md`](cli.md#applying-manifests)).

`-C <folder>` replaces the working folder, and goes with any of them. The search upward resolves
symbolic links first, then stops:

- before the home folder of the user;
- at a folder on another file system than the working folder;
- before a folder that belongs to another user, which is never looked
  into.

When the search finds nothing, the command fails and the message suggests
`-C`, `-p` and `-g`. up1x never falls back to the user workspace on its own.
`up1x -g init` makes the user workspace.

The home folder itself is never a workspace, however it is named: its entry
file would count for every folder below it. An entry file there, and a search
that starts there, is an error that suggests `-g`.

A folder with both `up1x.yaml` and `up1x.yml` is an error. An entry file
that is not a regular file, or that belongs to another user, is refused;
a symbolic link is followed and the file it leads to is checked.

### Choosing a Project by its name

`-p <name>` looks at the workspaces of this machine, from any folder:

- `projects/<name>` in the up1x folder of the user, for a Project that has no
  folder of its own; `up1x -p <name> init` makes it;
- every workspace whose summary has that Project
  ([below](#summaries-and-stores-left-behind)), or whose files declare it while
  the summary has none yet. One left behind does not count.

When more than one workspace has the name, the command fails and names them
all: up1x never chooses, as any clone may call its Project what it likes. When
none has it, the message suggests one with a similar name, and the `init` that
makes it. The name is a DNS-1123 label; anything else is refused before a
folder is looked at. A Project that was applied from another file than `up1x.yaml` or
`up1x.yml` is not opened by its name: the message gives the `-f` that chooses it, as
those files may declare another Project. `up1x -p <name> init` refuses a name that a workspace has.

## The folder `.up1x`

The folder `.up1x` at the root of a workspace holds pointers to the store
and a cache. up1x creates it with mode `0700` and writes in it a `.gitignore`
whose only line is `*`, again whenever that file is missing, so git
ignores the folder without any change to the `.gitignore` of the user. A
folder `.up1x` that is not a folder, a symbolic link, belongs to another
user, or is open to other users, is refused.

| File | Holds |
| --- | --- |
| `workspace-id` | The id of the workspace: a version 7 UUID, on one line. |
| `store-path` | The absolute path of the store folder, on one line. |
| `schema.json` | The JSON Schema of the files of the workspace, for editors, once `up1x schema sync` wrote it ([`cli.md`](cli.md#completion-in-editors)). It may be removed at any time. |
| `package-schema.json` | The same for the files of a Package. |

The store, the backup of its key, the socket of the kernel and its lock
file are never in this folder, so `git clean -fdx` and folders synced by
iCloud, Dropbox or Syncthing cannot remove or damage a store.

## The store folder

A new store folder is `stores/<id>` in the up1x folder of the user
([`trust.md`](trust.md)), `~/.up1x` unless `UP1X_HOME` names another, where
`<id>` is the id of the workspace. It is created with mode `0700`, and the
database of the store is the file `store.db` in it ([`store.md`](store.md)). Where the keyring
of the system cannot hold the key of the store, it is the file `key` in
it ([`secrets.md`](secrets.md)).

| The workspace has | up1x |
| --- | --- |
| no `workspace-id`, such as a fresh clone or after `git clean` | gives it a new id and a new, empty store folder, and writes `store-path`, then `workspace-id` |
| `workspace-id` and `store-path` | uses the folder in `store-path`, whatever the environment says now |
| `workspace-id` without `store-path` | uses the folder the environment gives for that id, and writes `store-path` |

`store-path` must name a folder `<id>` in a folder `stores`, where `<id>` is
the id in `workspace-id`. The up1x folder it is in may be another than the
environment gives now, but `store-path` can never point
at a folder that is not a store folder, or at the store of another
workspace.

A store folder that is missing is an error: up1x does not make an empty
store in its place. The message says to put the folder back, to restore a backup
with `up1x store restore <file>`, which makes the folder again
([`store.md`](store.md#backup-and-restore)), or to remove
`.up1x/workspace-id` to start a new store. A store folder that belongs to
another user or is open to other users is refused.

## Moved and copied workspaces

The store records the real path of its workspace when it is created.
When the kernel opens the store of a workspace at another path:

- if the recorded path leads to the same folder, or no longer holds a
  workspace with this id, the workspace was moved, and the store records
  the new path;
- if it still does, one workspace is a copy of the other, as after
  `cp -r`. The kernel does not start. The message names
  `up1x store relink`, which moves the store to this workspace, and
  `up1x store fork`, which gives this workspace a new store.

`up1x store relink <id>` makes the store folder `<id>` in the up1x
folder the environment gives the store of this workspace: after
`git clean` removed the id, or to move a store to a copy. The store must
exist and no kernel may hold it, nor the store this workspace points at
until then; the store records the real path of this workspace, then
`store-path` and `workspace-id` are written. The summary of the store
the workspace leaves, such as one a command made after `git clean`, is
removed, so that store is no longer listed. The workspace
the store was moved from is then a copy, and its kernel does not start.

`up1x store fork` gives this workspace a new id and a new, empty store
folder, as a fresh clone gets, and leaves the store it had to the
workspace it was copied from. A kernel that runs on that store for this
workspace, as its summary says, refuses the fork; one that runs on it for
the original does not. The new store has a fencing scope of its own
([`store.md`](store.md#leases)): the spec comes from the files with the
next apply, the values of Secrets are written again, and the resources of
the original are taken over with `up1x adopt --from-scope`, whose scope
the command prints when the summary of the original store gives it.

## Summaries and stores left behind

While it runs, the kernel keeps the file `summary.json` in the store
folder, mode 0600, written again within a second of each change of the
store and when the kernel starts:

| Field | Value |
| --- | --- |
| `workspace` | The real path of the workspace |
| `project` | The name of the Project, left out before the first apply |
| `entry` | The name of the entry file that it was applied from, left out with `project` |
| `scope` | The fencing scope of the store |
| `lastActive` | When the kernel saw the store change, or started, in RFC 3339 |
| `pendingInputs` | How many Inputs are `Pending` |
| `activeRuns` | How many Runs have not ended |
| `notLoaded` | Why the kernel has nothing installed, so that no Run goes on ([`kernel.md`](kernel.md#what-is-installed)); left out when it has |

`up1x workspace list` reads only these files, of every store folder in the
up1x folder the environment gives; it opens no store and starts no
kernel. It takes a kernel for `running` when one listens on the socket that
`kernel.json` names, as that file stays behind when a kernel is killed. So one that
is still starting, or ending its plugins, is `stopped`. It never takes the lock of
the store, which a starting kernel needs. Its connection counts as that of a client,
so it puts off that the kernel [stops for being idle](kernel.md#stopping). It looks whether the folder of each workspace is there, and asks the
service manager whether an installed [kernel service](kernel.md#the-kernel-service)
runs (`launchctl print`; `systemctl --user is-active`). A store whose kernel has not run since it was created, or since
an up1x without summaries, is not listed.

A store whose summary names a workspace that no longer exists, or no
longer has the id of the store, as after `git clean`, is left behind.
`up1x doctor` warns of one left behind by its own workspace, with the
`up1x store relink` that links it again, and notes the others, with the
path their workspace last had and the folder to remove to forget them. A
summary whose `workspace` is not an absolute path is not read.

## Removing a workspace

`up1x workspace remove` takes away what up1x keeps of a workspace, and no file of the
user. The store is the one that `workspace-id` and `store-path` name, or without a
`workspace-id` every store whose summary names the folder, which may be gone. The store
folder must be `stores/<id>` in the up1x folder that the environment gives, and neither it
nor `.up1x` may be a symbolic link. A store that records another path which still holds a
workspace with this id is that of the original of a copy, and is refused.

The command stops the kernel and holds the lock of the store until it ends, so no kernel
starts on it. It reads the store itself, by the Definitions installed there, so the
Packages of the workspace may be gone too. An object whose kind has a `lifecycle.delete`,
or no Definition, keeps the workspace unless `--force` is given: without the store up1x
can no longer delete what it made. So does a store folder that is missing, as nothing
tells then what was made, and one with a [folder of an object](store.md#folders-of-objects) that
holds something, of an object that is gone too. The command names each with its size.

A store that cannot be opened or read, as when another up1x wrote it or its file is
damaged, needs `--force` too. Of such a store the command reads only what each version has
([`store.md`](store.md)), or `summary.json` when the file is damaged. It removes the key from
the keyring by the id of the store, and prints the `up1x adopt --from-scope` with that id for
what the store made. When the file does not tell where the key is, and there is no key file,
the key stays in the keyring if it was there, and the command names its item.

Once the user said yes, it removes in this order:

1. the entry in `trust.yaml` ([`trust.md`](trust.md#trustyaml));
2. the key of the store in the keyring ([`secrets.md`](secrets.md)), unless the summary of
   another store has the same fencing scope, or another store has no summary to tell. Only
   the stores of this up1x folder are looked at: one that `up1x store restore` made under
   another `UP1X_HOME` loses the key too, so the command says that the key goes before it
   asks;
3. `store-path`, `schema.json`, `package-schema.json`, the `.gitignore` that up1x wrote and `workspace-id`, and
   then `.up1x` if nothing else is in it;
4. the store folder, with `summary.json` last.

It first writes the path of the workspace into the summary, so a removal that was cut off
is still in `up1x workspace list`, and the same command finishes it. It removes nothing
when the workspace got another store while the question was open.
