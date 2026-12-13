# Finding a workspace and its store

Every `up1x` command first finds the entry file of a workspace, then the
store of that workspace. It finds the same store whether it runs from a
terminal, cron, an IDE or a non-login shell over ssh.

## The entry file

The first of these that is given selects the entry file:

1. the file given with `-f`, relative to the working folder unless
   absolute;
2. the file named by the environment variable `UP1X_FILE`, the same way;
3. `-g` (`--global`): `up1x.yaml` or `up1x.yml` in the user workspace,
   the folder `workspace` in the configuration folder of the user
   ([`trust.md`](trust.md)), apart from `config.yaml` and `trust.yaml`;
4. `up1x.yaml` or `up1x.yml` in the working folder or the nearest folder
   above it.

`-C <folder>` replaces the working folder. The search upward resolves
symbolic links first, then stops:

- after the home folder of the user;
- at a folder on another file system than the working folder;
- before a folder that belongs to another user, which is never looked
  into.

When the search finds nothing, the command fails and the message suggests
`-g` and `-C`. up1x never falls back to the user workspace on its own.

A folder with both `up1x.yaml` and `up1x.yml` is an error. An entry file
that is not a regular file, or that belongs to another user, is refused;
a symbolic link is followed and the file it leads to is checked.

## The folder `.up1x`

The folder `.up1x` at the root of a workspace holds only pointers to the
store. up1x creates it with mode `0700` and writes in it a `.gitignore`
whose only line is `*`, again whenever that file is missing, so git
ignores the folder without any change to the `.gitignore` of the user. A
folder `.up1x` that is not a folder, a symbolic link, belongs to another
user, or is open to other users, is refused.

| File | Holds |
| --- | --- |
| `workspace-id` | The id of the workspace: a version 7 UUID, on one line. |
| `store-path` | The absolute path of the store folder, on one line. |

The store, the backup of its key, the socket of the kernel and its lock
file are never in this folder, so `git clean -fdx` and folders synced by
iCloud, Dropbox or Syncthing cannot remove or damage a store.

## The store folder

A new store folder is `$XDG_STATE_HOME/up1x/stores/<id>`, or
`~/.local/state/up1x/stores/<id>` when `XDG_STATE_HOME` is not set or is
not an absolute path, on macOS too, where `<id>` is the id of the
workspace. It is created with mode `0700`, and the database of the store
is the file `store.db` in it ([`store.md`](store.md)). Where the keyring
of the system cannot hold the key of the store, it is the file `key` in
it ([`secrets.md`](secrets.md)).

| The workspace has | up1x |
| --- | --- |
| no `workspace-id`, such as a fresh clone or after `git clean` | gives it a new id and a new, empty store folder, and writes `store-path`, then `workspace-id` |
| `workspace-id` and `store-path` | uses the folder in `store-path`, whatever the environment says now |
| `workspace-id` without `store-path` | uses the folder the environment gives for that id, and writes `store-path` |

`store-path` must name a folder `<id>` in a folder `stores` in a folder
`up1x`, where `<id>` is the id in `workspace-id`. The folder `up1x` may be
another than the environment gives now, but `store-path` can never point
at a folder that is not a store folder, or at the store of another
workspace.

A store folder that is missing is an error: up1x does not make an empty
store in its place. The message says to restore the folder, or to remove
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
