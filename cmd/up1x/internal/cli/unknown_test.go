package cli_test

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/up1x/up1x/cmd/up1x/internal/cli"
	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/ids"
)

// newOnce is newFleet with the converge, and an action once, of a machine that may
// not run again by itself.
func newOnce(t *testing.T) *ws {
	t.Helper()
	w := newFleet(t)
	const machine = "pkgs/machines/defs/machine.yaml"
	data, err := os.ReadFile(filepath.Join(w.dir, machine))
	if err != nil {
		t.Fatal(err)
	}
	const once = "traits: { effect: write, reversibility: reversible, idempotent: false, privilege: user } }\n"
	before, apply, _ := strings.Cut(string(data), "    - { name: apply")
	line, after, _ := strings.Cut(apply, "\n")
	inputs, _, _ := strings.Cut(line, "traits:")
	w.write(machine, before+"    - { name: apply"+inputs+once+after+"    - { name: once"+inputs+once, 0o600)
	w.write("pkgs/machines/bin/plugin.json", `{"kinds": ["Machine"], "actions": ["apply", "remove", "run", "once"]}`, 0o600)
	w.must("trust")
	return w
}

// cutOff runs up1x with args and kills its kernel once the action of a Run holds
// gate, as a machine that goes down does.
func (w *ws) cutOff(gate string, args ...string) result {
	w.t.Helper()
	done := make(chan result, 1)
	go func() { done <- w.up1x(opts{}, args...) }()
	for ; ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(gate + ".started"); err == nil {
			break
		}
		if len(done) > 0 {
			w.t.Fatalf("up1x %v ended before the kernel was killed: %+v", args, <-done)
		}
	}
	loc, err := w.location()
	if err != nil {
		w.t.Fatal(err)
	}
	info, _, err := daemon.ReadInfo(loc.Dir)
	if err != nil {
		w.t.Fatal(err)
	}
	if err := syscall.Kill(info.PID, syscall.SIGKILL); err != nil {
		w.t.Fatal(err)
	}
	return <-done
}

func TestApproveTellsWhatBecameOfARunWhoseKernelWasKilled(t *testing.T) {
	t.Parallel()
	w := newOnce(t)
	w.fleet("m1: { size: 1 }")
	w.must("apply")
	agent := []string{"CLAUDECODE=1"}
	for _, tc := range []struct {
		answer, phase string
		code          int
	}{
		{"retry", "Succeeded", cli.ExitSucceeded},
		{"assume-succeeded", "Succeeded", cli.ExitSucceeded},
		{"assume-failed", "Failed", cli.ExitFailed},
	} {
		gate := filepath.Join(t.TempDir(), "gate")
		r := w.cutOff(gate, "run", "m/m1", "once", "--with", "do=wait", "--with", "file="+gate)
		run := w.awaited(r)
		if !strings.Contains(r.stderr, "outcome is not known") || strings.Contains(r.stderr, "awaits approval") {
			t.Errorf("run printed %q, want that the outcome is not known", r.stderr)
		}
		// The command that status names gives the answer.
		if out := w.must("status").stdout; !strings.Contains(out, "? waits for you\n      machine/m1 once ") || !strings.Contains(out, "   up1x approve "+run[len(run)-8:]+"\n") {
			t.Errorf("status printed %q, want the command that answers", out)
		}
		for name, o := range map[string]opts{"without a terminal": {stdin: tc.answer + "\n"}, "by an agent": {terminal: true, stdin: tc.answer + "\n", env: agent}} {
			if r := w.up1x(o, "approve", run); r.code != cli.ExitAwaiting || !strings.Contains(r.stderr, "run in a terminal: up1x approve "+run[len(run)-8:]) {
				t.Errorf("approve %s = %d %q %q, want 4 and the command to run", name, r.code, r.stdout, r.stderr)
			}
		}
		if r := w.up1x(opts{terminal: true}, "approve", run, "--reject"); r.code != cli.ExitUsage || !strings.Contains(r.stderr, "up1x cancel ") {
			t.Errorf("approve --reject = %d %q, want 2 and up1x cancel", r.code, r.stderr)
		}
		// No answer is the default, and one that is none is asked for again.
		for typed, asked := range map[string]int{"\n": 1, "": 1, tc.answer: 1, "retyr\n\n": 2} {
			r := w.up1x(opts{terminal: true, stdin: typed}, "approve", run)
			if r.code != cli.ExitAwaiting || strings.Count(r.stderr, "[retry/assume-succeeded/assume-failed]: ") != asked || !strings.Contains(r.stderr, "outcome is not known") || !strings.HasSuffix(r.stderr, "up1x approve "+run[len(run)-8:]+"\n") {
				t.Errorf("approve answered %q = %d %q, want 4 after %d questions, and the command that answers", typed, r.code, r.stderr, asked)
			}
		}
		if phase, _ := w.runPhase(run); phase != "AwaitingInput" {
			t.Fatalf("the Run is %s before it is answered", phase)
		}
		if err := os.WriteFile(gate, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		r = w.up1x(opts{terminal: true, stdin: tc.answer + "\n"}, "approve", run)
		if phase, _ := w.runPhase(run); r.code != tc.code || phase != tc.phase || !strings.Contains(r.stderr, "may have taken effect all the same") ||
			!strings.Contains(r.stderr, "[retry/assume-succeeded/assume-failed]: ") {
			t.Errorf("approve with %s = %d %q %q and the Run is %s, want %d and %s", tc.answer, r.code, r.stdout, r.stderr, phase, tc.code, tc.phase)
		}
	}
}

func TestApproveWithoutANameAsksWhatBecameOfARun(t *testing.T) {
	t.Parallel()
	w := newOnce(t)
	w.fleet("m1: { size: 1 }")
	w.must("apply")
	gate := filepath.Join(t.TempDir(), "gate")
	run := w.awaited(w.cutOff(gate, "run", "m/m1", "once", "--with", "do=wait", "--with", "file="+gate))
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	const asks = "[retry/assume-succeeded/assume-failed]: "
	for _, tc := range []struct {
		typed, phase string
		code         int
	}{
		{"\n", "AwaitingInput", cli.ExitAwaiting},
		{"retry\n", "Succeeded", cli.ExitSucceeded},
	} {
		r := w.up1x(opts{terminal: true, stdin: tc.typed}, "approve")
		if phase, _ := w.runPhase(run); r.code != tc.code || phase != tc.phase || strings.Count(r.stderr, asks) != 1 {
			t.Errorf("approve answered %q = %d %q %q and the Run is %s, want one question, %d and %s", tc.typed, r.code, r.stdout, r.stderr, phase, tc.code, tc.phase)
		}
	}
}

func TestApproveOfAnApplyAnswersItsApprovalsAndAsksWhatBecameOfTheOthers(t *testing.T) {
	t.Parallel()
	w := newOnce(t)
	gate := filepath.Join(t.TempDir(), "gate")
	w.fleet("m1: { size: 1, test: { do: wait, file: "+gate+" } }", "m3: { size: 1 }")
	r := w.cutOff(gate, "apply")
	if r.code != cli.ExitAwaiting || !strings.Contains(r.stdout, "  ? machine/m1 apply               was cut off, so its outcome is not known; up1x approve ") || !strings.Contains(r.stdout, "  ? machine/m3 apply               up1x approve ") {
		t.Fatalf("apply = %d %q %q, want both Runs to wait, each for its own", r.code, r.stdout, r.stderr)
	}
	spec, _ := w.lastRun()["spec"].(map[string]any)
	by, _ := spec["causedBy"].(map[string]any)["apply"].(map[string]any)
	id, _ := by["id"].(string)
	r = w.up1x(opts{terminal: true, stdin: "assume-succeeded\ny\n"}, "approve", "--apply", id)
	if r.code != 0 || !strings.Contains(r.stdout, "✓ machine/m1 apply") || !strings.Contains(r.stdout, "✓ machine/m3 apply") {
		t.Errorf("approve --apply = %d %q %q, want both to succeed", r.code, r.stdout, r.stderr)
	}
}

func TestRunSaysThatTheOutcomeIsNotKnownAsTheTimeoutPassed(t *testing.T) {
	t.Parallel()
	w := newOnce(t)
	const machine = "pkgs/machines/defs/machine.yaml"
	data, err := os.ReadFile(filepath.Join(w.dir, machine))
	if err != nil {
		t.Fatal(err)
	}
	w.write(machine, strings.Replace(string(data), "{ name: once", "{ name: once, timeout: 1s", 1), 0o600)
	w.must("trust")
	w.fleet("m1: { size: 1 }")
	w.must("apply")
	r := w.up1x(opts{}, "run", "m/m1", "once", "--with", "do=hang")
	if run := w.awaited(r); !strings.Contains(r.stderr, "its outcome is not known: it ran longer than its timeout of 1s; run in a terminal to say what became of it: up1x approve "+ids.Short(run, nil)+"\n") {
		t.Errorf("run = %d %q %q, want 4 and its timeout", r.code, r.stdout, r.stderr)
	}
}
