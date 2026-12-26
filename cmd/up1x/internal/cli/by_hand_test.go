package cli_test

import (
	"strings"
	"testing"

	"github.com/up1x/up1x/cmd/up1x/internal/cli"
)

func TestAnApplyAndADeleteAskAboutWhatNobodySaysCanBeUndone(t *testing.T) {
	t.Parallel()
	w := newWS(t)
	const machine = "pkgs/machines/defs/machine.yaml"
	w.write(machine, strings.ReplaceAll(files()[machine], "effect: write, reversibility: reversible, idempotent: true, privilege: user", "effect: write, privilege: user"), 0o600)
	w.must("trust")
	r := w.up1x(opts{}, "apply")
	w.must("approve", w.awaited(r))
	// What the person types by itself is not asked about, though it says as little.
	if r := w.up1x(opts{}, "run", "m/m1"); r.code != cli.ExitSucceeded {
		t.Errorf("run = %d %q, want it to run at once", r.code, r.stderr)
	}
	if r := w.up1x(opts{}, "delete", "m/m1"); r.code != cli.ExitUsage || !strings.Contains(r.stdout, "NO") {
		t.Errorf("delete without a terminal = %d %q, want the table and 2", r.code, r.stdout)
	}
	if r := w.up1x(opts{terminal: true, stdin: "y\n"}, "delete", "m/m1"); r.code != cli.ExitSucceeded {
		t.Errorf("delete = %d %q %q", r.code, r.stdout, r.stderr)
	}
	// The yes answered the approval of the delete, as that of the apply was.
	if out := w.must("get", "inputs", "-o", "json").stdout; strings.Count(out, `"phase":"Satisfied"`) != 2 {
		t.Errorf("Inputs = %s, want one of the apply and one of the delete", out)
	}
}
