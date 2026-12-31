package cli_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/up1x/up1x/cmd/up1x/internal/cli"
	"github.com/up1x/up1x/kernel/apply"
)

// wantAnswer fails the test unless r ended with code and printed one JSON value alone,
// what the API answered, with n Runs in it.
func wantAnswer(t *testing.T, what string, r result, code, n int) {
	t.Helper()
	var res apply.WorkspaceResult
	if err := json.Unmarshal([]byte(r.stdout), &res); err != nil {
		t.Errorf("%s printed %q: %v; want one JSON value", what, r.stdout, err)
	}
	if r.code != code || len(res.Runs) != n {
		t.Errorf("%s = %d with the Runs %v, want %d with %d\n%s", what, r.code, res.Runs, code, n, r.stderr)
	}
}

func TestACommandThatPrintsTheAnswerExitsAsItsRunsDo(t *testing.T) {
	t.Parallel()
	w := newFleet(t)
	w.fleet("m1: { size: 1, test: { do: fail } }")
	r := w.up1x(opts{}, "apply", "-o", "json")
	wantAnswer(t, "an apply that fails", r, cli.ExitFailed, 1)
	if !strings.Contains(r.stderr, "Machine/m1 apply Failed in ") {
		t.Errorf("the apply told %q, want how its Run ended on standard error", r.stderr)
	}
	w.fleet("m1: { size: 1 }", "m3: { size: 1 }")
	wantAnswer(t, "an apply that awaits an approval", w.up1x(opts{}, "apply", "-o", "json"), cli.ExitAwaiting, 2)
	wantAnswer(t, "a dry run", w.up1x(opts{}, "apply", "-o", "json", "--dry-run"), cli.ExitSucceeded, 0)
}

func TestADeleteThatFailsExitsSoWhenItPrintsTheAnswer(t *testing.T) {
	t.Parallel()
	w := newFleet(t)
	w.fleet("m1: { size: 1 }")
	w.must("apply")
	// The delete reads the spec that is stored.
	w.fleet("m1: { size: 1, test: { do: fail } }")
	w.up1x(opts{}, "apply")
	if r := w.up1x(opts{}, "delete", "machine/m1"); r.code != cli.ExitFailed {
		t.Fatalf("delete = %d %q, want 1", r.code, r.stdout)
	}
	wantAnswer(t, "a delete that fails", w.up1x(opts{}, "delete", "machine/m1", "-o", "json"), cli.ExitFailed, 1)
}

func TestACommandThatStopsWaitingStillPrintsTheAnswer(t *testing.T) {
	w := newWSInProcess(t)
	const machine = "pkgs/machines/defs/machine.yaml"
	w.write(machine, strings.Replace(files()[machine], "size: { type: integer } } }", "size: { type: integer }, test: { type: object } } }", 1), 0o600)
	gate := filepath.Join(t.TempDir(), "gate")
	w.fleet("m1: { size: 1 }")
	w.must("trust")
	w.must("apply")
	// stopped runs up1x with args until the action of its Run holds gate, and stops it
	// then, as Ctrl-C does.
	stopped := func(args ...string) {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go func() {
			for ; ctx.Err() == nil; time.Sleep(20 * time.Millisecond) {
				if _, err := os.Stat(gate + ".started"); err == nil {
					cancel()
				}
			}
		}()
		r := w.inProcess(ctx, opts{}, slices.Insert(args, 1, "-C", w.dir))
		wantAnswer(t, strings.Join(args, " "), r, cli.ExitFailed, 1)
		if !strings.Contains(r.stderr, "up1x: ") {
			t.Errorf("up1x %v says %q, want why it ended", args, r.stderr)
		}
		// The Run ends, and the next one waits anew.
		if err := os.WriteFile(gate, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		for phase := ""; phase != "Succeeded"; phase, _ = w.runPhase(name(w.lastRun())) {
			time.Sleep(20 * time.Millisecond)
		}
		for _, f := range []string{gate, gate + ".started"} {
			if err := os.Remove(f); err != nil {
				t.Fatal(err)
			}
		}
	}
	w.fleet("m1: { size: 2, test: { do: wait, file: " + gate + " } }")
	stopped("apply", "-o", "json")
	stopped("delete", "machine/m1", "-o", "json")
}

func TestWhatIsNoAnswerNeverGoesToStandardOutput(t *testing.T) {
	t.Parallel()
	w := newWS(t)
	w.gitPackage("blog", "1.0.0")
	w.gitPackage("more", "1.0.0")
	w.list(blog)
	w.must("trust")
	w.must("apply")
	w.gitPackage("blog", "1.1.0")
	refused := func(want string, args ...string) {
		t.Helper()
		r := w.up1x(opts{}, args...)
		if r.code != cli.ExitUsage || r.stdout != "" || !strings.Contains(r.stderr, want) {
			t.Errorf("up1x %v = %d %q %q, want 2 with the table on standard error alone", args, r.code, r.stdout, r.stderr)
		}
	}
	refused("was: 1.0.0", "lock", "update", "-o", "json")
	wantAnswer(t, "lock update --dry-run", w.up1x(opts{}, "lock", "update", "--dry-run", "-o", "json"), cli.ExitSucceeded, 0)
	w.list(blog, "github.com/acme/more@^1")
	refused("added more 1.0.0", "apply", "-o", "json")
}

func TestAnApplyNamesWhatItKeepsThoughNoFileDeclaresIt(t *testing.T) {
	t.Parallel()
	w := newFleet(t)
	policies := "policies:\n" +
		"  - { name: keep-m1, kind: Machine, action: remove, when: \"object.metadata.name == 'm1'\", deny: it stays }\n" +
		"  - { name: ask-m2, kind: Machine, action: remove, when: \"object.metadata.name == 'm2'\", approve: owner }\n"
	entry, machines, _ := strings.Cut(files()["up1x.yaml"], "---\n")
	machines = "---\n" + machines
	w.write("up1x.yaml", entry+policies+machines+strings.Replace(machines, "name: m1", "name: m2", 1), 0o600)
	w.must("apply")
	w.write("up1x.yaml", entry+policies, 0o600)
	// The one is denied and the other rejected.
	const stays = "Machine/m2 stays, though no file declares it any more; up1x apply --retry-prune asks again\n"
	if r := w.up1x(opts{terminal: true, stdin: "n\n"}, "apply"); r.code != cli.ExitDenied || strings.Count(r.stdout, stays) != 1 {
		t.Fatalf("apply = %d %q %q, want 3 and what asks again", r.code, r.stdout, r.stderr)
	}
	want := "keep Machine/m1: no file declares it any more, but the Policy keep-m1 denies its delete\n" +
		"keep Machine/m2: no file declares it any more, but its delete was rejected; up1x apply --retry-prune asks again\n"
	for _, args := range [][]string{{"apply"}, {"apply", "--dry-run"}} {
		if r := w.must(args...); r.stdout != want {
			t.Errorf("up1x %v printed %q, want %q", args, r.stdout, want)
		}
	}
	if m2 := w.must("get", "machine/m2", "-o", "json").stdout; !strings.Contains(m2, `"PruneRejected"`) {
		t.Errorf("Machine/m2 = %s, want the condition PruneRejected", m2)
	}
	// The same no says so in up1x approve, as does --reject.
	for _, args := range [][]string{{"approve"}, {"approve", "--reject"}} {
		prune := w.awaited(w.up1x(opts{}, "apply", "--retry-prune"))
		if r := w.up1x(opts{terminal: true, stdin: "n\n"}, append(args, prune)...); strings.Count(r.stdout, stays) != 1 {
			t.Errorf("up1x %v = %d %q %q, want %q", args, r.code, r.stdout, r.stderr, stays)
		}
	}
}

func TestAnApplyNamesTheLabelsAndPoliciesThatALayerTakesAlong(t *testing.T) {
	t.Parallel()
	w := newWS(t)
	w.write("up1x.yaml", strings.Replace(files()["up1x.yaml"], "---\n",
		"policies:\n  - { name: ask-prod, kind: Machine, labels: { env: prod }, action: risky, approve: owner }\n---\n", 1), 0o600)
	w.write("up1x.prod.yaml", "apiVersion: up1x.dev/v1alpha1\nkind: Overlay\nmetadata: { name: prod }\n"+
		"spec: { target: { kind: Machine, name: m1 }, patch: { metadata: { labels: { env: prod, tier: front } } } }\n", 0o600)
	w.must("trust")
	w.must("apply", "--layer", "prod")
	want := "update Machine/m1\n  loses the labels: env, tier\n  these Policies no longer apply to it: ask-prod\n"
	for _, args := range [][]string{{"apply", "--no-layer", "--dry-run"}, {"apply", "--no-layer"}} {
		if r := w.must(args...); !strings.Contains(r.stdout, want) {
			t.Errorf("up1x %v printed %q, want %q in it", args, r.stdout, want)
		}
	}
}
