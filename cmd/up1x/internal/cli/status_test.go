package cli_test

import (
	"encoding/json"
	"path/filepath"
	"regexp"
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
		if r.code != 0 || r.stderr != "" {
			t.Errorf("status by %s = %d %q, want 0", name, r.code, r.stderr)
		}
		want := regexp.MustCompile(`^shop  \S+, kernel running

  \? waits for you
      machine/m3 apply        user:\S+, \d+s ago +up1x approve [0-9a-f]{8}
  ✗ not ready
      machine/m4              .*failed on purpose.*

  machines   m1  m3  m4
$`)
		if !want.MatchString(r.stdout) {
			t.Errorf("status by %s =\n%s\nwant what waits, what failed once as not ready, and the names", name, r.stdout)
		}
	}
	if n := runs(); n != before {
		t.Errorf("status made %d Runs", n-before)
	}
	out := w.must("status", "-o", "json").stdout
	wantOutput(t, "status", out)
	type object struct{ Target, Ready, Reason, Message, Created string }
	type run struct{ Run, Target, Action, Phase, Principal, Created, Type, Next string }
	var doc struct {
		Workspace, Project, Kernel string
		Objects, NotReady, Stopped []object
		Running, Waiting, Failed   []run
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(doc.Workspace, filepath.Base(w.dir)) || doc.Project != "shop" || doc.Kernel != "running" || len(doc.Objects) != 3 || len(doc.Stopped) != 0 {
		t.Errorf("status = %s, want the workspace and its three objects", out)
	}
	if x := doc.NotReady; len(x) != 1 || x[0].Target != "machine/m4" || x[0].Ready != "False" || !strings.Contains(x[0].Message, "failed on purpose") || x[0].Created == "" {
		t.Errorf("status has %+v for not Ready, want m4, with why", x)
	}
	if doc.Failed == nil || len(doc.Failed) != 0 {
		t.Errorf("status has %+v for what failed, want a list without the converge of m4", doc.Failed)
	}
	if x := doc.Running; len(x) != 1 || x[0].Target != "machine/m3" || x[0].Phase != "AwaitingInput" || x[0].Principal == "" {
		t.Errorf("status has the Runs %+v, want that of m3", x)
	}
	if x := doc.Waiting; len(x) != 1 || x[0].Target != "machine/m3" || x[0].Action != "apply" || x[0].Type != "approval" || x[0].Next != "up1x approve "+x[0].Run {
		t.Errorf("status has %+v for what waits, want that of m3 with its command", x)
	}
	// The command that status names gives the answer.
	line := w.must("status").stdout
	approve := strings.Fields(regexp.MustCompile(`up1x approve \S+`).FindString(line))
	w.must(approve[1:]...)
	if out := w.must("status").stdout; strings.Contains(out, "waits for you") || strings.Contains(out, "● running") {
		t.Errorf("status = %q once nothing runs, want the objects alone", out)
	}
}

func TestStatusOfAWorkspaceThatIsNotSetUpNamesTheNextCommand(t *testing.T) {
	t.Parallel()
	w := newWS(t)
	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\n", 0o600)
	for _, step := range []struct{ next, want string }{
		{"apply", "has not been applied yet; run up1x apply\n"},
		{"", "nothing to show: no object of a Package, Run or Input that you may list\n"},
	} {
		if r := w.must("status"); !strings.Contains(r.stdout, step.want) || r.stderr != "" {
			t.Errorf("status = %q %q, want %q", r.stdout, r.stderr, step.want)
		}
		out := w.must("status", "-o", "json").stdout
		wantOutput(t, "status", out)
		if told := strings.Contains(out, `"notLoaded":"`); told != (step.next != "") || told && !strings.Contains(out, "run up1x apply") {
			t.Errorf("status -o json = %s, want why there is nothing only before the apply", out)
		}
		if step.next != "" {
			w.must(step.next)
		}
	}
}

func TestStatusTellsARunThatFailedAndNotOneThatAPersonEnded(t *testing.T) {
	t.Parallel()
	w := newFleet(t)
	w.fleet("m1: { size: 1 }")
	w.must("apply")
	failed := func() (runs []struct {
		Run, Target, Action, Phase, Next string
		Error                            struct{ Reason, Message string }
	},
	) {
		var doc struct {
			Failed *[]struct {
				Run, Target, Action, Phase, Next string
				Error                            struct{ Reason, Message string }
			}
		}
		out := w.must("status", "-o", "json").stdout
		wantOutput(t, "status", out)
		if err := json.Unmarshal([]byte(out), &doc); err != nil || doc.Failed == nil {
			t.Fatalf("status = %s %v, want failed", out, err)
		}
		return *doc.Failed
	}
	w.must("approve", w.awaitedRun("risky"), "--reject")
	w.must("cancel", w.awaitedRun("risky"))
	if x := failed(); len(x) != 0 {
		t.Errorf("status has %+v for what failed, want neither the Run that was rejected nor the one that was cancelled", x)
	}
	w.up1x(opts{}, "approve", w.awaitedRun("risky", "--with", "do=fail"))
	x := failed()
	if len(x) != 1 || x[0].Target != "machine/m1" || x[0].Action != "risky" || x[0].Phase != "Failed" || !strings.Contains(x[0].Error.Message, "failed on purpose") || x[0].Next != "up1x logs "+x[0].Run {
		t.Fatalf("status has %+v for what failed, want the Run that did", x)
	}
	w.must(strings.Fields(x[0].Next)[1:]...)
	w.must("approve", w.awaitedRun("risky"))
	if x := failed(); len(x) != 0 {
		t.Errorf("status has %+v for what failed once it succeeded", x)
	}
}
