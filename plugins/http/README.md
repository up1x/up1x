# http

The Package `http`: the kind `HttpApi` in the group `http.up1x.dev`, a web
API at a `baseURL`, with the actions `get`, `head`, `put`, `delete`,
`post` and `patch`, one per HTTP method. Its contract, the inputs, the
outputs and the limits are in [`spec/official/http.md`](../../spec/official/http.md#the-package-http).

```yaml
packages: [http@^0.1.0-alpha.1]
httpapis:
  lights:
    baseURL: http://homeassistant.local:8123/api
    auth: { type: bearer, value: { secret: home-assistant, key: token } }
---
apiVersion: up1x.dev/v1alpha1
kind: Secret
metadata: { name: home-assistant }
spec: { keys: [token] }
```

```sh
up1x apply
up1x secret set home-assistant --key token
up1x run httpapi/lights get --with path=/states/light.kitchen
```

`up1x run` prints what came back, the `status`, the `headers` and the decoded `body`, as
YAML; with `-o json` it is in the Run, under `status.outputs`.

- A `path` that leaves `baseURL` fails the Run with `PathOutsideBaseURL`
  before anything is sent, and a redirect is followed only within the
  origin of `baseURL`, so the credential never reaches another host.
- TLS certificates are always verified; `http://` is allowed for an API
  on the local network.
- A JSON body comes back decoded; an integer beyond what a 64-bit float
  holds exactly, such as an int64 id, comes back as a string, and the log
  of the Run says so. A body of more than 1 MiB fails the Run.
- `get` and `head` read. The other methods write and are irreversible, so
  without a Policy that allows them up1x asks before they run. An API whose
  `get` changes something is made heavier with `traits` in the root file.

To give an API actions of its own, such as `on` for a lamp, [make a kind out of
it](../../docs/packages.md): what its actions may do then comes from the methods that they
use. [`examples/http`](../../examples/http/README.md) reads the items of a shop in that way.
