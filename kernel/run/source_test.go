package run_test

import (
	"bytes"
	"maps"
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
)

// vaultValue is the value that the Vault main keeps for the Secret vaulted.
const vaultValue = "vault-kept-value-0123456789"

// sourceFiles are secretFiles with a Vault, a kind of the plugin gadgets
// that implements the secret source Interface, a Policy that asks for an
// approval of every action of a Widget or a Vault, and more for the root
// files.
func sourceFiles(more string) map[string]string {
	files := secretFiles()
	files["pkgs/gadgets/defs/gadget.yaml"] = strings.Replace(files["pkgs/gadgets/defs/gadget.yaml"],
		"            peer:", "            test: { type: object }\n            peer:", 1)
	files["up1x.yaml"] = "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/widgets, ./pkgs/gadgets]\n" + more +
		"---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: ask }\nspec:\n" +
		"  match: { kinds: [widgets.example.com/Widget, gadgets.example.com/Vault] }\n" +
		"  decision: require\n  require: { input: { type: approval, from: [group:owner] } }\n"
	files["pkgs/gadgets/up1x-package.yaml"] = "package: { name: gadgets, version: 1.0.0 }\n" +
		"plugin: { type: exec, entry: bin/plugin, protocol: \"1\", roles: { kinds: [Gadget, Vault], actions: true } }\n" +
		"definitions: [\"defs/*.yaml\"]\n"
	files["pkgs/gadgets/defs/vault.yaml"] = `apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: vaults.gadgets.example.com }
spec:
  group: gadgets.example.com
  names: { kind: Vault, plural: vaults, singular: vault }
  owner: { plugin: gadgets }
  implements:
    - interface: secretsource.up1x.dev/v1
  versions:
    - name: v1
      served: true
      storage: true
      schema:
        spec:
          type: object
          properties:
            test: { type: object }
            token: { type: object, x-up1x-ref: { kind: up1x.dev/Secret } }
        status: { type: object }
  actions:
    - name: resolve
      inputs: { type: object, required: [secret, key], properties: { secret: { type: string }, key: { type: string } } }
      outputs: { type: object, required: [value], properties: { value: { type: string } } }
      traits: { effect: read, reversibility: reversible, idempotent: true, dryRun: true, privilege: user }
`
	return files
}

// sourceEnv runs Widgets whose plugin resolves Secrets that a Vault keeps.
type sourceEnv struct {
	*secretEnv
	// file holds the value the Vault main gives.
	file string
}

func newSourceEnv(t *testing.T, more string) *sourceEnv {
	t.Helper()
	return newSourceEnvWith(t, more, nil, func(v run.SecretValues) run.SecretValues { return v })
}

// newSourceEnvWith is newSourceEnv whose plugin has config too, and whose Invoker reads
// Secrets through what wrap gives.
func newSourceEnvWith(t *testing.T, more string, config map[string]any, wrap func(run.SecretValues) run.SecretValues) *sourceEnv {
	t.Helper()
	var values *secret.Values
	dir := t.TempDir()
	e := newInvokeEnv(t, invokeOptions{
		files: sourceFiles(more), config: config, actions: []string{"run", "quiet"}, gadgetKinds: []string{"Gadget", "Vault"},
		secrets: func(s *store.Store) run.SecretValues {
			values = secret.New(secret.Options{Store: s, Dir: dir, Keyring: secret.NoKeyring{}})
			return wrap(values)
		},
	})
	file := filepath.Join(t.TempDir(), "value")
	if err := os.WriteFile(file, []byte(vaultValue), 0o600); err != nil {
		t.Fatal(err)
	}
	return &sourceEnv{secretEnv: &secretEnv{invokeEnv: e, values: values, dir: dir}, file: file}
}

// vault stores the Vault name with spec, Ready when ready. A Vault
// without a spec gives the value of the file of e.
func (e *sourceEnv) vault(name string, ready bool, spec map[string]any) store.Record {
	e.t.Helper()
	if spec == nil {
		spec = map[string]any{"test": map[string]any{"do": "source", "file": e.file}}
	}
	rec := e.objectSpec("Vault", name, spec)
	if !ready {
		return rec
	}
	ctx := e.t.Context()
	err := e.store.Tx(ctx, func(tx *store.Tx) error {
		var err error
		rec, err = tx.Get(ctx, rec.Object.Key())
		if err != nil {
			return err
		}
		rec.Object.Status = object.SetCondition(rec.Object.Status, object.Condition{Type: render.ConditionReady, Status: object.ConditionTrue}, time.Now())
		rec, err = tx.Update(ctx, rec, nil)
		return err
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return rec
}

// sourceWorld stores the Vault main, Ready, the Secret vaulted it keeps,
// and the Widget w that refers to it.
func (e *sourceEnv) sourceWorld() store.Record {
	e.t.Helper()
	e.vault("main", true, nil)
	e.secret("vaulted", map[string]any{"source": map[string]any{"ref": "vault/main"}})
	return e.objectSpec("Widget", "w", map[string]any{"token": ref("vaulted", "value")})
}

// startAs creates a Run of action on target with inputs, at depth and
// through surface, and moves it to Running without judging it.
func (e *sourceEnv) startAs(target store.Record, inputs map[string]any, depth int, surface principal.Surface) string {
	e.t.Helper()
	res, err := kerneltest.Render(e.t, e.renderer, render.Input{Object: target.Object, Owners: kerneltest.RootOwned(target.Object)})
	if err != nil {
		e.t.Fatal(err)
	}
	ctx := e.t.Context()
	var name string
	err = e.store.Tx(ctx, func(tx *store.Tx) error {
		c, err := run.Create(ctx, tx, run.Request{
			Target: target, Render: res, Action: "run", Inputs: inputs,
			Principal: principal.Agent("budi"), CreatedBy: "agent:budi", Surface: surface,
			Depth: depth, Direct: true, PolicyDigest: e.set.Digest(),
		})
		if err != nil {
			return err
		}
		if _, err := run.Judge(ctx, tx, &c, policy.Decision{}, nil, time.Now()); err != nil {
			return err
		}
		name = c.Record.Object.Metadata.Name
		lease, err := tx.Acquire(ctx, store.ObjectKey(target.Object.Metadata.UID), "run/"+name, 0)
		if err != nil {
			return err
		}
		return run.Begin(ctx, tx, &c, &lease, time.Now())
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return name
}

// children returns the Runs that resolve values for the Run c.
func (e *sourceEnv) children(c run.Created) []run.Created {
	e.t.Helper()
	return e.runsWith(map[string]string{run.LabelResolvesFor: c.Record.Object.Metadata.Name})
}

// runsWith returns the Runs with labels, or every Run when labels is nil.
func (e *sourceEnv) runsWith(labels map[string]string) []run.Created {
	e.t.Helper()
	page, err := e.store.List(e.t.Context(), store.ListOptions{APIVersion: kinds.APIVersion, Kind: kinds.Run, Labels: labels})
	if err != nil {
		e.t.Fatal(err)
	}
	var out []run.Created
	for _, rec := range page.Items {
		c, err := run.Decode(rec)
		if err != nil {
			e.t.Fatal(err)
		}
		out = append(out, c)
	}
	return out
}

// useVaulted runs a Widget Run on w that resolves the key value of the
// Secret vaulted, logs it and outputs it.
func (e *sourceEnv) useVaulted(w store.Record) run.Created {
	e.t.Helper()
	return e.invoke(e.start(w, "run", map[string]any{
		"do": "secret", "refs": []any{ref("vaulted", "value")},
		"lines": []any{"got {v}"}, "outputs": map[string]any{"got": "{v}"},
	}))
}

func TestAValueFromASecretSourceIsResolvedByAChildRunAndMasked(t *testing.T) {
	t.Parallel()
	e := newSourceEnv(t, "")
	w := e.sourceWorld()
	parent := e.useVaulted(w)
	wantPhase(t, parent, kinds.PhaseSucceeded, "")
	// The plugin of the parent got the value: it gave it back masked.
	if got := parent.Status.Outputs["got"]; got != secret.Marker {
		t.Errorf("output = %v, want the value masked", got)
	}
	if log := e.logOf(parent); !strings.Contains(log, "got "+secret.Marker) || strings.Contains(log, vaultValue) {
		t.Errorf("log of the parent = %q, want the value masked", log)
	}
	children := e.children(parent)
	if len(children) != 1 {
		t.Fatalf("%d child Runs, want one", len(children))
	}
	child := children[0]
	wantPhase(t, child, kinds.PhaseSucceeded, "")
	if _, ok := child.Status.Outputs["value"]; ok {
		t.Errorf("the child stored its value: outputs %v", child.Status.Outputs)
	}
	if log := e.logOf(child); !strings.Contains(log, "giving vaulted/value: "+secret.Marker) || strings.Contains(log, vaultValue) {
		t.Errorf("log of the child = %q, want the value masked", log)
	}
	if child.Spec.Target.Kind != "Vault" || child.Spec.Target.Name != "main" || child.Spec.Action != "resolve" {
		t.Errorf("the child runs %s of %s %s, want resolve of Vault main", child.Spec.Action, child.Spec.Target.Kind, child.Spec.Target.Name)
	}
	if im := child.Spec.Implements; im == nil || im.Interface != "secretsource.up1x.dev/v1" || im.Action != "resolve" {
		t.Errorf("implements = %+v, want resolve of secretsource.up1x.dev/v1", im)
	}
	wantInputs := map[string]any{"secret": "vaulted", "key": "value"}
	if !maps.Equal(child.Spec.Inputs, wantInputs) {
		t.Errorf("inputs = %v, want %v", child.Spec.Inputs, wantInputs)
	}
	parentName := parent.Record.Object.Metadata.Name
	if child.Spec.ParentRun != parentName || child.Spec.IdempotencyKey != parentName+"/secret/vaulted/value/1" || child.Spec.CreatedBy != principal.Kernel {
		t.Errorf("parentRun %q, key %q, createdBy %q; want %s, %s/secret/vaulted/value/1 and kernel",
			child.Spec.ParentRun, child.Spec.IdempotencyKey, child.Spec.CreatedBy, parentName, parentName)
	}
	// Nothing of the store holds the value: not the outputs, the logs or
	// the audit log, nor any page of the store file.
	files, err := os.ReadDir(e.store.Workspace())
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		data, err := os.ReadFile(filepath.Join(e.store.Workspace(), f.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(data, []byte(vaultValue)) {
			t.Errorf("%s holds the value", f.Name())
		}
	}
	var audit bytes.Buffer
	if err := e.store.ExportAudit(t.Context(), &audit, store.AuditFilter{}); err != nil {
		t.Fatal(err)
	}
	entry := `"secretResolve":{"secret":"vaulted","key":"value","field":"/token","source":"vault/main","sourceRun":"` + child.Record.Object.Metadata.Name + `"}`
	if !strings.Contains(audit.String(), entry) || strings.Contains(audit.String(), vaultValue) {
		t.Errorf("audit log lacks %s, or holds the value:\n%s", entry, audit.String())
	}
	if !strings.Contains(audit.String(), `"run":"`+child.Record.Object.Metadata.Name+`"`) {
		t.Errorf("the child Run is not audited:\n%s", audit.String())
	}
}

func TestTheChildRunThatResolvesAValueInheritsItsParent(t *testing.T) {
	t.Parallel()
	e := newSourceEnv(t, "")
	w := e.sourceWorld()
	parent := e.invoke(e.startAs(w, map[string]any{"do": "secret", "refs": []any{ref("vaulted", "value")}}, 2, principal.MCP))
	wantPhase(t, parent, kinds.PhaseSucceeded, "")
	children := e.children(parent)
	if len(children) != 1 {
		t.Fatalf("%d child Runs, want one", len(children))
	}
	child := children[0]
	wantPhase(t, child, kinds.PhaseSucceeded, "")
	// The child only reads, at the depth of its parent, for the same
	// principal through the same surface.
	if child.Status.Traits.Complete().Effect != kinds.EffectRead {
		t.Errorf("effect = %s, want read", child.Status.Traits.Complete().Effect)
	}
	if child.Spec.Depth != 2 || child.Spec.Surface != string(principal.MCP) || child.Spec.Principal != "agent:budi" {
		t.Errorf("depth %d, surface %s, principal %s; want 2, mcp and agent:budi", child.Spec.Depth, child.Spec.Surface, child.Spec.Principal)
	}
	// A Policy asks for an approval of every action of a Vault, but the
	// child is not judged again: no Input was asked.
	page, err := e.store.List(t.Context(), store.ListOptions{APIVersion: kinds.APIVersion, Kind: kinds.Input})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 0 {
		t.Errorf("%d Inputs were asked, want none", len(page.Items))
	}
}

func TestRootFilesThatMakeResolveWriteDenyIt(t *testing.T) {
	t.Parallel()
	e := newSourceEnv(t, "traits: [{ kind: Vault, action: resolve, set: { effect: write } }]\n")
	w := e.sourceWorld()
	parent := e.useVaulted(w)
	wantRefused(t, parent, jsonrpc.CodeDenied, run.ReasonSecretSourceNotReadOnly)
	if n := len(e.runsWith(nil)); n != 1 {
		t.Errorf("%d Runs, want only the parent: no child Run is made", n)
	}
}

func TestResolveFromASecretSourceFailsNamingTheSecretAndTheSource(t *testing.T) {
	t.Parallel()
	e := newSourceEnv(t, "")
	e.vault("main", true, nil)
	e.vault("sealed", false, nil)
	e.vault("broken", true, map[string]any{"test": map[string]any{"do": "fail", "code": -32019, "reason": "ItemGone"}})
	e.objectSpec("Gadget", "plain", map[string]any{})
	for _, tc := range []struct {
		name, source, reason string
		code                 jsonrpc.Code
		child                bool
	}{
		{"missing", "vault/gone", run.ReasonSecretSourceNotFound, jsonrpc.CodeNotFound, false},
		{"unknown-kind", "safe/main", run.ReasonSecretSourceNotFound, jsonrpc.CodeNotFound, false},
		{"not-a-source", "gadget/plain", run.ReasonSecretSourceNotImplemented, jsonrpc.CodeInvalidInput, false},
		{"not-ready", "vault/sealed", run.ReasonSecretSourceNotReady, jsonrpc.CodeWaiting, false},
		{"failing", "vault/broken", run.ReasonSecretSourceFailed, -32019, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e.secret("s-"+tc.name, map[string]any{"source": map[string]any{"ref": tc.source}})
			target := e.objectSpec("Widget", "w-"+tc.name, map[string]any{"token": ref("s-"+tc.name, "value")})
			c := e.resolve(target, ref("s-"+tc.name, "value"))
			wantRefused(t, c, tc.code, tc.reason)
			if msg := c.Status.Error.Message; !strings.Contains(msg, "Secret s-"+tc.name) || !strings.Contains(msg, tc.source) {
				t.Errorf("message %q names neither the Secret nor the source", msg)
			}
			if got := len(e.children(c)); got != map[bool]int{false: 0, true: 1}[tc.child] {
				t.Errorf("%d child Runs", got)
			}
		})
	}
}

func TestAKeyTheSecretDoesNotDeclareIsRefusedBeforeAnyChildRun(t *testing.T) {
	t.Parallel()
	e := newSourceEnv(t, "")
	e.vault("main", true, nil)
	e.secret("vaulted", map[string]any{"source": map[string]any{"ref": "vault/main"}, "keys": []any{"token"}})
	w := e.objectSpec("Widget", "w", map[string]any{"token": ref("vaulted", "other")})
	c := e.resolve(w, ref("vaulted", "other"))
	wantRefused(t, c, jsonrpc.CodeNotFound, run.ReasonSecretKeyNotDeclared)
	if n := len(e.children(c)); n != 0 {
		t.Errorf("%d child Runs, want none", n)
	}
}

// The source of a value that a source resolves cannot be the source
// itself: the Vault loop holds the token it needs to reach its own store
// in a Secret that it keeps.
func TestASourceThatNeedsAValueOfItsOwnIsRefused(t *testing.T) {
	t.Parallel()
	e := newSourceEnv(t, "")
	e.secret("loop-token", map[string]any{"source": map[string]any{"ref": "vault/loop"}})
	e.vault("loop", true, map[string]any{
		"token": ref("loop-token", "value"),
		"test":  map[string]any{"do": "secret", "refs": []any{ref("loop-token", "value")}, "outputs": map[string]any{"value": "{v}"}},
	})
	w := e.objectSpec("Widget", "w", map[string]any{"token": ref("loop-token", "value")})
	c := e.resolve(w, ref("loop-token", "value"))
	wantRefused(t, c, jsonrpc.CodeDenied, run.ReasonSecretSourceFailed)
	children := e.children(c)
	if len(children) != 1 {
		t.Fatalf("%d child Runs, want one", len(children))
	}
	wantRefused(t, children[0], jsonrpc.CodeDenied, run.ReasonSecretSourceCycle)
}

// The plugin that needs the value may be the plugin of the source: the
// child Run is invoked on the same instance while the call of its parent
// waits for it.
func TestAPluginResolvesAValueThatItsOwnSourceKindKeeps(t *testing.T) {
	t.Parallel()
	e := newSourceEnv(t, "")
	e.vault("main", true, nil)
	e.secret("vaulted", map[string]any{"source": map[string]any{"ref": "vault/main"}})
	g := e.objectSpec("Gadget", "g", map[string]any{
		"identity": ref("vaulted", "value"),
		"test":     map[string]any{"do": "secret", "refs": []any{ref("vaulted", "value")}, "outputs": map[string]any{"got": "{v}"}},
	})
	c := e.invoke(e.start(g, "run", nil))
	wantPhase(t, c, kinds.PhaseSucceeded, "")
	if got := c.Status.Outputs["got"]; got != secret.Marker {
		t.Errorf("output = %v, want the value masked", got)
	}
	if children := e.children(c); len(children) != 1 || children[0].Status.Phase != kinds.PhaseSucceeded {
		t.Errorf("child Runs = %+v, want one that succeeded", children)
	} else if got := children[0].Record.Object.Metadata.Labels[run.LabelChildOf]; got != c.Record.Object.Metadata.Name {
		t.Errorf("the child Run is labelled a child of %q, want that of its parent", got)
	}
}

func TestTheChildRunStopsOnceItsParentEnded(t *testing.T) {
	t.Parallel()
	e := newSourceEnv(t, "")
	e.vault("main", true, map[string]any{"test": map[string]any{"do": "hang"}})
	e.secret("vaulted", map[string]any{"source": map[string]any{"ref": "vault/main"}})
	w := e.objectSpec("Widget", "w", map[string]any{"token": ref("vaulted", "value")})
	name := e.start(w, "run", map[string]any{"do": "secret", "refs": []any{ref("vaulted", "value")}})
	done := make(chan run.Created, 1)
	go func() { done <- e.invoke(name) }()
	deadline := time.Now().Add(patience)
	var child []run.Created
	for {
		child = e.runsWith(map[string]string{run.LabelResolvesFor: name})
		if len(child) == 1 && child[0].Status.Phase == kinds.PhaseRunning {
			if _, _, ok := e.invoker.Progress(child[0].Record.Object.Metadata.Name); ok {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("no child Run is being invoked: %+v", child)
		}
		time.Sleep(10 * time.Millisecond)
	}
	e.invoker.Cancel(t.Context(), name)
	parent := <-done
	if parent.Status.Phase == kinds.PhaseSucceeded {
		t.Errorf("the parent succeeded without its value")
	}
	// The call of the parent ends with it; the child is stopped then.
	for {
		ended := e.children(parent)
		if len(ended) == 1 && ended[0].Status.Phase == kinds.PhaseCancelled {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("child Runs = %+v, want one Cancelled", ended)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestAChildRunThatResolvedAValueForAStoppedKernelIsCancelled(t *testing.T) {
	t.Parallel()
	e := newSourceEnv(t, "")
	vault := e.vault("main", true, nil)
	w := e.objectSpec("Widget", "w", map[string]any{})
	parent := e.start(w, "run", nil)
	res, err := kerneltest.Render(t, e.renderer, render.Input{Object: vault.Object, Owners: kerneltest.RootOwned(vault.Object)})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	var name string
	err = e.store.Tx(ctx, func(tx *store.Tx) error {
		c, err := run.Create(ctx, tx, run.Request{
			Target: vault, Render: res, Action: "resolve", Inputs: map[string]any{"secret": "vaulted", "key": "value"},
			Internal: parent + "/secret/vaulted/value", ParentRun: parent, Resolves: true,
			Principal: principal.User("budi"), CreatedBy: principal.Kernel, Surface: principal.CLI, PolicyDigest: e.set.Digest(),
		})
		if err != nil {
			return err
		}
		if _, err := run.Judge(ctx, tx, &c, policy.Decision{}, nil, time.Now()); err != nil {
			return err
		}
		name = c.Record.Object.Metadata.Name
		return run.Begin(ctx, tx, &c, nil, time.Now())
	})
	if err != nil {
		t.Fatal(err)
	}
	x := run.NewExecutor(run.ExecutorOptions{Store: e.store, Invoker: e.invoker})
	if err := x.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	for _, c := range e.runsWith(nil) {
		if c.Record.Object.Metadata.Name == name && c.Status.Phase != kinds.PhaseCancelled {
			t.Errorf("the child Run is %s, want Cancelled", c.Status.Phase)
		}
	}
}

func TestTheSameKeyResolvedTwiceInOneInvokeGivesTheValueTwice(t *testing.T) {
	t.Parallel()
	e := newSourceEnv(t, "")
	w := e.sourceWorld()
	parent := e.invoke(e.start(w, "run", map[string]any{
		"do": "secret", "refs": []any{ref("vaulted", "value"), ref("vaulted", "value")},
		"outputs": map[string]any{"got": "{v}"},
	}))
	wantPhase(t, parent, kinds.PhaseSucceeded, "")
	children := e.children(parent)
	if len(children) != 2 {
		t.Fatalf("%d child Runs, want two", len(children))
	}
	keys := map[string]bool{}
	for _, c := range children {
		wantPhase(t, c, kinds.PhaseSucceeded, "")
		keys[c.Spec.IdempotencyKey] = true
	}
	if len(keys) != 2 {
		t.Errorf("the child Runs share their key: %v", keys)
	}
}

// The log of a child that resolves a value is held up to a bound, before the kernel
// knows the value: what the bound cuts must not show the start of it, nor half a
// character.
func TestAChildWhoseLogIsCutShowsNoPieceOfTheValue(t *testing.T) {
	t.Parallel()
	const value, bound = "leaked-value-0123456789", 1 << 20
	for name, tail := range map[string]string{"the value": value[:10], "a character": "€"[:2]} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newSourceEnv(t, "")
			text := strings.Repeat("a", bound-len(tail)) + value
			if name == "a character" {
				text = strings.Repeat("a", bound-len(tail)) + "€ and more"
			}
			e.vault("main", true, map[string]any{"test": map[string]any{"do": "secret", "chunks": []any{text}, "outputs": map[string]any{"value": value}}})
			e.secret("vaulted", map[string]any{"source": map[string]any{"ref": "vault/main"}})
			w := e.objectSpec("Widget", "w", map[string]any{"token": ref("vaulted", "value")})
			c := e.resolve(w, ref("vaulted", "value"))
			wantPhase(t, c, kinds.PhaseSucceeded, "")
			log := e.logOf(e.children(c)[0])
			if rest := strings.TrimLeft(log, "a"); rest != "" || len(log) < bound/2 {
				t.Errorf("log of the child is %d bytes and ends in %q, want nothing after the text before the cut", len(log), rest)
			}
		})
	}
}

// A child that writes to its log and then gives no value may have written
// a value the kernel never learned: its log is withheld.
func TestAChildThatGivesNoValueWritesNoLogOfItsOwn(t *testing.T) {
	t.Parallel()
	const leaked = "leaked-value-0123456789"
	for name, test := range map[string]map[string]any{
		"fails":           {"do": "secret", "lines": []any{"value " + leaked}, "fail": "no such item"},
		"gives no output": {"do": "log", "lines": []any{"value " + leaked}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newSourceEnv(t, "")
			e.vault("main", true, map[string]any{"test": test})
			e.secret("vaulted", map[string]any{"source": map[string]any{"ref": "vault/main"}})
			w := e.objectSpec("Widget", "w", map[string]any{"token": ref("vaulted", "value")})
			c := e.resolve(w, ref("vaulted", "value"))
			wantPhase(t, c, kinds.PhaseFailed, run.ReasonSecretSourceFailed)
			children := e.children(c)
			if len(children) != 1 {
				t.Fatalf("%d child Runs, want one", len(children))
			}
			log := e.logOf(children[0])
			if strings.Contains(log, leaked) || !strings.Contains(log, "withheld") {
				t.Errorf("log of the child = %q, want it withheld", log)
			}
		})
	}
}

func TestRootFilesThatMakeResolveNeedRootDenyIt(t *testing.T) {
	t.Parallel()
	e := newSourceEnv(t, "traits: [{ kind: Vault, action: resolve, set: { privilege: root } }]\n")
	w := e.sourceWorld()
	parent := e.useVaulted(w)
	wantRefused(t, parent, jsonrpc.CodeDenied, run.ReasonSecretSourceNeedsRoot)
	if retryable := parent.Status.Error.Retryable; retryable {
		t.Error("the refusal is retryable, want it permanent")
	}
	if n := len(e.children(parent)); n != 0 {
		t.Errorf("%d child Runs, want none", n)
	}
}
