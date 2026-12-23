package cli_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/apply"
)

const (
	machine = "---\napiVersion: machines.example.com/v1\nkind: Machine\nmetadata: { name: "
	// readsM1 is a Machine that waits for an output of m1, which has none.
	readsM1  = machine + "m2 }\nspec: { size: \"${refs['machine/m1'].status.outputs.size}\" }\n"
	neverRun = "never run, no effect in the tool: the object is only forgotten"
)

func TestAnObjectThatNeverRanAndWaitsForAnotherIsForgottenWithAWarning(t *testing.T) {
	t.Parallel()
	w := newWS(t)
	entry := files()["up1x.yaml"]
	w.write("up1x.yaml", entry+readsM1+strings.Replace(readsM1, "name: m2", "name: m3", 1), 0o600)
	w.must("trust")
	w.must("apply", "--save-only")

	want := "delete Machine/m2\n  warning: " + neverRun + "\n"
	if r := w.must("delete", "machine/m2"); r.stdout != want {
		t.Errorf("delete printed %q, want %q", r.stdout, want)
	}
	w.write("up1x.yaml", strings.Split(entry, "---\n")[0], 0o600)
	if r := w.must("apply", "--dry-run"); !strings.Contains(r.stdout, strings.Replace(want, "m2", "m3", 1)) {
		t.Errorf("apply --dry-run printed %q, want the warning on Machine/m3", r.stdout)
	}
	var res apply.WorkspaceResult
	if err := json.Unmarshal([]byte(w.must("apply", "--dry-run", "-o", "json").stdout), &res); err != nil {
		t.Fatal(err)
	}
	if len(res.Changes) == 0 || res.Changes[0].Target.Name != "m3" || len(res.Changes[0].Warnings) != 1 || res.Changes[0].Warnings[0] != neverRun {
		t.Errorf("changes of apply --dry-run -o json = %+v, want the warning on Machine/m3", res.Changes)
	}
	w.must("apply")
	if r := w.must("get", "machines"); strings.Contains(r.stdout, "m1") || strings.Contains(r.stdout, "m3") {
		t.Errorf("get machines printed %q after the apply, want none", r.stdout)
	}
}

func TestAnObjectThatRanAndWaitsForAnotherIsNotDeleted(t *testing.T) {
	t.Parallel()
	w := newWS(t)
	entry := files()["up1x.yaml"]
	w.write("up1x.yaml", entry+machine+"m2 }\nspec: { size: 2 }\n", 0o600)
	w.must("trust")
	w.must("apply")
	w.write("up1x.yaml", entry+readsM1, 0o600)
	w.must("apply")

	for _, args := range [][]string{{"delete", "machine/m2"}, {"apply"}, {"check"}} {
		if args[0] == "apply" {
			w.write("up1x.yaml", entry, 0o600)
		}
		r := w.up1x(opts{}, args...)
		out := r.stdout + r.stderr
		if r.code == 0 || !strings.Contains(out, "RefsNotReady") || !strings.Contains(out, "Machine/m2") || !strings.Contains(out, "machine/m1") || strings.Contains(out, "InternalError") {
			t.Errorf("%v = %d %q, want RefsNotReady that names Machine/m2 and machine/m1", args, r.code, out)
		}
	}
	if r := w.must("get", "machines"); !strings.Contains(r.stdout, "m2") {
		t.Errorf("get machines printed %q, want m2 kept", r.stdout)
	}
}
