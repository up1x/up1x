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
that no command that starts a kernel by itself gets around the rights, and `up1x
kernel install-service` refuses it before it writes anything. A backup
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
| `404` | Any other path, but for a [webhook](#webhooks) |
| `431` | A head longer than 16 KiB |

A request has to arrive within 10 seconds, the TLS handshake and any body
included, but for the body of a webhook, and its answer has to be sent within 30.
A server speaks no HTTP/2. A client follows no redirect, as the token is for that address
alone.

## Webhooks

An event source may take requests from outside, such as those of GitHub when
something is pushed: a Source of type `webhook`
([`plugins.md`](official/events.md#webhook)), or that of another plugin
([`protocol/`](protocol/README.md#sourcerequest)). They come in with

```text
POST /hooks/<path> HTTP/1.1
```

and need no token. In its place the sender signs them: a header holds the
HMAC-SHA256 of the body, as it is sent, with the value of a Secret. The kernel
verifies it, in constant time, before the plugin gets anything of the request. A
source may say instead that it takes any request.

| Answer | When |
| --- | --- |
| `200` | The event is in the event log ([`events/`](events/README.md)). A request that is sent again is answered the same, and adds no event. |
| `401` | The signature does not hold, or there is not exactly one |
| `404` | No object has the path |
| `405` | Another method than `POST`, for any path |
| `408` | The body did not arrive within 10 seconds |
| `413` | A body larger than 2 MiB |
| `503` | The plugin did not take the request within 10 seconds, the Secret has no value or cannot be read, the object was just changed, its source does not run yet, as when the server just started, or no more, while the object is being deleted, the server is stopping, or too many requests are being answered already: 16 for one path, 64 in all. Nothing says which. |

Whether a request that was not taken is sent again is up to its sender: Shopify
does so for a while, GitHub only when someone asks it to.

A signature says who made a request, not when. Whoever has recorded one can send it
again. As long as its event is in the event log that adds nothing; once it has left
it, after 24 hours or sooner when many or large events come in, it makes a new event
([`plugins.md`](official/events.md#webhook)).

The body of an answer is the text of its status and no more, and the kernel logs
nothing of a request. That a value of a Secret was read to verify requests, or why
it could not be, is in the audit log, once for each value
([`store.md`](store.md#audit-log)).

## Tokens

A token stands for one principal, `user:<name>` or `agent:<user>`. It is `up1x_`
and 32 random bytes in URL base64 without padding. The store keeps its SHA-256,
its principal and until when it lasts, never the token itself. One that would last
past the year 2262 is refused, as a time in the store ends there.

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
