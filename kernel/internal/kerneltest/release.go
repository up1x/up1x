package kerneltest

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

// assetsHost is where a ReleaseHost keeps the assets that the URLs of
// github.com redirect to, as GitHub does.
const assetsHost = "release-assets.example.com"

// ReleaseHost stands in for the releases of github.com: an HTTP server on
// this machine that the requests it is the http.RoundTripper of reach.
type ReleaseHost struct {
	t      *testing.T
	server *httptest.Server

	mu       sync.Mutex
	assets   map[string][]byte
	requests int
	// Redirect, when set, is the URL that every download leads to.
	Redirect string
}

// NewReleaseHost makes a host without releases.
func NewReleaseHost(t *testing.T) *ReleaseHost {
	t.Helper()
	h := &ReleaseHost{t: t, assets: map[string][]byte{}}
	h.server = httptest.NewServer(h)
	t.Cleanup(h.server.Close)
	return h
}

// RoundTrip sends req to the server of h whatever host it names.
func (h *ReleaseHost) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme != "https" {
		return nil, fmt.Errorf("a request without TLS: %s", req.URL)
	}
	to, err := url.Parse(h.server.URL)
	if err != nil {
		return nil, err
	}
	out := req.Clone(req.Context())
	out.Host = req.URL.Host
	out.URL.Scheme, out.URL.Host = to.Scheme, to.Host
	return http.DefaultTransport.RoundTrip(out)
}

// ServeHTTP answers as github.com and as the host it redirects to.
func (h *ReleaseHost) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.requests++
	p := r.URL.EscapedPath()
	data, ok := h.assets[p]
	switch {
	case !ok:
		http.NotFound(w, r)
	case r.Host == assetsHost:
		_, _ = w.Write(data)
	case r.Host == "github.com" && h.Redirect != "":
		http.Redirect(w, r, h.Redirect, http.StatusFound)
	case r.Host == "github.com":
		http.Redirect(w, r, "https://"+assetsHost+p, http.StatusFound) //nolint:gosec // the path of a test
	default:
		http.NotFound(w, r)
	}
}

// Requests returns how many requests h answered.
func (h *ReleaseHost) Requests() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.requests
}

// Publish puts data as the asset name in the release of tag of repo, in
// place of one that is there.
func (h *ReleaseHost) Publish(repo, tag, name string, data []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.assets["/"+repo+"/releases/download/"+url.PathEscape(tag)+"/"+name] = data
}

// PublishFolder publishes each file of the folder dir in the release of tag of
// repo.
func (h *ReleaseHost) PublishFolder(repo, tag, dir string) {
	h.t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		h.t.Fatal(err)
	}
	for _, e := range entries {
		data, err := os.ReadFile(filepath.Join(dir, e.Name())) //nolint:gosec // a file that the test made
		if err != nil {
			h.t.Fatal(err)
		}
		h.Publish(repo, tag, e.Name(), data)
	}
}

// Release publishes the archive for each of systems, written <os>_<arch>,
// and their checksum file, in the release of tag of repo, for the version of
// the Package name.
func (h *ReleaseHost) Release(repo, tag, name, version string, archive []byte, systems ...string) {
	var sums strings.Builder
	for _, s := range systems {
		asset := name + "_" + version + "_" + s + ".tar.gz"
		h.Publish(repo, tag, asset, archive)
		fmt.Fprintf(&sums, "%x  %s\n", sha256.Sum256(archive), asset)
	}
	h.Publish(repo, tag, name+"_"+version+"_checksums.txt", []byte(sums.String()))
}

// System is this machine as the names of the assets of a release write it.
const System = runtime.GOOS + "_" + runtime.GOARCH

// Archived is a file of an archive.
type Archived struct {
	tar.Header
	Content string
}

// Program is an executable file of an archive.
func Program(name, content string) Archived {
	return Archived{Name: name, Typeflag: tar.TypeReg, Mode: 0o755, Size: int64(len(content)), Content: content}
}

// Archive returns a .tar.gz archive of files.
func Archive(t *testing.T, files ...Archived) []byte {
	t.Helper()
	var buf bytes.Buffer
	z := gzip.NewWriter(&buf)
	w := tar.NewWriter(z)
	for _, f := range files {
		if err := w.WriteHeader(&f.Header); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(f.Content)); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []io.Closer{w, z} {
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return buf.Bytes()
}
