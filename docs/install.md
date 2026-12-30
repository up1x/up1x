# Install up1x

up1x is one program, which you put in a folder of your `PATH`. It runs on Linux and
macOS, on amd64 and arm64. On Windows, use it in WSL.

You need `curl` to install it. A minimal Linux, such as that of a container, also needs
the package `ca-certificates`. `git` is only for Packages of others, which up1x fetches.

## Install it

```sh
curl -fsSL https://raw.githubusercontent.com/up1x/up1x/main/install.sh | UP1X_VERSION=0.1.0-alpha.2 sh
```

The [script](../install.sh) downloads the release for your system, compares its checksum,
and puts `up1x` into `~/.local/bin`. It never uses sudo. To choose another folder, set
`UP1X_INSTALL_DIR` beside `UP1X_VERSION`.

Check that your shell finds it:

```console
$ up1x version
up1x 0.1.0-alpha.2 linux/arm64, commit ...
```

If it does not, add `~/.local/bin` to your `PATH`.

The plugins that run commands, services, schedules, workflows and web APIs are in it.

## Other ways

### From an archive

Each [release](https://github.com/up1x/up1x/releases) of up1x has an archive for
`linux_amd64`, `linux_arm64`, `darwin_amd64` and `darwin_arm64`; `darwin` is macOS.
Download one with the checksums, and compare them:

```sh
curl -fLO https://github.com/up1x/up1x/releases/download/v0.1.0-alpha.2/up1x_0.1.0-alpha.2_darwin_arm64.tar.gz
curl -fLO https://github.com/up1x/up1x/releases/download/v0.1.0-alpha.2/up1x_0.1.0-alpha.2_checksums.txt
shasum -a 256 --ignore-missing -c up1x_0.1.0-alpha.2_checksums.txt
```

On Linux, the last command is `sha256sum --ignore-missing -c`. When it says `OK`, unpack
the program:

```sh
tar -xzf up1x_0.1.0-alpha.2_darwin_arm64.tar.gz up1x
mkdir -p ~/.local/bin
mv up1x ~/.local/bin/
```

> [!NOTE]
> On macOS, download with `curl` as above. Apple has not checked up1x, so macOS may refuse
> a copy that a browser downloaded. Take the mark of the browser away with
> `xattr -d com.apple.quarantine up1x`.

### From source

With `git` and Go 1.27 or later:

```sh
git clone --depth 1 --branch v0.1.0-alpha.2 https://github.com/up1x/up1x
cd up1x
mkdir -p ~/.local/bin
go build -o ~/.local/bin/up1x ./cmd/up1x
```

## On a server or in CI

`up1x apply` asks nothing about what is in the folder. At a terminal, it asks whether you trust
a [Package](concepts.md#packages) from a git repository. Where nobody can answer, say so
beforehand in `~/.up1x/config.yaml`:

```yaml
trust:
  - { name: ci, path: ~/shop, packages: ["github.com/acme/**"], allow: true }
```

This trusts the folder `~/shop` for as long as its Packages come from there or from the folder
itself. Nobody is asked then, also when an agent adds such a Package. Commit
`up1x.lock`, and run `up1x apply --locked`, which refuses any other version. More about these
rules is in [`trust.md`](../spec/trust.md#trusting-by-a-rule).

## Update

Install the new version as you did the first one. Its plugins are new too, in every workspace.
Yours go on with it, and one that does not fit it says so in `up1x status`.
[The changelog](../CHANGELOG.md) says what changed.

### Go back to the version before

A new version may change the store, where up1x keeps the state of a workspace, the first time
that it runs there. An older version then refuses that store. The new one keeps a copy of the
store as it was, the file `before-upgrade.db` next to it, until the next such change.

What happened in the workspace since then is lost when you go back: Runs, logs and new values
of Secrets. What the Runs did stays done.

1. If you installed the kernel service, remove it with `up1x kernel install-service --uninstall`.
2. Install the older version, and put back the `up1x.yaml` and `up1x.lock` that you had with it.
3. Run `up1x status` in the folder of the workspace. It ends the newer kernel, and fails as the
   store is newer.
4. Put the copy in the place of the store, from the same folder:

   ```sh
   cd "$(cat .up1x/store-path)"
   cp before-upgrade.db store.db && rm -f store.db-wal store.db-shm
   ```

5. Run `up1x apply` in the folder of the workspace. Do 3 to 5 in each workspace that you used
   with the newer version.

## Remove

### One workspace

In the folder of the workspace, first take away what up1x started. This deletes Volumes with
their data too, and shows them before it asks. Then let up1x forget the workspace:

```sh
up1x delete --all
up1x kernel install-service --uninstall  # only if SERVICE in up1x workspace list is not empty
up1x workspace remove
```

The last command shows what goes and asks: the Runs, the logs and the values of Secrets, which
`up1x store backup <file> --with-key` keeps. Your `up1x.yaml` and your other files stay, and so
do the other workspaces. The next `up1x apply` starts anew.

If the list says `folder missing`, give the path from it to the last two commands:
`up1x workspace remove -C <path>`. It names what up1x made that is still there, which
`--force` leaves behind.

### All of up1x

Do the above in each workspace that `up1x workspace list` shows.

Then delete the program and its folder. That folder also has files that you wrote, as the
table below says, so keep those that you still want:

```sh
rm ~/.local/bin/up1x
rm -r ~/.up1x
```

All that up1x keeps for you is in `~/.up1x`, or in the folder that the variable `UP1X_HOME`
names:

| In `~/.up1x` | What it has |
| --- | --- |
| `config.yaml` | your settings; you write it |
| `trust.yaml` | which workspaces you applied or trust |
| `global`, `projects` | the [workspaces](concepts.md#workspaces) without a folder of their own, with each `up1x.yaml` that you wrote |
| `stores` | the state of each workspace, with the logs of its Runs |
| `cache` | the Packages that up1x fetched; you may delete it at any time |

A workspace itself has the folder `.up1x`, and the file `up1x.lock` if it uses Packages from git. If you used Secrets,
the keyring of your system may also have an item `up1x.dev/store/<id>` for each store that you
did not remove with `up1x workspace remove`.

Next, [get started with up1x](getting-started.md).
