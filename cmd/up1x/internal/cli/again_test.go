package cli_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/up1x/up1x/cmd/up1x/internal/cli"
)

func TestACommandAgainWaitsForTheRunThatIsThere(t *testing.T) {
	t.Parallel()
	w := newStoppable(t)
	w.machines("m1: { size: 2 }", "m2: { size: 1 }")
	entry := filepath.Join(w.dir, "up1x.yaml")
	data, err := os.ReadFile(entry)
	if err != nil {
		t.Fatal(err)
	}
	const free = "policies: ["
	w.write("up1x.yaml", strings.Replace(string(data), free, free+"{ name: ask, kind: Machine, action: apply, approve: owner }, { name: ask-remove, kind: Machine, action: remove, approve: owner }, ", 1), 0o600)
	for _, tc := range []struct {
		args []string
		// action is that of the Run, and dry the flag of a dry run, if any.
		action, dry string
	}{
		{args: []string{"apply"}, action: "apply", dry: "--dry-run"},
		{args: []string{"stop", "m/m1"}, action: "apply"},
		{args: []string{"delete", "m/m1"}, action: "remove", dry: "--dry-run"},
	} {
		what := strings.Join(tc.args, " ")
		name := w.awaited(w.up1x(opts{}, tc.args...))
		n := len(w.runsOf("m1", tc.action))
		if tc.dry != "" {
			if r := w.must(append(tc.args, tc.dry)...); strings.Contains(r.stdout+r.stderr, "approve") || strings.Contains(r.stdout+r.stderr, "run/") {
				t.Errorf("a dry run of %s again = %q %q, want no Run named", what, r.stdout, r.stderr)
			}
		}
		r := w.up1x(opts{}, tc.args...)
		if got := w.awaited(r); got != name {
			t.Errorf("%s again awaits %s, want %s", what, got, name)
		}
		if after := len(w.runsOf("m1", tc.action)); after != n {
			t.Errorf("%s again made %d Runs more", what, after-n)
		}
	}
	// Its first Run is still there to answer.
	r := w.up1x(opts{terminal: true, stdin: "y\ny\n"}, "delete", "m/m1")
	if r.code != cli.ExitSucceeded || !strings.Contains(r.stdout+r.stderr, "✓ machine/m1 remove") || len(w.runsOf("m1", "remove")) != 1 {
		t.Errorf("delete again on a terminal = %d %q %q, want the question, and 0", r.code, r.stdout, r.stderr)
	}
}

func TestAnApplyAgainOnATerminalAsksForTheSameApproval(t *testing.T) {
	t.Parallel()
	w := newFleet(t)
	w.fleet("m3: { size: 1 }")
	w.awaited(w.up1x(opts{}, "apply"))
	r := w.up1x(opts{terminal: true, stdin: "y\n"}, "apply")
	if r.code != cli.ExitSucceeded || strings.Count(r.stdout+r.stderr, question) != 1 || !strings.Contains(r.stdout, "✓ machine/m3 apply") {
		t.Errorf("apply again = %d %q %q, want one question, and 0", r.code, r.stdout, r.stderr)
	}
	if n := len(w.runsOf("m3", "apply")); n != 1 {
		t.Errorf("%d converges, want 1", n)
	}
	if r := w.must("apply"); r.stdout != "✓ nothing to change in 2 objects\n" {
		t.Errorf("apply once it succeeded printed %q, want no changes", r.stdout)
	}
}

func TestAnApplyAgainEndsAsTheRunThatIsRunning(t *testing.T) {
	t.Parallel()
	for ends, succeeds := range map[string]bool{"which succeeds": true, "which is cancelled": false} {
		t.Run(ends, func(t *testing.T) {
			t.Parallel()
			w := newFleet(t)
			gate := filepath.Join(t.TempDir(), "gate")
			w.fleet("m1: { size: 1, test: { do: wait, file: " + gate + " } }")
			first, again := make(chan result, 1), make(chan result, 1)
			go func() { first <- w.up1x(opts{}, "apply") }()
			for i := 0; ; i++ {
				if _, err := os.Stat(gate + ".started"); err == nil {
					break
				} else if i > 3000 {
					t.Fatal("the Run does not start")
				}
				time.Sleep(20 * time.Millisecond)
			}
			go func() { again <- w.up1x(opts{}, "apply") }()
			var r result
			select {
			case r = <-again:
				t.Errorf("the apply again ended before the Run: %d %q %q", r.code, r.stdout, r.stderr)
			case <-time.After(2 * time.Second):
			}
			if succeeds {
				if err := os.WriteFile(gate, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			} else {
				w.must("cancel", name(w.lastRun()))
			}
			if t.Failed() {
				<-first
				return
			}
			was, r := <-first, <-again
			if r.code != was.code || (r.code == cli.ExitSucceeded) != succeeds {
				t.Errorf("apply = %d, and again = %d %q %q; want the same, of the Run", was.code, r.code, r.stdout, r.stderr)
			}
			if n := len(w.runsOf("m1", "apply")); n != 1 {
				t.Errorf("%d converges, want 1", n)
			}
		})
	}
}
