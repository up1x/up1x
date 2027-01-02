package main

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// withLogs is a world with Commands and a Workflow that print what they are, applied, and
// the file that the Command slow waits for.
func withLogs(t *testing.T) (w *world, gate string) {
	t.Helper()
	gate = filepath.Join(t.TempDir(), "gate")
	w = newWorld(t)
	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\n"+
		"policies: [{ name: free, kind: Command, action: run, allow: true }]\n"+
		"commands:\n"+
		"  backup: { script: 'echo \"backup of $UP1X_INPUT_AT\"; echo done >&2', inputs: { type: object, properties: { at: { type: string } } } }\n"+
		"  slow: { script: \"echo begun; while [ ! -e '"+gate+"' ]; do sleep 0.05; done; printf over\" }\n"+
		"  idle: { argv: [echo, idle] }\n  twice: { argv: [echo, the command] }\n"+
		"  one: { argv: [echo, first] }\n  two: { argv: [echo, second] }\n  three: { argv: [echo, third] }\n"+
		"workflows:\n"+
		"  twice: { steps: [{ name: a, target: command/twice, action: run }] }\n"+
		"  release:\n    steps:\n"+
		"      - { name: one, target: command/one, action: run }\n"+
		"      - { name: two, target: command/two, action: run }\n"+
		"      - { name: three, target: command/three, action: run }\n"+
		"  outer:\n    steps:\n"+
		"      - { name: slow, target: command/slow, action: run }\n"+
		"      - { name: release, target: workflow/release, action: run }\n"+
		"services:\n  web: { backend: process, command: [sleep, \"3600\"] }\n")
	w.must("apply")
	return w, gate
}

// agoRun matches what up1x logs says of a Run that differs each time.
var agoRun = regexp.MustCompile(`[0-9]+[smhd] ago \([0-9a-f]+\)`)

func TestLogsOfAnObjectAreThoseOfItsLastRun(t *testing.T) {
	t.Parallel()
	w, _ := withLogs(t)
	for _, at := range []string{"monday", "tuesday", "wednesday"} {
		w.must("run", "backup", "--with", "at="+at)
	}
	last := runNameOf(w.lastRunOf("backup"))
	// A Command has no dry run, which its Run says, and that Run is newer.
	if r := w.up1x(nil, "run", "backup", "--with", "at=never", "--dry-run"); r.code != 1 {
		t.Fatalf("dry run = %d %q %q", r.code, r.stdout, r.stderr)
	}
	for _, name := range []string{"backup", "command/backup", "cmd/backup"} {
		r := w.must("logs", name)
		if want := "✓ command/backup succeeded AGO\ndone\n"; r.stdout != "backup of wednesday\n" || agoRun.ReplaceAllString(r.stderr, "AGO") != want {
			t.Errorf("logs %s = %q %q, want the last Run that was not dry, and %q", name, r.stdout, r.stderr, want)
		}
		if !strings.Contains(r.stderr, "("+last[len(last)-8:]+")\n") {
			t.Errorf("logs %s names another Run than %s: %q", name, last, r.stderr)
		}
	}
	// A Run that is named is told by its log alone, as before.
	if r := w.must("logs", last[len(last)-8:]); r.stdout != "backup of wednesday\n" || r.stderr != "done\n" {
		t.Errorf("logs of a Run = %q %q, want its log alone", r.stdout, r.stderr)
	}

	all := w.must("get", "command/backup", "--runs")
	if lines := strings.Split(strings.TrimSpace(all.stdout), "\n"); len(lines) != 5 || !strings.HasPrefix(lines[0], "RUN ") || strings.Contains(all.stdout, "Service") {
		t.Errorf("get command/backup --runs = %q, want a line for each of its four Runs", all.stdout)
	}
	if r := w.must("get", "command/idle", "--runs", "-o", "json"); !strings.Contains(r.stdout, `"items":[]`) {
		t.Errorf("get command/idle --runs = %q, want no Run", r.stdout)
	}
}

func TestARunIsMeantBeforeAnObjectWithTheSameName(t *testing.T) {
	t.Parallel()
	w, _ := withLogs(t)
	w.must("run", "backup", "--with", "at=monday")
	id := runNameOf(w.lastRunOf("backup"))
	id = id[len(id)-8:]
	entry := w.entry()
	w.write("up1x.yaml", strings.Replace(entry, "commands:\n", "commands:\n  x"+id+": { argv: [echo, other] }\n  \""+id+"\": { argv: [echo, the object] }\n", 1))
	w.must("apply")
	w.must("run", "command/"+id)
	if r := w.must("logs", id); r.stdout != "backup of monday\n" {
		t.Errorf("logs %s = %q %q, want the log of the Run", id, r.stdout, r.stderr)
	}
	if r := w.must("logs", "command/"+id); r.stdout != "the object\n" {
		t.Errorf("logs command/%s = %q %q, want that of the object", id, r.stdout, r.stderr)
	}
}

func TestLogsSaysWhyItHasNoneOfAnObject(t *testing.T) {
	t.Parallel()
	w, _ := withLogs(t)
	outputs, _ := w.object("service/web")["status"].(map[string]any)["outputs"].(map[string]any)
	file, _ := outputs["log"].(string)
	for name, want := range map[string]string{
		"idle":          "command/idle has no Run whose log is kept",
		"command/idle":  "command/idle has no Run whose log is kept",
		"twice":         `"twice" names more than one object: command/twice, workflow/twice`,
		"bakup":         `did you mean "backup"?`,
		"command/bakup": "did you mean command/backup?",
		"service/web":   "what the program of service/web writes is in " + file,
		"run/backup":    "invalid id reference",
		"1a2b3c4d":      "run 1a2b3c4d: ",
	} {
		if r := w.up1x(nil, "logs", name); r.code != 2 || r.stdout != "" || !strings.Contains(r.stderr, want) {
			t.Errorf("logs %s = %d %q %q, want 2 with %q", name, r.code, r.stdout, r.stderr, want)
		}
	}
	for _, args := range [][]string{{"get", "command", "--runs"}, {"get", "command/idle", "--runs", "-w"}, {"get", "command/idle", "--runs", "--rendered"}} {
		if r := w.up1x(nil, args...); r.code != 2 || !strings.Contains(r.stderr, "--runs") {
			t.Errorf("up1x %v = %d %q %q, want 2", args, r.code, r.stdout, r.stderr)
		}
	}
}

func TestLogsFollowsWhatRuns(t *testing.T) {
	t.Parallel()
	w, gate := withLogs(t)
	done := make(chan result, 1)
	go func() { done <- w.up1x(nil, "run", "outer") }()
	if !eventually(func() bool { runs := w.runsOf("slow", "run"); return len(runs) == 1 && phaseOf(runs[0]) == "Running" }) {
		t.Fatal("the first step does not start")
	}
	step, whole := w.onTerminal("logs", "slow", "--follow"), w.onTerminal("logs", "outer", "--follow")
	step.sees("begun")
	whole.sees("begun")
	if !strings.Contains(step.screen(), "● command/slow is running (") {
		t.Errorf("logs --follow does not say what it follows:\n%s", step.screen())
	}
	if r := w.must("logs", "slow"); r.stdout != "begun\n" {
		t.Errorf("logs = %q, want what there is so far", r.stdout)
	}
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if code := step.ends(); code != 0 || !strings.HasSuffix(step.screen(), "begun\r\nover") {
		t.Errorf("logs --follow = %d, want the whole log:\n%s", code, step.screen())
	}
	// A program that does not end its last line leaves none for what follows.
	if code := whole.ends(); code != 0 || !regexp.MustCompile(`begun\r\nover\r\n  \S+ release   workflow/release +[0-9.]+s\r\n      \S+ one `).MatchString(whole.screen()) ||
		strings.Count(whole.screen(), "begun") != 1 || strings.Count(whole.screen(), "third") != 1 || !strings.HasSuffix(whole.screen(), "third\r\n") {
		t.Errorf("logs --follow of the Workflow = %d, want the logs of all its steps once:\n%s", code, whole.screen())
	}
	<-done
}

func TestLogsOfAWorkflowHaveThoseOfItsStepsInOrder(t *testing.T) {
	t.Parallel()
	w, gate := withLogs(t)
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	w.must("run", "release")
	r := w.must("logs", "release")
	const steps = "  ✓ one       command/one           T\n  ✓ two       command/two           T\n  ✓ three     command/three         T\n"
	if got := steady(agoRun.ReplaceAllString(r.stderr, "AGO")); r.stdout != "first\nsecond\nthird\n" || got != "✓ workflow/release succeeded AGO\n"+steps {
		t.Errorf("logs of the Workflow = %q %q, want those of its steps in order", r.stdout, got)
	}
	parent := runNameOf(w.lastRunOf("release"))
	if r := w.must("logs", parent); r.stdout != "first\nsecond\nthird\n" || steady(r.stderr) != steps {
		t.Errorf("logs of the Run = %q %q, want those of its steps", r.stdout, r.stderr)
	}
	table := strings.Split(strings.TrimSpace(w.must("get", "run/"+parent[len(parent)-8:], "--runs").stdout), "\n")
	if len(table) != 4 || !slices.IsSortedFunc(table[1:], func(a, b string) int {
		order := func(l string) int {
			return slices.IndexFunc([]string{"   one ", "   two ", "   three "}, func(s string) bool { return strings.Contains(l, s) })
		}
		return order(a) - order(b)
	}) || !strings.Contains(table[3], "   three ") || strings.Fields(table[0])[1] != "STEP" {
		t.Errorf("get run --runs = %q, want its three steps", table)
	}
	// A Workflow in it has its steps below it.
	w.must("run", "outer")
	r = w.must("logs", "outer")
	if want := "begun\noverfirst\nsecond\nthird\n"; r.stdout != want {
		t.Errorf("logs of a Workflow of a Workflow = %q %q, want %q", r.stdout, r.stderr, want)
	}
}
