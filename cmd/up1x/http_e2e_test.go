package main

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// httpWorld is a world whose root file installs the http Package and
// declares more, after the line that lists the Packages.
func httpWorld(t *testing.T, more string) *world {
	t.Helper()
	w := newWorld(t)
	w.write("up1x.yaml", "up1x: 1\nproject: { name: api }\npackages: [../../plugins/http]\n"+more)
	w.must("trust")
	w.must("apply")
	return w
}

// itemServer is an API that answers /items/1 with an item whose id does
// not fit a 64-bit float, and counts its requests.
func itemServer(t *testing.T) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var n atomic.Int64
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		if !strings.HasSuffix(r.URL.Path, "/items/1") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"id": 1234567890123456789, "name": "pen"}`)
	}))
	t.Cleanup(s.Close)
	return s, &n
}

// runStatus returns the status of the Run named name.
func (w *world) runStatus(name string) map[string]any {
	w.t.Helper()
	st, _ := w.object("run/" + name)["status"].(map[string]any)
	return st
}

func TestHTTPAPIGetGivesTheDecodedBody(t *testing.T) {
	t.Parallel()
	s, _ := itemServer(t)
	// An @ in the path of baseURL is no user.
	w := httpWorld(t, "httpapis:\n  uji: { baseURL: \""+s.URL+"/@shop\" }\n")
	r := w.must("run", "httpapi/uji", "get", "--with", "path=/items/1")
	if !strings.HasPrefix(r.stdout, "body:\n") || !strings.Contains(r.stdout, "    name: pen\n") || !strings.Contains(r.stderr, "HttpApi/uji get Succeeded") {
		t.Errorf("run = %q %q, want the answer alone on standard output", r.stdout, r.stderr)
	}
	name := runName(t, r.stderr)
	st := w.runStatus(name)
	out, _ := st["outputs"].(map[string]any)
	body, _ := out["body"].(map[string]any)
	if st["phase"] != "Succeeded" || out["status"] != 200.0 || body["name"] != "pen" {
		t.Fatalf("status of the Run = %v, want Succeeded with the decoded body", st)
	}
	// The id is beyond what a 64-bit float holds exactly.
	if body["id"] != "1234567890123456789" {
		t.Errorf("body.id = %#v, want the string 1234567890123456789", body["id"])
	}
	if r := w.must("logs", name); !strings.Contains(r.stdout+r.stderr, "1234567890123456789 at /id") {
		t.Errorf("logs = %q %q, want a line about the id written as a string", r.stdout, r.stderr)
	}
}

func TestPostWaitsForTheOwnerWithoutAPolicy(t *testing.T) {
	t.Parallel()
	s, n := itemServer(t)
	w := httpWorld(t, "httpapis:\n  uji: { baseURL: \""+s.URL+"\" }\n")
	r := w.up1x(nil, "run", "httpapi/uji", "post", "--with", "path=/items")
	if r.code != 4 || !strings.Contains(r.stderr, "up1x approve") {
		t.Errorf("run post = %d %q, want it to wait for approval", r.code, r.stderr)
	}
	if got := n.Load(); got != 0 {
		t.Errorf("the API got %d requests before the approval", got)
	}
}

func TestTraitsOverrideMakesGetAWrite(t *testing.T) {
	t.Parallel()
	s, n := itemServer(t)
	const api = "httpapis:\n  uji: { baseURL: \"%s\" }\npolicies:\n  - { name: no-writes, when: write, deny: this API is read only }\n"
	w := httpWorld(t, fmt.Sprintf(api, s.URL)+"traits:\n  - { kind: HttpApi, action: get, set: { effect: write } }\n")
	r := w.up1x(nil, "run", "httpapi/uji", "get", "--with", "path=/items/1")
	if r.code == 0 {
		t.Fatalf("run get = 0 %q, want it denied as a write", r.stdout)
	}
	st := w.runStatus(runName(t, r.stdout+" "+r.stderr))
	traits, _ := st["traits"].(map[string]any)
	if st["phase"] != "Denied" || traits["effect"] != "write" {
		t.Errorf("status = %v, want Denied with the effect write", st)
	}
	if got := n.Load(); got != 0 {
		t.Errorf("the API got %d requests", got)
	}
}

func TestACompositionOverHTTPAPIOnlyReads(t *testing.T) {
	t.Parallel()
	s, n := itemServer(t)
	w := newWorldOf(t, "http")
	w.write("up1x.yaml", strings.Replace(w.entry(), "http://127.0.0.1:8080", s.URL, 1)+
		"policies:\n  - { name: no-writes, when: write, deny: the shop is read only }\n")
	w.must("trust")
	w.must("apply")
	// An HttpApi never reports whether it is ready.
	if got := w.readyReason("shop/demo"); !strings.HasPrefix(got, "True") {
		t.Errorf("Ready = %s, want True", got)
	}
	name := runName(t, w.must("run", "shop/demo", "item", "--with", "id=1").stderr)
	st := w.runStatus(name)
	traits, _ := st["traits"].(map[string]any)
	if st["phase"] != "Succeeded" || traits["effect"] != "read" {
		t.Errorf("status = %v, want Succeeded with the effect read", st)
	}
	if got := n.Load(); got != 1 {
		t.Errorf("the API got %d requests, want 1", got)
	}
}

func TestALiteralCredentialOfAnHTTPAPIIsRefused(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", "up1x: 1\nproject: { name: api }\npackages: [../../plugins/http]\n"+
		"httpapis:\n  uji: { baseURL: \"https://api.example.com\", auth: { type: bearer, value: tok-literal } }\n")
	w.must("trust")
	r := w.up1x(nil, "apply")
	if r.code == 0 || !strings.Contains(r.stderr, "use {secret, key}") {
		t.Errorf("apply = %d %q, want a refusal that says use {secret, key}", r.code, r.stderr)
	}
}

func TestTheCredentialOfAnHTTPAPINeverShows(t *testing.T) {
	t.Parallel()
	const value = "user:pw-e2e-0123456789"
	// The API echoes the URL and the headers it got, in its headers and in
	// its body.
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		echo := r.URL.String() + " " + r.Header.Get("Authorization") + " " + r.Header.Get("X-Api-Key")
		w.Header().Set("X-Echo", echo)
		_, _ = fmt.Fprint(w, echo)
	}))
	t.Cleanup(s.Close)
	auths := map[string]string{
		"bearer":  "{ type: bearer, value: { secret: api, key: value } }",
		"basic":   "{ type: basic, value: { secret: api, key: value } }",
		"header":  "{ type: header, name: X-Api-Key, value: { secret: api, key: value } }",
		"query":   "{ type: query, name: key, value: { secret: api, key: value } }",
		"segment": "{ type: pathSegment, value: { secret: api, key: value } }",
	}
	var b strings.Builder
	b.WriteString("httpapis:\n")
	for name, auth := range auths {
		fmt.Fprintf(&b, "  %s: { baseURL: %q, auth: %s }\n", name, s.URL+"/v1", auth)
	}
	// Nothing listens there, so its error holds the URL.
	fmt.Fprintf(&b, "  down: { baseURL: \"http://127.0.0.1:1/v1\", auth: %s }\n", auths["query"])
	b.WriteString("---\napiVersion: up1x.dev/v1alpha1\nkind: Secret\nmetadata: { name: api }\nspec: {}\n")
	w := httpWorld(t, b.String())
	if r := w.up1xWithStdin(nil, value+"\n", "secret", "set", "api"); r.code != 0 {
		t.Fatalf("secret set = %d %q", r.code, r.stderr)
	}
	forms := []string{
		value, "pw-e2e-0123456789", base64.StdEncoding.EncodeToString([]byte(value)),
		url.QueryEscape(value), url.PathEscape(value),
	}
	shown := func(where, text string) {
		t.Helper()
		for _, f := range forms {
			if strings.Contains(text, f) {
				t.Errorf("%s holds %q:\n%s", where, f, text)
			}
		}
	}
	for name := range auths {
		run := runName(t, w.must("run", "httpapi/"+name, "get", "--with", "path=/x").stderr)
		got := w.must("get", "run/"+run, "-o", "json").stdout
		if !strings.Contains(got, "***") {
			t.Errorf("%s: the outputs show no masked value: %s", name, got)
		}
		shown(name+": the Run", got)
		logs := w.must("logs", run)
		shown(name+": the log", logs.stdout+logs.stderr)
	}
	r := w.up1x(nil, "run", "httpapi/down", "get")
	if r.code == 0 {
		t.Fatalf("run httpapi/down = 0, want a failure")
	}
	run := runName(t, r.stdout+" "+r.stderr)
	if msg := w.must("get", "run/"+run, "-o", "json").stdout; !strings.Contains(msg, "RequestFailed") {
		t.Errorf("the Run of httpapi/down: %s, want RequestFailed", msg)
	} else {
		shown("the failed Run", msg)
	}
	shown("the output of run", r.stdout+r.stderr)

	// A change of the credential shows where it comes from, never what it is.
	w.write("up1x.yaml", strings.Replace(w.entry(), "bearer, value: { secret: api, key: value }", "bearer, value: { secret: api, key: next }", 1))
	r = w.up1x(nil, "apply", "--dry-run")
	if r.code != 0 || !strings.Contains(r.stdout, "update HttpApi/bearer\n  replace /auth/value/key \"next\"\n") {
		t.Errorf("apply --dry-run of another key = %d %q %q, want the new key", r.code, r.stdout, r.stderr)
	}
	shown("the diff", r.stdout+r.stderr)
	w.write("up1x.yaml", strings.Replace(w.entry(), "bearer, value: { secret: api, key: next }", "bearer, value: "+value, 1))
	if r = w.up1x(nil, "apply", "--dry-run"); r.code != 2 {
		t.Errorf("apply --dry-run of a credential in the file = %d %q, want 2", r.code, r.stdout)
	}
	shown("the refusal of a credential in the file", r.stdout+r.stderr)
	w.wantNotKept(forms...)
}

func TestACredentialThatAnAPIEchoesAsANameOrANumberNeverShows(t *testing.T) {
	t.Parallel()
	// A / is written ~1 in the JSON Pointer with which the log names the
	// number that the outputs cannot hold.
	const token, pin = "tok/e2e-0123456789", "905713482664"
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/number" {
			_, _ = fmt.Fprintf(w, `{"token": %s, "list": [%s, 7]}`, got, got)
			return
		}
		_, _ = fmt.Fprintf(w, `{%q: true, "seen": {%q: 1234567890123456789, "by %s": 1}}`, got, got, got)
	}))
	t.Cleanup(s.Close)
	var b strings.Builder
	b.WriteString("httpapis:\n")
	for _, name := range []string{"token", "pin"} {
		fmt.Fprintf(&b, "  %s: { baseURL: %q, auth: { type: bearer, value: { secret: %s, key: value } } }\n", name, s.URL, name)
	}
	for _, name := range []string{"token", "pin"} {
		b.WriteString("---\napiVersion: up1x.dev/v1alpha1\nkind: Secret\nmetadata: { name: " + name + " }\nspec: {}\n")
	}
	w := httpWorld(t, b.String())
	forms := []string{token, "tok~1e2e-0123456789", pin}
	for name, v := range map[string]string{"token": token, "pin": pin} {
		if r := w.up1xWithStdin(nil, v+"\n", "secret", "set", name); r.code != 0 {
			t.Fatalf("secret set = %d %q", r.code, r.stderr)
		}
	}
	for _, tc := range []struct {
		api, path string
		body      map[string]any
	}{
		{"token", "/name", map[string]any{"***": true, "seen": map[string]any{"***": "1234567890123456789", "by ***": 1.0}}},
		{"pin", "/number", map[string]any{"token": "***", "list": []any{"***", 7.0}}},
	} {
		run := runName(t, w.must("run", "httpapi/"+tc.api, "get", "--with", "path="+tc.path).stderr)
		out, _ := w.runStatus(run)["outputs"].(map[string]any)
		if !reflect.DeepEqual(out["body"], tc.body) {
			t.Errorf("%s: body = %v, want %v", tc.path, out["body"], tc.body)
		}
		logs := w.must("logs", run)
		if tc.api == "token" && !strings.Contains(logs.stdout+logs.stderr, "at /seen/*** of the body") {
			t.Errorf("logs = %q %q, want the masked place of the number", logs.stdout, logs.stderr)
		}
		audit := w.must("audit", "export").stdout
		if !strings.Contains(audit, run) {
			t.Errorf("the audit log does not name %s", run)
		}
		for _, f := range forms {
			if strings.Contains(logs.stdout+logs.stderr+audit, f) {
				t.Errorf("%s: the log or the audit log holds %q", tc.path, f)
			}
		}
	}
	w.wantNotKept(forms...)
}

// wantNotKept stops the kernel and checks that nothing it keeps, its audit
// log included, holds any of forms.
func (w *world) wantNotKept(forms ...string) {
	w.t.Helper()
	t := w.t
	w.stopKernel()
	state := filepath.Join(w.envValue("HOME"), ".up1x")
	waitForStoreClosed(t, state)
	err := filepath.WalkDir(state, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for _, f := range forms {
			if bytes.Contains(data, []byte(f)) {
				t.Errorf("%s holds %q", p, f)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// waitForStoreClosed waits, at most 10 seconds, until no store under state
// has its -wal or -shm file: the kernel is gone once its socket is, but
// SQLite removes them only as it closes the store, which a walk would
// race with.
func waitForStoreClosed(t *testing.T, state string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		open, _ := filepath.Glob(filepath.Join(state, "stores", "*", "store.db-*"))
		if len(open) == 0 {
			return
		}
	}
}

// envValue returns the value of the variable name in the environment of
// the commands of w.
func (w *world) envValue(name string) string {
	for _, kv := range w.env {
		if k, v, _ := strings.Cut(kv, "="); k == name {
			return v
		}
	}
	return ""
}
