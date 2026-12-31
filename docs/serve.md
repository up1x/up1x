# Running a server

`up1x serve` shares one workspace between people: they reach it from their own
machines, and Roles and approvals decide what each may do. It is experimental
until version 1.0. The contract is in [`spec/server.md`](../spec/server.md).

## On the machine of the server

Put up1x at `/usr/local/bin/up1x`, where the unit below starts it. Run it as an
ordinary user of its own, never as root, with the workspace in a folder of that user:

```sh
sudo useradd --create-home --shell /bin/bash up1x
sudo -iu up1x git clone https://example.com/ops/shop.git /home/up1x/shop
```

### Who may do what

The user of the server is an owner. Give the other people Roles
([`spec/rbac.md`](../spec/rbac.md)) in the files of the workspace, such as in
documents after the first one of `up1x.yaml`. Here siti is an owner too, and budi may
read and run the Commands:

```yaml
---
apiVersion: up1x.dev/v1alpha1
kind: RoleBinding
metadata: { name: owners }
spec: { role: owner, subjects: ["user:siti"] }
---
apiVersion: up1x.dev/v1alpha1
kind: Role
metadata: { name: dev }
spec:
  rules:
    - kinds: [exec.up1x.dev/Command]
      verbs: [get, list, watch, run]
---
apiVersion: up1x.dev/v1alpha1
kind: RoleBinding
metadata: { name: devs }
spec: { role: dev, subjects: ["user:budi"] }
```

A server asks more than a workspace of your own does. A Run that cannot be undone, and
so each one of a Command, waits for the approval of an owner other than who asked for
it. Have two owners, or free what needs no second look with a Policy:

```yaml
policies:
  - { name: runs-freely, kind: Command, action: run, when: "object.metadata.name in ['hello', 'backup']", allow: true }
```

The Package `exec` brings `host/local`, where Commands run by default, only to a
workspace of your own. Declare it for the server, or every apply warns that it does not
exist:

```yaml
hosts: { local: {} }
```

### The service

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

The user `up1x` has to be able to read the certificate and the key, and nobody else the
key. Restart the unit when the certificate is renewed. Start it, now and with the
machine:

```sh
sudo chgrp up1x /etc/up1x/key.pem
sudo chmod 640 /etc/up1x/key.pem
sudo systemctl daemon-reload
sudo systemctl enable --now up1x-shop
```

Its log, `journalctl -u up1x-shop`, says that nothing is installed until the first
apply, [below](#the-first-apply).

A Service of the workspace with `backend: systemd` runs under the systemd of the user
`up1x`, which without a login is there only after `sudo loginctl enable-linger up1x`.

While it stops, the server starts no other Run, refuses what would make one, and
answers webhooks with `503`. The Runs that wait go on when it starts again, and a
command that waits for a Run from elsewhere tries for 30 seconds to reach the server
again. A Run that was cut off, as by a crash, runs again when its action may run twice.
Of any other, such as that of a Command, `up1x approve` asks what became of it.

### Behind a proxy

Behind a proxy that ends TLS on the same machine, leave out the two flags and listen on
`127.0.0.1:7315`. The proxy has to pass the upgrade of `/rpc` on, and `/hooks/` with the
body as it is. For Caddy that is

```
shop.example.com {
	reverse_proxy 127.0.0.1:7315 {
		# Reads the whole body of a request before it passes it on.
		request_buffers 3MiB
	}
}
```

The users then reach `https://shop.example.com`, without a port.

### The first apply

As the user of the server, in the folder of the workspace:

```sh
sudo -iu up1x
cd shop
up1x apply
up1x serve token create user:siti --expires 30d
```

The token is shown once; give it to siti in a way that nobody else reads. `up1x
serve token list` shows what there is, and `up1x serve token revoke <id>` ends one
with its connections.

A server has no keyring as a rule. The key that the values of Secrets are encrypted with
is then in a file beside the store, which `up1x doctor` names.

A workspace that a server opened is no longer for a local kernel. A command there
reaches the server through its socket.

### Changing the workspace

Update the folder on the server, such as with `git pull`, and apply it, there or through
a context. If the workspace has Packages from git, commit `up1x.lock` with the files, as `up1x trust`
writes it on your own machine. An apply that has to change it leaves a difference in the
folder, at which the next `git pull` stops; `up1x apply --locked` refuses instead. After a
pull that changed the lock, an owner runs `up1x trust` before the apply, there or through a context. A
[rule](install.md#on-a-server-or-in-ci) in `~/.up1x/config.yaml` of the user of the server
gives that trust beforehand.

### Webhooks

Webhooks, such as those of GitHub, come in at `https://<server>/hooks/<path>`
without a token: they are signed with a Secret instead
([`spec/official/events.md`](../spec/official/events.md#webhook)). For one at `/hooks/github`:

```yaml
sources:
  github:
    type: webhook
    path: github
    verify: { secret: { secret: github-hook, key: value }, header: X-Hub-Signature-256, prefix: sha256= }
---
apiVersion: up1x.dev/v1alpha1
kind: Secret
metadata: { name: github-hook }
spec: {}
```

After the apply, `up1x secret set github-hook` asks for the value that the sender signs
with. A Trigger says what an event runs, in the name of who applied the Trigger last, so
the Policy above decides here too whether that waits for an approval.

Anyone who reaches the server can send requests there, signed or not. On a public
address, put a proxy in front that reads the whole body before it passes a request
on, as the one above does, and that limits how many each address may send: up1x takes
16 at once for one path and 64 in all, and slow senders without a key can hold those.
The event log is shared too: whoever sends to a webhook with `insecure: true` can fill
it and push out the events of other Sources before a Trigger read them. Use `verify` on
such an address.

## On the machine of each user

In `~/.up1x/config.yaml`:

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
