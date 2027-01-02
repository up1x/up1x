package cli_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/up1x/up1x/cmd/up1x/internal/cli"
	"github.com/up1x/up1x/kernel/storeloc"
)

// told is the part that the tests read of a Run in a document.
type told struct {
	Run, Target, Action, Phase, Log, Next string
	Error                                 struct{ Reason, Message string }
}

// toldBy reads r, what a command with -o json printed, as the document name of the spec.
func toldBy[T any](t *testing.T, name string, r result) (v T) {
	t.Helper()
	wantOutput(t, name, r.stdout)
	if err := json.Unmarshal([]byte(r.stdout), &v); err != nil || r.stderr != "" {
		t.Errorf("the command printed %q %q, %v; want one document", r.stdout, r.stderr, err)
	}
	return v
}

func TestTheAnswerToARunIsADocument(t *testing.T) {
	t.Parallel()
	w := newFleet(t)
	w.fleet("m1: { size: 1 }")
	w.must("apply")
	asks := func(args ...string) string { return w.awaitedRun("risky", args...) }
	// It asks nothing at a terminal either, and answers only what is named.
	typing := opts{terminal: true, stdin: "n\nn\n"}
	for _, c := range []struct {
		name   string
		args   []string
		inputs []string
		code   int
		phase  string
	}{
		{"an approval", nil, nil, cli.ExitSucceeded, "Succeeded"},
		{"an approval of what fails", nil, []string{"--with", "do=fail"}, cli.ExitFailed, "Failed"},
		{"a rejection", []string{"--reject"}, nil, cli.ExitSucceeded, "Denied"},
	} {
		run := asks(c.inputs...)
		r := w.up1x(typing, append([]string{"approve", run, "-o", "json"}, c.args...)...)
		if got := toldBy[told](t, "run", r); r.code != c.code || got.Run != run || got.Phase != c.phase || got.Target != "machine/m1" {
			t.Errorf("%s = %d %s, want %d and the Run %s %s", c.name, r.code, r.stdout, c.code, run, c.phase)
		}
	}
	last := toldBy[told](t, "run", w.must("logs", "m/m1", "-o", "json"))
	if last.Phase != "Denied" {
		t.Errorf("logs m/m1 = %+v, want the last Run on it", last)
	}
	waiting := asks()
	if r := w.up1x(typing, "approve", "-o", "json"); r.code != cli.ExitUsage || !strings.Contains(r.stdout, "up1x approve "+waiting[len(waiting)-8:]) {
		t.Errorf("approve of nothing = %d %s, want 2 and what awaits an answer", r.code, r.stdout)
	}
	run := asks()
	r := w.up1x(opts{env: []string{"CLAUDECODE=1"}}, "approve", run, "-o", "json")
	if got := toldBy[told](t, "failure", r); r.code != cli.ExitDenied || got.Error.Message == "" || strings.Contains(got.Error.Message, "exit 3") {
		t.Errorf("approve by an agent = %d %s, want 3 and why", r.code, r.stdout)
	}
	r = w.up1x(opts{}, "cancel", run, "-o", "json")
	if got := toldBy[told](t, "run", r); r.code != 0 || got.Run != run || got.Phase != "Cancelled" || got.Next != "" {
		t.Errorf("cancel = %d %s, want the Run Cancelled", r.code, r.stdout)
	}
}

func TestTheAnswerToAnInputThatNeedsATerminalIsADocument(t *testing.T) {
	t.Parallel()
	w := applied(t)
	w.up1x(opts{}, "run", "machine/m1", "run", "--with", "do=ask", "--with", "input={type: secret, prompt: PIN}")
	run := name(w.lastRun())
	if phase, _ := w.runPhase(run); phase != "AwaitingInput" {
		t.Fatalf("the Run is %s, want it to ask something", phase)
	}
	r := w.up1x(opts{}, "approve", run, "-o", "json")
	if got := toldBy[told](t, "run", r); r.code != cli.ExitAwaiting || got.Phase != "AwaitingInput" || !strings.Contains(got.Next, "up1x approve "+run) {
		t.Errorf("approve = %d %s, want 4 and the command for a terminal", r.code, r.stdout)
	}
}

func TestTheAnswerToAnApplyTellsOfEachOfItsRuns(t *testing.T) {
	t.Parallel()
	w := newFleet(t)
	type changes struct {
		Changes  []any
		ApplyID  string
		Runs     []told
		Summary  map[string]int
		Warnings []string
	}
	w.fleet("m3: { size: 1 }")
	apply := toldBy[changes](t, "changes", w.up1x(opts{}, "apply", "-o", "json"))
	r := w.up1x(opts{}, "approve", "--apply", apply.ApplyID, "-o", "json")
	if got := toldBy[changes](t, "changes", r); r.code != 0 || len(got.Changes) != 0 || len(got.Runs) != 1 || got.Runs[0].Target != "machine/m3" || got.Runs[0].Phase != "Succeeded" {
		t.Errorf("approve --apply = %d %s, want the Run of m3 Succeeded", r.code, r.stdout)
	}
	w.fleet("m3: { size: 2 }")
	apply = toldBy[changes](t, "changes", w.up1x(opts{}, "apply", "-o", "json"))
	r = w.up1x(opts{}, "approve", "--apply", apply.ApplyID, "--reject", "-o", "json")
	if got := toldBy[changes](t, "changes", r); r.code != 0 || len(got.Runs) != 1 || got.Runs[0].Phase != "Denied" {
		t.Errorf("approve --apply --reject = %d %s, want 0 and the Run Denied", r.code, r.stdout)
	}
	// A prune that is rejected leaves the object, which is to know.
	w.write("up1x.yaml", strings.Replace(files()["up1x.yaml"], "---\n", "policies: [{ name: ask, kind: Machine, action: remove, approve: owner }]\n---\n", 1), 0o600)
	r = w.up1x(opts{}, "apply", "-o", "json")
	for _, run := range toldBy[changes](t, "changes", r).Runs {
		if run.Phase != "AwaitingInput" {
			continue
		}
		r = w.up1x(opts{}, "approve", run.Run, "--reject", "-o", "json")
		var got struct{ Warnings []string }
		if got = toldBy[struct{ Warnings []string }](t, "run", r); len(got.Warnings) != 1 || !strings.Contains(got.Warnings[0], "--retry-prune") {
			t.Errorf("approve --reject of a prune = %s, want that the object stays", r.stdout)
		}
		return
	}
	t.Errorf("apply = %s, want a prune that awaits an approval", r.stdout)
}

func TestACancelOfARunThatGoesOnSaysSoInTheDocument(t *testing.T) {
	t.Parallel()
	w := applied(t)
	gate := filepath.Join(t.TempDir(), "gate")
	done := make(chan result, 1)
	go func() {
		done <- w.up1x(opts{}, "run", "machine/m1", "run", "--with", "do=emit", "--with", "wait="+gate)
	}()
	for ; ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(gate + ".started"); err == nil {
			break
		}
		if len(done) > 0 {
			t.Fatalf("the Run ended before the cancel: %+v", <-done)
		}
	}
	run := w.runningRun("run")
	r := w.up1x(opts{}, "cancel", run, "-o", "json")
	// It may end before the document is made.
	if got := toldBy[told](t, "run", r); r.code != 0 || got.Run != run || got.Phase != "Cancelled" && !strings.Contains(got.Next, "asked to stop") {
		t.Errorf("cancel = %d %s, want 0 and that the Run is asked to stop", r.code, r.stdout)
	}
	<-done
}

func TestTheWorkspacesAreADocument(t *testing.T) {
	t.Parallel()
	w := newWS(t)
	if r := w.must("workspace", "list", "-o", "json"); r.stdout != "{\"items\":[]}\n" {
		t.Errorf("workspace list without one = %q, want no items", r.stdout)
	}
	w.must("trust")
	w.must("apply")
	w.summary(func(s storeloc.Summary) bool { return s.Project == "shop" && s.NotLoaded == "" })
	type list struct {
		Items []struct {
			ID, Project, Workspace, Kernel, Problem string
			LastActive                              time.Time
			PendingInputs, ActiveRuns               *int
		}
	}
	got := toldBy[list](t, "workspaces", w.must("workspace", "list", "-o", "json"))
	if len(got.Items) != 1 {
		t.Fatalf("workspace list = %+v, want one", got)
	}
	if x := got.Items[0]; x.ID == "" || x.Project != "shop" || x.Kernel != "running" || x.Problem != "" || time.Since(x.LastActive) > time.Hour || x.PendingInputs == nil || x.ActiveRuns == nil {
		t.Errorf("workspace list = %+v, want the workspace with its kernel", x)
	}
	w.stopKernel()
	if err := os.Rename(w.dir, w.dir+"-gone"); err != nil {
		t.Fatal(err)
	}
	got = toldBy[list](t, "workspaces", w.at(".").must("workspace", "list", "-o", "json"))
	if x := got.Items[0]; x.Kernel != "stopped" || x.Problem != "folder missing" {
		t.Errorf("workspace list = %+v, want the kernel stopped and the folder missing", x)
	}
}

func TestTheSchemaFilesAreNamedInTheDocument(t *testing.T) {
	t.Parallel()
	w := applied(t)
	for what, path := range toldBy[map[string]string](t, "schemas", w.must("schema", "sync", "-o", "json")) {
		if _, err := os.Stat(path); err != nil || !filepath.IsAbs(path) {
			t.Errorf("the file of %s is %q, %v; want its path", what, path, err)
		}
	}
}

func TestStatusAndDoctorTellOfAWorkspaceThatIsNotWhole(t *testing.T) {
	t.Parallel()
	type findings struct {
		Findings []struct{ Level, Message, Next string }
	}
	// doctor returns what doctor finds, and fails the test unless its code is that of the same
	// call without -o.
	doctor := func(t *testing.T, w *ws) string {
		t.Helper()
		was, r := w.up1x(opts{}, "doctor"), w.up1x(opts{}, "doctor", "-o", "json")
		warns := false
		for _, f := range toldBy[findings](t, "findings", r).Findings {
			warns = warns || f.Level == "warning"
			line := map[string]string{"ok": "✓ ", "note": "- ", "warning": "! "}[f.Level] + f.Message
			if f.Next != "" {
				line += "; " + f.Next
			}
			if !strings.Contains(was.stdout, line[:min(len(line), 40)]) {
				t.Errorf("doctor -o json says %q, and doctor %q", line, was.stdout)
			}
		}
		if r.code != was.code || warns != (r.code == cli.ExitFailed) || strings.Contains(r.stdout, `"error"`) {
			t.Errorf("doctor -o json = %d %s, want %d and no error", r.code, r.stdout, was.code)
		}
		return r.stdout
	}
	status := func(t *testing.T, w *ws) string {
		t.Helper()
		out := w.must("status", "-o", "json")
		toldBy[any](t, "status", out)
		return out.stdout
	}
	t.Run("never applied", func(t *testing.T) {
		t.Parallel()
		w := newWS(t)
		w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\n", 0o600)
		if out := doctor(t, w); !strings.Contains(out, "no kernel runs") {
			t.Errorf("doctor = %s, want that no kernel runs", out)
		}
		if out := status(t, w); !strings.Contains(out, "has not been applied yet; run up1x apply") || !strings.Contains(out, `"objects":[]`) {
			t.Errorf("status = %s, want to apply", out)
		}
	})
	t.Run("the kernel stopped", func(t *testing.T) {
		t.Parallel()
		w := applied(t)
		w.stopKernel()
		if out := doctor(t, w); !strings.Contains(out, "no kernel runs") {
			t.Errorf("doctor = %s, want that no kernel runs", out)
		}
		if out := status(t, w); !strings.Contains(out, `"target":"machine/m1"`) {
			t.Errorf("status = %s, want m1", out)
		}
	})
	t.Run("a broken file", func(t *testing.T) {
		t.Parallel()
		w := applied(t)
		w.write("up1x.yaml", "up1x: 1\nproject: { name: shop\n", 0o600)
		w.stopKernel()
		if out := doctor(t, w); !strings.Contains(out, "the workspace files do not load: ") {
			t.Errorf("doctor = %s, want that the files do not load", out)
		}
		if out := status(t, w); !strings.Contains(out, `"notLoaded":"`) || !strings.Contains(out, `"target":"machine/m1"`) || !strings.Contains(out, "may be old") {
			t.Errorf("status = %s, want what is stored, and why it may be old", out)
		}
	})
}
