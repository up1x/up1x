package run_test

import (
	"context"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/store"
)

// newInputEnv runs Machines whose action risky takes sensitive inputs whose
// names join to the same.
func newInputEnv(t *testing.T) *execEnv {
	t.Helper()
	f := machineFiles()
	def := "pkgs/machines/defs/machine.yaml"
	const sensitive = "{ type: string, x-up1x-sensitive: true }"
	before, after, _ := strings.Cut(f[def], "- name: risky\n")
	f[def] = before + "- name: risky\n" + strings.Replace(after, widgetInputs,
		"{ type: object, additionalProperties: true, properties: { a: { type: object, properties: { b: "+sensitive+" } }, a-b: "+sensitive+
			", b-c: "+sensitive+", b.c: "+sensitive+" } }", 1)
	return newExecEnvWith(t, execSetup{files: f, kinds: []string{"Machine"}, actions: execActionNames})
}

// joined are inputs of the action risky whose names join to the same. The
// plugin outputs the digest of the values that it gets for them.
func joined() map[string]any {
	return map[string]any{
		"a-b": "value-of-a-b-1", "a": map[string]any{"b": "value-of-a-b-2"}, "b-c": "value-of-b-c-1", "b.c": "value-of-b-c-2",
		"do": "secret", "refs": []any{[]any{"a-b"}, []any{"a", "b"}, []any{"b-c"}, []any{"b.c"}},
		"outputs": map[string]any{"got": "{sum}"},
	}
}

// digestFunc returns the digest of a Run with inputs.
type digestFunc func(inputs map[string]any) (string, error)

// askRisky creates a Run of the action risky with inputs, lets edit change it
// within the same transaction, and waits for its approval.
func (e *execEnv) askRisky(inputs map[string]any, edit func(ctx context.Context, tx *store.Tx, c run.Created, digest digestFunc, sealer *secret.Sealer) error) string {
	e.t.Helper()
	ctx := e.t.Context()
	m := e.machine("m1", "")
	sealer, err := e.secrets.Sealer(ctx)
	if err != nil {
		e.t.Fatal(err)
	}
	var name string
	if err := e.store.Tx(ctx, func(tx *store.Tx) error {
		r, err := apply.NewRenderer(ctx, tx, e.ws.Catalog, render.Project{})
		if err != nil {
			return err
		}
		res, err := r.Render(ctx, m)
		if err != nil {
			return err
		}
		c, err := run.Create(ctx, tx, run.Request{
			Target: m, Render: res, Action: "risky", Inputs: inputs, Sealer: sealer,
			Principal: principal.User("budi"), CreatedBy: "user:budi", Surface: principal.CLI,
			Direct: true, PolicyDigest: e.set.Digest(),
		})
		if err != nil {
			return err
		}
		name = c.Record.Object.Metadata.Name
		if edit != nil {
			digest := func(inputs map[string]any) (string, error) {
				subject, err := run.SubjectOf(m, res, "risky", inputs, "", e.set.Digest())
				if err != nil {
					return "", err
				}
				return subject.Digest()
			}
			return edit(ctx, tx, c, digest, sealer)
		}
		return nil
	}); err != nil {
		e.t.Fatal(err)
	}
	e.executor.Submit(name)
	e.awaitPhase(name, kinds.PhaseAwaitingInput)
	return name
}

// temporarySecrets returns the names of the temporary Secrets of the Run
// named name.
func (e *execEnv) temporarySecrets(name string) []string {
	e.t.Helper()
	page, err := e.store.List(e.t.Context(), store.ListOptions{
		APIVersion: kinds.APIVersion, Kind: kinds.Secret, Labels: map[string]string{run.LabelRun: name},
	})
	if err != nil {
		e.t.Fatal(err)
	}
	var out []string
	for _, rec := range page.Items {
		out = append(out, rec.Object.Metadata.Name)
	}
	return out
}

func TestSensitiveInputsWhoseNamesJoinToTheSameAreKeptApart(t *testing.T) {
	t.Parallel()
	e := newInputEnv(t)
	e.start()
	name := e.askRisky(joined(), nil)
	if got := e.temporarySecrets(name); len(got) != 4 {
		t.Errorf("temporary Secrets = %v, want one for each of the 4 inputs", got)
	}
	e.approve(name)
	c := e.awaitPhase(name, kinds.PhaseSucceeded)
	if want := hexSum("value-of-a-b-1 value-of-a-b-2 value-of-b-c-1 value-of-b-c-2"); c.Status.Outputs["got"] != want {
		t.Errorf("the plugin got other values: digest %v, want %s", c.Status.Outputs["got"], want)
	}
	if got := e.temporarySecrets(name); len(got) != 0 {
		t.Errorf("temporary Secrets of a final Run = %v, want none", got)
	}
}

// A Run may wait for its approval while the kernel is upgraded: the reference
// in its spec names the Secret, whatever name the kernel would choose now.
func TestARunWhoseTemporarySecretHasTheNameOfAnOlderKernelGetsItsValue(t *testing.T) {
	t.Parallel()
	e := newInputEnv(t)
	e.start()
	inputs := map[string]any{"a-b": "value-of-a-b-1", "do": "secret", "refs": []any{[]any{"a-b"}}, "outputs": map[string]any{"got": "{sum}"}}
	name := e.askRisky(inputs, func(ctx context.Context, tx *store.Tx, c run.Created, digest digestFunc, sealer *secret.Sealer) error {
		id := c.Record.Object.Metadata.Name
		now, older := run.TemporarySecretName(id, "/a-b"), id+"-input-a-b"
		rec, err := tx.Get(ctx, secretKey(now))
		if err != nil {
			return err
		}
		if err := tx.Delete(ctx, secretKey(now), rec.Object.Metadata.ResourceVersion); err != nil {
			return err
		}
		rec.Object.Metadata.Name, rec.Object.Metadata.UID, rec.Object.Metadata.ResourceVersion = older, "", ""
		if rec, err = tx.Create(ctx, rec, &store.Author{Principal: principal.Kernel, FieldManager: render.FieldManagerKernel}); err != nil {
			return err
		}
		if err := sealer.Put(ctx, tx, rec.Object.Metadata.UID, kinds.DefaultSecretKey, secret.NewValue([]byte("value-of-a-b-1"))); err != nil {
			return err
		}
		rc := c.Record
		in := rc.Object.Spec["inputs"].(map[string]any)
		in["a-b"] = map[string]any{"secret": older, "key": kinds.DefaultSecretKey}
		if rc.Object.Status["digest"], err = digest(in); err != nil {
			return err
		}
		_, err = tx.Update(ctx, rc, &store.Author{Principal: "user:budi", FieldManager: "test"})
		return err
	})
	if got := e.temporarySecrets(name); len(got) != 1 || got[0] != name+"-input-a-b" {
		t.Fatalf("temporary Secrets = %v, want the one of the older kernel", got)
	}
	e.approve(name)
	c := e.awaitPhase(name, kinds.PhaseSucceeded)
	if want := hexSum("value-of-a-b-1"); c.Status.Outputs["got"] != want {
		t.Errorf("the plugin got another value: digest %v, want %s", c.Status.Outputs["got"], want)
	}
	if got := e.temporarySecrets(name); len(got) != 0 {
		t.Errorf("temporary Secrets of a final Run = %v, want none", got)
	}
}
