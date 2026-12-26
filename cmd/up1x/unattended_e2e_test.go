package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/check"
)

// unattended are the findings of up1x check about what does not go on by itself, each as
// its code and message.
func (w *world) unattended(env ...string) (out []check.Finding) {
	w.t.Helper()
	r := w.up1x(env, "check", "-o", "json")
	var res struct{ Findings []check.Finding }
	if err := json.Unmarshal([]byte(r.stdout), &res); err != nil {
		w.t.Fatalf("check = %d %s %s: %v", r.code, r.stdout, r.stderr, err)
	}
	return slices.DeleteFunc(res.Findings, func(f check.Finding) bool { return f.Code != "StopsWithKernel" && f.Code != "TriggerWaitsForApproval" })
}

func TestAScheduleThatWillNotRunByItselfIsWarnedOf(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	const root = "up1x: 1\nproject: { name: shop }\npackages: [../../plugins/exec, ../../plugins/events, ../../plugins/flow]\n" +
		"commands:\n  backup: { argv: [\"true\"] }\n  tidy: { argv: [\"true\"] }\n" +
		"workflows:\n  night:\n    steps:\n      - { name: look, target: host/local, action: probe }\n      - parallel:\n          - { name: clean, target: command/tidy, action: run }\n" +
		"sources:\n  nightly: { type: cron, schedule: \"0 2 * * *\" }\n"
	trigger := func(target, action string) string {
		return "triggers:\n  save: { source: source/nightly, run: [{ target: " + target + ", action: " + action + " }] }\n"
	}
	allow := func(via string) string {
		return "policies:\n  - { name: save-runs, kind: Command, action: run, via: " + via + ", allow: true }\n"
	}
	// allowIf is allow for the Runs that the plugin by makes at depth for the Trigger.
	allowIf := func(via, by string, depth int) string {
		return strings.Replace(allow(via), "allow: true", fmt.Sprintf(`if: "run.createdBy == '%s' && run.depth == %d && run.onBehalfOf == 'trigger.events.up1x.dev/save'", allow: true`, by, depth), 1)
	}
	const stops = "Source/nightly works only while the kernel runs, which stops 10 minutes after the last command"
	w.write("up1x.yaml", root)
	w.must("trust")
	for name, tt := range map[string]struct{ more, message, suggestion string }{
		"a Command": {
			trigger("command/backup", "run"),
			"the Run of command/backup that Trigger/save makes waits for an approval each time: it cannot be undone",
			`{ name: command-backup-run-event, kind: Command, action: run, via: event, if: "object.metadata.name == 'backup'", allow: true }`,
		},
		"a Command that a Policy allows":                 {trigger("command/backup", "run") + allow("event"), "", ""},
		"an action that reads":                           {trigger("host/local", "probe"), "", ""},
		"a Workflow":                                     {trigger("workflow/night", "run"), "the step clean of workflow/night, which Trigger/save runs, waits for an approval each time: it cannot be undone", `via: orchestrator, if: "object.metadata.name == 'tidy'", allow: true }`},
		"a Workflow whose step a Policy allows":          {trigger("workflow/night", "run") + allow("orchestrator"), "", ""},
		"a Command that a Policy allows for the Trigger": {trigger("command/backup", "run") + allowIf("event", "plugin:events", 0), "", ""},
		"a Workflow whose step a Policy allows for it":   {trigger("workflow/night", "run") + allowIf("orchestrator", "plugin:flow", 1), "", ""},
		"a Workflow that a Policy denies":                {trigger("workflow/night", "run") + "policies: [{ name: no, kind: Workflow, action: run, deny: not at night }]\n", "", ""},
		"a Trigger that is stopped":                      {strings.Replace(trigger("command/backup", "run"), "{ source:", "{ suspend: true, source:", 1), "", ""},
		"a Command that a Policy has a person see": {
			trigger("command/backup", "run") + "policies: [{ name: look, kind: Command, action: run, approve: owner }]\n",
			"the Run of command/backup that Trigger/save makes waits for an approval each time: it cannot be undone, and the Policy look asks first", "change what asks for it",
		},
	} {
		w.write("up1x.yaml", root+tt.more)
		found := w.unattended()
		if i := slices.IndexFunc(found, func(f check.Finding) bool { return f.Code == "StopsWithKernel" }); i < 0 || found[i].Message != stops || !strings.Contains(found[i].Suggestion, "up1x kernel install-service") {
			t.Errorf("%s: check finds %+v, want that the Source stops with the kernel", name, found)
		} else {
			found = slices.Delete(found, i, i+1)
		}
		switch {
		case tt.message == "" && len(found) > 0:
			t.Errorf("%s: check finds %+v, want nothing else", name, found)
		case tt.message != "" && (len(found) != 1 || found[0].Message != tt.message || !strings.Contains(found[0].Suggestion, tt.suggestion) || found[0].Line == 0):
			t.Errorf("%s: check finds %+v, want %q with %q", name, found, tt.message, tt.suggestion)
		}
	}

	// An apply tells it too, once.
	w.write("up1x.yaml", root+trigger("command/backup", "run"))
	for _, args := range [][]string{{"apply", "--dry-run"}, {"apply"}} {
		r := w.must(args...)
		if strings.Count(r.stderr, "warning: "+stops) != 1 || strings.Count(r.stderr, "warning: the Run of command/backup") != 1 {
			t.Errorf("up1x %v says %q, want both warnings once", args, r.stderr)
		}
	}
	if r := w.must("apply"); strings.Contains(r.stderr, "Source/nightly") || strings.Contains(r.stderr, "command/backup") {
		t.Errorf("another apply says %q again", r.stderr)
	}
	// What did not change is not told again with what did.
	w.write("up1x.yaml", strings.Replace(root, "tidy: {", "tidy: { description: x,", 1)+trigger("command/backup", "run"))
	if r := w.must("apply"); strings.Contains(r.stderr, "Source/nightly") {
		t.Errorf("an apply of something else says %q", r.stderr)
	}
}

func TestThePolicyThatACheckSuggestsLetsItsTargetRunAlone(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	long := "a" + strings.Repeat("-long", 12)
	root := "up1x: 1\nproject: { name: shop }\npackages: [../../plugins/exec, ../../plugins/events, ../../plugins/flow]\n" +
		"commands:\n  backup: { argv: [\"true\"] }\n  tidy: { argv: [\"true\"] }\n  " + long + ": { argv: [\"true\"] }\n" +
		"workflows:\n  night: { steps: [{ name: clean, target: command/tidy, action: run }] }\n" +
		"sources:\n  second: { type: cron, schedule: \"* * * * * *\" }\n" +
		"triggers:\n  save:\n    source: source/second\n    throttle: { per: \"'all'\", window: 1h }\n" +
		"    run: [{ target: command/backup, action: run }, { target: command/tidy, action: run }, { target: workflow/night, action: run }, { target: command/" + long + ", action: run }]\n"
	w.write("up1x.yaml", root)
	w.must("trust")
	names := map[string]bool{}
	policies := "policies:\n"
	found := w.unattended()
	for n := 4; n > 0; n-- {
		var item string
		for _, f := range found {
			if _, after, ok := strings.Cut(f.Suggestion, "add this to policies: "); ok && item == "" {
				item = after
			}
		}
		name, _, _ := strings.Cut(strings.TrimPrefix(item, "{ name: "), ",")
		if item == "" || names[name] || len(found) != n+1 {
			t.Fatalf("check finds %+v with\n%s\nwant %d Runs that wait, with a Policy of another name", found, policies, n)
		}
		names[name] = true
		policies += "  - " + item + "\n"
		w.write("up1x.yaml", root+policies)
		found = w.unattended()
	}
	if len(found) != 1 || found[0].Code != "StopsWithKernel" {
		t.Errorf("check finds %+v with every Policy it suggested, want no Run that waits", found)
	}
	// With but the first Policy, that of command/backup, all else still waits.
	first, _, _ := strings.Cut(strings.TrimPrefix(policies, "policies:\n"), "\n")
	w.write("up1x.yaml", root+"policies:\n"+first+"\n")
	w.must("apply")
	w.asks("tidy")
	w.asks(long)
	if !eventually(func() bool {
		rs := w.runsOf("backup", "run")
		return len(rs) > 0 && phaseOf(rs[0]) == "Succeeded"
	}) {
		t.Errorf("Runs of command/backup = %v, want one that Succeeded", w.runsOf("backup", "run"))
	}
}
