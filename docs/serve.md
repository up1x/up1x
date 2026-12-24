# Running a server

`up1x serve` shares one workspace between people: they reach it from their own
machines, and Roles and approvals decide what each may do. It is experimental
until version 1.0. The contract is in [`spec/server.md`](../spec/server.md).

## On the machine of the server

Run it as an ordinary user of its own, never as root, with the workspace in a
folder of that user:

```sh
sudo useradd --create-home --shell /bin/bash up1x
sudo -iu up1x git clone https://example.com/ops/shop.git /home/up1x/shop
```

Give the people Roles in the files of the workspace
([`spec/rbac.md`](../spec/rbac.md)). The user of the server is an owner without
one.

A unit for systemd, `/etc/systemd/system/up1x-shop.service`:

```ini
[Unit]
Description=up1x server of the workspace shop
Wants=network-online.target
After=network-online.target

[Service]
User=up1x
WorkingDirectory=/home/up1x/shop
ExecStart=/usr/local/bin/up1x serve --listen 0.0.0.0:7315 --tls-cert /etc/up1x/cert.pem --tls-key /etc/up1x/key.pem
Restart=on-failure
RestartSec=5
# A stop reaches up1x alone, which lets the Runs that are running end, for this
# long at most; then it is killed with their programs.
KillMode=mixed
TimeoutStopSec=5min

[Install]
WantedBy=multi-user.target
```

While it stops, the server starts no other Run, refuses what would make one, and
answers webhooks with `503`. The Runs that wait go on when it starts again, and so
does one that was cut off, as after a crash.

The user `up1x` has to be able to read both files. Restart the unit when the
certificate is renewed. Behind a proxy that ends TLS on the same machine, leave
out the two flags and listen on `127.0.0.1:7315`; the proxy has to pass the
upgrade of `/rpc` on.

Then, as the user of the server and in the folder of the workspace:

```sh
up1x trust
up1x apply
up1x serve token create user:siti --expires 30d
```

The token is shown once; give it to siti in a way that nobody else reads. `up1x
serve token list` shows what there is, and `up1x serve token revoke <id>` ends one
with its connections.

To change the files of the workspace, update the folder on the server, such as
with `git pull`, and apply it, there or through a context.

Webhooks, such as those of GitHub, come in at `https://<server>/hooks/<path>`
without a token: they are signed with a Secret instead
([`spec/plugins.md`](../spec/plugins.md#webhook)). A proxy passes `/hooks/` on with
the body as it is.

Anyone who reaches the server can send requests there, signed or not. On a public
address, put a proxy in front that reads the whole body before it passes a request
on, and that limits how many each address may send: up1x takes 16 at once for one
path and 64 in all, and slow senders without a key can hold those. The event log is
shared too: whoever sends to a webhook with `insecure: true` can fill it and push out
the events of other Sources before a Trigger read them. Use `verify` on such an
address.

A workspace that a server opened is no longer for a local kernel. A command there
reaches the server through its socket.

## On the machine of each user

In `config.yaml` of the configuration folder, `~/.config/up1x` unless
`XDG_CONFIG_HOME` says otherwise:

```yaml
contexts:
  shop: { url: "https://shop.example.com:7315" }
workspaces:
  # Commands in this folder use the server.
  /home/siti/shop: shop
```

Add `caFile`, an absolute path, for a certificate that the system does not know.
Then:

```sh
up1x login shop
up1x get services --context shop
```

`up1x login` keeps the token in the keyring of the system, for that address alone.
Where there is no keyring, as in CI, set `UP1X_TOKEN`, and `UP1X_CONTEXT` in place
of `--context`.
