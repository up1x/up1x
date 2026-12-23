package cli_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/up1x/up1x/cmd/up1x/internal/cli"
	"github.com/up1x/up1x/kernel/secret"
)

// secrets is the workspace with a Secret without keys, plain, and one
// with the key token, api, trusted and applied.
func secrets(t *testing.T) *ws {
	t.Helper()
	w := newWS(t)
	w.write("up1x.yaml", files()["up1x.yaml"]+
		"---\napiVersion: up1x.dev/v1alpha1\nkind: Secret\nmetadata: { name: plain }\nspec: {}\n"+
		"---\napiVersion: up1x.dev/v1alpha1\nkind: Secret\nmetadata: { name: api }\nspec: { keys: [token] }\n", 0o600)
	w.must("trust")
	w.must("apply")
	return w
}

// keyFile returns the path of the key file of the store of w.
func (w *ws) keyFile() string {
	w.t.Helper()
	loc, err := w.location()
	if err != nil {
		w.t.Fatal(err)
	}
	return filepath.Join(loc.Dir, secret.KeyFile)
}

func TestSecretSetReadsStandardInputWithoutItsLineEnd(t *testing.T) {
	t.Parallel()
	w := secrets(t)
	const plain = "stdin-secret-value"
	r := w.up1x(opts{stdin: plain + "\n"}, "secret", "set", "plain")
	if r.code != cli.ExitSucceeded || !strings.Contains(r.stdout, "secret/plain key value set") {
		t.Fatalf("secret set = %d %q %q, want key value set", r.code, r.stdout, r.stderr)
	}
	for _, out := range []string{w.must("get", "secret/plain", "-o", "json").stdout, w.must("get", "secret/plain", "-o", "yaml").stdout} {
		if strings.Contains(out, plain) {
			t.Errorf("get prints the value: %s", out)
		}
	}
}

func TestSecretSetNeedsADeclaredKey(t *testing.T) {
	t.Parallel()
	w := secrets(t)
	r := w.up1x(opts{stdin: "v"}, "secret", "set", "api")
	if r.code != cli.ExitUsage || !strings.Contains(r.stderr, "token") {
		t.Errorf("secret set without --key = %d %q, want a usage error naming token", r.code, r.stderr)
	}
	r = w.up1x(opts{stdin: "v"}, "secret", "set", "api", "--key", "other")
	if r.code != cli.ExitUsage || !strings.Contains(r.stderr, "token") {
		t.Errorf("secret set --key other = %d %q, want a usage error naming token", r.code, r.stderr)
	}
	if r := w.up1x(opts{stdin: "v"}, "secret", "set", "api", "--key", "token"); r.code != cli.ExitSucceeded {
		t.Errorf("secret set --key token = %d %q", r.code, r.stderr)
	}
}

func TestSecretSetPromptsWithoutEchoOnATerminal(t *testing.T) {
	t.Parallel()
	w := secrets(t)
	typed := "typed-at-the-prompt"
	r := w.up1x(opts{hidden: &typed}, "secret", "set", "plain")
	if r.code != cli.ExitSucceeded || !strings.Contains(r.stderr, "Value of secret/plain key value:") {
		t.Errorf("secret set on a terminal = %d %q %q, want a prompt on stderr", r.code, r.stdout, r.stderr)
	}
	if strings.Contains(r.stdout+r.stderr, typed) {
		t.Errorf("the typed value is shown: %q %q", r.stdout, r.stderr)
	}
	if r.hiddenKept {
		t.Error("the typed value was not cleared from memory")
	}
	// An agent is never prompted.
	r = w.up1x(opts{hidden: &typed, env: []string{"CLAUDECODE=1"}}, "secret", "set", "plain")
	if r.code != cli.ExitUsage {
		t.Errorf("secret set by an agent on a terminal = %d %q, want a usage error", r.code, r.stderr)
	}
}

func TestAnAgentSetsASecretOnStandardInput(t *testing.T) {
	t.Parallel()
	w := secrets(t)
	r := w.up1x(opts{stdin: "agent-value", env: []string{"CLAUDECODE=1"}}, "secret", "set", "plain")
	if r.code != cli.ExitSucceeded {
		t.Errorf("secret set by an agent = %d %q", r.code, r.stderr)
	}
}

func TestSecretSetTakesNoValueAsAnArgument(t *testing.T) {
	t.Parallel()
	w := secrets(t)
	if r := w.up1x(opts{stdin: "v"}, "secret", "set", "plain", "the-value"); r.code != cli.ExitUsage {
		t.Errorf("secret set with a value argument = %d, want a usage error", r.code)
	}
	if r := w.up1x(opts{stdin: "\n"}, "secret", "set", "plain"); r.code != cli.ExitUsage {
		t.Errorf("secret set of an empty value = %d, want a usage error", r.code)
	}
}

func TestDoctorWarnsOfAKeyFile(t *testing.T) {
	t.Parallel()
	w := secrets(t)
	// The Secrets have no value yet, which doctor warns of too.
	if r := w.up1x(opts{}, "doctor"); strings.Contains(r.stdout, "key of the store") {
		t.Errorf("doctor before any key = %q, want no warning of a key file", r.stdout)
	}
	// The kernel of these tests has no keyring, so the key goes to a file.
	w.up1x(opts{stdin: "v"}, "secret", "set", "plain")
	path := w.keyFile()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("key file mode %04o, want 0600", fi.Mode().Perm())
	}
	r := w.up1x(opts{}, "doctor")
	if r.code != cli.ExitFailed || !strings.Contains(r.stdout, "warning: the key of the store is in the file "+path) {
		t.Errorf("doctor = %d %q, want a warning of the key file", r.code, r.stdout)
	}

	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	r = w.up1x(opts{}, "doctor")
	if !strings.Contains(r.stdout, "mode 0644") {
		t.Errorf("doctor with a key file others read = %q, want a warning of its mode", r.stdout)
	}
	w.stopKernel()
	r = w.up1x(opts{stdin: "v"}, "secret", "set", "plain")
	if r.code == cli.ExitSucceeded || !strings.Contains(r.stderr, "0600") {
		t.Errorf("secret set with a key file others read = %d %q, want it refused", r.code, r.stderr)
	}
}

func TestDoctorWarnsOfShortSecretValuesWithoutShowingThem(t *testing.T) {
	t.Parallel()
	w := secrets(t)
	set := func(stdin string, args ...string) {
		t.Helper()
		if r := w.up1x(opts{stdin: stdin}, append([]string{"secret", "set"}, args...)...); r.code != cli.ExitSucceeded {
			t.Fatalf("secret set %v = %d %q", args, r.code, r.stderr)
		}
	}
	set("pin1", "plain")
	set("a-long-enough-token", "api", "--key", "token")
	r := w.up1x(opts{}, "doctor")
	if r.code != cli.ExitFailed || !strings.Contains(r.stdout, "shorter than 6 characters") ||
		!strings.Contains(r.stdout, "plain/value") || strings.Contains(r.stdout, "api/token") {
		t.Errorf("doctor = %d %q, want a warning that names plain/value only", r.code, r.stdout)
	}
	if strings.Contains(r.stdout, "pin1") {
		t.Errorf("doctor shows the value: %q", r.stdout)
	}
	set("a-longer-value", "plain")
	if r := w.up1x(opts{}, "doctor"); strings.Contains(r.stdout, "shorter than") {
		t.Errorf("doctor after a long value = %q", r.stdout)
	}
}

func TestALostKeyFailsSecretSetAndNoNewKeyIsMade(t *testing.T) {
	t.Parallel()
	w := secrets(t)
	if r := w.up1x(opts{stdin: "v"}, "secret", "set", "plain"); r.code != cli.ExitSucceeded {
		t.Fatalf("secret set = %d %q", r.code, r.stderr)
	}
	path := w.keyFile()
	w.stopKernel()
	if err := os.Rename(path, path+".lost"); err != nil {
		t.Fatal(err)
	}
	r := w.up1x(opts{stdin: "v"}, "secret", "set", "plain")
	if r.code == cli.ExitSucceeded || !strings.Contains(r.stderr, "no new key is made") {
		t.Errorf("secret set without the key = %d %q, want a clear error", r.code, r.stderr)
	}
	if _, err := os.Stat(path); err == nil {
		t.Error("a new key file was made")
	}
}
