package cli_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/up1x/up1x/cmd/up1x/internal/cli"
)

// machines is the workspace of files, trusted and applied.
func machines(t *testing.T) *ws {
	t.Helper()
	w := newWS(t)
	for name, data := range files() {
		w.write(name, data, 0o600)
	}
	w.must("trust")
	w.must("apply")
	return w
}

// lastRun returns the newest Run of the workspace w.
func (w *ws) lastRun() map[string]any {
	w.t.Helper()
	var page struct{ Items []map[string]any }
	if err := json.Unmarshal([]byte(w.must("get", "runs", "-o", "json").stdout), &page); err != nil {
		w.t.Fatal(err)
	}
	list := page.Items
	if len(list) == 0 {
		w.t.Fatal("no Run")
	}
	newest := list[0]
	for _, r := range list {
		if name(r) > name(newest) {
			newest = r
		}
	}
	return newest
}

func name(obj map[string]any) string {
	meta, _ := obj["metadata"].(map[string]any)
	s, _ := meta["name"].(string)
	return s
}

func TestASensitiveInputReachesTheRunOnlyAsAReference(t *testing.T) {
	t.Parallel()
	w := machines(t)
	const plain = "cli-sensitive-token-1"
	if r := w.up1x(opts{}, "run", "m/m1", "--with", "token="+plain); r.code != cli.ExitSucceeded {
		t.Fatalf("run --with token = %d %q %q", r.code, r.stdout, r.stderr)
	}
	run := w.lastRun()
	spec, _ := run["spec"].(map[string]any)
	in, _ := spec["inputs"].(map[string]any)
	ref, _ := in["token"].(map[string]any)
	secretName, _ := ref["secret"].(string)
	if secretName == "" || ref["key"] != "value" {
		t.Fatalf("spec.inputs.token = %v, want a reference {secret, key}", in["token"])
	}
	out := w.must("get", "run/"+name(run), "-o", "json").stdout
	if strings.Contains(out, plain) {
		t.Errorf("the Run holds the value: %s", out)
	}
	// The temporary Secret goes once the Run has ended.
	if r := w.up1x(opts{}, "get", "secret/"+secretName); r.code == cli.ExitSucceeded {
		t.Errorf("get secret/%s = %d %q, want it gone after the Run ended", secretName, r.code, r.stdout)
	}
}

func TestApproveAnswersASecretOnlyAtAHiddenPrompt(t *testing.T) {
	t.Parallel()
	w := machines(t)
	r := w.up1x(opts{}, "run", "m/m1", "--with", "do=ask", "--with", "input={type: secret, prompt: PIN}")
	if r.code != cli.ExitAwaiting {
		t.Fatalf("run that asks for a secret = %d %q %q, want %d", r.code, r.stdout, r.stderr, cli.ExitAwaiting)
	}
	id := name(w.lastRun())
	// Without a terminal, approve does not wait and reads nothing.
	const piped = "piped-secret-never-read"
	r = w.up1x(opts{stdin: piped + "\n"}, "approve", id)
	if r.code != cli.ExitAwaiting || !strings.Contains(r.stderr, "up1x approve") {
		t.Errorf("approve without a terminal = %d %q %q, want %d and the approve command", r.code, r.stdout, r.stderr, cli.ExitAwaiting)
	}
	if out := w.must("get", "run/"+id, "-o", "json").stdout; !strings.Contains(out, `"AwaitingInput"`) {
		t.Errorf("the Run after approve without a terminal: %s, want it still AwaitingInput", out)
	}
	// At a terminal, the secret is typed at a hidden prompt.
	typed := "typed-pin-24680"
	r = w.up1x(opts{terminal: true, hidden: &typed}, "approve", id)
	if r.code != cli.ExitSucceeded || !strings.Contains(r.stderr, "PIN: ") {
		t.Fatalf("approve at a terminal = %d %q %q, want success after the prompt PIN", r.code, r.stdout, r.stderr)
	}
	if strings.Contains(r.stdout+r.stderr, typed) {
		t.Errorf("the typed secret is shown: %q %q", r.stdout, r.stderr)
	}
	if r.hiddenKept {
		t.Error("the typed secret was not cleared from memory")
	}
	out := w.must("get", "run/"+id, "-o", "json").stdout
	if strings.Contains(out, typed) || !strings.Contains(out, `"resolvedLength": 15`) && !strings.Contains(out, `"resolvedLength":15`) {
		t.Errorf("the Run after the answer: %s, want the plugin to resolve 15 bytes and no value", out)
	}
}

func TestApproveAnswersATextAtAPrompt(t *testing.T) {
	t.Parallel()
	w := machines(t)
	r := w.up1x(opts{}, "run", "m/m1", "--with", "do=ask", "--with", "input={type: text, prompt: Name}")
	if r.code != cli.ExitAwaiting {
		t.Fatalf("run that asks for a text = %d %q %q", r.code, r.stdout, r.stderr)
	}
	id := name(w.lastRun())
	r = w.up1x(opts{terminal: true, stdin: "shop-eu\n"}, "approve", id)
	if r.code != cli.ExitSucceeded || !strings.Contains(r.stderr, "Name: ") {
		t.Fatalf("approve a text = %d %q %q", r.code, r.stdout, r.stderr)
	}
	if out := w.must("get", "run/"+id, "-o", "json").stdout; !strings.Contains(out, "shop-eu") {
		t.Errorf("the Run after the answer: %s, want the answer in its outputs", out)
	}
}

// TestATextInputOfAKindWithInputsOfItsOwnIsWhatWasTyped gives the inputs that the
// Definition of a kind declares, rather than the object.
func TestATextInputOfAKindWithInputsOfItsOwnIsWhatWasTyped(t *testing.T) {
	t.Parallel()
	w := machines(t)
	for typed, want := range map[string]any{"file=1.0": "1.0", "file=007": "007", "succeedAt=3": 3.0} {
		w.must("run", "m/m1", "--with", typed)
		spec, _ := w.lastRun()["spec"].(map[string]any)
		in, _ := spec["inputs"].(map[string]any)
		key, _, _ := strings.Cut(typed, "=")
		if in[key] != want {
			t.Errorf("--with %s gave the inputs %v, want %v", typed, in, want)
		}
	}
	// The value of a Secret that is there already may be named in place of a text.
	w.write("up1x.yaml", files()["up1x.yaml"]+"---\napiVersion: up1x.dev/v1alpha1\nkind: Secret\nmetadata: { name: gh }\nspec: {}\n", 0o600)
	w.must("apply")
	if r := w.up1x(opts{stdin: "s3cret-value"}, "secret", "set", "gh"); r.code != cli.ExitSucceeded {
		t.Fatalf("secret set = %d %q", r.code, r.stderr)
	}
	w.must("run", "m/m1", "--with", "token={secret: gh, key: value}")
	spec, _ := w.lastRun()["spec"].(map[string]any)
	in, _ := spec["inputs"].(map[string]any)
	if ref, _ := in["token"].(map[string]any); ref["secret"] != "gh" {
		t.Errorf("--with token={secret: gh, key: value} gave the inputs %v, want the reference", in)
	}
	r := w.up1x(opts{}, "run", "m/m1", "nope")
	if want := "its actions: apply, run, exec, risky; to give an input, run: up1x -C " + w.dir + " run m/m1 --with <name>=<value>"; r.code != cli.ExitUsage || !strings.Contains(r.stderr, want) {
		t.Errorf("run m/m1 nope = %d %q, want %q", r.code, r.stderr, want)
	}
}
