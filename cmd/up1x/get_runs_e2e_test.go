package main

import (
	"regexp"
	"strings"
	"testing"
)

// inTable matches what differs in each row of a table of Runs: its id, and how long ago it was made.
var inTable = regexp.MustCompile(`(?m)^[0-9a-f]{8}|[0-9]+[smhd] ago| {3,}|user:\S+`)

func tableOfRuns(text string) string {
	return inTable.ReplaceAllStringFunc(text, func(s string) string {
		switch {
		case s[0] == ' ':
			return "|"
		case strings.HasSuffix(s, " ago"):
			return "AGO"
		case strings.HasPrefix(s, "user:"):
			return "ME"
		}
		return "ID"
	})
}

func TestGetRunsLeavesOutTheStepsAndSaysHowMany(t *testing.T) {
	t.Parallel()
	w := withShips(t)
	w.must("run", "deploy/test", "ship", "--with", "version=1")
	w.must("run", "command/test")
	r := w.must("get", "runs")
	const head = "RUN|TARGET|ACTION|PHASE|BY|WHEN|TOOK\n"
	_, rows, _ := strings.Cut(steady(tableOfRuns(r.stdout)), "\n")
	if !strings.HasPrefix(tableOfRuns(r.stdout), head) || !strings.HasSuffix(rows, "ID|deploy/test|ship|Succeeded|ME|AGO|T\nID|command/test|run|Succeeded|ME|AGO|T\n") || strings.Contains(rows, "exec") {
		t.Errorf("get runs = %q, want the Runs alone", r.stdout)
	}
	if r.stderr != "4 steps are not shown; --all shows them\n" {
		t.Errorf("get runs says %q, want how many steps are left out", r.stderr)
	}
	all := w.must("get", "runs", "--all")
	if n := strings.Count(all.stdout, "\n") - strings.Count(r.stdout, "\n"); n != 4 || all.stderr != "" || strings.Count(all.stdout, "host/local") < 4 {
		t.Errorf("get runs --all = %q %q, want the four steps too", all.stdout, all.stderr)
	}
	for _, args := range [][]string{{"get", "runs", "-o", "json"}, {"get", "runs", "--all", "-o", "json"}} {
		if r := w.must(args...); strings.Count(r.stdout, `"up1x.dev/child-of":`) != 4 || r.stderr != "" {
			t.Errorf("%q = %q %q, want every Run and nothing else", args, r.stdout, r.stderr)
		}
	}
	for _, args := range [][]string{{"get", "commands", "--all"}, {"get", "command/test", "--all"}, {"get", "command/test", "--runs", "--all"}} {
		if r := w.up1x(nil, args...); r.code != 2 || !strings.Contains(r.stderr, "up1x get runs --all") {
			t.Errorf("%q = %d %q, want 2", args, r.code, r.stderr)
		}
	}
	w.env = append(w.env, "LC_ALL=C")
	if r := w.must("get", "runs"); strings.ContainsFunc(r.stdout+r.stderr, func(c rune) bool { return c > '~' }) {
		t.Errorf("get runs in ASCII = %q %q", r.stdout, r.stderr)
	}
}

func TestGetRunsFollowsRunsAndNotTheirSteps(t *testing.T) {
	t.Parallel()
	w := withShips(t)
	runs, all := w.watch("runs"), w.watch("runs", "--all")
	runs.next()
	all.next()
	w.must("run", "deploy/test", "ship", "--with", "version=1")
	steps, done := false, false
	for !done {
		l := all.next()
		steps = steps || strings.Contains(l, "host/local")
		done = strings.Contains(l, "deploy/test") && strings.Contains(l, "Succeeded")
	}
	if !steps {
		t.Error("get runs -w --all shows no step")
	}
	for done = false; !done; {
		l := runs.next()
		if strings.Contains(l, "host/local") {
			t.Errorf("get runs -w shows the step %q", l)
		}
		done = strings.Contains(l, "deploy/test") && strings.Contains(l, "Succeeded")
	}
	runs.interrupt()
	all.interrupt()
}

func TestGetRunsNamesTheTriggerThatARunIsOf(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", "up1x: 1\nproject: { name: clock }\n"+
		"policies:\n  - { name: tick-runs-freely, kind: Command, action: run, allow: true }\n"+
		"commands:\n  noted: { argv: [\"true\"] }\n"+
		"sources:\n  tick: { type: cron, schedule: \"* * * * * *\", timezone: UTC }\n"+
		"triggers:\n  on-tick: { source: source/tick, run: [{ target: command/noted, action: run }] }\n")
	w.must("apply")
	if !eventually(func() bool {
		return strings.Contains(tableOfRuns(w.must("get", "runs").stdout), "|command/noted|run|Succeeded|trigger/on-tick|")
	}) {
		t.Errorf("get runs = %q, want the Runs of the Trigger to name it", w.must("get", "runs").stdout)
	}
	w.must("run", "noted")
	if got := tableOfRuns(w.must("get", "command/noted", "--runs").stdout); !strings.Contains(got, "|ME|") || !strings.Contains(got, "|trigger/on-tick|") {
		t.Errorf("get --runs = %q, want who asked for each", got)
	}
	for _, r := range w.agent().call("up1x_get", `{"up1x_target":"command/noted","subresource":"runs"}`).Items {
		if r.OnBehalfOf == "trigger/on-tick" {
			return
		}
	}
	t.Error("no Run that an agent lists names the Trigger")
}
