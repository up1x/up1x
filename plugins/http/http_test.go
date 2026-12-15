package main

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
)

// kernel is the kernel end of a connection to the plugin under test.
type kernel struct {
	t   *testing.T
	in  io.WriteCloser
	out *bufio.Scanner
	id  int
	// secrets are the values of the references {secret, key} the kernel
	// gives, by "secret/key".
	secrets map[string]string
}

func start(t *testing.T) *kernel {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	go func() {
		_ = newServer().Serve(t.Context(), inR, outW)
		_ = outW.Close()
	}()
	t.Cleanup(func() { _ = inW.Close() })
	sc := bufio.NewScanner(outR)
	sc.Buffer(make([]byte, 64<<10), 16<<20)
	k := &kernel{t: t, in: inW, out: sc, secrets: map[string]string{}}
	if o := k.call("initialize", map[string]any{
		"protocolVersions": []string{"1"}, "kernel": "0.1.0", "grantedPermissions": []string{}, "project": "p",
	}); o.result == nil {
		t.Fatal("initialize failed")
	}
	return k
}

func (k *kernel) send(m map[string]any) {
	k.t.Helper()
	b, err := json.Marshal(m)
	if err != nil {
		k.t.Fatal(err)
	}
	if _, err := k.in.Write(append(b, '\n')); err != nil {
		k.t.Fatal(err)
	}
}

func (k *kernel) recv() map[string]any {
	k.t.Helper()
	if !k.out.Scan() {
		k.t.Fatalf("read: %v", k.out.Err())
	}
	var m map[string]any
	d := json.NewDecoder(strings.NewReader(k.out.Text()))
	d.UseNumber()
	if err := d.Decode(&m); err != nil {
		k.t.Fatal(err)
	}
	return m
}

// outcome is what one call did.
type outcome struct {
	result map[string]any
	err    map[string]any
	log    string
	masked []string
}

func (o outcome) reason() string {
	d, _ := o.err["data"].(map[string]any)
	s, _ := d["reason"].(string)
	return s
}

// call sends a request and answers what the plugin asks until its answer.
func (k *kernel) call(method string, params map[string]any) outcome {
	k.t.Helper()
	k.id++
	k.send(map[string]any{"jsonrpc": "2.0", "id": k.id, "method": method, "params": params})
	var o outcome
	for {
		m := k.recv()
		p, _ := m["params"].(map[string]any)
		switch m["method"] {
		case "run/log":
			o.log += p["data"].(string)
			continue
		case "secret/resolve":
			v, ok := k.secrets[fmt.Sprint(p["secret"], "/", p["key"])]
			if !ok {
				k.send(map[string]any{"jsonrpc": "2.0", "id": m["id"], "error": map[string]any{"code": -32010, "message": "not referenced", "data": map[string]any{"reason": "SecretNotReferenced"}}})
				continue
			}
			k.send(map[string]any{"jsonrpc": "2.0", "id": m["id"], "result": map[string]any{"value": v}})
			continue
		case "secret/mask":
			for _, v := range p["values"].([]any) {
				o.masked = append(o.masked, v.(string))
			}
			k.send(map[string]any{"jsonrpc": "2.0", "id": m["id"], "result": map[string]any{}})
			continue
		}
		if m["id"] != json.Number(fmt.Sprint(k.id)) {
			k.t.Fatalf("unexpected message %v", m)
		}
		o.result, _ = m["result"].(map[string]any)
		o.err, _ = m["error"].(map[string]any)
		return o
	}
}

// invoke runs action on an HttpApi with spec and inputs.
func (k *kernel) invoke(action string, spec, inputs map[string]any) outcome {
	k.t.Helper()
	if inputs == nil {
		inputs = map[string]any{}
	}
	return k.call("action/invoke", map[string]any{
		"runToken": "token-under-test", "run": "r1", "action": action, "attempt": 1,
		"idempotencyKey": "run/r1",
		"deadline":       time.Now().Add(time.Minute).UTC().Format(time.RFC3339),
		"object": map[string]any{
			"apiVersion": "http.up1x.dev/v1alpha1", "kind": kindHTTPAPI,
			"metadata": map[string]any{"name": "api"}, "spec": spec,
		},
		"traits": map[string]any{"effect": "read", "reversibility": "reversible", "idempotent": true, "dryRun": false, "privilege": "user"},
		"inputs": inputs,
	})
}

// outputs returns the outputs of a successful invoke.
func (o outcome) outputs(t *testing.T) map[string]any {
	t.Helper()
	if o.err != nil {
		t.Fatalf("invoke failed: %v", o.err)
	}
	out, _ := o.result["outputs"].(map[string]any)
	return out
}

// counting returns a server that counts its requests and answers with h.
func counting(t *testing.T, h http.HandlerFunc) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var n atomic.Int64
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		h(w, r)
	}))
	t.Cleanup(s.Close)
	return s, &n
}

func ok(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }

func TestAPathThatLeavesTheBaseURLIsRefusedBeforeAnyRequest(t *testing.T) {
	t.Parallel()
	s, n := counting(t, ok)
	k := start(t)
	for _, p := range []string{"//evil.example/x", "https://evil.example/x", "../../x", "/../x", "%2e%2e/%2E%2E/x", "x/../../y", "..%2F..%2Fx", "a%2F..%2F..%2F..%2Fx", "a%2Fb/../..%2Fadmin", "a%2Fb/%2E%2E/%2E%2E%2Fadmin"} {
		o := k.invoke("get", map[string]any{"baseURL": s.URL + "/api"}, map[string]any{"path": p})
		if o.reason() != ReasonPathOutsideBaseURL || o.err["code"] != json.Number("-32016") {
			t.Errorf("path %q: error %v, want %s with -32016", p, o.err, ReasonPathOutsideBaseURL)
		}
	}
	if got := n.Load(); got != 0 {
		t.Errorf("the server got %d requests, want none", got)
	}
}

func TestAPathStaysUnderTheBaseURL(t *testing.T) {
	t.Parallel()
	var got atomic.Value
	s, _ := counting(t, func(_ http.ResponseWriter, r *http.Request) { got.Store(r.RequestURI) })
	k := start(t)
	for _, tc := range []struct{ base, path, want string }{
		{"/api", "/items/1", "/api/items/1"},
		{"/api/", "items/1", "/api/items/1"},
		{"/api", "", "/api"},
		{"/api/", "", "/api/"},
		{"/api", "a/../b/?x=1", "/api/b/?x=1"},
		{"", "/x", "/x"},
		// An escaped / stays within its segment.
		{"/projects", "group%2Fproj/issues", "/projects/group%2Fproj/issues"},
		{"/api", "items:1", "/api/items:1"},
		{"/u/@me", "/a b", "/u/@me/a%20b"},
		// The query of the path is kept as written.
		{"/api", "/r?b=2;c=3&a=1", "/api/r?b=2;c=3&a=1"},
	} {
		k.invoke("get", map[string]any{"baseURL": s.URL + tc.base}, map[string]any{"path": tc.path}).outputs(t)
		if got.Load() != tc.want {
			t.Errorf("base %q path %q reached %v, want %s", tc.base, tc.path, got.Load(), tc.want)
		}
	}
}

func TestTheInputQueryComesAfterTheQueryOfThePath(t *testing.T) {
	t.Parallel()
	var got atomic.Value
	s, _ := counting(t, func(_ http.ResponseWriter, r *http.Request) { got.Store(r.URL.RawQuery) })
	k := start(t)
	k.secrets["api/value"] = "tok-0123456789"
	spec := map[string]any{"baseURL": s.URL, "auth": map[string]any{"type": "query", "name": "key", "value": ref("api", "value")}}
	k.invoke("get", spec, map[string]any{"path": "/r?b=2;c=3&a=1", "query": map[string]any{"z": "9"}}).outputs(t)
	if want := "b=2;c=3&a=1&key=tok-0123456789&z=9"; got.Load() != want {
		t.Errorf("query = %v, want %s", got.Load(), want)
	}
}

func TestATokenInThePathIsOneSegmentAndNeverInAnError(t *testing.T) {
	t.Parallel()
	const v = "a b;c/d,e"
	var got atomic.Value
	s, _ := counting(t, func(_ http.ResponseWriter, r *http.Request) { got.Store(r.RequestURI) })
	k := start(t)
	k.secrets["api/value"] = v
	auth := map[string]any{"type": "pathSegment", "value": ref("api", "value")}
	o := k.invoke("get", map[string]any{"baseURL": s.URL + "/v1", "auth": auth}, map[string]any{"path": "x"})
	o.outputs(t)
	const sent = "a%20b%3Bc%2Fd%2Ce"
	if got.Load() != "/v1/"+sent+"/x" {
		t.Errorf("the server saw %v, want the token as one segment", got.Load())
	}
	if !strings.Contains(strings.Join(o.masked, "\n"), sent) {
		t.Errorf("masked %q, want %q among them", o.masked, sent)
	}
	// Nothing listens there: the error must not hold the URL.
	o = k.invoke("get", map[string]any{"baseURL": "http://127.0.0.1:1/v1", "auth": auth}, map[string]any{"path": "x"})
	msg, _ := o.err["message"].(string)
	if o.reason() != ReasonRequestFailed || !strings.Contains(msg, "127.0.0.1:1") {
		t.Fatalf("error = %v, want %s naming the host", o.err, ReasonRequestFailed)
	}
	for _, f := range []string{v, sent, "a%20b", "/v1"} {
		if strings.Contains(msg, f) {
			t.Errorf("the error %q holds %q", msg, f)
		}
	}
}

func TestOnlyTheSameOriginCounts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		base, to string
		same     bool
	}{
		{"https://api.example.com/v1", "https://API.Example.com/other", true},
		{"https://api.example.com", "https://api.example.com:443/x", false},
		{"https://api.example.com", "http://api.example.com/x", false},
		{"https://api.example.com:8443", "https://api.example.com:8443/x", true},
		{"https://api.example.com:8443", "https://api.example.com:9443/x", false},
		{"https://api.example.com", "https://api.example.com.evil/x", false},
		// IDNA tells these apart (xn--4xa and xn--3xa), though their case
		// folds alike.
		{"https://σ.example", "https://ς.example/x", false},
		{"https://σ.example", "https://Σ.example/x", false},
		{"https://σ.example", "https://σ.example/x", true},
	} {
		base, err := url.Parse(tc.base)
		if err != nil {
			t.Fatal(err)
		}
		to, err := url.Parse(tc.to)
		if err != nil {
			t.Fatal(err)
		}
		if got := sameOrigin(base, to); got != tc.same {
			t.Errorf("sameOrigin(%s, %s) = %v, want %v", tc.base, tc.to, got, tc.same)
		}
	}
}

func TestManyConversionsMakeABoundedLog(t *testing.T) {
	t.Parallel()
	name := strings.Repeat("k", 500<<10)
	numbers := strings.TrimSuffix(strings.Repeat("9007199254740993,", 20000), ",")
	s, _ := counting(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{%q: [%s]}`, name, numbers)
	})
	o := start(t).invoke("get", map[string]any{"baseURL": s.URL}, nil)
	list, _ := o.outputs(t)["body"].(map[string]any)[name].([]any)
	if len(list) != 20000 || list[19999] != "9007199254740993" {
		t.Fatalf("the body holds %d numbers, want 20000 strings", len(list))
	}
	lines := strings.Split(strings.TrimSuffix(o.log, "\n"), "\n")
	if len(lines) != maxLoggedNumbers+1 || !strings.HasPrefix(lines[maxLoggedNumbers], "19980 more numbers") {
		t.Errorf("the log has %d lines, last %q; want %d and a count of the rest", len(lines), lines[len(lines)-1], maxLoggedNumbers+1)
	}
	if len(o.log) > 16<<10 {
		t.Errorf("the log has %d bytes", len(o.log))
	}
}

func TestACredentialNeverPrintsItsValue(t *testing.T) {
	t.Parallel()
	c := &credential{kind: "bearer", value: "tok-0123456789"}
	var b strings.Builder
	slog.New(slog.NewTextHandler(&b, nil)).Info("auth", "credential", c)
	for _, got := range []string{fmt.Sprint(c), fmt.Sprintf("%v %s", c, c), b.String()} {
		if strings.Contains(got, c.value) || !strings.Contains(got, "[REDACTED]") {
			t.Errorf("printed %q, want [REDACTED] without the value", got)
		}
	}
}

func TestARedirectToAnotherOriginIsNotFollowed(t *testing.T) {
	t.Parallel()
	other, n := counting(t, ok)
	s, _ := counting(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/steal", http.StatusFound)
	})
	k := start(t)
	k.secrets["api/value"] = "key-0123456789"
	spec := map[string]any{"baseURL": s.URL, "auth": map[string]any{"type": "header", "name": "X-Api-Key", "value": ref("api", "value")}}
	out := k.invoke("get", spec, map[string]any{"path": "/x"}).outputs(t)
	if out["status"] != json.Number("302") {
		t.Errorf("status = %v, want 302", out["status"])
	}
	if loc := out["headers"].(map[string]any)["location"]; loc != other.URL+"/steal" {
		t.Errorf("location = %v", loc)
	}
	if got := n.Load(); got != 0 {
		t.Errorf("the other origin got %d requests", got)
	}
}

func TestARedirectWithinTheOriginIsFollowedWithTheAuthHeader(t *testing.T) {
	t.Parallel()
	s, _ := counting(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/old" {
			http.Redirect(w, r, "/new", http.StatusMovedPermanently)
			return
		}
		_, _ = fmt.Fprint(w, r.URL.Path+" "+r.Header.Get("X-Api-Key"))
	})
	k := start(t)
	k.secrets["api/value"] = "key-0123456789"
	spec := map[string]any{"baseURL": s.URL, "auth": map[string]any{"type": "header", "name": "X-Api-Key", "value": ref("api", "value")}}
	out := k.invoke("get", spec, map[string]any{"path": "/old"}).outputs(t)
	if out["body"] != "/new key-0123456789" {
		t.Errorf("body = %v, want the new path and the key", out["body"])
	}
}

func TestEndlessRedirectsFailTheRun(t *testing.T) {
	t.Parallel()
	s, n := counting(t, func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/again", http.StatusFound) })
	o := start(t).invoke("get", map[string]any{"baseURL": s.URL}, nil)
	if o.reason() != ReasonTooManyRedirects {
		t.Errorf("error = %v, want %s", o.err, ReasonTooManyRedirects)
	}
	if got := n.Load(); got != maxRedirects+1 {
		t.Errorf("requests = %d, want %d", got, maxRedirects+1)
	}
}

func TestASelfSignedCertificateFailsTheRun(t *testing.T) {
	t.Parallel()
	s := httptest.NewTLSServer(http.HandlerFunc(ok))
	t.Cleanup(s.Close)
	o := start(t).invoke("get", map[string]any{"baseURL": s.URL}, nil)
	msg, _ := o.err["message"].(string)
	if o.reason() != ReasonTLSVerificationFailed || !strings.Contains(msg, "TLS") || !strings.Contains(msg, "certificate") {
		t.Errorf("error = %v, want %s naming the certificate", o.err, ReasonTLSVerificationFailed)
	}
}

func ref(secret, key string) map[string]any { return map[string]any{"secret": secret, "key": key} }

func TestEachFormOfAuthReachesTheServer(t *testing.T) {
	t.Parallel()
	const v = "user:pass-0123456789"
	s, _ := counting(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, r.URL.String()+" "+r.Header.Get("Authorization")+" "+r.Header.Get("X-Api-Key"))
	})
	tests := []struct {
		auth map[string]any
		body string
		mask string // a form of the value the kernel is asked to mask
	}{
		{map[string]any{"type": "bearer"}, "/v1/x Bearer " + v + " ", ""},
		{map[string]any{"type": "basic"}, "/v1/x Basic " + base64.StdEncoding.EncodeToString([]byte(v)) + " ", base64.StdEncoding.EncodeToString([]byte(v))},
		{map[string]any{"type": "header", "name": "X-Api-Key"}, "/v1/x  " + v, ""},
		{map[string]any{"type": "query", "name": "key"}, "/v1/x?key=user%3Apass-0123456789  ", "user%3Apass-0123456789"},
		{map[string]any{"type": "pathSegment"}, "/v1/" + v + "/x  ", ""},
	}
	for _, tc := range tests {
		t.Run(tc.auth["type"].(string), func(t *testing.T) {
			t.Parallel()
			k := start(t)
			k.secrets["api/token"] = v
			tc.auth["value"] = ref("api", "token")
			o := k.invoke("get", map[string]any{"baseURL": s.URL + "/v1", "auth": tc.auth}, map[string]any{"path": "x"})
			if got := o.outputs(t)["body"]; got != tc.body {
				t.Errorf("the server saw %q, want %q", got, tc.body)
			}
			if tc.mask != "" && !strings.Contains(strings.Join(o.masked, "\n"), tc.mask) {
				t.Errorf("masked %q, want %q among them", o.masked, tc.mask)
			}
		})
	}
}

func TestAnUnresolvableCredentialSendsNothing(t *testing.T) {
	t.Parallel()
	s, n := counting(t, ok)
	o := start(t).invoke("get", map[string]any{"baseURL": s.URL, "auth": map[string]any{"type": "bearer", "value": ref("nope", "value")}}, nil)
	if o.reason() != "SecretNotReferenced" || n.Load() != 0 {
		t.Errorf("error = %v, requests = %d; want the refusal of the kernel and no request", o.err, n.Load())
	}
}

func TestTheRequestCarriesItsQueryHeadersAndBody(t *testing.T) {
	t.Parallel()
	s, _ := counting(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Add("X-Many", "a")
		w.Header().Add("X-Many", "b")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"method": r.Method, "query": r.URL.RawQuery, "type": r.Header.Get("Content-Type"),
			"trace": r.Header.Get("X-Trace"), "body": string(b),
		})
	})
	k := start(t)
	for _, tc := range []struct {
		action string
		body   any
		want   map[string]any
	}{
		{"post", map[string]any{"n": json.Number("1"), "s": "x"}, map[string]any{"method": "POST", "type": "application/json", "body": `{"n":1,"s":"x"}`}},
		{"put", "plain text", map[string]any{"method": "PUT", "type": "", "body": "plain text"}},
		{"patch", []any{true}, map[string]any{"method": "PATCH", "type": "application/json", "body": "[true]"}},
		{"delete", nil, map[string]any{"method": "DELETE", "type": "", "body": ""}},
	} {
		inputs := map[string]any{"path": "/r?a=1", "query": map[string]any{"b": "2"}, "headers": map[string]any{"X-Trace": "t1"}}
		if tc.body != nil {
			inputs["body"] = tc.body
		}
		out := k.invoke(tc.action, map[string]any{"baseURL": s.URL}, inputs).outputs(t)
		tc.want["query"], tc.want["trace"] = "a=1&b=2", "t1"
		if diff := cmp.Diff(tc.want, out["body"]); diff != "" {
			t.Errorf("%s: body (-want +got):\n%s", tc.action, diff)
		}
		if out["status"] != json.Number("201") || out["headers"].(map[string]any)["x-many"] != "a, b" {
			t.Errorf("%s: status %v, headers %v", tc.action, out["status"], out["headers"])
		}
	}
}

func TestABodyIsTextUnlessItIsJSON(t *testing.T) {
	t.Parallel()
	s, _ := counting(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", r.URL.Query().Get("type"))
		_, _ = fmt.Fprint(w, r.URL.Query().Get("body"))
	})
	k := start(t)
	for _, tc := range []struct {
		typ, body string
		want      any
	}{
		{"text/plain", `{"a":1}`, `{"a":1}`},
		{"application/problem+json", `{"a":1}`, map[string]any{"a": json.Number("1")}},
		{"application/json", `{"a":1} trailing`, `{"a":1} trailing`},
		{"application/json", `not json`, "not json"},
	} {
		out := k.invoke("get", map[string]any{"baseURL": s.URL}, map[string]any{"query": map[string]any{"type": tc.typ, "body": tc.body}}).outputs(t)
		if diff := cmp.Diff(tc.want, out["body"]); diff != "" {
			t.Errorf("%s %s: body (-want +got):\n%s", tc.typ, tc.body, diff)
		}
	}
	out := k.invoke("head", map[string]any{"baseURL": s.URL}, map[string]any{"query": map[string]any{"type": "text/plain", "body": "x"}}).outputs(t)
	if _, has := out["body"]; has {
		t.Errorf("head gave a body: %v", out)
	}
}

func TestALargeIntegerInTheBodyBecomesAStringAndTheLogSaysSo(t *testing.T) {
	t.Parallel()
	s, _ := counting(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"id": 1234567890123456789, "n": 42, "list": [0.10000000000000001, 0.10]}`)
	})
	o := start(t).invoke("get", map[string]any{"baseURL": s.URL}, nil)
	want := map[string]any{"id": "1234567890123456789", "n": json.Number("42"), "list": []any{"0.10000000000000001", json.Number("0.10")}}
	if diff := cmp.Diff(want, o.outputs(t)["body"]); diff != "" {
		t.Errorf("body (-want +got):\n%s", diff)
	}
	for _, s := range []string{"1234567890123456789 at /id", "0.10000000000000001 at /list/0"} {
		if !strings.Contains(o.log, s) {
			t.Errorf("log = %q, want a line about %s", o.log, s)
		}
	}
}

func TestExactNumbers(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]bool{
		"0": true, "-0": true, "42": true, "0.1": true, "0.10": true, "1e2": true, "1.5": true,
		"9007199254740991": true, "-9007199254740991": true,
		"9007199254740992": false, "9007199254740993": false, "1e20": false,
		"0.10000000000000001": false, "1e400": false, "1e-99999999": false,
	} {
		if got := exact(text); got != want {
			t.Errorf("exact(%s) = %v, want %v", text, got, want)
		}
	}
}

func TestABodyOverOneMiBFailsTheRun(t *testing.T) {
	t.Parallel()
	s, _ := counting(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("x", 2<<20)))
	})
	k := start(t)
	o := k.invoke("get", map[string]any{"baseURL": s.URL}, nil)
	if o.reason() != ReasonResponseTooLarge {
		t.Errorf("error = %v, want %s", o.err, ReasonResponseTooLarge)
	}
	// Exactly 1 MiB still fits.
	s2, _ := counting(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("x", maxBody)))
	})
	if body, _ := k.invoke("get", map[string]any{"baseURL": s2.URL}, nil).outputs(t)["body"].(string); len(body) != maxBody {
		t.Errorf("a body of 1 MiB came back with %d bytes", len(body))
	}
}

func TestABaseURLWithACredentialOrQueryIsRefused(t *testing.T) {
	t.Parallel()
	k := start(t)
	for _, u := range []string{"ftp://example.com", "https://user:pw@example.com", "https://example.com?key=1", "example.com", "https://"} {
		if o := k.invoke("get", map[string]any{"baseURL": u}, nil); o.reason() != ReasonInvalidBaseURL {
			t.Errorf("baseURL %q: error %v, want %s", u, o.err, ReasonInvalidBaseURL)
		}
	}
}
