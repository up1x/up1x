# The server

`up1x serve` runs the kernel of a workspace as that of a server, which many
users share: the kernel of local mode ([`kernel.md`](kernel.md)), with a listener
on the network and the rights of each caller ([`rbac.md`](rbac.md)). It is
experimental until version 1.0.

```text
up1x serve [--listen <host>:<port>] [--tls-cert <file> --tls-key <file>] [-C <dir>] [-f <file>] [-g]
```

It runs in the foreground as an ordinary user, after the local kernel of the
workspace, if one runs, has stopped, and never stops for being idle. up1x installs
no service for it; [`docs/serve.md`](../docs/serve.md) has a unit for systemd. A
workspace whose local kernel is a service is refused until that is removed.

The folder of the workspace is that of the server. Its operator updates it, such
as with `git pull`: no client sends a file of it, and `up1x apply` through a
context applies the folder as it is on the server.

## Where it listens

By default a server listens on `127.0.0.1:7315`. Without a certificate it only
listens on a loopback address, or `localhost` when the system takes that for one;
any other address without `--tls-cert` and `--tls-key`, each a file in PEM, is
refused before the store is opened. TLS is at least version 1.2. A certificate
that is renewed is read when the server starts again. The flags, or `serve` in
the configuration of the user ([`trust.md`](trust.md)), set these; nothing in a
workspace does.

The socket of [`kernel.md`](kernel.md#the-socket) stays open, for the user of the
server alone. `kernel.json` then holds `server: true` and `address`, where it
listens on the network.

## The store of a server

A store that a server opened is marked, in its meta entry `server`. A local
kernel, which judges no rights, refuses it from then on, naming `up1x serve`, so
that no command that starts a kernel by itself gets around the rights. A backup
and the store restored from it keep the mark.

## The upgrade

A client sends a request of HTTP/1.1 over TLS, or without it to a loopback
address:

```text
GET /rpc HTTP/1.1
Authorization: Bearer <token>
Connection: Upgrade
Upgrade: up1x-jsonrpc/1
```

The server answers `101 Switching Protocols` with the same `Upgrade`, and from
then on the connection carries the JSON-RPC of the socket, one message a line,
`api/hello` first ([`api.md`](api.md#the-connection)).

| Answer | When |
| --- | --- |
| `401` | No token, or one that is wrong, expired or revoked. Its body says nothing else, and it comes before anything else of the request is looked at. |
| `426` | A valid token, but no request for that upgrade |
| `404` | Any other path |
| `431` | A head longer than 16 KiB |

The head has to arrive within 10 seconds, the TLS handshake included. A server
speaks no HTTP/2. A client follows no redirect, as the token is for that address
alone.

## Tokens

A token stands for one principal, `user:<name>` or `agent:<user>`. It is `up1x_`
and 32 random bytes in URL base64 without padding. The store keeps its SHA-256,
its principal and until when it lasts, never the token itself.

| Method | Params | Result |
| --- | --- | --- |
| `kernel/createToken` | `principal`; `expires`, a duration such as `720h`, 90 days without it | `id`, `principal`, `created`, `expires` and `token`, which is told this once |
| `kernel/tokens` | | `tokens`, each as above without `token` |
| `kernel/revokeToken` | `id` | `{}` |

These are answered on the socket of the server only, to an owner who is no agent:
an agent is refused with `AgentCannotManageTokens`, whatever its Roles, and a
local kernel answers `NotAServer`. A call over the network is refused with
`SocketOnly`.

Every connection belongs to the token it was made with. Revoking a token, or its
end, closes its connections at once and makes no other. The audit log records who
made and who revoked a token ([`store.md`](store.md#audit-log)). A restored store
has no tokens: one of the backup may have been revoked since.

A token of an agent makes whoever holds it an agent. With the token of a user, the
markers of the client and the surface `mcp` still do
([`agent-markers.md`](agent-markers.md)).

## Who may do what

The user that the server runs as is an owner, as if a RoleBinding named them, over
the socket and with a token of their name: they can read the store as it is, and
nobody else could apply anything to a new one. Their agents need a RoleBinding.

`kernel/status` answers anyone who said hello, and on the socket before that. It
tells someone who is no owner only `version` and `server`. The other methods of
the kernel process are for owners on the socket, after a hello.

A password that someone types to raise privileges serves that one Run: a server
keeps none in memory for the next, whatever the Project says
([`runs.md`](runs.md#privilege)).
