package run_test

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/policy"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/store"

	_ "modernc.org/sqlite"
)

// sensitiveFiles are a Widget whose actions take and give sensitive
// values, and ask for Inputs.
func sensitiveFiles() map[string]string {
	return map[string]string{
		"up1x.yaml":                      "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/widgets]\n",
		"pkgs/widgets/up1x-package.yaml": "package: { name: widgets, version: 1.0.0 }\nplugin: { type: exec, entry: bin/plugin, protocol: \"1\", roles: { kinds: [Widget], actions: true } }\ndefinitions: [\"defs/*.yaml\"]\n",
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
            key: { type: object, x-up1x-ref: { kind: up1x.dev/Secret } }
        status:
          type: object
          properties:
            password: { type: string, x-up1x-sensitive: true }
  actions:
    - name: run
      inputs:
        type: object
        additionalProperties: true
        properties:
          token: { type: string, x-up1x-sensitive: true }
      outputs:
        type: object
        additionalProperties: true
        properties:
          token: { type: string, x-up1x-sensitive: true }
          c: { type: string, x-up1x-sensitive: true }
          b-c: { type: string, x-up1x-sensitive: true }
          b: { type: object, properties: { c: { type: string, x-up1x-sensitive: true } } }
          ok: { type: boolean }
      traits: { effect: write, reversibility: reversible, idempotent: true, privilege: user }
    - name: once
      inputs: { type: object }
      traits: { effect: write, reversibility: irreversible, idempotent: false, privilege: user }
`,
	}
}

// sensitiveEnv runs Widgets with the Secrets the kernel keeps.
type sensitiveEnv struct {
	*secretEnv
}

func newSensitiveEnv(t *testing.T) *sensitiveEnv {
	t.Helper()
	var values *secret.Values
	dir := t.TempDir()
	e := newInvokeEnv(t, invokeOptions{
		files: sensitiveFiles(), actions: []string{"run", "once"},
		secrets: func(s *store.Store) run.SecretValues {
			values = secret.New(secret.Options{Store: s, Dir: dir, Keyring: secret.NoKeyring{}})
			return values
		},
	})
	return &sensitiveEnv{secretEnv: &secretEnv{invokeEnv: e, values: values, dir: dir}}
}

func (e *sensitiveEnv) sealer() *secret.Sealer {
	e.t.Helper()
	s, err := e.values.Sealer(e.t.Context())
	if err != nil {
		e.t.Fatal(err)
	}
	return s
}

// create makes a Run of action on target with inputs and returns it, not
// judged yet.
func (e *sensitiveEnv) create(target store.Record, action string, inputs map[string]any, sealer *secret.Sealer) (run.Created, error) {
	e.t.Helper()
	res, err := kerneltest.Render(e.t, e.renderer, render.Input{Object: target.Object, Owners: kerneltest.RootOwned(target.Object)})
	if err != nil {
		e.t.Fatal(err)
	}
	var c run.Created
	err = e.store.Tx(e.t.Context(), func(tx *store.Tx) error {
		var err error
		c, err = run.Create(e.t.Context(), tx, run.Request{
			Target: target, Render: res, Action: action, Inputs: inputs,
			Principal: principal.User("budi"), CreatedBy: "user:budi", Surface: principal.CLI,
			Direct: true, PolicyDigest: e.set.Digest(), Sealer: sealer,
		})
		return err
	})
	return c, err
}

// begin judges the Run named name and starts it.
func (e *sensitiveEnv) begin(name string, target store.Record) {
	e.t.Helper()
	err := e.store.Tx(e.t.Context(), func(tx *store.Tx) error {
		c, err := run.Get(e.t.Context(), tx, name)
		if err != nil {
			return err
		}
		if _, err := run.Judge(e.t.Context(), tx, &c, policy.Decision{}, nil, time.Now()); err != nil {
			return err
		}
		lease, err := tx.Acquire(e.t.Context(), store.ObjectKey(target.Object.Metadata.UID), "run/"+name, 0)
		if err != nil {
			return err
		}
		return run.Begin(e.t.Context(), tx, &c, &lease, time.Now())
	})
	if err != nil {
		e.t.Fatal(err)
	}
}

func secretKey(name string) object.Key {
	return object.Key{APIVersion: kinds.APIVersion, Kind: kinds.Secret, Namespace: object.DefaultNamespace, Name: name}
}

// recordIn returns the record of key as tx sees it.
func (e *sensitiveEnv) recordIn(tx *store.Tx, key object.Key) store.Record {
	e.t.Helper()
	rec, err := tx.Get(e.t.Context(), key)
	if err != nil {
		e.t.Error(err)
	}
	return rec
}

// wantNoSecret fails unless the Secret name is gone.
func (e *sensitiveEnv) wantNoSecret(name string) {
	e.t.Helper()
	if _, err := e.store.Get(e.t.Context(), secretKey(name)); !errors.Is(err, store.ErrNotFound) {
		e.t.Errorf("Secret %s: %v, want it gone", name, err)
	}
}

// wantValue fails unless key value of the Secret name opens to want.
func (e *sensitiveEnv) wantValue(name, want string) {
	e.t.Helper()
	v, err := e.values.Read(e.t.Context(), object.Key{Name: name}, kinds.DefaultSecretKey)
	if err != nil {
		e.t.Fatalf("read Secret %s: %v", name, err)
	}
	if string(v.Bytes()) != want {
		e.t.Errorf("Secret %s holds %d bytes, not the value", name, len(v.Bytes()))
	}
}

// dump returns what the store holds about the Run named name and its
// target: their records, revisions, the Secrets and Inputs, the log and
// the audit log. Without withInputs, the spec of the Run is left out.
func (e *sensitiveEnv) dump(name string, target object.Key, withInputs bool) []byte {
	e.t.Helper()
	ctx := e.t.Context()
	var buf bytes.Buffer
	add := func(v any) {
		b, err := json.Marshal(v)
		if err != nil {
			e.t.Fatal(err)
		}
		buf.Write(b)
	}
	rc := e.get(name).Record
	if !withInputs {
		// The inputs of the test plugin tell it what to give back.
		rc.Object.Spec, rc.Effective = nil, nil
	}
	add(rc)
	add(e.record(target))
	revs, err := e.store.Revisions(ctx, target)
	if err != nil {
		e.t.Fatal(err)
	}
	add(revs)
	for _, kind := range []string{kinds.Secret, kinds.Input} {
		page, err := e.store.List(ctx, store.ListOptions{APIVersion: kinds.APIVersion, Kind: kind})
		if err != nil {
			e.t.Fatal(err)
		}
		add(page.Items)
	}
	logs, _, err := e.store.ReadLog(ctx, rc.Object.Metadata.UID, 0, 1000, 0)
	if err != nil {
		e.t.Fatal(err)
	}
	add(logs)
	if err := e.store.ExportAudit(ctx, &buf, store.AuditFilter{}); err != nil {
		e.t.Fatal(err)
	}
	return buf.Bytes()
}

func TestASensitiveOutputIsKeptInASecretOfItsObject(t *testing.T) {
	t.Parallel()
	e := newSensitiveEnv(t)
	w := e.object("Widget", "w")
	const val = "output-secret-value-123"
	name := e.start(w, "run", map[string]any{"outputs": map[string]any{"token": val, "ok": true}})
	c := e.invoke(name)
	wantPhase(t, c, kinds.PhaseSucceeded, "")
	want := run.SensitiveSecretName("Widget", "w", "/token")
	if want != "widget-w-token" {
		t.Errorf("name of the Secret = %s, want widget-w-token", want)
	}
	if got := c.Status.Outputs["token"]; !jsonEqual(got, ref(want, "value")) {
		t.Errorf("outputs.token = %v, want a reference to %s", got, want)
	}
	if c.Status.Outputs["ok"] != true {
		t.Errorf("outputs.ok = %v, want true: only sensitive outputs change", c.Status.Outputs["ok"])
	}
	e.wantValue(want, val)
	sec := e.record(secretKey(want))
	if sec.DeleteWith != w.Object.Metadata.UID || sec.Owners.Object != render.FieldManagerKernel {
		t.Errorf("Secret %s goes with %q and is owned by %q, want the Widget and the kernel", want, sec.DeleteWith, sec.Owners.Object)
	}
	if bytes.Contains(e.dump(name, w.Object.Key(), false), []byte(val)) {
		t.Error("the store holds the sensitive output in the clear")
	}
	// The Secret goes with the Widget.
	err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		rec, err := tx.Get(t.Context(), w.Object.Key())
		if err != nil {
			return err
		}
		return tx.Delete(t.Context(), w.Object.Key(), rec.Object.Metadata.ResourceVersion)
	})
	if err != nil {
		t.Fatal(err)
	}
	e.wantNoSecret(want)
}

func TestAReferenceAPluginGivesForASensitiveOutputMustBeOneTheObjectHolds(t *testing.T) {
	t.Parallel()
	e := newSensitiveEnv(t)
	e.secret("deploy-key", map[string]any{}, "value", "deploy-key-value-1")
	w := e.objectSpec("Widget", "w", map[string]any{"key": ref("deploy-key", "value")})
	own := run.SensitiveSecretName("Widget", "w", "/token")
	// Nothing is kept for the output yet, so whoever makes that Secret first owns it.
	early := e.invoke(e.start(w, "run", map[string]any{"outputs": map[string]any{"token": ref(own, "value")}}))
	wantPhase(t, early, kinds.PhaseFailed, run.ReasonInvalidOutput)
	for _, given := range []map[string]any{ref("deploy-key", "value"), ref(own, "value")} {
		if given["secret"] == own {
			e.wantNoSecret(own)
			e.kept(w, map[string]any{"token": "value-of-the-plugin"}, "token")
		}
		c := e.invoke(e.start(w, "run", map[string]any{"outputs": map[string]any{"token": given}}))
		wantPhase(t, c, kinds.PhaseSucceeded, "")
		if got := c.Status.Outputs["token"]; !jsonEqual(got, given) {
			t.Errorf("outputs.token = %v, want the reference the plugin gave", got)
		}
	}
	// A reference to a Secret the Widget does not hold is refused: what
	// renders from the output would resolve a Secret nobody gave it.
	c := e.invoke(e.start(w, "run", map[string]any{"outputs": map[string]any{"token": ref("prod-root", "value")}}))
	wantPhase(t, c, kinds.PhaseFailed, run.ReasonInvalidOutput)
	c = e.invoke(e.start(w, "run", map[string]any{"do": "status", "status": map[string]any{"outputs": map[string]any{"password": ref("prod-root", "value")}}}))
	wantPhase(t, c, kinds.PhaseFailed, run.ReasonInvalidOutput)
	if outputs, _ := e.record(w.Object.Key()).Object.Status["outputs"].(map[string]any); outputs["password"] != nil {
		t.Errorf("status.outputs.password = %v, want nothing written", outputs["password"])
	}
}

// kept runs an action on target that gives outputs, and returns the name of the
// Secret that the output at path refers to.
func (e *sensitiveEnv) kept(target store.Record, outputs map[string]any, path ...string) string {
	e.t.Helper()
	c := e.invoke(e.start(target, "run", map[string]any{"outputs": outputs}))
	wantPhase(e.t, c, kinds.PhaseSucceeded, "")
	at := c.Status.Outputs
	for _, p := range path {
		at, _ = at[p].(map[string]any)
	}
	name, _ := at["secret"].(string)
	return name
}

func TestSensitiveOutputsWhoseNamesJoinToTheSameAreKeptApart(t *testing.T) {
	t.Parallel()
	e := newSensitiveEnv(t)
	ab, a := e.object("Widget", "a-b"), e.object("Widget", "a")
	first := e.kept(ab, map[string]any{"c": "value-of-a-b-c"}, "c")
	second := e.kept(a, map[string]any{"b-c": "value-of-a-b-c-2"}, "b-c")
	// Two outputs of one object may join to the same name too.
	third := e.kept(a, map[string]any{"b": map[string]any{"c": "value-of-a-b-c-3"}}, "b", "c")
	if first != "widget-a-b-c" || !strings.HasPrefix(second, "widget-a-b-c-") || !strings.HasPrefix(third, "widget-a-b-c-") || second == third {
		t.Errorf("Secrets = %q, %q and %q, want widget-a-b-c and two others that begin so", first, second, third)
	}
	// Later writes replace the value in the Secret it has.
	if again := e.kept(a, map[string]any{"b-c": "value-of-a-b-c-4"}, "b-c"); again != second {
		t.Errorf("the output moved from Secret %s to %s", second, again)
	}
	e.wantValue(first, "value-of-a-b-c")
	e.wantValue(second, "value-of-a-b-c-4")
	e.wantValue(third, "value-of-a-b-c-3")
	// A plugin may give the reference back.
	if given := e.kept(a, map[string]any{"b-c": ref(second, "value")}, "b-c"); given != second {
		t.Errorf("the reference to %s became one to %s", second, given)
	}
}

func TestASensitiveOutputLeavesASecretOfTheUserWithItsNameAlone(t *testing.T) {
	t.Parallel()
	e := newSensitiveEnv(t)
	w := e.object("Widget", "foo")
	e.secret("widget-foo-token", map[string]any{}, "value", "value-of-the-user")
	before := e.record(secretKey("widget-foo-token"))
	name := e.kept(w, map[string]any{"token": "value-of-the-plugin"}, "token")
	if !strings.HasPrefix(name, "widget-foo-token-") {
		t.Errorf("Secret of the output = %q, want widget-foo-token with a hash", name)
	}
	e.wantValue(name, "value-of-the-plugin")
	e.wantValue("widget-foo-token", "value-of-the-user")
	if after := e.record(secretKey("widget-foo-token")); after.Object.Metadata.ResourceVersion != before.Object.Metadata.ResourceVersion {
		t.Error("the Secret of the user changed")
	}
	// The name gives a plugin no way to the Secret of the user.
	c := e.invoke(e.start(w, "run", map[string]any{"outputs": map[string]any{"token": ref("widget-foo-token", "value")}}))
	wantPhase(t, c, kinds.PhaseFailed, run.ReasonInvalidOutput)
	// The output stays where it is when the Secret of the user is gone.
	if err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		return tx.Delete(t.Context(), before.Object.Key(), e.recordIn(tx, before.Object.Key()).Object.Metadata.ResourceVersion)
	}); err != nil {
		t.Fatal(err)
	}
	if again := e.kept(w, map[string]any{"token": "value-of-the-plugin-2"}, "token"); again != name {
		t.Errorf("the output moved from Secret %s to %s", name, again)
	}
	e.wantValue(name, "value-of-the-plugin-2")
	// A Secret that is not there yet may become one of the user.
	c = e.invoke(e.start(w, "run", map[string]any{"outputs": map[string]any{"token": ref("widget-foo-token", "value")}}))
	wantPhase(t, c, kinds.PhaseFailed, run.ReasonInvalidOutput)

	// Whoever takes the other name too, of all things, only makes the Run fail.
	v := e.object("Widget", "bar")
	e.secret("widget-bar-token", map[string]any{}, "value", "value-of-the-user")
	sum := sha256.Sum256([]byte(v.Object.Metadata.UID + "/token"))
	e.secret("widget-bar-token-"+hex.EncodeToString(sum[:])[:10], map[string]any{}, "value", "value-of-the-user")
	c = e.invoke(e.start(v, "run", map[string]any{"outputs": map[string]any{"token": "value-of-the-plugin"}}))
	wantPhase(t, c, kinds.PhaseFailed, run.ReasonInvalidOutput)
}

func TestSensitiveOutputsAreKeptAllOrNotAtAll(t *testing.T) {
	t.Parallel()
	e := newSensitiveEnv(t)
	w := e.object("Widget", "foo")
	both := func(b, token string) map[string]any {
		return map[string]any{"b": map[string]any{"c": b}, "token": token}
	}
	wantPhase(t, e.invoke(e.start(w, "run", map[string]any{"outputs": both("first-b", "first-token")})), kinds.PhaseSucceeded, "")
	e.wantValue("widget-foo-b-c", "first-b")
	e.wantValue("widget-foo-token", "first-token")

	taken := func(ptr, name string) {
		sum := sha256.Sum256([]byte(w.Object.Metadata.UID + ptr))
		e.secret(name+"-"+hex.EncodeToString(sum[:])[:10], map[string]any{}, "value", "value-of-the-user")
	}
	// The output b-c joins to the same name as c of b.
	taken("/b-c", "widget-foo-b-c")
	out := both("second-b", "second-token")
	out["b-c"] = "refused"
	c := e.invoke(e.start(w, "run", map[string]any{"outputs": out}))
	wantPhase(t, c, kinds.PhaseFailed, run.ReasonInvalidOutput)
	e.wantValue("widget-foo-b-c", "first-b")
	e.wantValue("widget-foo-token", "first-token")

	// Neither is a Secret made for one of two new outputs that join to the
	// same name.
	w = e.object("Widget", "bar")
	taken("/b-c", "widget-bar-b-c")
	taken("/b/c", "widget-bar-b-c")
	c = e.invoke(e.start(w, "run", map[string]any{"outputs": map[string]any{"b": map[string]any{"c": "x-value"}, "b-c": "y-value"}}))
	wantPhase(t, c, kinds.PhaseFailed, run.ReasonInvalidOutput)
	e.wantNoSecret("widget-bar-b-c")
}

func TestAReferenceInTheStatusOfAnObjectResolvesNothing(t *testing.T) {
	t.Parallel()
	e := newSensitiveEnv(t)
	e.secret("prod-root", map[string]any{}, "value", "prod-root-value-1")
	w := e.object("Widget", "w")
	// Whatever reaches the status, a Run resolves only what the effective
	// specs hold.
	err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		rec, err := tx.Get(t.Context(), w.Object.Key())
		if err != nil {
			return err
		}
		rec.Object.Status = map[string]any{"outputs": map[string]any{"password": ref("prod-root", "value")}}
		_, err = tx.Update(t.Context(), rec, nil)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	wantRefused(t, e.resolve(e.record(w.Object.Key()), ref("prod-root", "value")), jsonrpc.CodeDenied, run.ReasonSecretNotReferenced)
}

func TestASensitiveStatusOutputIsKeptInASecret(t *testing.T) {
	t.Parallel()
	e := newSensitiveEnv(t)
	w := e.object("Widget", "w")
	const val = "status-password-456"
	c := e.invoke(e.start(w, "run", map[string]any{"do": "status", "status": map[string]any{"outputs": map[string]any{"password": val}}}))
	wantPhase(t, c, kinds.PhaseSucceeded, "")
	want := run.SensitiveSecretName("Widget", "w", "/password")
	outputs, _ := e.record(w.Object.Key()).Object.Status["outputs"].(map[string]any)
	if got := outputs["password"]; !jsonEqual(got, ref(want, "value")) {
		t.Errorf("status.outputs.password = %v, want a reference to %s", got, want)
	}
	e.wantValue(want, val)
	if bytes.Contains(e.dump(c.Record.Object.Metadata.Name, w.Object.Key(), false), []byte(val)) {
		t.Error("the store holds the sensitive status in the clear")
	}
}

func TestTheNameOfALongSensitiveSecretIsShortenedTheSameWayEachTime(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("a", 60)
	got := run.SensitiveSecretName("Widget", long, "/token")
	if len(got) > 63 || object.CheckName(got) != nil {
		t.Errorf("name %q is not a valid name of at most 63 characters", got)
	}
	if again := run.SensitiveSecretName("Widget", long, "/token"); again != got {
		t.Errorf("name changed: %q, then %q", got, again)
	}
	if other := run.SensitiveSecretName("Widget", long, "/tokens"); other == got {
		t.Errorf("two fields give the same name %q", got)
	}
	if !strings.HasPrefix(got, "widget-aaa") {
		t.Errorf("name %q does not start with the kind and the name", got)
	}
	if got := run.SensitiveSecretName("Widget", "w", "/db/password"); got != "widget-w-db-password" {
		t.Errorf("short name = %q, want widget-w-db-password", got)
	}
}

func TestASensitiveInputIsKeptInATemporarySecretOfTheRun(t *testing.T) {
	t.Parallel()
	e := newSensitiveEnv(t)
	w := e.object("Widget", "w")
	const val = "input-token-789"
	if _, err := e.create(w, "run", map[string]any{"token": val}, nil); !errors.Is(err, run.ErrNeedsSealer) {
		t.Fatalf("Create without a sealer = %v, want ErrNeedsSealer", err)
	}
	c, err := e.create(w, "run", map[string]any{"token": val}, e.sealer())
	if err != nil {
		t.Fatal(err)
	}
	name := c.Record.Object.Metadata.Name
	tmp := run.TemporarySecretName(name, "/token")
	if got := c.Spec.Inputs["token"]; !jsonEqual(got, ref(tmp, "value")) {
		t.Errorf("spec.inputs.token = %v, want a reference to %s", got, tmp)
	}
	e.wantValue(tmp, val)
	if bytes.Contains(e.dump(name, w.Object.Key(), true), []byte(val)) {
		t.Error("the store holds the sensitive input in the clear")
	}
	e.begin(name, w)
	wantPhase(t, e.invoke(name), kinds.PhaseSucceeded, "")
	e.wantNoSecret(tmp)
}

func TestTheTemporarySecretOfACancelledRunIsDeleted(t *testing.T) {
	t.Parallel()
	e := newSensitiveEnv(t)
	w := e.object("Widget", "w")
	c, err := e.create(w, "run", map[string]any{"token": "input-token-789"}, e.sealer())
	if err != nil {
		t.Fatal(err)
	}
	name := c.Record.Object.Metadata.Name
	err = e.store.Tx(t.Context(), func(tx *store.Tx) error {
		c, err := run.Get(t.Context(), tx, name)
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
	e.wantNoSecret(run.TemporarySecretName(name, "/token"))
}

// ask starts a Run of action that asks for the Input in, invokes it, and
// returns the Run and the Input.
func (e *sensitiveEnv) ask(w store.Record, action string, in map[string]any) (run.Created, run.Input) {
	e.t.Helper()
	c := e.invoke(e.start(w, action, map[string]any{"do": "ask", "input": in}))
	var input run.Input
	if len(c.Status.Obligations) == 1 {
		err := e.store.Tx(e.t.Context(), func(tx *store.Tx) error {
			var err error
			input, err = run.GetInput(e.t.Context(), tx, c.Status.Obligations[0].Input)
			return err
		})
		if err != nil {
			e.t.Fatal(err)
		}
	}
	return c, input
}

// answer answers the Input in with value, through surface.
func (e *sensitiveEnv) answer(in run.Input, value string, surface principal.Surface) error {
	e.t.Helper()
	sealer := e.sealer()
	return e.store.Tx(e.t.Context(), func(tx *store.Tx) error {
		_, err := run.Answer(e.t.Context(), tx, run.AnswerRequest{
			Input: in.Record.Object.Metadata.Name, By: principal.User("budi"), Surface: surface,
			Value: value, Sealer: sealer, Owner: "budi", Now: time.Now(),
		})
		return err
	})
}

func TestAPluginAsksForASecretAndGetsItOnTheNextAttempt(t *testing.T) {
	t.Parallel()
	e := newSensitiveEnv(t)
	w := e.object("Widget", "w")
	c, in := e.ask(w, "run", map[string]any{"type": "secret", "prompt": "One-time code"})
	wantPhase(t, c, kinds.PhaseAwaitingInput, "")
	if s := run.StateOf(c.Status); s.Awaiting != run.AwaitingRequest {
		t.Fatalf("the Run awaits %q, want the request of its plugin", s.Awaiting)
	}
	if in.Spec.Type != kinds.InputSecret || in.Spec.Prompt != "One-time code" {
		t.Errorf("Input = %+v, want a secret Input with the prompt", in.Spec)
	}
	name := c.Record.Object.Metadata.Name
	key := c.Spec.IdempotencyKey
	const val = "otp-code-31415"
	if err := e.answer(in, val, principal.MCP); !errors.Is(err, &run.Error{Code: run.CodeDenied, Reason: run.ReasonSecretAnswerSurface}) {
		t.Errorf("answer through MCP = %v, want it refused", err)
	}
	if err := e.answer(in, val, principal.CLI); err != nil {
		t.Fatal(err)
	}
	c = e.get(name)
	wantPhase(t, c, kinds.PhaseRunning, "")
	inName := in.Record.Object.Metadata.Name
	e.wantValue(inName, val)
	c = e.invoke(name)
	wantPhase(t, c, kinds.PhaseSucceeded, "")
	out := c.Status.Outputs
	if out["attempt"] != json.Number("2") && out["attempt"] != float64(2) && !jsonEqual(out["attempt"], 2) {
		t.Errorf("attempt = %v, want 2", out["attempt"])
	}
	if out["key"] != key {
		t.Errorf("idempotency key = %v, want %s as on the first attempt", out["key"], key)
	}
	answers, _ := out["answers"].(map[string]any)
	if !jsonEqual(answers[inName], ref(inName, "value")) {
		t.Errorf("answers = %v, want a reference to the Secret of %s", answers, inName)
	}
	if !jsonEqual(out["resolvedLength"], len(val)) {
		t.Errorf("the plugin resolved %v bytes, want %d", out["resolvedLength"], len(val))
	}
	// The answer is in no Input, and the temporary Secret is gone.
	if bytes.Contains(e.dump(name, w.Object.Key(), true), []byte(val)) {
		t.Error("the store holds the secret answer in the clear")
	}
	e.wantNoSecret(inName)
}

func TestAPluginAsksForATextAndAChoice(t *testing.T) {
	t.Parallel()
	e := newSensitiveEnv(t)
	w := e.object("Widget", "w")
	c, in := e.ask(w, "run", map[string]any{"type": "choice", "prompt": "Region?", "schema": map[string]any{"enum": []any{"eu", "us"}}})
	wantPhase(t, c, kinds.PhaseAwaitingInput, "")
	if err := e.answer(in, "mars", principal.MCP); !errors.Is(err, &run.Error{Code: run.CodeInvalidInput, Reason: run.ReasonInvalidAnswer}) {
		t.Errorf("answer outside the options = %v, want it refused", err)
	}
	// An agent may answer a choice.
	if err := e.answer(in, "eu", principal.MCP); err != nil {
		t.Fatal(err)
	}
	c = e.invoke(c.Record.Object.Metadata.Name)
	wantPhase(t, c, kinds.PhaseSucceeded, "")
	answers, _ := c.Status.Outputs["answers"].(map[string]any)
	if answers[in.Record.Object.Metadata.Name] != "eu" {
		t.Errorf("answers = %v, want eu", answers)
	}
}

func TestTheSchemaOfARequestedInputIsMasked(t *testing.T) {
	t.Parallel()
	e := newSensitiveEnv(t)
	w := e.object("Widget", "w")
	const secretValue = "s3cret-region-name"
	_, in := e.ask(w, "run", map[string]any{
		"type": "choice", "prompt": "Region?", "mask": secretValue,
		"schema": map[string]any{"enum": []any{"eu", secretValue}, "description": "not " + secretValue},
	})
	data, err := json.Marshal(in.Spec.Schema)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), secretValue) {
		t.Errorf("schema of the Input = %s, want the value of the Run masked", data)
	}
}

func TestAnActionThatIsNotIdempotentMayNotAskForAnInput(t *testing.T) {
	t.Parallel()
	e := newSensitiveEnv(t)
	w := e.object("Widget", "w")
	c, _ := e.ask(w, "once", map[string]any{"type": "text", "prompt": "Name?"})
	wantRefused(t, c, jsonrpc.CodeDenied, run.ReasonRequestNotAllowed)
	if len(c.Status.Obligations) != 0 {
		t.Errorf("the Run waits for %v", c.Status.Obligations)
	}
}

func TestAPluginNeverAsksForAnApproval(t *testing.T) {
	t.Parallel()
	e := newSensitiveEnv(t)
	w := e.object("Widget", "w")
	c, _ := e.ask(w, "run", map[string]any{"type": "approval", "prompt": "Deploy?"})
	wantRefused(t, c, jsonrpc.CodeDenied, run.ReasonRequestType)
}

func TestAnExpiredTextInputExpiresTheRunLikeAnApproval(t *testing.T) {
	t.Parallel()
	e := newSensitiveEnv(t)
	w := e.object("Widget", "w")
	c, in := e.ask(w, "run", map[string]any{"type": "text", "prompt": "Name?"})
	wantPhase(t, c, kinds.PhaseAwaitingInput, "")
	err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := run.ExpireInputs(t.Context(), tx, time.Now().Add(run.RequestExpiry+time.Minute))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	wantPhase(t, e.get(c.Record.Object.Metadata.Name), kinds.PhaseExpired, run.ReasonExpired)
	_ = in
}

func TestARejectedRequestDeniesTheRun(t *testing.T) {
	t.Parallel()
	e := newSensitiveEnv(t)
	w := e.object("Widget", "w")
	c, in := e.ask(w, "run", map[string]any{"type": "text", "prompt": "Name?"})
	other := in.Record
	other.Object.Metadata = object.Meta{Name: in.Record.Object.Metadata.Name + "-other", Namespace: in.Record.Object.Metadata.Namespace, Labels: in.Record.Object.Metadata.Labels}
	err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		// The plugin may ask for more than one.
		if _, err := tx.Create(t.Context(), other, nil); err != nil {
			return err
		}
		_, err := run.Answer(t.Context(), tx, run.AnswerRequest{
			Input: in.Record.Object.Metadata.Name, By: principal.User("budi"), Surface: principal.CLI,
			Reject: true, Owner: "budi", Now: time.Now(),
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	wantPhase(t, e.get(c.Record.Object.Metadata.Name), kinds.PhaseDenied, run.ReasonRejected)
	if err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		left, err := run.GetInput(t.Context(), tx, other.Object.Metadata.Name)
		if err == nil && left.Status.Phase != kinds.InputStale {
			t.Errorf("the other Input is %s, want Stale", left.Status.Phase)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// jsonEqual reports whether a and b are the same JSON value.
func jsonEqual(a, b any) bool {
	ja, err1 := json.Marshal(a)
	jb, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && bytes.Equal(ja, jb)
}

// wantOutcomeNotKept checks that the Run c, whose plugin ended its action,
// went Unknown and is retried, saying why with reason.
func wantOutcomeNotKept(t *testing.T, c run.Created, reason string) {
	t.Helper()
	if c.Status.Phase != kinds.PhaseRunning || c.Status.Attempt != 2 {
		t.Errorf("phase %s attempt %d, want Running at attempt 2: the outcome is unknown, not the plugin's fault", c.Status.Phase, c.Status.Attempt)
	}
	for _, v := range c.Status.Conditions {
		m, _ := v.(map[string]any)
		if m["type"] == run.ConditionOutcomeNotKept {
			if m["reason"] != reason {
				t.Errorf("condition %s has reason %v, want %s", run.ConditionOutcomeNotKept, m["reason"], reason)
			}
			return
		}
	}
	t.Errorf("conditions %v, want %s", c.Status.Conditions, run.ConditionOutcomeNotKept)
}

func TestSensitiveOutputsWithoutTheKeyOfTheStoreLeaveTheOutcomeUnknown(t *testing.T) {
	t.Parallel()
	// The key file cannot be made inside a file.
	notDir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notDir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	e := newInvokeEnv(t, invokeOptions{
		files: sensitiveFiles(), actions: []string{"run", "once"},
		secrets: func(s *store.Store) run.SecretValues {
			return secret.New(secret.Options{Store: s, Dir: notDir, Keyring: secret.NoKeyring{}})
		},
	})
	w := e.object("Widget", "w")
	const val = "unkept-output-value-1"
	c := e.invoke(e.start(w, "run", map[string]any{"outputs": map[string]any{"token": val}}))
	wantOutcomeNotKept(t, c, run.ReasonSecretKeyUnavailable)
	if c.Status.Outputs != nil {
		t.Errorf("outputs = %v, want none kept", c.Status.Outputs)
	}
	if _, err := e.store.Get(t.Context(), secretKey(run.SensitiveSecretName("Widget", "w", "/token"))); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Secret of the output: %v, want none", err)
	}
}

func TestAStoreThatFailsToKeepTheOutputsLeavesTheOutcomeUnknown(t *testing.T) {
	t.Parallel()
	e := newSensitiveEnv(t)
	w := e.object("Widget", "w")
	name := e.start(w, "run", map[string]any{"outputs": map[string]any{"token": "failed-output-value-1"}})
	// The store refuses every value of a Secret from now on.
	db, err := sql.Open("sqlite", filepath.Join(e.store.Workspace(), "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.ExecContext(t.Context(), `CREATE TRIGGER refuse_values BEFORE INSERT ON secret_values
		BEGIN SELECT RAISE(ABORT, 'injected failure'); END`); err != nil {
		t.Fatal(err)
	}
	c := e.invoke(name)
	wantOutcomeNotKept(t, c, run.ReasonOutcomeNotRecorded)
	if _, err := e.store.Get(t.Context(), secretKey(run.SensitiveSecretName("Widget", "w", "/token"))); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Secret of the output: %v, want none: the failed write is undone", err)
	}
}
