package run_test

import (
	"encoding/json"
	"maps"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/store"
)

// maskEnv runs Widgets that declare names in the outputs of the action run
// and in their status, and refer to a Secret of the value v.
func maskEnv(t *testing.T, v string) (*secretEnv, store.Record) {
	t.Helper()
	files := secretFiles()
	files["pkgs/widgets/defs/widget.yaml"] = `apiVersion: up1x.dev/v1alpha1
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
            note: { type: string }
            login: { type: object, x-up1x-ref: { kind: up1x.dev/Secret }, x-up1x-sensitive: true }
        status:
          type: object
          properties:
            password: { type: string }
            login: { type: string, x-up1x-sensitive: true }
  actions:
    - name: run
      inputs: { type: object }
      outputs:
        type: object
        properties:
          password: { type: string }
          port: { type: integer }
          users: { type: array, items: { type: object, properties: { password: { type: string } } } }
          tags: { type: object, additionalProperties: { type: string } }
          free: {}
      traits: { effect: read, reversibility: reversible, idempotent: true, privilege: user }
    - name: typed
      inputs: { type: object, additionalProperties: true, properties: { output: {} } }
      outputs: { type: object, properties: { value: { x-up1x-type-from: output } } }
      traits: { effect: read, reversibility: reversible, idempotent: true, privilege: user }
    - name: wait
      orchestrates: true
      inputs: { type: object }
`
	var values *secret.Values
	dir := t.TempDir()
	e := &secretEnv{dir: dir, invokeEnv: newInvokeEnv(t, invokeOptions{
		files: files, actions: []string{"run", "typed", "wait"},
		secrets: func(s *store.Store) run.SecretValues {
			values = secret.New(secret.Options{Store: s, Dir: dir, Keyring: secret.NoKeyring{}})
			return values
		},
	})}
	e.values = values
	e.secret("cred", map[string]any{}, "value", v)
	return e, e.objectSpec("Widget", "w", map[string]any{"token": ref("cred", "value")})
}

// withCred runs the action run of w, which resolves the Secret cred and
// then does what inputs say.
func (e *secretEnv) withCred(w store.Record, inputs map[string]any) run.Created {
	e.t.Helper()
	in := map[string]any{"do": "secret", "refs": []any{ref("cred", "value")}}
	maps.Copy(in, inputs)
	return e.invoke(e.start(w, "run", in))
}

func TestADeclaredNameStaysAndIsStillReferredTo(t *testing.T) {
	t.Parallel()
	e, w := maskEnv(t, "password")
	c := e.withCred(w, map[string]any{
		"outputs": map[string]any{
			"password": "p1", "users": []any{map[string]any{"password": "p2"}},
			"free": map[string]any{"password": "p3"},
		},
		"status": map[string]any{
			"outputs":    map[string]any{"password": "p4", "login": "login-of-db"},
			"conditions": []any{map[string]any{"type": "Ready", "status": "True", "reason": "Up"}},
			"password":   "p5",
		},
	})
	wantPhase(t, c, kinds.PhaseSucceeded, "")
	// Only where the schema does not say password is it data from outside.
	want := map[string]any{
		"password": "p1", "users": []any{map[string]any{"password": "p2"}},
		"free": map[string]any{secret.Marker: "p3"},
	}
	if diff := cmp.Diff(want, c.Status.Outputs); diff != "" {
		t.Errorf("outputs (-want +got):\n%s", diff)
	}
	rec := e.record(w.Object.Key())
	login := run.SensitiveSecretName("Widget", "w", "/login")
	want = map[string]any{
		"outputs":     map[string]any{"password": "p4", "login": ref(login, "value")},
		"conditions":  []any{map[string]any{"type": "Ready", "status": "True", "reason": "Up"}},
		secret.Marker: "p5",
	}
	if diff := cmp.Diff(want, rec.Object.Status); diff != "" {
		t.Errorf("status (-want +got):\n%s", diff)
	}
	e.objects.Put(rec.Object, "")
	reader := kerneltest.Object(t, e.ws.Catalog, "Widget", "reader",
		`{"note": "${refs['widget/w'].status.outputs.password}", "login": "${refs['widget/w'].status.outputs.login}"}`)
	res, err := kerneltest.Render(t, e.renderer, render.Input{Object: reader, Owners: kerneltest.RootOwned(reader)})
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(map[string]any{"note": "p4", "login": ref(login, "value")}, res.Spec); diff != "" {
		t.Errorf("spec of the reader (-want +got):\n%s", diff)
	}
}

// The reference to the Secret of a sensitive output is written by the
// kernel, and both its members and the name of the Secret are public.
func TestTheReferenceOfASensitiveOutputIsNeverMasked(t *testing.T) {
	t.Parallel()
	for _, v := range []string{"secret", "key", "widget-w-login"} {
		e, w := maskEnv(t, v)
		c := e.withCred(w, map[string]any{"status": map[string]any{"outputs": map[string]any{"login": "login-of-db"}}})
		wantPhase(t, c, kinds.PhaseSucceeded, "")
		outputs, _ := e.record(w.Object.Key()).Object.Status["outputs"].(map[string]any)
		if want := ref("widget-w-login", "value"); !jsonEqual(outputs["login"], want) {
			t.Errorf("with the secret %q, status.outputs.login = %v, want %v", v, outputs["login"], want)
		}
	}
}

func TestNamesThatHoldASecretAreMaskedAndStayApart(t *testing.T) {
	t.Parallel()
	e, w := maskEnv(t, "tok-0123456789")
	members := map[string]any{"b {v}": "2", "{v}": "3", "{b64}": "1", "***": "0", "x": map[string]any{"{v}": true}}
	want := map[string]any{"b ***": "2", "***-3": "3", "***-2": "1", "***": "0", "x": map[string]any{"***": true}}
	c := e.withCred(w, map[string]any{
		"outputs": map[string]any{"free": members},
		"status":  map[string]any{"seen": members, "outputs": map[string]any{"other": members}},
	})
	wantPhase(t, c, kinds.PhaseSucceeded, "")
	if diff := cmp.Diff(want, c.Status.Outputs["free"]); diff != "" {
		t.Errorf("outputs (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff(map[string]any{"seen": want, "outputs": map[string]any{"other": want}}, e.record(w.Object.Key()).Object.Status); diff != "" {
		t.Errorf("status (-want +got):\n%s", diff)
	}
	failed := e.withCred(w, map[string]any{"fail": "no", "details": members})
	wantPhase(t, failed, kinds.PhaseFailed, "FailedOnPurpose")
	if diff := cmp.Diff(want, failed.Status.Error.Details); diff != "" {
		t.Errorf("details (-want +got):\n%s", diff)
	}
	plan, err := e.invoker.Plan(t.Context(), e.start(w, "run", map[string]any{
		"do": "secret", "refs": []any{ref("cred", "value")},
		"plan": map[string]any{"changes": []any{map[string]any{
			"target": "widget/w", "op": "update", "diff": []any{map[string]any{"op": "add", "path": "/spec/x", "value": members}},
		}}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(map[string]any{"changes": []any{map[string]any{
		"target": "widget/w", "op": "update", "diff": []any{map[string]any{"op": "add", "path": "/spec/x", "value": want}},
	}}}, plan.Doc); diff != "" {
		t.Errorf("plan (-want +got):\n%s", diff)
	}
}

// The names of the fields of a plan and of the details that up1x defines
// are kept, whatever the secret is.
func TestTheNamesOfTheProtocolAreNeverMasked(t *testing.T) {
	t.Parallel()
	e, w := maskEnv(t, "target")
	plan, err := e.invoker.Plan(t.Context(), e.start(w, "run", map[string]any{
		"do": "secret", "refs": []any{ref("cred", "value")},
		"plan": map[string]any{"changes": []any{map[string]any{"target": "widget/w", "op": "none"}}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(map[string]any{"changes": []any{map[string]any{"target": "widget/w", "op": "none"}}}, plan.Doc); diff != "" {
		t.Errorf("plan (-want +got):\n%s", diff)
	}
	e, w = maskEnv(t, "exitCode")
	c := e.withCred(w, map[string]any{"fail": "no", "details": map[string]any{"exitCode": json.Number("3")}})
	wantPhase(t, c, kinds.PhaseFailed, "FailedOnPurpose")
	if diff := cmp.Diff(map[string]any{"exitCode": json.Number("3")}, c.Status.Error.Details); diff != "" {
		t.Errorf("details (-want +got):\n%s", diff)
	}
	e, w = maskEnv(t, "reason")
	status := map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "True", "reason": "Up"}}}
	wantPhase(t, e.withCred(w, map[string]any{"status": status}), kinds.PhaseSucceeded, "")
	if diff := cmp.Diff(status, e.record(w.Object.Key()).Object.Status); diff != "" {
		t.Errorf("status (-want +got):\n%s", diff)
	}
	// The kernel reads the details of Waiting once they are masked.
	const wakeAt = "2100-01-01T00:00:00Z"
	for _, v := range []string{"wakeAt", "runs"} {
		e, w = maskEnv(t, v)
		c := e.invoke(e.start(w, "wait", map[string]any{
			"do": "orchestrate", "refs": []any{ref("cred", "value")},
			"waiting": map[string]any{"wakeAt": wakeAt, "runs": []any{}},
		}))
		wantPhase(t, c, kinds.PhaseRunning, "")
		if c.Status.Waiting == nil || c.Status.Waiting.WakeAt != wakeAt {
			t.Errorf("with the secret %q, the Run waits for %+v, want %s", v, c.Status.Waiting, wakeAt)
		}
	}
}

// Elsewhere the names of members are not masked, as what reads them back
// needs them.
func TestTheNamesOfACheckpointAnInputSchemaAndAnEventStay(t *testing.T) {
	t.Parallel()
	const v = "tok-0123456789"
	e, w := maskEnv(t, v)
	c := e.invoke(e.start(w, "run", map[string]any{
		"do": "checkpoint", "refs": []any{ref("cred", "value")}, "checkpoint": map[string]any{v: v},
	}))
	if diff := cmp.Diff(map[string]any{v: secret.Marker}, c.Status.Checkpoint); diff != "" {
		t.Errorf("checkpoint (-want +got):\n%s", diff)
	}
	se := &sensitiveEnv{secretEnv: e}
	_, in := se.ask(w, "run", map[string]any{
		"type": "text", "prompt": "Region?", "mask": "maxLength",
		"schema": map[string]any{"maxLength": json.Number("3"), "description": "maxLength"},
	})
	if diff := cmp.Diff(map[string]any{"maxLength": json.Number("3"), "description": secret.Marker}, in.Spec.Schema); diff != "" {
		t.Errorf("schema of the Input (-want +got):\n%s", diff)
	}
	e = newSecretEnv(t, "events:emit")
	w = e.world()
	e.object("Widget", "ticks")
	wantPhase(t, e.invoke(e.start(w, "run", map[string]any{
		"do": "secret", "refs": []any{ref("api-token", "value")}, "event": tick("s1", map[string]any{"{v}": "{v}"}),
	})), kinds.PhaseSucceeded, "")
	got, _, err := e.store.EventsAfter(t.Context(), 0, "ticks", 10)
	if err != nil || len(got) != 1 {
		t.Fatalf("events = %v, %v; want one", got, err)
	}
	if data := kerneltest.Map(t, string(got[0].JSON))["data"]; !jsonEqual(data, map[string]any{v: secret.Marker}) {
		t.Errorf("data of the event = %v", data)
	}
}

func TestANumberThatIsASecretIsMasked(t *testing.T) {
	t.Parallel()
	e, w := maskEnv(t, "123456789")
	n := json.Number("123456789")
	c := e.withCred(w, map[string]any{
		// The outputs are checked against their schema as the plugin gave
		// them, so a declared number is masked as well.
		"outputs": map[string]any{"port": n, "free": []any{n, json.Number("1234567890")}},
		"status":  map[string]any{"outputs": map[string]any{"n": n}},
	})
	wantPhase(t, c, kinds.PhaseSucceeded, "")
	if diff := cmp.Diff(map[string]any{"port": secret.Marker, "free": []any{secret.Marker, json.Number("1234567890")}}, c.Status.Outputs); diff != "" {
		t.Errorf("outputs (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff(map[string]any{"outputs": map[string]any{"n": secret.Marker}}, e.record(w.Object.Key()).Object.Status); diff != "" {
		t.Errorf("status (-want +got):\n%s", diff)
	}
}

func TestANumberThatIsAShortSecretIsNotMasked(t *testing.T) {
	t.Parallel()
	e, w := maskEnv(t, "8080")
	c := e.withCred(w, map[string]any{"outputs": map[string]any{"port": json.Number("8080"), "free": "8080"}})
	wantPhase(t, c, kinds.PhaseSucceeded, "")
	if diff := cmp.Diff(map[string]any{"port": json.Number("8080"), "free": secret.Marker}, c.Status.Outputs); diff != "" {
		t.Errorf("outputs (-want +got):\n%s", diff)
	}
}

// The error that names the place of an invalid output writes the names of
// members as tokens of a JSON Pointer.
func TestASecretIsMaskedInTheJSONPointerOfAnError(t *testing.T) {
	t.Parallel()
	e, w := maskEnv(t, "tok/0123~456789")
	c := e.withCred(w, map[string]any{"outputs": map[string]any{"tags": map[string]any{"{v}": true}}, "lines": []any{"at /tok~10123~0456789"}})
	wantPhase(t, c, kinds.PhaseFailed, run.ReasonInvalidOutput)
	if msg := c.Status.Error.Message; strings.Contains(msg, "0123") || !strings.Contains(msg, "/tags/***") {
		t.Errorf("error = %q", msg)
	}
	if got := e.logOf(c); got != "at /***\n" {
		t.Errorf("log = %q", got)
	}
}
