package cli_test

import (
	"strings"
	"testing"

	"github.com/up1x/up1x/cmd/up1x/internal/cli"
)

func TestApproveAtATerminalShowsTheRunAndThenAsks(t *testing.T) {
	t.Parallel()
	w := newFleet(t)
	w.fleet("m1: { size: 1 }")
	w.must("apply")
	run := w.awaited(w.up1x(opts{}, "run", "machine/m1", "risky"))
	for _, no := range []string{"n\n", "\n", ""} {
		r := w.up1x(opts{terminal: true, stdin: no}, "approve", run)
		about, _, asked := strings.Cut(r.stderr, "[y/N]")
		if r.code != cli.ExitAwaiting || !asked || !strings.Contains(about, "\n  why: it cannot be undone\n  spec:\n") || !strings.Contains(r.stderr, "--reject") {
			t.Errorf("approve answered %q = %d %q %q, want the Run shown, a question and how to reject it", no, r.code, r.stdout, r.stderr)
		}
		if phase, _ := w.runPhase(run); phase != "AwaitingInput" {
			t.Fatalf("the Run is %s after a no, want it to wait", phase)
		}
	}
	if r := w.up1x(opts{terminal: true, stdin: "y\n"}, "approve", run); r.code != 0 || !strings.Contains(r.stderr, "Machine/m1 risky Succeeded") {
		t.Errorf("approve = %d %q %q, want the Run to end", r.code, r.stdout, r.stderr)
	}
	// Without a terminal the command itself is the answer.
	run = w.awaited(w.up1x(opts{}, "run", "machine/m1", "risky"))
	if r := w.must("approve", run); strings.Contains(r.stderr, "[y/N]") {
		t.Errorf("approve without a terminal = %q, want no question", r.stderr)
	}
	// Nor is a rejection a question.
	run = w.awaited(w.up1x(opts{}, "run", "machine/m1", "risky"))
	if r := w.up1x(opts{terminal: true}, "approve", run, "--reject"); r.code != 0 || r.stdout+r.stderr != "" {
		t.Errorf("approve --reject = %d %q %q", r.code, r.stdout, r.stderr)
	}
}

func TestApproveOfAnApplyAsksAboutEachRun(t *testing.T) {
	t.Parallel()
	w := newFleet(t)
	entry, _, _ := strings.Cut(files()["up1x.yaml"], "---\n")
	const machine = "---\napiVersion: machines.example.com/v1\nkind: Machine\nmetadata: { name: %s }\nspec: { size: 1 }\n"
	w.write("up1x.yaml", entry+"policies: [{ name: ask, kind: Machine, action: apply, approve: owner }]\n"+strings.ReplaceAll(machine, "%s", "m1")+strings.ReplaceAll(machine, "%s", "m2"), 0o600)
	w.up1x(opts{}, "apply")
	spec, _ := w.lastRun()["spec"].(map[string]any)
	by, _ := spec["causedBy"].(map[string]any)["apply"].(map[string]any)
	id, _ := by["id"].(string)
	r := w.up1x(opts{terminal: true, stdin: "n\ny\n"}, "approve", "--apply", id)
	if r.code != cli.ExitAwaiting || strings.Count(r.stdout, "[y/N]") != 2 || strings.Count(r.stdout, "why: the Policy ask asks first\n") != 2 || strings.Count(r.stdout, "Succeeded") != 1 {
		t.Errorf("approve --apply = %d %q %q, want two questions, the second Run ended and the first left", r.code, r.stdout, r.stderr)
	}
	if out := w.must("get", "runs", "-o", "json").stdout; strings.Count(out, `"phase":"AwaitingInput"`) != 1 {
		t.Errorf("Runs = %s, want one that still waits", out)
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
