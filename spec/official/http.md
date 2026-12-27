# The Package http

The official Package `http` calls web APIs without code: the kind
`HttpApi` of the group `http.up1x.dev`, with one action per HTTP method.
A kind that wraps one API is a Composition whose calls are actions of an
`HttpApi`, so that its traits are those of the methods it uses.

## HttpApi

- `baseURL`, required: an `http` or `https` URL with a host, and without a
  user, a query or a fragment.
- `auth`, optional: `{type, name, value}`. `value` is a reference
  `{secret, key}` to the credential, never the credential itself. `type`
  says how it is sent:
  - `bearer`: the header `Authorization: Bearer <value>`;
  - `basic`: the header `Authorization: Basic` with the base64 of the
    value, which is written `user:password`;
  - `header`: the header called `name`;
  - `query`: the query parameter called `name`;
  - `pathSegment`: a segment of the path right after the path of
    `baseURL`, escaped as one segment, as the bot token of the Telegram
    API.

  `name` is written for `header` and `query`, and only for them.

`HttpApi` has no lifecycle: apply only stores it. It implements
`connection.up1x.dev/v1` ([`interfaces/`](../interfaces/)): `endpoint` is
`baseURL`, and `auth` is `{type, secret, key}` from `auth`, with `name` for
`header` and `query`.

## Actions

| Action | Method | effect | reversibility | idempotent |
| --- | --- | --- | --- | --- |
| `get` | GET | `read` | `reversible` | true |
| `head` | HEAD | `read` | `reversible` | true |
| `put` | PUT | `write` | `irreversible` | true |
| `delete` | DELETE | `write` | `irreversible` | true |
| `post` | POST | `write` | `irreversible` | false |
| `patch` | PATCH | `write` | `irreversible` | false |

All have `privilege: user`, `dryRun: false` and `runsPrograms: false`. `get` is
the default action.

Inputs, all optional:

- `path`: the path under `baseURL`, such as `/items/1` or `items/1`, with
  or without a query. Its `.` and `..` segments are resolved, and it is
  sent as it is escaped, so `%2F` stays within its segment; a segment
  that is not validly escaped is escaped. A path with a scheme and a host
  of its own, such as `https://example.com/x`, one that starts with `//`,
  or one that leads out of the path of `baseURL`, as written or once
  decoded (`..%2F..`), fails the Run with the code `-32016` and the reason
  `PathOutsideBaseURL`, before anything is sent. No path is `baseURL`
  itself.
- `query`: an object of strings. The query of `path` is kept as it is
  written, and these parameters are added after it.
- `headers`: an object of strings, the headers of the request. The
  credential of `auth` replaces a header of the same name; a credential
  of the query is added after the parameters of `query`.
- `body`, only for `put`, `post` and `patch`: a string is sent as it is;
  any other value as JSON, with `Content-Type: application/json` unless
  `headers` writes one.

The outputs are `{status, headers, body}`:

- `status`: the status code. Every response, whatever its status, makes
  the Run succeed; a Composition reads `status` to tell.
- `headers`: the headers of the response, by name in lower case; the
  values of a header given more than once are joined with `, `.
- `body`, absent when the response has none: when its `Content-Type` is
  `application/json` or ends with `+json` and it holds one JSON value,
  that value; otherwise its text. A number of that JSON that the outputs
  cannot hold exactly ([`schema.md`](../schema.md)) becomes a string with the
  same text, and a line of the log of the Run on `stderr` names it and its
  JSON Pointer, each cut to 200 bytes. The log names the first 20 such
  numbers, and one more line counts the rest.

## Limits

- A request goes only to the origin of `baseURL`: the same scheme, port
  and host, the host compared without case only when it is ASCII. A redirect within that
  origin is followed, at most 10 times, with the same headers; one more
  fails the Run with `TooManyRedirects`. A redirect to another origin is
  not followed: its response, with its status and its `location` header,
  is the outputs.
- TLS certificates are always checked against the root CAs of the
  system; there is no way to turn that off. One that fails the check
  fails the Run with `TLSVerificationFailed`.
- A body of more than 1 MiB fails the Run with `ResponseTooLarge`, and the
  message says that the request was sent. A body is never cut.
- A request that gets no response fails the Run with `RequestFailed`; its
  message names the host, never the URL.
- Before anything is sent the Run fails with `InvalidBaseURL` when `baseURL`
  is no `http` or `https` URL with a host and nothing after its path,
  `InvalidAuth` when `auth.value` is no reference to a Secret, and
  `InvalidBody` when `body` cannot be written as JSON.

## Credentials

The plugin resolves `auth.value` with `secret/resolve`, so the kernel
masks the credential in all the Run writes. It also has the kernel mask
the forms it sends that the kernel would not find: the base64 of a `basic`
value and the password in it, and the value as it is escaped in a path or
a query.
