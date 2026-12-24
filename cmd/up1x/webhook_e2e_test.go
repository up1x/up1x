package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/object"
)

// webhookEntry is a workspace whose Triggers run a Command for each request to
// its webhooks. A developer may apply Sources of type webhook alone.
const webhookEntry = `up1x: 1
project: { name: hooks }
packages: [../../plugins/exec, ../../plugins/events]
policies:
  - { name: hooks-run-freely, kind: Command, action: run, allow: true }
commands:
  pushed:
    argv: [sh, -c, 'echo "$UP1X_INPUT_WHAT"']
    inputs: { type: object, properties: { what: { type: string } } }
sources:
  github: { type: webhook, path: github, verify: { secret: { secret: hook, key: value }, header: X-Hub-Signature-256, prefix: sha256= } }
  shopify: { type: webhook, path: shop/orders, verify: { secret: { secret: hook, key: value }, header: X-Shopify-Hmac-Sha256, encoding: base64 }, idHeader: X-Shopify-Webhook-Id }
triggers:
  on-push:
    source: source/github
    when: event.data.json.ref == 'refs/heads/main'
    run: [{ target: command/pushed, action: run, with: { what: "push ${event.data.json.id}" } }]
  on-order:
    source: source/shopify
    run: [{ target: command/pushed, action: run, with: { what: "order ${event.data.json.name}" } }]
---
apiVersion: up1x.dev/v1alpha1
kind: Secret
metadata: { name: hook }
spec: {}
---
apiVersion: exec.up1x.dev/v1alpha1
kind: Host
metadata: { name: local }
spec: {}
---
apiVersion: up1x.dev/v1alpha1
kind: Role
metadata: { name: hooks }
spec:
  rules:
    - { kinds: [events.up1x.dev/Source], verbs: [get, apply], when: "object.spec.type == 'webhook'" }
---
apiVersion: up1x.dev/v1alpha1
kind: RoleBinding
metadata: { name: hooks }
spec: { role: hooks, subjects: ["user:dewi"] }
`

func TestSignedWebhooksRunTheActionsOfTheirTriggersOnce(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", webhookEntry)
	// A command makes the store, where serve looks for the address.
	w.must("trust")
	address := w.serve()
	w.must("trust")
	w.must("apply")
	const key = "a key of the sender"
	if r := w.up1xWithStdin(nil, key, "secret", "set", "hook"); r.code != 0 {
		t.Fatalf("secret set = %d %q", r.code, r.stderr)
	}
	post := func(path, body string, headers ...string) int {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+address+"/hooks/"+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < len(headers); i += 2 {
			req.Header.Set(headers[i], headers[i+1])
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		text, err := io.ReadAll(resp.Body)
		if err != nil || string(text) != http.StatusText(resp.StatusCode)+"\n" {
			t.Errorf("answer = %q (%v), want the status alone", text, err)
		}
		return resp.StatusCode
	}
	sum := func(body string) []byte {
		mac := hmac.New(sha256.New, []byte(key))
		mac.Write([]byte(body))
		return mac.Sum(nil)
	}
	github := func(body string) []string {
		return []string{"X-Hub-Signature-256", "sha256=" + hex.EncodeToString(sum(body)), "X-GitHub-Event", "push"}
	}
	shopify := func(body, id string) []string {
		return []string{"X-Shopify-Hmac-Sha256", base64.StdEncoding.EncodeToString(sum(body)), "X-Shopify-Webhook-Id", id}
	}

	push, order := `{"ref": "refs/heads/main", "id": 820982911946154508}`, `{"name": "#1001"}`
	runs := func() []string {
		var out []string
		for _, r := range w.triggerRuns("pushed") {
			in, _ := r["spec"].(map[string]any)["inputs"].(map[string]any)
			what, _ := in["what"].(string)
			out = append(out, what)
		}
		slices.Sort(out)
		return out
	}
	// A Trigger reads the events from when it runs on, so the first ones may
	// come too early for it.
	for i := 0; ; i++ {
		early := fmt.Sprintf(`{"ref": "refs/heads/main", "id": %d, "name": "early"}`, i)
		a, b := post("github", early, github(early)...), post("shop/orders", early, shopify(early, "early-"+strconv.Itoa(i))...)
		made := runs()
		if slices.Contains(made, "order early") && slices.ContainsFunc(made, func(r string) bool { return strings.HasPrefix(r, "push ") }) {
			break
		}
		if i == 300 {
			t.Fatalf("signed requests give %d and %d, and the Runs %q", a, b, made)
		}
		time.Sleep(200 * time.Millisecond)
	}
	for body, headers := range map[string][]string{push: github(push), order: shopify(order, "w-1")} {
		path := map[string]string{push: "github", order: "shop/orders"}[body]
		if code := post(path, body, headers...); code != http.StatusOK {
			t.Fatalf("a signed request for %s = %d, want 200", path, code)
		}
	}
	// Sent again, forged, changed, and one that no Trigger is for.
	for range 2 {
		if code := post("github", push, github(push)...); code != http.StatusOK {
			t.Errorf("the push again = %d, want 200", code)
		}
		if code := post("shop/orders", order, shopify(order, "w-1")...); code != http.StatusOK {
			t.Errorf("the order again = %d, want 200", code)
		}
	}
	forged := strings.Replace(push, "main", "evil", 1)
	for name, headers := range map[string][]string{"no signature": nil, "that of another body": github(push), "that of the other sender": shopify(push, "w-2")} {
		if code := post("github", forged, headers...); code != http.StatusUnauthorized {
			t.Errorf("a push with %s = %d, want 401", name, code)
		}
	}
	branch := `{"ref": "refs/heads/draft"}`
	if code := post("github", branch, github(branch)...); code != http.StatusOK {
		t.Errorf("a push to another branch = %d, want 200", code)
	}
	// The same order under another id is another one, and ends what came before.
	if code := post("shop/orders", order, shopify(order, "w-3")...); code != http.StatusOK {
		t.Errorf("another order = %d, want 200", code)
	}

	inputs := func() []string {
		return slices.DeleteFunc(runs(), func(r string) bool { return r == "order early" || (strings.HasPrefix(r, "push ") && len(r) < 10) })
	}
	want := []string{"order #1001", "order #1001", "push 820982911946154508"}
	if !eventually(func() bool { return len(inputs()) >= len(want) }) || !slices.Equal(inputs(), want) {
		t.Errorf("Runs = %q, want %q", inputs(), want)
	}
	if audit := w.must("audit", "export").stdout; strings.Contains(audit, key) || !strings.Contains(audit, `"secretResolve":{"field":"/verify/secret","key":"value","secret":"hook"}`) {
		t.Error("the audit log holds the key, or does not say that it was read")
	}
}

func TestAServerThatIsStoppedEndsWithItsLastRunThoughWebhooksKeepComing(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	gate := filepath.Join(t.TempDir(), "gate")
	w.write("up1x.yaml", "up1x: 1\nproject: { name: hooks }\npackages: [../../plugins/exec, ../../plugins/events]\n"+
		"policies: [{ name: hooks-run-freely, kind: Command, action: run, allow: true }]\n"+
		"commands:\n  slow: { argv: [sh, -c, 'touch "+gate+".started; while [ ! -e "+gate+" ]; do sleep 0.1; done'] }\n  pushed: { argv: [sleep, \"1\"] }\n"+
		"sources:\n  any: { type: webhook, path: any, insecure: true }\n"+
		"triggers:\n  on-any: { source: source/any, run: [{ target: command/pushed, action: run }] }\n"+
		"---\napiVersion: exec.up1x.dev/v1alpha1\nkind: Host\nmetadata: { name: local }\nspec: {}\n")
	// A command makes the store, where serve looks for the address.
	w.must("trust")
	address, stop := w.server()
	w.must("trust")
	w.must("apply")

	// Each delivery is a Run of a second, and ten come each second.
	var last atomic.Int32
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		for i := 0; ctx.Err() == nil; i++ {
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+address+"/hooks/any", strings.NewReader(strconv.Itoa(i)))
			if err != nil {
				return
			}
			code := 0
			if resp, err := http.DefaultClient.Do(req); err == nil {
				code = resp.StatusCode
				_ = resp.Body.Close()
			}
			last.Store(int32(code))
			time.Sleep(100 * time.Millisecond)
		}
	}()
	if !eventually(func() bool { return len(w.triggerRuns("pushed")) > 0 }) {
		t.Fatal("no delivery makes a Run")
	}
	loc, err := w.location()
	if err != nil {
		t.Fatal(err)
	}
	c, err := daemon.Dial(t.Context(), loc)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if err := c.Call(t.Context(), api.MethodHello, api.HelloParams{Surface: "cli"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := c.Call(t.Context(), api.MethodRun, api.RunParams{Target: api.Ref{APIVersion: "exec.up1x.dev/v1alpha1", Kind: "Command", Name: "slow"}, Action: "run"}, nil); err != nil {
		t.Fatal(err)
	}
	if !eventually(func() bool { _, err := os.Stat(gate + ".started"); return err == nil }) {
		t.Fatal("the slow Run does not start")
	}

	ended := stop()
	if !eventually(func() bool { return last.Load() == http.StatusServiceUnavailable }) {
		t.Errorf("a delivery while the server stops = %d, want 503", last.Load())
	}
	select {
	case <-ended:
		t.Error("the server ended with a Run Running")
	case <-time.After(2 * time.Second):
	}
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ended:
	case <-time.After(time.Minute):
		t.Fatal("the server goes on after its last Run ended")
	}

	// The next server goes on with what the deliveries asked for before, and no Run
	// was cut off: that would now be another attempt, or a question.
	w.serve()
	runs := func(phase string) int {
		n := 0
		for _, r := range w.triggerRuns("pushed") {
			if st, _ := r["status"].(map[string]any); st["attempt"] != 1.0 || st["phase"] == "AwaitingInput" {
				t.Errorf("run %s is %v at attempt %v", runNameOf(r), st["phase"], st["attempt"])
			}
			if phaseOf(r) == phase {
				n++
			}
		}
		return n
	}
	if left := runs("Pending"); !eventually(func() bool { return runs("Pending") < max(left, 1) }) {
		t.Errorf("%d Runs are still Pending, want them to go on", left)
	}
	if slow := w.triggerRuns("slow"); len(slow) != 1 || phaseOf(slow[0]) != "Succeeded" {
		t.Errorf("the slow Run is %v, want Succeeded", slow)
	}
}

func TestARoleThatGrantsWebhooksAloneGrantsNoSourceThatReadsTheServer(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", webhookEntry)
	// A command makes the store, where serve looks for the address.
	w.must("trust")
	address := w.serve()
	w.must("trust")
	w.must("apply")
	token := strings.TrimSpace(w.must("serve", "token", "create", "user:dewi").stdout)
	dewi, err := daemon.ConnectRemote(t.Context(), daemon.RemoteOptions{URL: "http://" + address, Token: token})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dewi.Close() }()
	if err := dewi.Call(t.Context(), api.MethodHello, api.HelloParams{Surface: "cli"}, nil); err != nil {
		t.Fatal(err)
	}
	send := func(name, spec string) string {
		t.Helper()
		o := object.Object{APIVersion: "events.up1x.dev/v1alpha1", Kind: "Source", Metadata: object.Meta{Name: name}}
		if err := json.Unmarshal([]byte(spec), &o.Spec); err != nil {
			t.Fatal(err)
		}
		err := dewi.Call(t.Context(), api.MethodApply, api.ApplyParams{Objects: []object.Object{o}}, &apply.Result{})
		if err == nil {
			return ""
		}
		if je, ok := errors.AsType[*jsonrpc.Error](err); ok {
			return je.Reason()
		}
		return err.Error()
	}
	if got := send("mine", `{"type": "webhook", "path": "mine", "insecure": true}`); got != "" {
		t.Fatalf("apply of a webhook = %s", got)
	}
	for name, c := range map[string]struct{ source, spec string }{
		"a file":                       {"other", `{"type": "file", "path": "/etc/passwd"}`},
		"a poll":                       {"other", `{"type": "poll", "url": "http://169.254.169.254/latest"}`},
		"a webhook turned into a file": {"mine", `{"type": "file", "path": "/etc/passwd", "insecure": null}`},
	} {
		if got := send(c.source, c.spec); got != "Forbidden" {
			t.Errorf("apply of %s = %q, want Forbidden", name, got)
		}
	}
	if spec, _ := w.object("source/mine")["spec"].(map[string]any); spec["type"] != "webhook" {
		t.Errorf("the Source is %v, want it as it was", spec)
	}
}
