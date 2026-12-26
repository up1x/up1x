package run_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/store"
)

// secretFiles are a Widget that holds a reference to a Secret, refers to
// a Gadget, and has a slot Link, which a Gadget implements. A Gadget holds
// an identity, the password of a privilege, and a reference to another
// Gadget.
func secretFiles() map[string]string {
	pkg := func(name, kind string) string {
		return "package: { name: " + name + ", version: 1.0.0 }\n" +
			"plugin: { type: exec, entry: bin/plugin, protocol: \"1\", roles: { kinds: [" + kind + "], actions: true } }\n" +
			"definitions: [\"defs/*.yaml\"]\n"
	}
	return map[string]string{
		"up1x.yaml":                      "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/widgets, ./pkgs/gadgets]\n",
		"pkgs/widgets/up1x-package.yaml": pkg("widgets", "Widget"),
		"pkgs/widgets/bin/plugin":        "#!/bin/sh\n",
		"pkgs/widgets/defs/widget.yaml": `apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: widgets.widgets.example.com }
spec:
  group: widgets.example.com
  names: { kind: Widget, plural: widgets, singular: widget }
  owner: { plugin: widgets }
  versions:
    - name: v1
      served: true
      storage: true
      schema:
        spec:
          type: object
          properties:
            token: { type: object, x-up1x-ref: { kind: up1x.dev/Secret } }
            host: { type: string, x-up1x-ref: { kind: gadgets.example.com/Gadget } }
            link: { type: string, x-up1x-ref: { interface: gadgets.example.com/v1 } }
        status: { type: object }
  actions:
    - name: run
      inputs: { type: object }
      traits: { effect: read, reversibility: reversible, idempotent: true, privilege: user }
    - name: quiet
      inputs: { type: object }
      logs: ephemeral
      traits: { effect: read, reversibility: reversible, idempotent: true, privilege: user }
`,
		"pkgs/gadgets/up1x-package.yaml": pkg("gadgets", "Gadget"),
		"pkgs/gadgets/bin/plugin":        "#!/bin/sh\n",
		"pkgs/gadgets/defs/link.yaml": `apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: links.gadgets.example.com }
spec:
  abstract: true
  group: gadgets.example.com
  names: { kind: Link, plural: links }
  versions:
    - name: v1
      served: true
      storage: true
`,
		"pkgs/gadgets/defs/gadget.yaml": `apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: gadgets.gadgets.example.com }
spec:
  group: gadgets.example.com
  names: { kind: Gadget, plural: gadgets, singular: gadget }
  owner: { plugin: gadgets }
  implements:
    - interface: gadgets.example.com/v1
  versions:
    - name: v1
      served: true
      storage: true
      schema:
        spec:
          type: object
          properties:
            identity: { type: object, x-up1x-ref: { kind: up1x.dev/Secret } }
            become:
              type: object
              properties:
                password: { type: object, x-up1x-ref: { kind: up1x.dev/Secret }, x-up1x-privilege-secret: true }
            peer: { type: string, x-up1x-ref: { kind: gadgets.example.com/Gadget } }
        status: { type: object }
  actions:
    - name: run
      traits: { privilege: user }
`,
	}
}

// secretEnv runs Widgets whose plugin resolves Secrets.
type secretEnv struct {
	*invokeEnv
	values *secret.Values
	// dir is where the key file of the store is.
	dir string
}

func newSecretEnv(t *testing.T, permissions ...string) *secretEnv {
	t.Helper()
	return newSecretEnvWith(t, invokeOptions{permissions: permissions})
}

// newSecretEnvWith is newSecretEnv with o, whose files, actions and secrets it sets.
func newSecretEnvWith(t *testing.T, o invokeOptions) *secretEnv {
	t.Helper()
	var values *secret.Values
	dir := t.TempDir()
	o.files, o.actions = secretFiles(), []string{"run", "quiet"}
	o.secrets = func(s *store.Store) run.SecretValues {
		values = secret.New(secret.Options{Store: s, Dir: dir, Keyring: secret.NoKeyring{}})
		return values
	}
	e := newInvokeEnv(t, o)
	return &secretEnv{invokeEnv: e, values: values, dir: dir}
}

// secret stores the Secret name, with spec, and a value for each of vals,
// key then value.
func (e *secretEnv) secret(name string, spec map[string]any, vals ...string) {
	e.t.Helper()
	e.objectSpec("Secret", name, spec)
	for i := 0; i+1 < len(vals); i += 2 {
		err := e.values.Set(e.t.Context(), secret.SetRequest{
			Secret: object.Key{Name: name}, Key: vals[i], Value: secret.NewValue([]byte(vals[i+1])),
			Principal: principal.User("budi"), Surface: principal.CLI,
		})
		if err != nil {
			e.t.Fatal(err)
		}
	}
}

func ref(name, key string) map[string]any { return map[string]any{"secret": name, "key": key} }

// world stores the Secrets and objects of the tests: the Widget w refers
// to the Gadget web1, whose peer is web2, and to web3 through its slot.
func (e *secretEnv) world() store.Record {
	e.t.Helper()
	e.secret("api-token", map[string]any{}, "value", "tok-0123456789")
	e.secret("ssh-key", map[string]any{"keys": []any{"private"}}, "private", "ssh-private-key-material")
	e.secret("sudo", map[string]any{}, "value", "sudo-password-1")
	e.secret("peer-key", map[string]any{}, "value", "peer-key-material")
	e.secret("link-key", map[string]any{}, "value", "link-key-material")
	e.secret("stray", map[string]any{}, "value", "stray-value-xyz")
	e.objectSpec("Gadget", "web2", map[string]any{"identity": ref("peer-key", "value")})
	e.objectSpec("Gadget", "web1", map[string]any{
		"identity": ref("ssh-key", "private"),
		"become":   map[string]any{"password": ref("sudo", "value")},
		"peer":     "gadget/web2",
	})
	e.objectSpec("Gadget", "web3", map[string]any{"identity": ref("link-key", "value")})
	return e.objectSpec("Widget", "w", map[string]any{
		"token": ref("api-token", "value"),
		"host":  "gadget/web1",
		"link":  "gadget/web3",
	})
}

// resolve runs a Widget Run that resolves refs and outputs the first value.
func (e *secretEnv) resolve(target store.Record, refs ...map[string]any) run.Created {
	e.t.Helper()
	list := make([]any, len(refs))
	for i, r := range refs {
		list[i] = r
	}
	return e.invoke(e.start(target, "run", map[string]any{
		"do": "secret", "refs": list, "outputs": map[string]any{"got": "{v}"},
	}))
}

func wantRefused(t *testing.T, c run.Created, code jsonrpc.Code, reason string) {
	t.Helper()
	wantPhase(t, c, kinds.PhaseFailed, reason)
	if c.Status.Error.Code != int(code) {
		t.Errorf("error code = %d, want %d", c.Status.Error.Code, code)
	}
}

func TestAPluginWithoutThePermissionGetsNoSecret(t *testing.T) {
	t.Parallel()
	e := newSecretEnvWith(t, invokeOptions{mayNotResolve: true})
	wantRefused(t, e.resolve(e.world(), ref("api-token", "value")), jsonrpc.CodeDenied, run.ReasonMissingPermission)
}

func TestAPluginResolvesTheSecretsItsTargetRefersTo(t *testing.T) {
	t.Parallel()
	e := newSecretEnv(t)
	w := e.world()
	for _, tc := range []struct {
		name string
		ref  map[string]any
	}{
		{"held by the target", ref("api-token", "value")},
		{"held by the object a field of the target refers to", ref("ssh-key", "private")},
		{"held by the object in a slot of the target", ref("link-key", "value")},
	} {
		c := e.resolve(w, tc.ref)
		wantPhase(t, c, kinds.PhaseSucceeded, "")
		// The output is the value, masked.
		if got := c.Status.Outputs["got"]; got != secret.Marker {
			t.Errorf("%s: output = %v, want the value masked", tc.name, got)
		}
	}
}

func TestResolveRefusesReferencesTheTargetDoesNotHold(t *testing.T) {
	t.Parallel()
	e := newSecretEnv(t)
	w := e.world()
	// The Secret exists, but nothing the Run may reach refers to it.
	wantRefused(t, e.resolve(w, ref("stray", "value")), jsonrpc.CodeDenied, run.ReasonSecretNotReferenced)
	// The peer of the Gadget the target refers to is two hops away.
	wantRefused(t, e.resolve(w, ref("peer-key", "value")), jsonrpc.CodeDenied, run.ReasonSecretNotReferenced)
	// The right Secret with another key is another reference.
	wantRefused(t, e.resolve(w, ref("ssh-key", "value")), jsonrpc.CodeDenied, run.ReasonSecretNotReferenced)
}

func TestThePasswordOfAPrivilegeIsNeverResolvedYet(t *testing.T) {
	t.Parallel()
	e := newSecretEnv(t)
	w := e.world()
	wantRefused(t, e.resolve(w, ref("sudo", "value")), jsonrpc.CodeDenied, run.ReasonPrivilegeSecret)
}

func TestResolveFailsForAReferenceWithoutAValue(t *testing.T) {
	t.Parallel()
	e := newSecretEnv(t)
	// A key that was dropped from keys keeps its row in the store, but is
	// never given back.
	e.secret("bot", map[string]any{"keys": []any{"token", "chat"}}, "token", "bot-token-123", "chat", "chat-123456")
	err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		rec, err := tx.Get(t.Context(), object.Key{APIVersion: kinds.APIVersion, Kind: kinds.Secret, Namespace: object.DefaultNamespace, Name: "bot"})
		if err != nil {
			return err
		}
		rec.Object.Spec = map[string]any{"keys": []any{"token"}}
		rec.Effective = rec.Object.Spec
		_, err = tx.Update(t.Context(), rec, &store.Author{Principal: "user:budi", FieldManager: "test"})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	e.secret("empty", map[string]any{})
	e.secret("damaged", map[string]any{}, "value", "damaged-value-1")
	err = e.store.Tx(t.Context(), func(tx *store.Tx) error {
		rec, err := tx.Get(t.Context(), object.Key{APIVersion: kinds.APIVersion, Kind: kinds.Secret, Namespace: object.DefaultNamespace, Name: "damaged"})
		if err != nil {
			return err
		}
		return tx.SetSealedSecretValue(t.Context(), rec.Object.Metadata.UID, "value", []byte("not a sealed value"), false)
	})
	if err != nil {
		t.Fatal(err)
	}
	e.secret("vaulted", map[string]any{"source": map[string]any{"ref": "vaultsource/main"}})
	for _, tc := range []struct {
		target, name, key, reason string
		code                      jsonrpc.Code
	}{
		{"w-missing", "missing", "value", run.ReasonSecretNotFound, jsonrpc.CodeNotFound},
		{"w-empty", "empty", "value", run.ReasonSecretValueNotSet, jsonrpc.CodeNotFound},
		{"w-dropped", "bot", "chat", run.ReasonSecretKeyNotDeclared, jsonrpc.CodeNotFound},
		{"w-damaged", "damaged", "value", run.ReasonSecretValueUnreadable, jsonrpc.CodeInternalError},
		{"w-vaulted", "vaulted", "value", run.ReasonSecretSourceNotFound, jsonrpc.CodeNotFound},
	} {
		target := e.objectSpec("Widget", tc.target, map[string]any{"token": ref(tc.name, tc.key)})
		wantRefused(t, e.resolve(target, ref(tc.name, tc.key)), tc.code, tc.reason)
	}
}

func TestResolveRefusesTheTokenOfAnEndedRun(t *testing.T) {
	t.Parallel()
	e := newSecretEnv(t)
	w := e.world()
	wantPhase(t, e.resolve(w, ref("api-token", "value")), kinds.PhaseSucceeded, "")
	c := e.invoke(e.start(w, "run", map[string]any{"do": "stalesecret", "refs": []any{ref("api-token", "value")}}))
	wantRefused(t, c, jsonrpc.CodeDenied, "InvalidRunToken")
}

func TestEveryResolveIsAuditedWithItsChainWithoutTheValue(t *testing.T) {
	t.Parallel()
	e := newSecretEnv(t)
	w := e.world()
	ok := e.resolve(w, ref("ssh-key", "private"))
	refused := e.resolve(w, ref("stray", "value"))
	var buf bytes.Buffer
	if err := e.store.ExportAudit(t.Context(), &buf, store.AuditFilter{}); err != nil {
		t.Fatal(err)
	}
	log := buf.String()
	for _, v := range []string{"ssh-private-key-material", "stray-value-xyz"} {
		if strings.Contains(log, v) {
			t.Fatalf("the audit log holds the value %q:\n%s", v, log)
		}
	}
	want := map[string]string{
		ok.Record.Object.Metadata.Name: `"secretResolve":{"secret":"ssh-key","key":"private",` +
			`"via":{"apiVersion":"gadgets.example.com/v1","kind":"Gadget","name":"web1"},"viaField":"/host","field":"/identity"}`,
		refused.Record.Object.Metadata.Name: `"secretResolve":{"secret":"stray","key":"value","refused":"SecretNotReferenced"}`,
	}
	for runName, entry := range want {
		found := false
		for line := range strings.SplitSeq(log, "\n") {
			if strings.Contains(line, `"run":"`+runName+`"`) && strings.Contains(line, entry) {
				found = true
			}
		}
		if !found {
			t.Errorf("no audit entry of run %s with %s in:\n%s", runName, entry, log)
		}
	}
}

func TestSecretsAreMaskedInTheLogInTheirUsualForms(t *testing.T) {
	t.Parallel()
	e := newSecretEnv(t)
	w := e.world()
	const v = "tok-0123456789"
	// The base64 of the secret does not show within that of user:secret,
	// so only registering it masks it.
	derived := base64.StdEncoding.EncodeToString([]byte("user:" + v))
	c := e.invoke(e.start(w, "run", map[string]any{
		"do": "secret", "refs": []any{ref("api-token", "value")},
		"mask":  []any{"{auth}"},
		"lines": []any{"plain {v} here", "b64 {b64raw}", "url {urlraw}", "pct {pct}", "json {json}", "auth Basic {auth}"},
	}))
	wantPhase(t, c, kinds.PhaseSucceeded, "")
	entries, _, err := e.store.ReadLog(t.Context(), c.Record.Object.Metadata.UID, 0, 100, 0)
	if err != nil {
		t.Fatal(err)
	}
	var log strings.Builder
	for _, en := range entries {
		log.Write(en.Data)
	}
	for _, form := range []string{
		v, base64.RawStdEncoding.EncodeToString([]byte(v)), base64.RawURLEncoding.EncodeToString([]byte(v)), url.QueryEscape(v), derived,
	} {
		if strings.Contains(log.String(), form) {
			t.Errorf("the log holds %q:\n%s", form, log.String())
		}
	}
	if !strings.Contains(log.String(), "plain *** here\n") || !strings.Contains(log.String(), "b64 ***\n") ||
		!strings.Contains(log.String(), "auth Basic ***\n") {
		t.Errorf("log = %q", log.String())
	}
}

func TestMaskingCoversTheNamesAndListsOfOutputs(t *testing.T) {
	t.Parallel()
	e := newSecretEnv(t)
	w := e.world()
	c := e.invoke(e.start(w, "run", map[string]any{
		"do": "secret", "refs": []any{ref("api-token", "value")},
		"outputs": map[string]any{"{v}": "value {v}", "list": []any{"{v}"}},
	}))
	wantPhase(t, c, kinds.PhaseSucceeded, "")
	if got := c.Status.Outputs[secret.Marker]; got != "value ***" {
		t.Errorf("outputs = %v, want the name and the value masked", c.Status.Outputs)
	}
	if l, _ := c.Status.Outputs["list"].([]any); len(l) != 1 || l[0] != secret.Marker {
		t.Errorf("outputs.list = %v", c.Status.Outputs["list"])
	}
}

func TestAShortSecretIsMaskedOnlyAsAWholeString(t *testing.T) {
	t.Parallel()
	e := newSecretEnv(t)
	e.secret("pin", map[string]any{}, "value", "pass")
	w := e.objectSpec("Widget", "w", map[string]any{"token": ref("pin", "value")})
	c := e.invoke(e.start(w, "run", map[string]any{
		"do": "secret", "refs": []any{ref("pin", "value")},
		"lines":   []any{"compass and password", "{v}"},
		"outputs": map[string]any{"word": "compass", "whole": "{v}"},
	}))
	wantPhase(t, c, kinds.PhaseSucceeded, "")
	entries, _, err := e.store.ReadLog(t.Context(), c.Record.Object.Metadata.UID, 0, 100, 0)
	if err != nil {
		t.Fatal(err)
	}
	var log strings.Builder
	for _, en := range entries {
		log.Write(en.Data)
	}
	if log.String() != "compass and password\n***\n" {
		t.Errorf("log = %q", log.String())
	}
	if c.Status.Outputs["word"] != "compass" || c.Status.Outputs["whole"] != secret.Marker {
		t.Errorf("outputs = %v", c.Status.Outputs)
	}
}

func TestEveryWayOutOfARunIsMasked(t *testing.T) {
	t.Parallel()
	e := newSecretEnv(t)
	w := e.world()
	const v = "tok-0123456789"
	// An ephemeral Run: its log and progress go to followers.
	c := e.invoke(e.start(w, "quiet", map[string]any{
		"do": "secret", "refs": []any{ref("api-token", "value")},
		"lines": []any{"log {v}"}, "progress": "at {v}",
		"status":  map[string]any{"outputs": map[string]any{"said": "{v}"}},
		"outputs": map[string]any{"text": "out {v}", "n": map[string]any{"deep": "{v}"}},
	}))
	wantPhase(t, c, kinds.PhaseSucceeded, "")
	e.mu.Lock()
	followed := strings.Join(e.followed, "|")
	e.mu.Unlock()
	if strings.Contains(followed, v) || !strings.Contains(followed, "stdout: log ***\n") ||
		!strings.Contains(followed, "progress: at ***") || !strings.Contains(followed, "outputs: text: out ***") {
		t.Errorf("followed = %q", followed)
	}
	if deep, _ := c.Status.Outputs["n"].(map[string]any); deep["deep"] != secret.Marker {
		t.Errorf("outputs = %v", c.Status.Outputs)
	}
	st := e.record(w.Object.Key()).Object.Status
	if out, _ := st["outputs"].(map[string]any); out["said"] != secret.Marker {
		t.Errorf("status = %v", st)
	}
	// An error: its message and details.
	failed := e.invoke(e.start(w, "run", map[string]any{
		"do": "secret", "refs": []any{ref("api-token", "value")}, "fail": "could not log in with {v}",
	}))
	wantPhase(t, failed, kinds.PhaseFailed, "FailedOnPurpose")
	if failed.Status.Error.Message != "could not log in with ***" {
		t.Errorf("error message = %q", failed.Status.Error.Message)
	}
	if d, _ := failed.Status.Error.Details.(map[string]any); d["said"] != "could not log in with ***" {
		t.Errorf("error details = %v", failed.Status.Error.Details)
	}
}

// logOf returns the stored log of the Run c, its streams together.
func (e *secretEnv) logOf(c run.Created) string {
	e.t.Helper()
	entries, _, err := e.store.ReadLog(e.t.Context(), c.Record.Object.Metadata.UID, 0, 1000, 0)
	if err != nil {
		e.t.Fatal(err)
	}
	var log strings.Builder
	for _, en := range entries {
		log.Write(en.Data)
	}
	return log.String()
}

// A plugin may send a secret in pieces: a key of many lines over several
// run/log calls, a token cut in two without a line end, or a secret where
// a line grows too long to be held back whole.
func TestASecretSentInPiecesIsMaskedInTheLog(t *testing.T) {
	t.Parallel()
	e := newSecretEnv(t)
	const pem = "-----BEGIN KEY-----\nMIIEvQIBADANBgkqhkiG9w0BAQEFAASC\n-----END KEY-----"
	const token = "tok-0123456789"
	e.secret("pem", map[string]any{}, "value", pem)
	e.secret("api-token", map[string]any{}, "value", token)
	const phrase = "pâsswörd-€-𝄞"
	e.secret("phrase", map[string]any{}, "value", phrase)
	long := strings.Repeat("x", 64<<10+10)
	for _, tc := range []struct {
		name   string
		secret string
		chunks []any
		want   string
	}{
		{"a key of many lines", "pem", []any{"key: " + pem[:25], pem[25:40], pem[40:] + "\n", "done\n"}, "key: ***\ndone\n"},
		{"a token without a line end", "api-token", []any{"token=" + token[:6], token[6:] + " done"}, "token=*** done"},
		{"a phrase cut within its characters", "phrase", []any{"é " + phrase + " ü\n"}, "é *** ü\n"},
		{"a token where a long line is cut", "api-token", []any{long + token[:5], token[5:] + "\n"}, long + "***\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := e.objectSpec("Widget", "w-"+tc.secret+"-"+strings.ReplaceAll(tc.name, " ", "-"), map[string]any{"token": ref(tc.secret, "value")})
			c := e.invoke(e.start(w, "run", map[string]any{
				"do": "secret", "refs": []any{ref(tc.secret, "value")}, "chunks": tc.chunks, "bytewise": tc.secret == "phrase",
			}))
			wantPhase(t, c, kinds.PhaseSucceeded, "")
			if got := e.logOf(c); got != tc.want {
				if len(got) > 200 {
					got = got[len(got)-200:]
				}
				t.Errorf("log ends %q, want %q", got, tc.want[max(len(tc.want)-200, 0):])
			}
		})
	}
}

// What the plugin writes into the error of a dry run, and the plan itself,
// are masked before an approval shows them.
func TestThePlanOfADryRunAndItsErrorAreMasked(t *testing.T) {
	t.Parallel()
	e := newSecretEnv(t)
	w := e.world()
	plan, err := e.invoker.Plan(t.Context(), e.start(w, "run", map[string]any{
		"do": "secret", "refs": []any{ref("api-token", "value")},
		"plan": map[string]any{"changes": []any{map[string]any{"target": "widget/w", "op": "update", "summary": "log in with {v}"}}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	if changes, _ := plan.Doc["changes"].([]any); len(changes) != 1 || changes[0].(map[string]any)["summary"] != "log in with ***" {
		t.Errorf("plan = %v", plan.Doc)
	}
	w2 := e.objectSpec("Widget", "w2", map[string]any{"token": ref("api-token", "value")})
	_, err = e.invoker.Plan(t.Context(), e.start(w2, "run", map[string]any{
		"do": "secret", "refs": []any{ref("api-token", "value")}, "fail": "no {v} here",
	}))
	rpcErr, ok := errors.AsType[*jsonrpc.Error](err)
	if !ok || rpcErr.Message != "no *** here" || rpcErr.Data == nil || rpcErr.Data.Details.(map[string]any)["said"] != "no *** here" {
		t.Errorf("Plan = %v, want the error masked", err)
	}
}

// The mask of a Run goes once the Run has ended, however it ended.
func TestTheMaskOfARunGoesOnceItEnds(t *testing.T) {
	t.Parallel()
	e := newSecretEnv(t)
	w := e.world()
	start := func() string {
		name := e.start(w, "run", map[string]any{"do": "crash", "untilAttempt": json.Number("2")})
		// The first attempt crashes; the Run waits for its second.
		wantPhase(t, e.invoke(name), kinds.PhaseRunning, "")
		if !e.invoker.HasMask(name) {
			t.Fatal("a Run that runs again has lost its mask")
		}
		return name
	}
	cancelled := start()
	if err := e.invoker.Stop(t.Context(), cancelled, func(tx *store.Tx, _ bool) error {
		c, err := run.Get(t.Context(), tx, cancelled)
		if err != nil {
			return err
		}
		if err := c.Advance(run.Cancel, "", "cancelled", time.Now()); err != nil {
			return err
		}
		return c.Save(t.Context(), tx)
	}); err != nil {
		t.Fatal(err)
	}
	if e.invoker.HasMask(cancelled) {
		t.Error("a Run cancelled while idle kept its mask")
	}
	// A Run that ends some other way loses its mask at the next sweep.
	other := start()
	err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		c, err := run.Get(t.Context(), tx, other)
		if err != nil {
			return err
		}
		if err := c.Advance(run.Cancel, "", "cancelled", time.Now()); err != nil {
			return err
		}
		return c.Save(t.Context(), tx)
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.invoker.SweepMaskers(t.Context()); err != nil {
		t.Fatal(err)
	}
	if e.invoker.HasMask(other) {
		t.Error("the sweep kept the mask of an ended Run")
	}
}

func TestResolveFailsWhenTheKeyOfTheStoreCannotBeRead(t *testing.T) {
	t.Parallel()
	e := newSecretEnv(t)
	e.objectSpec("Secret", "api-token", map[string]any{})
	// Another opener writes the value, so the one of the kernel has not
	// read the key yet when the key file goes.
	writer := secret.New(secret.Options{Store: e.store, Dir: e.dir, Keyring: secret.NoKeyring{}})
	err := writer.Set(t.Context(), secret.SetRequest{
		Secret: object.Key{Name: "api-token"}, Value: secret.NewValue([]byte("tok-0123456789")),
		Principal: principal.User("budi"), Surface: principal.CLI,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(e.dir, "key")); err != nil {
		t.Fatal(err)
	}
	w := e.objectSpec("Widget", "w", map[string]any{"token": ref("api-token", "value")})
	wantRefused(t, e.resolve(w, ref("api-token", "value")), jsonrpc.CodeInternalError, run.ReasonSecretKeyUnavailable)
}

func TestAPluginReadsTheObjectsItsTargetRefersTo(t *testing.T) {
	t.Parallel()
	e := newSecretEnv(t)
	w := e.world()
	get := func(kind, name string) run.Created {
		return e.invoke(e.start(w, "run", map[string]any{"do": "get", "object": map[string]any{
			"apiVersion": "gadgets.example.com/v1", "kind": kind, "name": name,
		}}))
	}
	for _, name := range []string{"web1", "web3"} {
		c := get("Gadget", name)
		wantPhase(t, c, kinds.PhaseSucceeded, "")
		if c.Status.Outputs["name"] != name || c.Status.Outputs["spec"] == nil {
			t.Errorf("object/get of gadget/%s = %v", name, c.Status.Outputs)
		}
	}
	// The peer of web1 is two hops away.
	wantRefused(t, get("Gadget", "web2"), jsonrpc.CodeDenied, run.ReasonObjectNotReferenced)
	c := e.invoke(e.start(w, "run", map[string]any{"do": "get", "object": map[string]any{
		"apiVersion": "widgets.example.com/v1", "kind": "Widget", "name": "w",
	}}))
	wantPhase(t, c, kinds.PhaseSucceeded, "")
}

// secretCalls returns what the audit log records of the calls of
// secret/resolve by the Run named name.
func (e *invokeEnv) secretCalls(name string) []store.AuditSecretResolve {
	e.t.Helper()
	var b strings.Builder
	if err := e.store.ExportAudit(e.t.Context(), &b, store.AuditFilter{Run: name}); err != nil {
		e.t.Fatal(err)
	}
	var out []store.AuditSecretResolve
	for line := range strings.Lines(b.String()) {
		var entry store.AuditEntry
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			e.t.Fatal(err)
		}
		if entry.SecretResolve != nil {
			out = append(out, *entry.SecretResolve)
		}
	}
	return out
}

func TestTheAuditLogNeverHoldsAValueThatAPluginGaveAsAName(t *testing.T) {
	t.Parallel()
	e := newSecretEnv(t)
	w := e.world()
	granted := store.AuditSecretResolve{Secret: "api-token", Key: "value", Field: "/token"}
	for _, tc := range []struct {
		name string
		ref  map[string]any
		want store.AuditSecretResolve
	}{
		{"as the name", ref("{v}", "value"), store.AuditSecretResolve{Secret: secret.Marker, Key: "value", Refused: run.ReasonSecretNotReferenced}},
		{"as the key", ref("api-token", "{v}"), store.AuditSecretResolve{Secret: "api-token", Key: secret.Marker, Refused: run.ReasonSecretNotReferenced}},
		{"in what is no name", ref("not a name: {v}", "value"), store.AuditSecretResolve{Refused: "InvalidParams"}},
		{"nowhere", ref("stray", "value"), store.AuditSecretResolve{Secret: "stray", Key: "value", Refused: run.ReasonSecretNotReferenced}},
	} {
		c := e.resolve(w, ref("api-token", "value"), tc.ref)
		wantPhase(t, c, kinds.PhaseFailed, tc.want.Refused)
		if diff := cmp.Diff([]store.AuditSecretResolve{granted, tc.want}, e.secretCalls(c.Record.Object.Metadata.Name)); diff != "" {
			t.Errorf("%s: calls in the audit log (-want +got):\n%s", tc.name, diff)
		}
	}
	var log bytes.Buffer
	if err := e.store.ExportAudit(t.Context(), &log, store.AuditFilter{}); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(log.Bytes(), []byte("tok-0123456789")) {
		t.Error("the audit log holds the value")
	}
}

func TestAKeyLongerThanAnySecretDeclaresIsRefused(t *testing.T) {
	t.Parallel()
	e := newSecretEnv(t)
	longest := strings.Repeat("k", 253)
	e.secret("wide", map[string]any{"keys": []any{longest}}, longest, "value-of-the-longest-key")
	w := e.objectSpec("Widget", "wide", map[string]any{"token": ref("wide", longest)})
	c := e.resolve(w, ref("wide", longest))
	wantPhase(t, c, kinds.PhaseSucceeded, "")
	want := []store.AuditSecretResolve{{Secret: "wide", Key: longest, Field: "/token"}}
	if diff := cmp.Diff(want, e.secretCalls(c.Record.Object.Metadata.Name)); diff != "" {
		t.Errorf("calls in the audit log (-want +got):\n%s", diff)
	}
	wantRefused(t, e.resolve(w, ref("wide", longest+"k")), jsonrpc.CodeInvalidParams, "InvalidParams")
}

func TestALongErrorOfAPluginIsCutInTheRunAndWholeInItsLog(t *testing.T) {
	t.Parallel()
	e := newSecretEnv(t)
	w := e.world()
	const value, kib64 = "tok-0123456789", 64 << 10
	fail := func(msg string, details any) run.Created {
		return e.invoke(e.start(w, "run", map[string]any{
			"do": "secret", "refs": []any{ref("api-token", "value")}, "fail": msg, "details": details,
		}))
	}

	c := fail("it failed", map[string]any{"all": "{long}"})
	if got := c.Status.Error; got.Message != "it failed" || got.Details != nil {
		t.Errorf("error = %q, details %t; want the long details left out", got.Message, got.Details != nil)
	}
	c = fail("it failed: {long}", nil)
	wantPhase(t, c, kinds.PhaseFailed, "FailedOnPurpose")
	if got := c.Status.Error; !strings.HasPrefix(got.Message, "it failed: aaa") || len(got.Message) > kib64+100 || !strings.HasSuffix(got.Message, "more bytes left out)") {
		t.Errorf("error = %.40q of %d bytes, want it cut at 64 KiB", got.Message, len(got.Message))
	}
	if log := e.logOf(c); !strings.HasSuffix(log, "it failed: "+strings.Repeat("a", 15<<20)+"\n") {
		t.Errorf("the log holds %d bytes, want the whole message", len(log))
	}

	// The secret is masked before the message is cut within it.
	c = fail(strings.Repeat("é", kib64/2-3)+"{v} and more", map[string]any{"few": "bytes"})
	if got := c.Status.Error; strings.Contains(got.Message, value[:3]) || !utf8.ValidString(got.Message) || got.Details == nil {
		t.Errorf("error ends in %q, details %v; want the secret masked and the details kept", got.Message[kib64-20:], got.Details)
	}

	c = fail("short", map[string]any{"few": "bytes"})
	if got := c.Status.Error; got.Message != "short" || strings.Contains(e.logOf(c), "short") {
		t.Errorf("error = %q, log %q; want a short message as it is, not in the log", got.Message, e.logOf(c))
	}
}
