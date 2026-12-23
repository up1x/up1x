package run_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/store"
)

// webhookEnv is an execEnv whose plugin has webhooks for its Machines, behind
// a server.
type webhookEnv struct {
	*execEnv
	url string
	// log is where the plugin notes the requests it gets.
	log string
	// halt stops KeepSources.
	halt func()
	// inFlight counts the requests that are being answered.
	inFlight atomic.Int64
}

const (
	githubHook  = `{"webhook": {"path": "github", "verify": {"secret": {"secret": "hook", "key": "value"}, "header": "X-Hub-Signature-256", "prefix": "sha256=", "encoding": "hex"}, "idHeader": "X-GitHub-Delivery"}}`
	shopifyHook = `{"webhook": {"path": "shop/orders", "verify": {"secret": {"secret": "hook", "key": "value"}, "header": "X-Shopify-Hmac-Sha256", "encoding": "base64"}}}`
	openHook    = `{"webhook": {"path": "open", "insecure": true}}`
)

func newWebhookEnv(t *testing.T, timeout time.Duration, capabilities plugin.Capabilities, setup ...func(*execSetup)) *webhookEnv {
	t.Helper()
	files := eventSourceFiles()
	// Clocks are the sources of another plugin, which has no webhooks.
	files["up1x.yaml"] = strings.Replace(files["up1x.yaml"], "[./pkgs/machines]", "[./pkgs/machines, ./pkgs/clocks]", 1)
	files["pkgs/clocks/up1x-package.yaml"] = "package: { name: clocks, version: 1.0.0 }\nplugin: { type: exec, entry: bin/plugin, protocol: \"1\", roles: { kinds: [Clock], sources: [Clock] } }\ndefinitions: [\"defs/*.yaml\"]\n"
	files["pkgs/clocks/bin/plugin"] = "#!/bin/sh\n"
	files["pkgs/clocks/defs/clock.yaml"] = "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: clocks.clocks.example.com }\nspec:\n" +
		"  group: clocks.example.com\n  names: { kind: Clock, plural: clocks }\n  owner: { plugin: clocks }\n" +
		"  versions: [{ name: v1, served: true, storage: true, schema: { spec: { type: object }, status: { type: object } } }]\n"
	files["pkgs/machines/defs/machine.yaml"] = strings.Replace(files["pkgs/machines/defs/machine.yaml"], "size: { type: integer }",
		"size: { type: integer }, webhook: { type: object, properties: { path: { type: string }, insecure: { type: boolean }, idHeader: { type: string }, "+
			"verify: { type: object, properties: { secret: { type: object, x-up1x-ref: { kind: up1x.dev/Secret } }, plain: { type: object }, header: { type: string }, prefix: { type: string }, encoding: { type: string } } } } }", 1)
	log := filepath.Join(t.TempDir(), "sources.jsonl")
	o := execSetup{
		files: files, kinds: []string{"Machine"}, actions: execActionNames, sources: []string{"Machine"},
		config:      map[string]any{"sources": []string{"Machine"}, "sourceLog": log, "webhooks": true},
		sourceRetry: time.Minute, capabilities: capabilities, webhookTimeout: timeout,
	}
	for _, f := range setup {
		f(&o)
	}
	e := &webhookEnv{log: log, execEnv: newExecEnvWith(t, o)}
	e.start()
	e.keep()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.inFlight.Add(1)
		defer e.inFlight.Add(-1)
		e.live.Load().ServeWebhook(t.Context(), w, r)
	}))
	t.Cleanup(s.Close)
	e.url = s.URL
	return e
}

var asServer = plugin.Capabilities{plugin.CapabilityWebhook: struct{}{}}

// keep runs KeepSources until halt, or the end of the test.
func (e *webhookEnv) keep() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.invoker.KeepSources(ctx, 5*time.Millisecond, slog.New(slog.DiscardHandler))
	}()
	e.halt = func() {
		cancel()
		<-done
	}
	e.t.Cleanup(e.halt)
}

// change gives the Machine name the spec spec.
func (e *webhookEnv) change(name, spec string) {
	e.t.Helper()
	ctx := e.t.Context()
	err := e.store.Tx(ctx, func(tx *store.Tx) error {
		obj := kerneltest.Object(e.t, e.ws.Catalog, "machines.example.com/Machine", name, spec)
		rec, err := tx.Get(ctx, obj.Key())
		if err != nil {
			return err
		}
		rec.Object.Spec = obj.Spec
		return e.write(ctx, tx, &rec, &store.Author{Principal: "user:budi", FieldManager: render.FieldManagerRootFiles})
	})
	if err != nil {
		e.t.Fatal(err)
	}
}

// remove deletes the object of key.
func (e *webhookEnv) remove(key object.Key) {
	e.t.Helper()
	err := e.store.Tx(e.t.Context(), func(tx *store.Tx) error {
		rec, err := tx.Get(e.t.Context(), key)
		if err != nil {
			return err
		}
		return tx.Delete(e.t.Context(), key, rec.Object.Metadata.ResourceVersion)
	})
	if err != nil {
		e.t.Fatal(err)
	}
}

func (e *webhookEnv) setSecret(value string) {
	e.t.Helper()
	if err := e.secrets.Set(e.t.Context(), secret.SetRequest{Secret: object.Key{Name: "hook"}, Value: secret.NewValue([]byte(value)), Principal: principal.User("budi"), Surface: principal.CLI}); err != nil {
		e.t.Fatal(err)
	}
}

// post sends body to path with headers, name then value, and returns the answer.
func (e *webhookEnv) post(path, body string, headers ...string) (int, string) {
	e.t.Helper()
	return e.send(http.MethodPost, path, strings.NewReader(body), headers...)
}

func (e *webhookEnv) send(method, path string, body io.Reader, headers ...string) (int, string) {
	e.t.Helper()
	req, err := http.NewRequestWithContext(e.t.Context(), method, e.url+run.HooksPath+path, body)
	if err != nil {
		e.t.Fatal(err)
	}
	for i := 0; i < len(headers); i += 2 {
		req.Header.Add(headers[i], headers[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	text, err := io.ReadAll(resp.Body)
	if err != nil {
		e.t.Fatal(err)
	}
	if want := http.StatusText(resp.StatusCode) + "\n"; string(text) != want {
		e.t.Errorf("%s %s answers %q, want no more than %q", method, path, text, want)
	}
	return resp.StatusCode, string(text)
}

// awaitStatus sends body to path until the answer is want.
func (e *webhookEnv) awaitStatus(want int, path, body string, headers ...string) {
	e.t.Helper()
	deadline := time.Now().Add(patience)
	for {
		got, _ := e.post(path, body, headers...)
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("%s answers %d, want %d", path, got, want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// taken returns the requests the plugin got, as <name> <id> <body>.
func (e *webhookEnv) taken() []string {
	e.t.Helper()
	data, _ := os.ReadFile(e.log)
	var out []string
	for line := range strings.Lines(string(data)) {
		var n struct{ Op, Name, ID, Body string }
		if err := json.Unmarshal([]byte(line), &n); err != nil {
			e.t.Fatal(err)
		}
		if n.Op == "request" {
			out = append(out, n.Name+" "+n.ID+" "+n.Body)
		}
	}
	return out
}

// awaitReady waits until the condition Ready of the Machine name has reason,
// none for "", and returns its message.
func (e *webhookEnv) awaitReady(name, reason string) string {
	e.t.Helper()
	deadline := time.Now().Add(patience)
	for {
		rec, err := e.store.Get(e.t.Context(), object.Key{APIVersion: "machines.example.com/v1", Kind: "Machine", Namespace: object.DefaultNamespace, Name: name})
		if err != nil {
			e.t.Fatal(err)
		}
		got, msg := "", ""
		conds, _ := rec.Object.Status["conditions"].([]any)
		for _, c := range conds {
			if m, _ := c.(map[string]any); m["type"] == "Ready" {
				got, _ = m["reason"].(string)
				msg, _ = m["message"].(string)
			}
		}
		if got == reason {
			return msg
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("Ready of %s is %q %q, want %q", name, got, msg, reason)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// keyReads returns the entries of the audit log about keys of webhooks.
func (e *webhookEnv) keyReads() []store.AuditEntry {
	e.t.Helper()
	var b bytes.Buffer
	if err := e.store.ExportAudit(e.t.Context(), &b, store.AuditFilter{}); err != nil {
		e.t.Fatal(err)
	}
	var out []store.AuditEntry
	for line := range strings.Lines(b.String()) {
		var a store.AuditEntry
		if err := json.Unmarshal([]byte(line), &a); err != nil {
			e.t.Fatal(err)
		}
		if a.SecretResolve != nil && a.Run == "" {
			out = append(out, a)
		}
	}
	return out
}

func signed(key, body string) []byte {
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte(body))
	return mac.Sum(nil)
}

func github(key, body string) string { return "sha256=" + hex.EncodeToString(signed(key, body)) }

func TestASignedRequestReachesTheSourceOfItsWebhook(t *testing.T) {
	t.Parallel()
	e := newWebhookEnv(t, 0, asServer)
	e.objectOf("up1x.dev/Secret", "hook", "{}")
	e.setSecret("key-one")
	e.machine("gh", githubHook)
	e.machine("shop", shopifyHook)
	e.machine("open", openHook)
	digest := func(body string) string {
		sum := sha256.Sum256([]byte(body))
		return "sha256:" + hex.EncodeToString(sum[:])
	}

	e.awaitStatus(http.StatusOK, "github", "push", "X-Hub-Signature-256", github("key-one", "push"), "X-GitHub-Delivery", "d-1")
	e.awaitStatus(http.StatusOK, "shop/orders", "order", "X-Shopify-Hmac-Sha256", base64.StdEncoding.EncodeToString(signed("key-one", "order")))
	e.awaitStatus(http.StatusOK, "open", "any")
	// A name of a delivery that can be none is not used.
	if code, _ := e.post("github", "ping", "X-Hub-Signature-256", github("key-one", "ping"), "X-GitHub-Delivery", strings.Repeat("d", 81)); code != http.StatusOK {
		t.Errorf("a request with a long id = %d", code)
	}
	want := []string{"gh d-1 push", "shop " + digest("order") + " order", "open " + digest("any") + " any", "gh " + digest("ping") + " ping"}
	if got := e.taken(); !slices.Equal(got, want) {
		t.Errorf("requests = %q, want %q", got, want)
	}

	// A new value counts at once, and the audit log names each value once,
	// however many requests it verified, and never holds it.
	e.setSecret("key-two")
	if code, _ := e.post("github", "push", "X-Hub-Signature-256", github("key-one", "push")); code != http.StatusUnauthorized {
		t.Errorf("a request signed with the value before = %d, want 401", code)
	}
	if code, _ := e.post("github", "push", "X-Hub-Signature-256", github("key-two", "push")); code != http.StatusOK {
		t.Errorf("a request signed with the new value = %d", code)
	}
	// shop reads the new one too, once the kernel looks at it.
	for deadline := time.Now().Add(patience); len(e.keyReads()) < 4 && time.Now().Before(deadline); {
		time.Sleep(5 * time.Millisecond)
	}
	var reads []string
	for _, a := range e.keyReads() {
		reads = append(reads, fmt.Sprintf("%s %s %s %s %s", a.Principal, a.Target.Name, a.SecretResolve.Secret, a.SecretResolve.Field, a.SecretResolve.Refused))
	}
	slices.Sort(reads)
	if want := []string{"user:budi gh hook /webhook/verify/secret ", "user:budi gh hook /webhook/verify/secret ", "user:budi shop hook /webhook/verify/secret ", "user:budi shop hook /webhook/verify/secret "}; !slices.Equal(reads, want) {
		t.Errorf("audit log = %q, want %q", reads, want)
	}
}

func TestARequestThatIsNotSignedAsItsWebhookSaysNeverReachesThePlugin(t *testing.T) {
	t.Parallel()
	e := newWebhookEnv(t, 0, asServer)
	e.objectOf("up1x.dev/Secret", "hook", "{}")
	e.setSecret("key")
	e.machine("gh", githubHook)
	e.machine("shop", shopifyHook)
	const header = "X-Hub-Signature-256"
	good := github("key", "push")
	e.awaitStatus(http.StatusOK, "github", "push", header, good)
	e.awaitStatus(http.StatusOK, "shop/orders", "order", "X-Shopify-Hmac-Sha256", base64.StdEncoding.EncodeToString(signed("key", "order")))
	before := len(e.taken())

	for name, c := range map[string]struct {
		body    string
		headers []string
	}{
		"no header":                   {"push", nil},
		"an empty header":             {"push", []string{header, ""}},
		"another key":                 {"push", []string{header, github("other", "push")}},
		"an empty key":                {"push", []string{header, github("", "push")}},
		"one byte of the body":        {"pusH", []string{header, good}},
		"a byte after the body":       {"push\n", []string{header, good}},
		"no body":                     {"", []string{header, good}},
		"without the prefix":          {"push", []string{header, strings.TrimPrefix(good, "sha256=")}},
		"another prefix":              {"push", []string{header, "sha1=" + strings.TrimPrefix(good, "sha256=")}},
		"the first half":              {"push", []string{header, good[:len(good)/2]}},
		"the prefix alone":            {"push", []string{header, "sha256="}},
		"another encoding":            {"push", []string{header, "sha256=" + base64.StdEncoding.EncodeToString(signed("key", "push"))}},
		"two headers, one good":       {"push", []string{header, good, header, github("other", "push")}},
		"the header of another":       {"push", []string{"X-Shopify-Hmac-Sha256", base64.StdEncoding.EncodeToString(signed("key", "push"))}},
		"the signature of a delivery": {"push", []string{"X-GitHub-Delivery", good}},
	} {
		if code, _ := e.post("github", c.body, c.headers...); code != http.StatusUnauthorized {
			t.Errorf("%s = %d, want 401", name, code)
		}
	}
	for path, want := range map[string]int{
		"nobody": http.StatusNotFound, "": http.StatusNotFound, "github/": http.StatusNotFound, "GitHub": http.StatusNotFound, "github/more": http.StatusNotFound, "shop": http.StatusNotFound,
	} {
		if code, _ := e.post(path, "push", header, good); code != want {
			t.Errorf("/hooks/%s = %d, want %d", path, code, want)
		}
	}
	for _, path := range []string{"github", "nobody"} {
		if code, _ := e.send(http.MethodGet, path, http.NoBody, header, good); code != http.StatusMethodNotAllowed {
			t.Errorf("GET of %s = %d, want 405", path, code)
		}
	}
	if got := e.taken(); len(got) != before {
		t.Errorf("the plugin got %q", got[before:])
	}
}

func TestABodyThatIsTooLargeOrTooSlowIsRefused(t *testing.T) {
	t.Parallel()
	e := newWebhookEnv(t, 0, asServer)
	e.machine("open", openHook)
	e.awaitStatus(http.StatusOK, "open", "first")
	large := strings.Repeat("a", run.MaxWebhookBody)
	if code, _ := e.post("open", large); code != http.StatusOK {
		t.Errorf("a body of the size allowed = %d", code)
	}
	if code, _ := e.post("open", large+"a"); code != http.StatusRequestEntityTooLarge {
		t.Errorf("a larger body = %d, want 413", code)
	}
	// One that does not tell its size.
	if code, _ := e.send(http.MethodPost, "open", io.MultiReader(strings.NewReader(large), strings.NewReader("a"))); code != http.StatusRequestEntityTooLarge {
		t.Errorf("a larger body in chunks = %d, want 413", code)
	}
	if got := len(e.taken()); got != 2 {
		t.Errorf("the plugin got %d requests, want 2", got)
	}

	slow := newWebhookEnv(t, time.Second, asServer)
	slow.machine("open", openHook)
	slow.awaitStatus(http.StatusOK, "open", "first")
	pr, pw := io.Pipe()
	defer func() { _ = pw.Close() }()
	go func() { _, _ = io.WriteString(pw, "never ends") }()
	if code, _ := slow.send(http.MethodPost, "open", pr); code != http.StatusRequestTimeout {
		t.Errorf("a body that does not end = %d, want 408", code)
	}
	if code, _ := slow.post("open", "stall"); code != http.StatusServiceUnavailable {
		t.Errorf("a plugin that does not answer = %d, want 503", code)
	}
}

func TestRequestsThatNeverEndTakeABoundedShareOfTheKernel(t *testing.T) {
	t.Parallel()
	e := newWebhookEnv(t, time.Minute, asServer)
	e.machine("open", openHook)
	e.machine("other", `{"webhook": {"path": "other", "insecure": true}}`)
	e.awaitStatus(http.StatusOK, "open", "first")
	e.awaitStatus(http.StatusOK, "other", "first")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var senders sync.WaitGroup
	// Some more than are taken for one webhook, so that none of its places is
	// left.
	const places = 16
	for range places + 8 {
		pr, pw := io.Pipe()
		context.AfterFunc(ctx, func() { _ = pw.Close() })
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.url+run.HooksPath+"open", pr)
		if err != nil {
			t.Fatal(err)
		}
		senders.Go(func() {
			if resp, err := http.DefaultClient.Do(req); err == nil {
				_ = resp.Body.Close()
			}
		})
	}
	for deadline := time.Now().Add(patience); e.inFlight.Load() < places; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%d requests came in, want %d", e.inFlight.Load(), places)
		}
	}
	e.awaitStatus(http.StatusServiceUnavailable, "open", "one more")
	if code, _ := e.post("other", "meanwhile"); code != http.StatusOK {
		t.Errorf("a request for another webhook = %d, want 200", code)
	}
	cancel()
	senders.Wait()
	e.awaitStatus(http.StatusOK, "open", "after them")
}

func TestAWebhookWhosePluginOrSecretIsNotThereAnswersThatItIsUnavailable(t *testing.T) {
	t.Parallel()
	e := newWebhookEnv(t, 0, asServer)
	e.objectOf("up1x.dev/Secret", "hook", "{}")
	e.machine("gh", githubHook)
	e.machine("open", openHook)
	sign := []string{"X-Hub-Signature-256", github("", "push")}
	if msg := e.awaitReady("gh", run.ReasonWebhookRefused); !strings.Contains(msg, "no value") {
		t.Errorf("Ready of a webhook whose Secret has no value says %q", msg)
	}
	// Without the value nothing is verified, a signature with no key least of all.
	if code, _ := e.post("github", "push", sign...); code != http.StatusServiceUnavailable {
		t.Errorf("a request before the value = %d, want 503", code)
	}
	e.setSecret("key")
	if code, _ := e.post("github", "push", "X-Hub-Signature-256", github("key", "push")); code != http.StatusOK {
		t.Errorf("a request after the value = %d", code)
	}
	e.awaitReady("gh", "")

	e.awaitStatus(http.StatusOK, "open", "first")
	if code, _ := e.post("open", "fail"); code != http.StatusServiceUnavailable {
		t.Errorf("a plugin that fails = %d, want 503", code)
	}
	// What the object says counts from when it is applied, not from when the
	// source starts again.
	e.halt()
	e.resize("open", 3)
	if code, _ := e.post("open", "late"); code != http.StatusServiceUnavailable {
		t.Errorf("a request for an object that changed = %d, want 503", code)
	}
}

func TestAWebhookTheKernelDoesNotServeIsNotReady(t *testing.T) {
	t.Parallel()
	e := newWebhookEnv(t, 0, asServer)
	e.objectOf("up1x.dev/Secret", "hook", "{}")
	e.setSecret("key")
	e.objectOf("up1x.dev/Secret", "far", `{"source": {"ref": "vault/main"}}`)
	verify := `"verify": {"secret": {"secret": "hook", "key": "value"}, "header": "X-Sig", "encoding": "hex"}`
	for name, c := range map[string]struct{ spec, want string }{
		"neither":     {`{"webhook": {"path": "p"}}`, "either verify"},
		"both":        {`{"webhook": {"path": "p", "insecure": true, ` + verify + `}}`, "either verify"},
		"insecure-no": {`{"webhook": {"path": "p", "insecure": false}}`, "either verify"},
		"no-path":     {`{"webhook": {"insecure": true}}`, "the path"},
		"dots":        {`{"webhook": {"path": "a/../b", "insecure": true}}`, "the path"},
		"slash":       {`{"webhook": {"path": "/p", "insecure": true}}`, "the path"},
		"no-header":   {`{"webhook": {"path": "p", "verify": {"secret": {"secret": "hook", "key": "value"}, "encoding": "hex"}}}`, "the header"},
		"encoding":    {`{"webhook": {"path": "p", "verify": {"secret": {"secret": "hook", "key": "value"}, "header": "X-Sig", "encoding": "none"}}}`, "encoding"},
		"no-secret":   {`{"webhook": {"path": "p", "verify": {"header": "X-Sig", "encoding": "hex"}}}`, "names the Secret"},
		"far-secret":  {`{"webhook": {"path": "p-far", "verify": {"secret": {"secret": "far", "key": "value"}, "header": "X-Sig", "encoding": "hex"}}}`, "whose value the store keeps"},
		// The plugin asks for a Secret that the object does not refer to, in a
		// field that says so.
		"plain": {`{"webhook": {"path": "p", "verify": {"plain": {"secret": "hook", "key": "value"}, "header": "X-Sig", "encoding": "hex"}}}`, "holds a reference"},
	} {
		e.machine(name, c.spec)
		if msg := e.awaitReady(name, run.ReasonWebhookRefused); !strings.Contains(msg, c.want) {
			t.Errorf("Ready of %s says %q, want %q", name, msg, c.want)
		}
	}
	for _, path := range []string{"p", "p-far", "a/../b", "b"} {
		if code, _ := e.post(path, "x", "X-Sig", hex.EncodeToString(signed("", "x"))); code == http.StatusOK {
			t.Errorf("/hooks/%s takes a request", path)
		}
	}
	if got := e.taken(); len(got) > 0 {
		t.Errorf("the plugin got %q", got)
	}
}

func TestAPathStaysWithTheObjectThatHasIt(t *testing.T) {
	t.Parallel()
	e := newWebhookEnv(t, 0, asServer)
	first := e.machine("zoe", openHook)
	e.awaitStatus(http.StatusOK, "open", "1")
	// This one comes first in any order of names or UIDs.
	e.machine("abe", openHook)
	e.awaitReady("abe", run.ReasonWebhookPathTaken)
	if msg := e.awaitReady("abe", run.ReasonWebhookPathTaken); strings.Contains(msg, "zoe") {
		t.Errorf("the condition names the other object: %q", msg)
	}
	if code, _ := e.post("open", "2"); code != http.StatusOK {
		t.Errorf("a request = %d", code)
	}

	// Also once the kernel starts again, with a plugin that just crashed, so
	// that the first source may start after the second.
	inst, err := e.plugins.Get(t.Context(), "machines")
	if err != nil {
		t.Fatal(err)
	}
	e.halt()
	e.stop()
	inst.Kill("test")
	<-inst.Gone()
	e.restart()
	e.keep()
	e.awaitStatus(http.StatusOK, "open", "3")
	e.awaitReady("abe", run.ReasonWebhookPathTaken)
	e.clock.add(2 * time.Minute)
	e.awaitStatus(http.StatusOK, "open", "3 again")
	for _, r := range e.taken() {
		if !strings.HasPrefix(r, "zoe ") {
			t.Errorf("abe got the request %q", r)
		}
	}

	// It is free once the first is gone.
	e.remove(first.Object.Key())
	for deadline := time.Now().Add(patience); ; time.Sleep(5 * time.Millisecond) {
		// Each time, as a start may be under way that saw it taken.
		e.clock.add(2 * time.Minute)
		if code, _ := e.post("open", "5"); code == http.StatusOK {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("abe does not get the path that is free")
		}
	}
	e.awaitReady("abe", "")
	if got := e.taken(); !strings.HasPrefix(got[len(got)-1], "abe ") {
		t.Errorf("the last request went to %q, want abe", got[len(got)-1])
	}
}

// marking sets, or with "" removes, the mark of the Run that is asked to delete
// the object of key.
func (e *webhookEnv) marking(key object.Key, name string) {
	e.t.Helper()
	err := e.store.Tx(e.t.Context(), func(tx *store.Tx) error {
		rec, err := tx.Get(e.t.Context(), key)
		if err != nil {
			return err
		}
		if rec.Object.Status = maps.Clone(rec.Object.Status); rec.Object.Status == nil {
			rec.Object.Status = map[string]any{}
		}
		if rec.Object.Status[run.StatusDeletionRequested] = name; name == "" {
			delete(rec.Object.Status, run.StatusDeletionRequested)
		}
		_, err = tx.Update(e.t.Context(), rec, nil)
		return err
	})
	if err != nil {
		e.t.Fatal(err)
	}
}

func TestAPathStaysWithAnObjectWhoseDeletionIsNotDone(t *testing.T) {
	t.Parallel()
	e := newWebhookEnv(t, 0, asServer)
	holder := e.machine("zoe", openHook)
	zoe := holder.Object.Key()
	e.awaitStatus(http.StatusOK, "open", "1")
	e.machine("abe", openHook)
	e.awaitReady("abe", run.ReasonWebhookPathTaken)
	e.marking(zoe, "a-run")
	for range 4 {
		// Each time abe asks for the path again.
		e.clock.add(2 * time.Minute)
		e.awaitStatus(http.StatusServiceUnavailable, "open", "2")
		time.Sleep(20 * time.Millisecond)
	}
	e.awaitReady("abe", run.ReasonWebhookPathTaken)
	// The delete was denied.
	e.marking(zoe, "")
	e.awaitStatus(http.StatusOK, "open", "3")
	e.awaitReady("zoe", "")
	for _, r := range e.taken() {
		if !strings.HasPrefix(r, "zoe ") {
			t.Errorf("abe got the request %q", r)
		}
	}
}

func TestTheReadyOfThePluginComesBackAfterAnObjectDidNotRender(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		// mends says whether the Secret has its value before the object renders.
		mends bool
		// newer is a condition Ready that the plugin writes once it renders.
		newer string
		want  string
	}{
		"with the webhook":     {true, "", "Up"},
		"before the webhook":   {false, "", "Up"},
		"but not over a newer": {true, "Newer", "Newer"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newWebhookEnv(t, 0, asServer, func(o *execSetup) { o.config["sourceReady"] = true })
			e.objectOf("up1x.dev/Secret", "hook", "{}")
			gh := e.machine("gh", githubHook)
			e.awaitReady("gh", run.ReasonWebhookRefused)
			sourceNotes(t, e.log, 1)
			held := func() bool {
				rec, err := e.store.Get(t.Context(), gh.Object.Key())
				return err == nil && rec.HeldReady != nil
			}
			for deadline := time.Now().Add(patience); !held(); time.Sleep(5 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("the Ready of the plugin is not kept")
				}
			}
			// ready leaves the object as a rendering does that fails, or that
			// follows one that failed, with the condition Ready of reason.
			ready := func(fails bool, reason string) {
				t.Helper()
				err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
					rec, err := tx.Get(t.Context(), gh.Object.Key())
					if err != nil {
						return err
					}
					rec.Rendered = maps.Clone(rec.Rendered)
					if rec.Rendered["waiting"] = true; !fails {
						delete(rec.Rendered, "waiting")
					}
					rec.Object.Status = maps.Clone(rec.Object.Status)
					delete(rec.Object.Status, "conditions")
					if reason != "" {
						rec.Object.Status = object.SetCondition(rec.Object.Status, object.Condition{Type: render.ConditionReady, Status: object.ConditionTrue, Reason: reason}, time.Now())
					}
					_, err = tx.Update(t.Context(), rec, nil)
					return err
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			ready(true, render.ReasonRenderFailed)
			if tt.mends {
				e.setSecret("key")
			}
			ready(false, tt.newer)
			if !tt.mends {
				e.awaitReady("gh", run.ReasonWebhookRefused)
				e.setSecret("key")
			}
			e.awaitStatus(http.StatusOK, "github", "push", "X-Hub-Signature-256", github("key", "push"))
			e.awaitReady("gh", tt.want)
		})
	}
}

func TestAHolderKeepsItsPathWhateverTheOthersDoWhenTheKernelStartsAgain(t *testing.T) {
	t.Parallel()
	e := newWebhookEnv(t, 0, asServer)
	// Older than the holder: a source whose plugin breaks, and one that asks
	// for the path later.
	e.objectOf("clocks.example.com/Clock", "old", "{}")
	e.machine("abe", `{"webhook": {"path": "abe", "insecure": true}}`)
	e.awaitStatus(http.StatusOK, "abe", "1")
	e.machine("zoe", openHook)
	e.awaitStatus(http.StatusOK, "open", "1")
	e.change("abe", openHook)
	e.awaitReady("abe", run.ReasonWebhookPathTaken)

	e.halt()
	e.stop()
	e.build()
	e.routes.broken = "clocks"
	e.start()
	// The source does not run yet, so its sender has to try again.
	if code, _ := e.post("open", "early"); code != http.StatusServiceUnavailable {
		t.Errorf("a request before the source runs = %d, want 503", code)
	}
	for _, path := range []string{"abe", "nobody"} {
		if code, _ := e.post(path, "early"); code != http.StatusNotFound {
			t.Errorf("a request for %s, which nobody has, = %d, want 404", path, code)
		}
	}
	e.keep()
	for i := range 4 {
		e.awaitStatus(http.StatusOK, "open", fmt.Sprintf("again %d", i))
		e.clock.add(2 * time.Minute)
		time.Sleep(20 * time.Millisecond)
	}
	e.awaitReady("abe", run.ReasonWebhookPathTaken)
	e.awaitReady("zoe", "")
	for _, r := range e.taken() {
		if strings.HasPrefix(r, "abe ") && !strings.HasSuffix(r, " 1") {
			t.Errorf("abe got the request %q", r)
		}
	}
}

func TestARequestForAPathThatNobodyHasCountsAmongTheOthers(t *testing.T) {
	t.Parallel()
	e := newWebhookEnv(t, time.Second, asServer)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var senders sync.WaitGroup
	// As many as are taken in all, each sent again once it is refused, which the
	// answer to a request without its body only tells after that time.
	for i := range 64 {
		path := fmt.Sprintf("hook%d", i/16)
		if i%16 == 0 {
			e.machine(path, `{"webhook": {"path": "`+path+`", "insecure": true}}`)
			e.awaitStatus(http.StatusOK, path, "first")
		}
		senders.Go(func() {
			for ctx.Err() == nil {
				pr, pw := io.Pipe()
				stop := context.AfterFunc(ctx, func() { _ = pw.Close() })
				req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.url+run.HooksPath+path, pr)
				if err != nil {
					t.Error(err)
					return
				}
				if resp, err := http.DefaultClient.Do(req); err == nil {
					_ = resp.Body.Close()
				}
				stop()
				_ = pw.Close()
				time.Sleep(time.Millisecond)
			}
		})
	}
	// The store is not read for one more.
	e.awaitStatus(http.StatusServiceUnavailable, "nobody", "1")
	cancel()
	senders.Wait()
	e.awaitStatus(http.StatusNotFound, "nobody", "2")
}

func TestAPathIsFreeOnceItsObjectGivesAnother(t *testing.T) {
	t.Parallel()
	e := newWebhookEnv(t, 0, asServer)
	zoe := e.machine("zoe", openHook)
	e.awaitStatus(http.StatusOK, "open", "1")
	e.change("zoe", `{"webhook": {"path": "new", "insecure": true}}`)
	e.awaitStatus(http.StatusOK, "new", "2")
	e.awaitStatus(http.StatusNotFound, "open", "3")
	e.change("zoe", "{}")
	e.awaitStatus(http.StatusNotFound, "new", "4")
	e.change("zoe", openHook)
	e.awaitStatus(http.StatusOK, "open", "5")
	e.remove(zoe.Object.Key())
	e.awaitStatus(http.StatusNotFound, "open", "6")
}

func TestAForgedRequestKeepsNoWriterWaitingNorWaitsForOne(t *testing.T) {
	t.Parallel()
	e := newWebhookEnv(t, 0, asServer, func(o *execSetup) { o.serve = true })
	e.objectOf("up1x.dev/Secret", "hook", "{}")
	e.setSecret("key")
	rec := e.machine("gh", githubHook)
	if err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		return tx.SetGranted(t.Context(), rec.Object.Metadata.UID, map[string]map[string]bool{"": {"hook": true}})
	}); err != nil {
		t.Fatal(err)
	}
	e.awaitStatus(http.StatusOK, "github", "push", "X-Hub-Signature-256", github("key", "push"))
	e.halt()
	// The last look of the kernel may have come before the grant: this one has
	// the audit log say how it stands now.
	e.awaitStatus(http.StatusOK, "github", "push", "X-Hub-Signature-256", github("key", "push"))
	err := e.store.Tx(t.Context(), func(*store.Tx) error {
		answers := make(chan int, 1)
		go func() {
			code, _ := e.post("github", "push", "X-Hub-Signature-256", github("other", "push"))
			answers <- code
		}()
		select {
		case code := <-answers:
			if code != http.StatusUnauthorized {
				t.Errorf("a forged request = %d, want 401", code)
			}
		case <-time.After(5 * time.Second):
			t.Error("a forged request waits for a writer of the store")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestASourceSaysWhetherTheSecretOfItsWebhookCanBeRead(t *testing.T) {
	t.Parallel()
	e := newWebhookEnv(t, 0, asServer, func(o *execSetup) {
		o.serve = true
		o.config["sourceReady"] = true
	})
	secret := e.objectOf("up1x.dev/Secret", "hook", "{}")
	hook := secret.Object.Key()
	rec := e.machine("gh", githubHook)
	grant := func(ok bool) {
		t.Helper()
		if err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
			return tx.SetGranted(t.Context(), rec.Object.Metadata.UID, map[string]map[string]bool{"": {"hook": ok}})
		}); err != nil {
			t.Fatal(err)
		}
	}
	// No request comes in: the condition follows what is so.
	want := func(reason, says string) {
		t.Helper()
		deadline := time.Now().Add(patience)
		for {
			msg := e.awaitReady("gh", reason)
			if strings.Contains(msg, says) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("Ready = %q, want %q", msg, says)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	want(run.ReasonWebhookRefused, "nobody who may use Secret hook")
	sourceNotes(t, e.log, 1)
	grant(true)
	want(run.ReasonWebhookRefused, "no value")
	e.setSecret("key")
	// The plugin wrote Ready=True while the kernel had its own.
	want("Up", "")
	grant(false)
	want(run.ReasonWebhookRefused, "nobody who may use Secret hook")
	grant(true)
	want("Up", "")
	e.remove(hook)
	want(run.ReasonWebhookRefused, "not found")
	e.objectOf("up1x.dev/Secret", "hook", "{}")
	want(run.ReasonWebhookRefused, "no value")
	e.setSecret("key")
	want("Up", "")
}

func TestAWebhookOnAServerTakesTheSecretItsObjectWasGranted(t *testing.T) {
	t.Parallel()
	e := newWebhookEnv(t, 0, asServer, func(o *execSetup) { o.serve = true })
	e.objectOf("up1x.dev/Secret", "hook", "{}")
	e.setSecret("key")
	rec := e.machine("gh", githubHook)
	if msg := e.awaitReady("gh", run.ReasonWebhookRefused); !strings.Contains(msg, "nobody who may use Secret hook") {
		t.Errorf("Ready = %q, want the Secret not granted", msg)
	}
	grant := func(granted map[string]map[string]bool) {
		t.Helper()
		if err := e.store.Tx(t.Context(), func(tx *store.Tx) error { return tx.SetGranted(t.Context(), rec.Object.Metadata.UID, granted) }); err != nil {
			t.Fatal(err)
		}
	}
	sign := []string{"X-Hub-Signature-256", github("key", "push")}
	for name, c := range map[string]struct {
		granted map[string]map[string]bool
		want    int
	}{
		"another Secret": {map[string]map[string]bool{"": {"other": true}}, http.StatusServiceUnavailable},
		"refused":        {map[string]map[string]bool{"": {"hook": false}}, http.StatusServiceUnavailable},
		"granted":        {map[string]map[string]bool{"": {"hook": true}}, http.StatusOK},
	} {
		grant(c.granted)
		if code, _ := e.post("github", "push", sign...); code != c.want {
			t.Errorf("%s = %d, want %d", name, code, c.want)
		}
	}
	refused := 0
	for _, a := range e.keyReads() {
		if a.SecretResolve.Refused == run.ReasonSecretNotGranted {
			refused++
		}
	}
	if refused == 0 {
		t.Error("the audit log does not say that the Secret was not granted")
	}
}

func TestALocalKernelTakesNoWebhook(t *testing.T) {
	t.Parallel()
	e := newWebhookEnv(t, 0, nil)
	e.machine("open", openHook)
	sourceNotes(t, e.log, 1)
	e.halt()
	if code, _ := e.post("open", "x"); code != http.StatusNotFound {
		t.Errorf("a request = %d, want 404", code)
	}
}
