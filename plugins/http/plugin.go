// Package http is the plugin of the Package http: it calls web APIs
// for the kind HttpApi, one action per HTTP method.
//
// Every request goes to the origin of the baseURL of its HttpApi: a path
// that leaves baseURL is refused before anything is sent, and a redirect
// is followed only within the same origin, so the credential never reaches
// another host.
// TLS certificates are always verified with the root CAs of the system.
package http

import (
	"embed"
	"net/http"

	"github.com/up1x/up1x/sdk"
)

// Files are the files of the Package.
//
//go:embed up1x-package.yaml defs
var Files embed.FS

// kindHTTPAPI is the kind the plugin serves.
const kindHTTPAPI = "HttpApi"

// methods are the HTTP methods of the actions, by action.
var methods = map[string]string{
	"get":    http.MethodGet,
	"head":   http.MethodHead,
	"put":    http.MethodPut,
	"delete": http.MethodDelete,
	"post":   http.MethodPost,
	"patch":  http.MethodPatch,
}

// Main serves the plugin as version on standard input and output until the
// kernel stops it, and returns the exit code of the program.
func Main(version string, _ []string) int { return newServer(version).Main() }

func newServer(version string) *sdk.Server {
	s := sdk.NewServer(sdk.Info{Name: "http", Version: version, Kinds: []string{kindHTTPAPI}})
	for action := range methods {
		s.Action(kindHTTPAPI, action, call)
	}
	return s
}
