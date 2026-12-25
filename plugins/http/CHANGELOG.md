# Changelog

What changes in the Package `http`.

## 0.1.0-alpha.1

The first version.

### Added

- `HttpApi` calls a web API with the methods GET, HEAD, POST, PUT, PATCH and DELETE, without code.
- Send the credential from a Secret as a bearer token, basic authentication, a header, a query parameter or a part of the path. It never reaches another host.
- GET and HEAD run freely; the other methods ask first unless a Policy allows them.
