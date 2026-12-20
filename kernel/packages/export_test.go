package packages

import (
	"net/http"
	"net/url"
)

// What the tests outside the package reach.
var Unpack = unpack

// Proxy returns the proxy of o for req.
func (o *Options) Proxy(req *http.Request) (*url.URL, error) { return o.proxy(req) }

// ReleaseURL returns the URL of the release of src at version.
func ReleaseURL(src Source, version string) (string, error) {
	return releaseURL(src, &checkout{version: version})
}
