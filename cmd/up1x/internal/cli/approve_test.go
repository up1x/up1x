package cli_test

import (
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/up1x/up1x/cmd/up1x/internal/cli"
)

// question is what a command asks at the end about an approval.
const question = "? [y = yes, n = reject, Enter = later] "

func TestAnAnswerToAnApprovalMeansTheSameInEachCommand(t *testing.T) {
	t.Parallel()
	agent := []string{"CLAUDECODE=1"}
	for _, command := range []string{"run", "approve"} {
		t.Run(command, func(t *testing.T) {
			t.Parallel()
			w := newFleet(t)
			w.fleet("m1: { size: 1 }")
			w.must("apply")
			for typed, want := range map[string]struct {
				code, asked int
				phase       string
			}{
				"y\n":        {cli.ExitSucceeded, 1, "Succeeded"},
				"YES\n":      {cli.ExitSucceeded, 1, "Succeeded"},
				"n\n":        {cli.ExitDenied, 1, "Denied"},
				"No\n":       {cli.ExitDenied, 1, "Denied"},
				"\n":         {cli.ExitAwaiting, 1, "AwaitingInput"},
				"":           {cli.ExitAwaiting, 1, "AwaitingInput"}, // Ctrl+D
				"y":          {cli.ExitAwaiting, 1, "AwaitingInput"}, // Ctrl+D within a line
				"n":          {cli.ExitAwaiting, 1, "AwaitingInput"},
				"yeah\ny\n":  {cli.ExitSucceeded, 2, "Succeeded"},
				"later\nn\n": {cli.ExitDenied, 2, "Denied"},
				"q\n\n":      {cli.ExitAwaiting, 2, "AwaitingInput"},
			} {
				args := []string{"run", "machine/m1", "risky"}
				if command == "approve" {
					args = []string{"approve", w.awaited(w.up1x(opts{env: agent}, args...))}
				}
				r := w.up1x(opts{terminal: true, stdin: typed}, args...)
				run := name(w.lastRun())
				if phase, reason := w.runPhase(run); r.code != want.code || phase != want.phase || (phase == "Denied") != (reason == "Rejected") {
					t.Errorf("%s answered %q = %d and the Run is %s (%s), want %d and %s\n%s", command, typed, r.code, phase, reason, want.code, want.phase, r.stderr)
				}
				about, _, _ := strings.Cut(r.stderr, question)
				if strings.Contains(r.stdout, "Approve") || strings.Count(r.stderr, question) != want.asked || strings.Count(about, "\n  why: it cannot be undone\n") != 1 || strings.Count(about, "\n  spec:\n") != 1 {
					t.Errorf("%s answered %q printed %q, want the Run shown and %d questions", command, typed, r.stderr, want.asked)
				}
				later := strings.Contains(r.stderr, "Machine/m1 risky awaits approval (run/…") && strings.HasSuffix(r.stderr, "); run: up1x approve "+run+"\n")
				if later != (want.code == cli.ExitAwaiting) {
					t.Errorf("%s answered %q printed %q, want how to answer later only when that is left", command, typed, r.stderr)
				}
				if want.code != cli.ExitAwaiting {
					continue
				}
				if r := w.up1x(opts{terminal: true, stdin: "y\n"}, "approve", run); r.code != 0 || !strings.Contains(r.stderr, "Machine/m1 risky Succeeded") {
					t.Errorf("approve of what was left with %q = %d %q, want the Run to end", typed, r.code, r.stderr)
				}
			}
		})
	}
}

func TestApproveWithoutAQuestion(t *testing.T) {
	t.Parallel()
	w := newFleet(t)
	w.fleet("m1: { size: 1 }")
	w.must("apply")
	// Without a terminal the command itself is the answer.
	run := w.awaited(w.up1x(opts{}, "run", "machine/m1", "risky"))
	if r := w.must("approve", run); strings.Contains(r.stderr, question) {
		t.Errorf("approve without a terminal = %q, want no question", r.stderr)
	}
	// Nor is a rejection a question. It ends as a no to the question does, but for the exit code.
	told := func(r result) string {
		return regexp.MustCompile(`run/…[0-9a-f]+`).ReplaceAllString(r.stderr, "run/…")
	}
	run = w.awaited(w.up1x(opts{}, "run", "machine/m1", "risky"))
	_, no, _ := strings.Cut(told(w.up1x(opts{terminal: true, stdin: "n\n"}, "approve", run)), question)
	if !strings.HasPrefix(no, "Machine/m1 risky Denied (run/…)\n") {
		t.Errorf("approve answered with a no printed %q, want how the Run ended", no)
	}
	for _, terminal := range []bool{true, false} {
		run = w.awaited(w.up1x(opts{}, "run", "machine/m1", "risky"))
		if r := w.up1x(opts{terminal: terminal}, "approve", run, "--reject"); r.code != 0 || r.stdout != "" || told(r) != no {
			t.Errorf("approve --reject = %d %q %q, want 0 and %q", r.code, r.stdout, r.stderr, no)
		}
	}
}

func TestARunLeftForLaterIsWaitedForAsOneOfSomebodyElse(t *testing.T) {
	t.Parallel()
	w := newFleet(t)
	w.fleet("m1: { size: 1 }")
	w.must("apply")
	from := time.Now()
	r := w.up1x(opts{terminal: true, stdin: "\n"}, "run", "machine/m1", "risky", "--wait", "2s")
	if took := time.Since(from); r.code != cli.ExitAwaiting || took < 2*time.Second || strings.Count(r.stderr, question) != 1 {
		t.Errorf("run --wait 2s = %d after %s, want 4 once that is over and one question\n%s", r.code, took, r.stderr)
	}
}

func TestApproveOfAnApplyAsksAboutEachRun(t *testing.T) {
	t.Parallel()
	w := newFleet(t)
	entry, _, _ := strings.Cut(files()["up1x.yaml"], "---\n")
	const machine = "---\napiVersion: machines.example.com/v1\nkind: Machine\nmetadata: { name: %s }\nspec: { size: 1 }\n"
	const policy = "policies: [{ name: ask, kind: Machine, action: apply, approve: owner }]\n"
	w.write("up1x.yaml", entry+policy+strings.ReplaceAll(machine, "%s", "m1")+strings.ReplaceAll(machine, "%s", "m2"), 0o600)
	w.up1x(opts{}, "apply")
	spec, _ := w.lastRun()["spec"].(map[string]any)
	by, _ := spec["causedBy"].(map[string]any)["apply"].(map[string]any)
	id, _ := by["id"].(string)
	r := w.up1x(opts{terminal: true, stdin: "n\n\n"}, "approve", "--apply", id)
	if r.code != cli.ExitDenied || strings.Count(r.stdout, question) != 2 || strings.Count(r.stdout, "why: the Policy ask asks first\n") != 2 ||
		strings.Count(r.stdout, " apply Denied") != 1 || strings.Count(r.stdout, " apply awaits approval") != 1 {
		t.Errorf("approve --apply = %d %q %q, want two questions, the first Run denied and the second left", r.code, r.stdout, r.stderr)
	}
	r = w.up1x(opts{terminal: true, stdin: "y\n"}, "approve", w.awaited(result{code: cli.ExitAwaiting, stdout: r.stdout}))
	if r.code != 0 || !strings.Contains(r.stdout, " apply Succeeded") {
		t.Errorf("approve = %d %q %q, want the Run that was left to end", r.code, r.stdout, r.stderr)
	}
	// Those of an apply are rejected as each of them is.
	w.write("up1x.yaml", strings.ReplaceAll(entry+policy+strings.ReplaceAll(machine, "%s", "m1")+strings.ReplaceAll(machine, "%s", "m2"), "size: 1", "size: 2"), 0o600)
	w.up1x(opts{}, "apply")
	spec, _ = w.lastRun()["spec"].(map[string]any)
	by, _ = spec["causedBy"].(map[string]any)["apply"].(map[string]any)
	id, _ = by["id"].(string)
	if r := w.up1x(opts{}, "approve", "--apply", id, "--reject"); r.code != 0 || strings.Count(r.stdout, " apply Denied (run/…") != 2 {
		t.Errorf("approve --apply --reject = %d %q %q, want 0 and how both ended", r.code, r.stdout, r.stderr)
	}
}

func TestApproveOfARunOfAnApplySaysWhatTheApplyWould(t *testing.T) {
	t.Parallel()
	w := newFleet(t)
	entry, _, _ := strings.Cut(files()["up1x.yaml"], "---\n")
	w.write("up1x.yaml", entry+"policies: [{ name: ask, kind: Machine, action: apply, approve: owner }]\n"+
		"---\napiVersion: machines.example.com/v1\nkind: Machine\nmetadata: { name: m1 }\nspec: { size: 1, test: { do: log, lines: [from the plugin] } }\n", 0o600)
	r := w.must("approve", w.awaited(w.up1x(opts{}, "apply")))
	if !strings.Contains(r.stdout, "Machine/m1 apply Succeeded") || strings.Contains(r.stdout+r.stderr, "\nfrom the plugin\n") {
		t.Errorf("approve = %q %q, want how the Run ended and not its log", r.stdout, r.stderr)
	}
}

func TestApproveOfAPartFollowsTheApplyOfItsComposition(t *testing.T) {
	t.Parallel()
	w := newOnce(t)
	gate := filepath.Join(t.TempDir(), "gate")
	w.write("pkgs/machines/defs/crew.yaml", "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: crews.crews.example.com }\nspec:\n"+
		"  group: crews.example.com\n  names: { kind: Crew, plural: crews }\n  owner: { compose: true }\n"+
		"  versions: [{ name: v1, schema: { spec: { type: object } } }]\n  compose:\n"+
		"    - { id: one, template: { apiVersion: machines.example.com/v1, kind: Machine, spec: { size: 1, test: { do: wait, file: "+gate+" } } } }\n", 0o600)
	entry, _, _ := strings.Cut(files()["up1x.yaml"], "---\n")
	w.write("up1x.yaml", entry+"---\napiVersion: crews.example.com/v1\nkind: Crew\nmetadata: { name: c }\nspec: {}\n", 0o600)
	w.must("trust")
	r := w.cutOff(gate, "apply")
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r = w.up1x(opts{terminal: true, stdin: "retry\n"}, "approve", w.awaited(r))
	if r.code != 0 || strings.Count(r.stderr, "Machine/c-one apply Succeeded in ") != 1 || strings.Count(r.stderr, "Crew/c converge Succeeded in ") != 1 {
		t.Errorf("approve = %d %q %q, want the end of the part and of the whole", r.code, r.stdout, r.stderr)
	}
}

func TestOnAServerApproveWithoutANameAsksOnlyWhatIsTheCallersToAnswer(t *testing.T) {
	w := newWSInProcess(t)
	u, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	me := "user:" + u.Username
	w.write("up1x.yaml", strings.Replace(files()["up1x.yaml"], "name: shop }", "name: shop }\ngroups: { finance: [\"user:siti\"] }\npolicies:\n"+
		"  - { name: pay, kind: Machine, action: run, approve: finance }", 1)+
		"---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: mine }\nspec: { match: { kinds: [machines.example.com/Machine], actions: [exec] }, decision: require, "+
		"require: { input: { type: approval, from: [\""+me+"\"], selfApprove: true } } }\n"+
		"---\napiVersion: up1x.dev/v1alpha1\nkind: RoleBinding\nmetadata: { name: owners }\nspec: { role: owner, subjects: [\""+me+"\"] }\n", 0o600)
	w.serve()
	theirs := w.awaited(w.up1x(opts{}, "run", "machine/m1", "run"))
	if r := w.up1x(opts{terminal: true, stdin: "y\n"}, "approve"); r.code != 0 || r.stdout != "nothing awaits your answer\n" || r.stderr != "" {
		t.Errorf("approve = %d %q %q, want 0 and that nothing is theirs to answer", r.code, r.stdout, r.stderr)
	}
	mine := w.awaited(w.up1x(opts{}, "run", "machine/m1", "exec"))
	r := w.up1x(opts{terminal: true, stdin: "y\n"}, "approve")
	if r.code != 0 || strings.Count(r.stderr, question) != 1 || strings.Contains(r.stdout+r.stderr, theirs[len(theirs)-8:]) || strings.Contains(r.stderr, "NotAsked") {
		t.Errorf("approve = %d %q %q, want one question, about their own", r.code, r.stdout, r.stderr)
	}
	for run, want := range map[string]string{theirs: "AwaitingInput", mine: "Succeeded"} {
		if phase, _ := w.runPhase(run); phase != want {
			t.Errorf("the Run %s is %s, want %s", run, phase, want)
		}
	}
}
