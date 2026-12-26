package cli_test

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/up1x/up1x/cmd/up1x/internal/cli"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/value"
)

// audit returns the entries that up1x audit export writes with args, and
// checks that each stands on a line of its own.
func (w *ws) audit(args ...string) []store.AuditEntry {
	w.t.Helper()
	out := w.must(append([]string{"audit", "export"}, args...)...).stdout
	var entries []store.AuditEntry
	for line := range strings.Lines(out) {
		var e store.AuditEntry
		if err := value.Unmarshal([]byte(line), &e); err != nil || !strings.HasSuffix(line, "\n") {
			w.t.Fatalf("line %q is not an entry: %v", line, err)
		}
		if n := len(entries); n > 0 && e.Seq <= entries[n-1].Seq {
			w.t.Fatalf("entry %d follows entry %d", e.Seq, entries[n-1].Seq)
		}
		entries = append(entries, e)
	}
	return entries
}

// auditedWS is a workspace whose Machine m1 refers to the Secret plain, and
// has the action asroot, which asks for root.
func auditedWS(t *testing.T) *ws {
	t.Helper()
	w := newWS(t)
	w.write("up1x.yaml", strings.Replace(files()["up1x.yaml"], "spec: { size: 1 }", "spec: { size: 1, token: { secret: plain, key: value } }", 1)+
		"---\napiVersion: up1x.dev/v1alpha1\nkind: Secret\nmetadata: { name: plain }\nspec: {}\n", 0o600)
	def := files()["pkgs/machines/defs/machine.yaml"]
	def = strings.Replace(def, "size: { type: integer } } }", "size: { type: integer }, token: { type: object, x-up1x-ref: { kind: up1x.dev/Secret } } } }", 1)
	def = strings.ReplaceAll(def, "properties: { do:", "properties: { refs: { type: array }, fail: { type: string }, do:")
	w.write("pkgs/machines/defs/machine.yaml", def+
		"    - { name: asroot, traits: { effect: write, reversibility: reversible, idempotent: true, privilege: root } }\n", 0o600)
	const pkg = "pkgs/machines/up1x-package.yaml"
	w.write(pkg, strings.Replace(files()[pkg], "actions: true }", "actions: true }, permissions: [privileged]", 1), 0o600)
	w.must("trust")
	w.must("apply")
	return w
}

func TestAuditExportHoldsWhatRunsDidWithoutTheValuesOfSecrets(t *testing.T) {
	t.Parallel()
	w := auditedWS(t)
	const plain = "audited-secret-value"
	if r := w.up1x(opts{stdin: plain}, "secret", "set", "plain"); r.code != 0 {
		t.Fatalf("secret set = %d %q", r.code, r.stderr)
	}
	// The Run resolves the Secret and puts its value in its error.
	if r := w.up1x(opts{}, "run", "m/m1", "--with", "do=secret", "--with", "refs=[{secret: plain, key: value}]", "--with", "fail=boom {v}"); r.code != cli.ExitFailed {
		t.Fatalf("run of secret = %d %q %q, want 1", r.code, r.stdout, r.stderr)
	}
	resolving := name(w.lastRun())
	if r := w.up1x(opts{}, "run", "m/m1", "risky"); r.code != cli.ExitAwaiting {
		t.Fatalf("run risky = %d %q, want 4", r.code, r.stderr)
	}
	risky := name(w.lastRun())
	w.must("approve", risky)
	if r := w.up1x(opts{}, "run", "m/m1", "asroot"); r.code != cli.ExitAwaiting {
		t.Fatalf("run asroot = %d %q, want 4", r.code, r.stderr)
	}
	asRoot := name(w.lastRun())

	if out := w.must("audit", "export").stdout; strings.Contains(out, plain) {
		t.Errorf("the export holds the value of a Secret:\n%s", out)
	}
	all := w.audit()
	for what, is := range map[string]func(store.AuditEntry) bool{
		"the converge of the apply": func(e store.AuditEntry) bool {
			return e.Action == "apply" && e.Target.Name == "m1" && e.CreatedBy == "kernel" && e.Phase == "Succeeded"
		},
		"the approval": func(e store.AuditEntry) bool {
			return e.Run == risky && e.Answer != nil && e.Answer.SelfApproved && strings.HasPrefix(e.Answer.By, "user:")
		},
		"the value written": func(e store.AuditEntry) bool { return e.Run == "" && e.SecretValue != nil && e.Target.Name == "plain" },
		"the value resolved": func(e store.AuditEntry) bool {
			return e.Run == resolving && e.SecretResolve != nil && e.SecretResolve.Secret == "plain" && e.SecretResolve.Refused == ""
		},
	} {
		if !slices.ContainsFunc(all, is) {
			t.Errorf("no entry of %s in %+v", what, all)
		}
	}

	root := w.audit("--privileged")
	if len(root) == 0 {
		t.Error("no privileged entry, want those of the Run of asroot")
	}
	for _, e := range root {
		if e.Run != asRoot || e.Traits.Privilege != kinds.PrivilegeRoot {
			t.Errorf("privileged entry %+v, want only those of the Run %s", e, asRoot)
		}
	}
	of := w.audit("--run", risky[len(risky)-8:])
	if want := slices.DeleteFunc(slices.Clone(all), func(e store.AuditEntry) bool { return e.Run != risky }); len(of) == 0 || len(of) != len(want) {
		t.Errorf("%d entries of the Run %s, want %d", len(of), risky, len(want))
	}
	// The time of an entry, as the export writes it, is a bound of the next.
	at := all[len(all)/2].At
	before, since := w.audit("--until", at.Format(time.RFC3339Nano)), w.audit("--since", at.Format(time.RFC3339Nano))
	if len(before)+len(since) != len(all) || since[0].At.Before(at) || !before[len(before)-1].At.Before(at) {
		t.Errorf("%d entries until and %d since %v, want all %d in one of them", len(before), len(since), at, len(all))
	}
	if r := w.up1x(opts{env: []string{"CLAUDECODE=1"}}, "audit", "export"); r.code != 0 || r.stdout == "" {
		t.Errorf("export by an agent = %d %q, want it to work", r.code, r.stderr)
	}
}

func TestAuditExportEndsAfterAPluginAskedForASecretWithAHugeName(t *testing.T) {
	t.Parallel()
	w := auditedWS(t)
	for _, ref := range []string{"{secret: '{long}', key: value}", "{secret: plain, key: '{long}'}"} {
		if r := w.up1x(opts{}, "run", "m/m1", "--with", "do=secret", "--with", "refs=["+ref+"]"); r.code != cli.ExitFailed {
			t.Fatalf("run with %s = %d %q, want 1", ref, r.code, r.stderr)
		}
		run := name(w.lastRun())
		if !slices.ContainsFunc(w.audit(), func(e store.AuditEntry) bool {
			return e.Run == run && e.SecretResolve != nil && *e.SecretResolve == store.AuditSecretResolve{Refused: "InvalidParams"}
		}) {
			t.Errorf("the export holds no refused secret/resolve of the Run with %s, or what it asked for", ref)
		}
	}
}

func TestAuditExportOfManyPagesIsWhole(t *testing.T) {
	t.Parallel()
	w := applied(t)
	w.stopKernel()
	s, _ := w.openStore()
	// More than one message of the kernel can hold.
	const size = 64 << 10
	const many = jsonrpc.MaxMessageSize/size + 1
	first := store.AuditEntry{
		Run: "019b1d2e-0000-7000-8000-000000000001", Principal: "user:alice", CreatedBy: "user:alice", Surface: "cli", Action: "bulk",
		Target: store.AuditTarget{APIVersion: "machines.example.com/v1", Kind: "Machine", Name: "m1"}, Reason: strings.Repeat("x", size),
	}
	err := s.Tx(t.Context(), func(tx *store.Tx) error {
		for range many {
			if _, err := tx.AppendAudit(t.Context(), first); err != nil {
				return err
			}
		}
		return nil
	})
	if err := errors.Join(err, s.Close()); err != nil {
		t.Fatal(err)
	}
	got := w.audit("--run", first.Run)
	if len(got) != many || got[many-1].Seq != got[0].Seq+many-1 {
		t.Errorf("exported %d entries, want all %d in order", len(got), many)
	}
}

// fullDisk is an output that takes nothing.
type fullDisk struct{}

func (fullDisk) Write([]byte) (int, error) { return 0, errors.New("no space left on device") }

func TestAuditExportFailsWhenItCannotWrite(t *testing.T) {
	w := newWSInProcess(t)
	w.must("trust")
	w.must("apply")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	code := cli.Run(t.Context(), &cli.Env{
		Args: []string{"audit", "export", "-C", w.dir}, Stdin: strings.NewReader(""), Stdout: fullDisk{}, Stderr: &stderr,
		Environ: os.Environ(), Version: "1.0.0", Program: self, Keyring: secret.NoKeyring{},
	})
	if code != cli.ExitFailed || !strings.Contains(stderr.String(), "no space left") {
		t.Errorf("export to a full disk = %d %q, want 1 and why", code, stderr.String())
	}
}

func TestAuditExportUsage(t *testing.T) {
	t.Parallel()
	w := newWS(t)
	for _, args := range [][]string{
		{"audit"},
		{"audit", "list"},
		{"audit", "export", "more"},
		{"audit", "export", "-o", "yaml"},
		{"audit", "export", "--since", "yesterday"},
		{"audit", "export", "--until", ""},
		{"audit", "export", "--run", ""},
	} {
		if r := w.up1x(opts{}, args...); r.code != cli.ExitUsage {
			t.Errorf("up1x %s = %d %q, want 2", strings.Join(args, " "), r.code, r.stderr)
		}
	}
}

func TestAnApprovalNamesTheSecretsOfASpecAndNeverTheirValues(t *testing.T) {
	t.Parallel()
	w := auditedWS(t)
	const plain = "approved-secret-value"
	if r := w.up1x(opts{stdin: plain}, "secret", "set", "plain"); r.code != 0 {
		t.Fatalf("secret set = %d %q", r.code, r.stderr)
	}
	r := w.up1x(opts{terminal: true, stdin: "y\n"}, "run", "m/m1", "risky")
	if r.code != 0 || !strings.Contains(r.stderr, "\n    token:\n      key: \"value\"\n      secret: \"plain\"\n") {
		t.Errorf("run = %d %q, want the reference to the Secret", r.code, r.stderr)
	}
	if out := r.stderr + w.must("get", "inputs", "-o", "json").stdout; strings.Contains(out, plain) {
		t.Errorf("the approval holds the value: %q", out)
	}
}
