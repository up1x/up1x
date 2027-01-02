package main

import (
	"regexp"
	"strings"
	"testing"
)

func TestCancelTakesTheNameOfWhatRuns(t *testing.T) {
	t.Parallel()
	w, _ := withLogs(t)
	// runs starts target and returns its Run once there are slow Runs of the Command slow. The
	// second one of these waits for the first.
	runs := func(target string, slow int) string {
		t.Helper()
		done := make(chan result, 1)
		go func() { done <- w.up1x(nil, "run", target) }()
		t.Cleanup(func() { <-done })
		if !eventually(func() bool { all := w.runsOf("slow", "run"); return len(all) == slow && phaseOf(all[0]) != "Pending" }) {
			t.Fatalf("%s does not start", target)
		}
		name := target[strings.Index(target, "/")+1:]
		return runNameOf(w.lastRunOf(name))
	}
	short := func(run string) string { return run[len(run)-8:] }
	phase := func(run string) string { return phaseOf(w.object("run/" + run)) }
	refused := func(name string, wants ...string) {
		t.Helper()
		r := w.up1x(nil, "cancel", name)
		for _, want := range wants {
			if r.code != 2 || r.stdout != "" || !strings.Contains(r.stderr, want) {
				t.Errorf("cancel %s = %d %q %q, want 2 with %q", name, r.code, r.stdout, r.stderr, want)
			}
		}
	}

	refused("idle", "command/idle has no Run to cancel")
	refused("twice", `"twice" names more than one object: command/twice, workflow/twice`)
	refused("bakup", `did you mean "backup"?`)
	refused("command/bakup", "did you mean command/backup?")
	refused("run/backup", "invalid id reference")

	// What a Workflow runs is the Workflow's to end.
	outer := runs("outer", 1)
	refused("slow", "command/slow runs only as a step of workflow/outer", "up1x cancel "+short(outer))
	if got := phase(outer); got != "Running" {
		t.Fatalf("the Workflow is %s after the cancel of its step, want Running", got)
	}
	// The one that was started by itself is the one that is meant.
	alone := runs("command/slow", 2)
	r := w.must("cancel", "slow")
	if !strings.HasPrefix(r.stdout, "cancel of command/slow ("+short(alone)+") requested") && r.stdout != "command/slow ("+short(alone)+") cancelled\n" {
		t.Errorf("cancel slow = %q, want that it cancels %s", r.stdout, alone)
	}
	if !eventually(func() bool { return phase(alone) == "Cancelled" }) || phase(outer) != "Running" {
		t.Errorf("the Command is %s and the Workflow %s, want only the Command Cancelled", phase(alone), phase(outer))
	}

	if r = w.must("cancel", "workflow/outer"); !strings.Contains(r.stdout, "workflow/outer ("+short(outer)+")") {
		t.Errorf("cancel workflow/outer = %q, want it to name %s", r.stdout, outer)
	}
	if !eventually(func() bool { return phase(outer) == "Cancelled" }) {
		t.Errorf("the Workflow is %s, want Cancelled", phase(outer))
	}
	r = w.up1x(nil, "cancel", "outer")
	if want := regexp.MustCompile(`nothing to cancel: workflow/outer cancelled [0-9]+s ago \(` + short(outer) + `\)`); r.code != 2 || !want.MatchString(r.stderr) {
		t.Errorf("cancel of what has ended = %d %q, want 2 with %s", r.code, r.stderr, want)
	}
}
