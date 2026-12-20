package packages_test

import (
	"bytes"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/packages"
)

func TestAnArchiveWithTooMuchContentIsRefused(t *testing.T) {
	const limit = 1 << 20
	license := kerneltest.Program("LICENSE", strings.Repeat("a", limit))
	program := kerneltest.Program("tool", "one")
	for name, files := range map[string][]kerneltest.Archived{
		"in the program":  {kerneltest.Program("tool", strings.Repeat("a", limit))},
		"in another file": {license, program},
	} {
		data := kerneltest.Archive(t, files...)
		if len(data) > limit/10 {
			t.Fatalf("the archive has %d bytes, want few", len(data))
		}
		if err := packages.Unpack(bytes.NewReader(data), "tool", t.TempDir(), limit); err == nil || !strings.Contains(err.Error(), "larger than 1 MiB") {
			t.Errorf("%s: unpack = %v, want it too large", name, err)
		}
		if err := packages.Unpack(bytes.NewReader(data), "tool", t.TempDir(), 2*limit); err != nil {
			t.Errorf("%s: unpack within the limit: %v", name, err)
		}
	}
}

func TestProxyOfARelease(t *testing.T) {
	const password = "hunter2"
	for _, c := range []struct {
		env  map[string]string
		want string
		fail bool
	}{
		{env: map[string]string{"HTTPS_PROXY": "http://proxy:3128"}, want: "http://proxy:3128"},
		{env: map[string]string{"https_proxy": "proxy:3128"}, want: "http://proxy:3128"},
		{env: map[string]string{"HTTPS_PROXY": "http://proxy:3128", "NO_PROXY": "example.com, hub.com"}, want: "http://proxy:3128"},
		{env: map[string]string{"HTTPS_PROXY": "http://proxy:3128", "no_proxy": "localhost, GitHub.com"}},
		{env: map[string]string{"HTTPS_PROXY": "http://proxy:3128", "NO_PROXY": "*"}},
		{env: map[string]string{"HTTPS_PROXY": "http://u:" + password + "@proxy:port"}, fail: true},
	} {
		o := &packages.Options{Env: c.env}
		got, err := o.Proxy(&http.Request{URL: &url.URL{Scheme: "https", Host: "github.com"}})
		text := ""
		if got != nil {
			text = got.String()
		}
		if text != c.want || (err != nil) != c.fail {
			t.Errorf("proxy with %v = %q, %v; want %q", c.env, text, err, c.want)
		}
		if err != nil && strings.Contains(err.Error(), password) {
			t.Errorf("the error holds the password: %v", err)
		}
	}
}

func TestReleaseURLKeepsThePathOfTheRepositoryEscaped(t *testing.T) {
	got, err := packages.ReleaseURL(packages.Source{Repository: "https://github.com/a/b%3Fx", Folder: "plugins/tool"}, "1.0.0")
	if want := "https://github.com/a/b%3Fx/releases/download/plugins%2Ftool%2Fv1.0.0/"; err != nil || got != want {
		t.Errorf("releaseURL = %s, %v; want %s", got, err, want)
	}
}
