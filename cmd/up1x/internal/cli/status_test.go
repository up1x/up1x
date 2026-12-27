package cli_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/up1x/up1x/cmd/up1x/internal/cli"
)

func TestStatusTellsWhatIsReadyWhatRunsAndWhatWaits(t *testing.T) {
	t.Parallel()
	w := newFleet(t)
	w.fleet("m1: { size: 1 }", "m3: { size: 1 }", "m4: { size: 1, test: { do: fail } }")
	if r := w.up1x(opts{}, "apply"); r.code != cli.ExitFailed {
		t.Fatalf("apply = %d %q %q, want 1", r.code, r.stdout, r.stderr)
	}
	runs := func() int {
		var list struct{ Items []any }
		if err := json.Unmarshal([]byte(w.must("get", "runs", "-o", "json").stdout), &list); err != nil {
			t.Fatal(err)
		}
		return len(list.Items)
	}
	before := runs()
	for name, o := range map[string]opts{"a person": {}, "an agent": {env: []string{"CLAUDECODE=1"}}} {
		r := w.up1x(o, "status")
		objects, rest, ok1 := strings.Cut(r.stdout, "\nRuns that have not ended:\n")
		under, waiting, ok2 := strings.Cut(rest, "\nAwaiting an answer:\n")
		if r.code != 0 || !ok1 || !ok2 {
			t.Fatalf("status by %s = %d %q %q, want three parts", name, r.code, r.stdout, r.stderr)
		}
		if lines := strings.Split(objects, "\n"); lines[0] != "Objects:" || !strings.HasPrefix(lines[2], "Machine   m4     False") || !strings.Contains(lines[2], "failed on purpose") || !strings.Contains(objects, "Machine   m1 ") {
			t.Errorf("status by %s has the objects %q, want m4 first, with why", name, objects)
		}
		if strings.Count(under, "\n") != 2 || !strings.Contains(under, "Machine/m3   apply    AwaitingInput") {
			t.Errorf("status by %s has the Runs %q, want that of m3 alone", name, under)
		}
		if strings.Count(waiting, "\n") != 2 || !strings.Contains(waiting, "Machine/m3   apply    approval   up1x approve ") {
			t.Errorf("status by %s has the Inputs %q, want that of m3 with its command", name, waiting)
		}
	}
	if n := runs(); n != before {
		t.Errorf("status made %d Runs", n-before)
	}
	if r := w.up1x(opts{}, "status", "-o", "json"); r.code != cli.ExitUsage {
		t.Errorf("status -o json = %d, want 2", r.code)
	}
	// The command that status names gives the answer.
	line := w.must("status").stdout
	approve := strings.Fields(line[strings.LastIndex(line, "up1x approve "):])
	w.must(approve[1:]...)
	if out := w.must("status").stdout; strings.Contains(out, "Runs") || strings.Contains(out, "Awaiting") {
		t.Errorf("status = %q once nothing runs, want the objects alone", out)
	}
}

func TestStatusOfAWorkspaceThatIsNotSetUpNamesTheNextCommand(t *testing.T) {
	t.Parallel()
	w := newWS(t)
	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\n", 0o600)
	for _, step := range []struct{ next, want string }{
		{"trust", "not trusted on this machine yet; review it and run up1x apply, which asks at a terminal whether you trust it, or up1x trust\n"},
		{"apply", "has not been applied yet; run up1x apply\n"},
		{"", "nothing to show: no object of a Package, Run or Input that you may list\n"},
	} {
		if r := w.must("status"); !strings.Contains(r.stdout, step.want) || r.stderr != "" {
			t.Errorf("status = %q %q, want %q", r.stdout, r.stderr, step.want)
		}
		if step.next != "" {
			w.must(step.next)
		}
	}
}
