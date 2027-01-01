package main

import (
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestACommandThatRunsLongerThanItsTimeoutFailsAndRunsAgainAtOnce(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	head, _, _ := strings.Cut(w.entry(), "commands:")
	w.write("up1x.yaml", head+"policies: [{ name: free, kind: Command, action: run, allow: true }]\ncommands:\n"+
		"  slow: { script: 'echo started; [ -e quick ] || sleep 600', timeout: 3s }\n")
	w.must("apply")
	r := w.up1x(nil, "run", "slow")
	const want = "up1x: Timeout: the action ran longer than its timeout of 3s and was stopped; spec.timeout sets another\n"
	if r.code != 1 || r.stdout != "started\n" || !strings.Contains(r.stderr, want) {
		t.Errorf("run = %d %q %q, want 1 and %q", r.code, r.stdout, r.stderr, want)
	}
	// Nothing holds the Command any more.
	w.write("quick", "")
	begin := time.Now()
	if r := w.must("run", "slow"); r.stdout != "started\n" {
		t.Errorf("run = %q %q, want it to run again", r.stdout, r.stderr)
	}
	if took := time.Since(begin); took > time.Minute {
		t.Errorf("the next run took %s", took)
	}
}

// leavesAProcess is the argv of a program that tells the id of a process, which goes on in a
// process group of its own when the program is stopped and holds its output.
const leavesAProcess = `[bash, -c, "set -m; sleep 600 & echo $!; wait"]`

// endLater ends the process whose id stdout tells, one of leavesAProcess, after the test.
func endLater(t *testing.T, stdout string) {
	t.Helper()
	pid, err := strconv.Atoi(strings.TrimSpace(stdout))
	if err != nil || pid <= 1 {
		t.Fatalf("log = %q, want the id of a process", stdout)
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
}

func TestACommandThatLeavesAProcessPastItsTimeoutIsNotRunAgainBesideIt(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	head, _, _ := strings.Cut(w.entry(), "commands:")
	w.write("up1x.yaml", head+"policies: [{ name: free, kind: Command, action: run, allow: true }]\ncommands:\n"+
		"  migrate: { argv: "+leavesAProcess+", timeout: 2s }\n")
	w.must("apply")
	r := w.up1x(nil, "run", "migrate")
	endLater(t, r.stdout)
	if r.code != 4 || !strings.Contains(r.stderr, "a process that bash started still runs") || !strings.Contains(r.stderr, "it ran longer than its timeout of 2s") {
		t.Errorf("run = %d %q %q, want 4, its timeout and what still runs", r.code, r.stdout, r.stderr)
	}
}

func TestAStepOfAWorkflowThatRunsOutOfTimeFailsIt(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\n"+
		"policies: [{ name: free, kind: Command, action: run, allow: true }]\n"+
		"commands:\n"+
		"  slow: { argv: [sleep, \"600\"], timeout: 2s }\n"+
		"  stuck: { argv: [sleep, \"600\"] }\n"+
		"  next: { argv: [\"true\"] }\n"+
		"workflows:\n"+
		"  stops:\n    steps:\n"+
		"      - { name: slow, target: command/slow, action: run }\n"+
		"      - { name: next, target: command/next, action: run }\n"+
		"  goes-on:\n    steps:\n"+
		"      - { name: stuck, target: command/stuck, action: run, timeout: 2s, continueOnError: true }\n"+
		"      - { name: next, target: command/next, action: run }\n")
	w.must("apply")

	r := w.up1x(nil, "run", "workflow/stops")
	if r.code != 1 || !strings.Contains(r.stderr, "up1x: CallFailed: step slow failed: ") {
		t.Errorf("run = %d %q %q, want 1 and why", r.code, r.stdout, r.stderr)
	}
	children := w.childRuns(runNameOf(w.object("run/" + runName(t, r.stderr))))
	if len(children) != 1 || phaseOf(children["slow"]) != "Failed" {
		t.Errorf("child Runs = %v, want the first step alone, Failed", children)
	}

	r = w.must("run", "workflow/goes-on")
	children = w.childRuns(runNameOf(w.object("run/" + runName(t, r.stderr))))
	if len(children) != 2 || phaseOf(children["stuck"]) != "Failed" || phaseOf(children["next"]) != "Succeeded" {
		t.Fatalf("child Runs = %v, want the step after the one that failed to succeed", children)
	}
	// The bound was that of the step, not that of the Command.
	e, _ := children["stuck"]["status"].(map[string]any)["error"].(map[string]any)
	if msg, _ := e["message"].(string); e["reason"] != "Timeout" || !strings.Contains(msg, "its timeout of 2s") || strings.Contains(msg, "spec.timeout") {
		t.Errorf("error of the step = %v, want Timeout after 2s, without a field of the Command", e)
	}
}
