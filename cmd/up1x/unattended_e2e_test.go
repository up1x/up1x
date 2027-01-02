package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/check"
)

// unattended are the findings of up1x check about what does not go on by itself, each as
// its code and message.
func (w *world) unattended() (out []check.Finding) {
	w.t.Helper()
	r := w.up1x(nil, "check", "-o", "json")
	var res struct{ Findings []check.Finding }
	if err := json.Unmarshal([]byte(r.stdout), &res); err != nil {
		w.t.Fatalf("check = %d %s %s: %v", r.code, r.stdout, r.stderr, err)
	}
	return slices.DeleteFunc(res.Findings, func(f check.Finding) bool { return f.Code != "StopsWithKernel" && f.Code != "TriggerWaitsForApproval" })
}

func TestAScheduleThatWillNotRunByItselfIsWarnedOf(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	const root = "up1x: 1\nproject: { name: shop }\n" +
		"commands:\n  backup: { argv: [\"true\"] }\n  tidy: { argv: [\"true\"] }\n" +
		"workflows:\n  night:\n    steps:\n      - { name: look, target: host/local, action: probe }\n      - parallel:\n          - { name: clean, target: command/tidy, action: run }\n" +
		"  morning: { steps: [{ target: workflow/tidies, action: run }] }\n" +
		"  tidies: { steps: [{ target: host/local, action: probe }], finally: [{ target: command/tidy, action: run }] }\n" +
		"sources:\n  nightly: { type: cron, schedule: \"0 2 * * *\" }\npackages: [./pkgs/site]\nsites: { blog: {} }\n"
	w.write("pkgs/site/up1x-package.yaml", publishPackage)
	trigger := func(target, action string) string {
		return "triggers:\n  save: { source: source/nightly, run: [{ target: " + target + ", action: " + action + " }] }\n"
	}
	allow := func(via string) string {
		return "policies:\n  - { name: save-runs, kind: Command, action: run, via: " + via + ", allow: true }\n"
	}
	// allowIf is allow for the Runs that by makes at depth for the Trigger.
	allowIf := func(via, by string, depth int) string {
		return strings.Replace(allow(via), "allow: true", fmt.Sprintf(`when: "run.createdBy == '%s' && run.depth == %d && run.onBehalfOf == 'trigger.events.up1x.dev/save'", allow: true`, by, depth), 1)
	}
	const stops = "Source/nightly works only while the kernel runs, which stops 10 minutes after the last command"
	w.write("up1x.yaml", root)
	for name, tt := range map[string]struct{ more, message, suggestion string }{
		"a Command": {
			trigger("command/backup", "run"),
			"the Run of command/backup that Trigger/save makes waits for an approval each time: nothing says that it can be undone",
			`{ name: command-backup-run-event, kind: Command, action: run, via: event, when: "object.metadata.name == 'backup'", allow: true }`,
		},
		"a Command that a Policy allows":                 {trigger("command/backup", "run") + allow("event"), "", ""},
		"an action that reads":                           {trigger("host/local", "probe"), "", ""},
		"a Workflow":                                     {trigger("workflow/night", "run"), "the step clean of workflow/night, which Trigger/save runs, waits for an approval each time: nothing says that it can be undone", `via: orchestrator, when: "object.metadata.name == 'tidy'", allow: true }`},
		"a Workflow whose step a Policy allows":          {trigger("workflow/night", "run") + allow("orchestrator"), "", ""},
		"a Command that a Policy allows for the Trigger": {trigger("command/backup", "run") + allowIf("event", "plugin:events", 0), "", ""},
		"a Workflow whose step a Policy allows for it":   {trigger("workflow/night", "run") + allowIf("orchestrator", "kernel", 1), "", ""},
		"finally of a Workflow": {
			trigger("workflow/morning", "run"), "the step step-1/finally-1 of workflow/morning, which Trigger/save runs, waits for an approval each time: nothing says that it can be undone", "allow: true }",
		},
		"a Workflow that a Policy denies": {trigger("workflow/night", "run") + "policies: [{ name: no, kind: Workflow, action: run, deny: not at night }]\n", "", ""},
		"steps of a kind": {
			trigger("site/blog", "publish"),
			"the Run of site/blog that Trigger/save makes waits for an approval each time: Host/local: nothing says that it can be undone",
			`{ name: site-blog-publish-event, kind: Site, action: publish, via: event, when: "object.metadata.name == 'blog'", allow: true }`,
		},
		"steps of a kind that a Policy allows": {trigger("site/blog", "publish") + "policies: [{ name: free, kind: Site, action: publish, via: event, allow: true }]\n", "", ""},
		"steps of a kind that says it":         {trigger("site/blog", "check"), "", ""},
		"steps of a kind, one of them of root": {
			trigger("site/blog", "install"), "the Run of site/blog that Trigger/save makes waits for an approval each time: Host/local: it cannot be undone, and Host/local: it runs as root", "change what asks for it",
		},
		"a Trigger that is stopped": {strings.Replace(trigger("command/backup", "run"), "{ source:", "{ suspend: true, source:", 1), "", ""},
		"a Command that a Policy has a person see": {
			trigger("command/backup", "run") + "policies: [{ name: look, kind: Command, action: run, approve: owner }]\n",
			"the Run of command/backup that Trigger/save makes waits for an approval each time: nothing says that it can be undone, and the Policy look asks first", "change what asks for it",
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

// publishPackage has the kind Site, whose actions have steps: publish, of which nobody says that
// it can be undone, with an input that only the event gives, check, of which the kind does,
// and install, which runs as root.
const publishPackage = `package: { name: site, version: 1.0.0 }
---
apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: sites.site.example.com }
spec:
  group: site.example.com
  names: { kind: Site, plural: sites, singular: site }
  shorthand: sites
  owner: { compose: true }
  versions: [{ name: v1, schema: { spec: { type: object } } }]
  actions:
    - name: publish
      inputs: { type: object, required: [note], properties: { note: { type: string } } }
      steps: [{ target: host/local, action: exec, when: inputs.note != 'no', with: { argv: [echo, "${inputs.note}"] } }]
    - { name: check, traits: { reversibility: reversible }, steps: [{ target: host/local, action: exec, with: { argv: [echo, ok] } }] }
    - { name: install, traits: { reversibility: reversible }, steps: [{ target: host/local, action: exec-root, with: { argv: [echo, ok] } }] }
`

func TestThePolicyThatACheckSuggestsLetsItsTargetRunAlone(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	long := "a" + strings.Repeat("-long", 12)
	root := "up1x: 1\nproject: { name: shop }\n" +
		"commands:\n  backup: { argv: [\"true\"] }\n  tidy: { argv: [\"true\"] }\n  " + long + ": { argv: [\"true\"] }\n" +
		"workflows:\n  night: { steps: [{ name: clean, target: command/tidy, action: run }] }\n" +
		"sources:\n  second: { type: cron, schedule: \"* * * * * *\" }\n" +
		"triggers:\n  save:\n    source: source/second\n    throttle: { per: \"'all'\", window: 1h }\n" +
		"    run: [{ target: command/backup, action: run }, { target: command/tidy, action: run }, { target: workflow/night, action: run }, { target: command/" + long + ", action: run }]\n"
	w.write("up1x.yaml", root)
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

func TestAScheduleThatWaitsForAValueIsNotWarnedOf(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("pkgs/alarm/bin/plugin", "#!/bin/sh\nexit 1\n")
	if err := os.Chmod(filepath.Join(w.ws, "pkgs/alarm/bin/plugin"), 0o700); err != nil {
		t.Fatal(err)
	}
	w.write("pkgs/alarm/up1x-package.yaml", `package: { name: alarm, version: 1.0.0 }
plugin: { type: exec, entry: bin/plugin, protocol: "1", roles: { actions: true } }
---
apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: zones.alarm.example.com }
spec:
  group: alarm.example.com
  names: { kind: Zone, plural: zones, singular: zone }
  owner: { plugin: alarm }
  versions: [{ name: v1, schema: { spec: { type: object }, status: { type: object } } }]
  actions: [{ name: find, traits: { privilege: user } }]
---
apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: alarms.alarm.example.com }
spec:
  group: alarm.example.com
  names: { kind: Alarm, plural: alarms, singular: alarm }
  shorthand: alarms
  owner: { compose: true }
  versions: [{ name: v1, schema: { spec: { type: object } } }]
  compose:
    - { id: zone, template: { apiVersion: alarm.example.com/v1, kind: Zone, spec: {} } }
    - { id: first, template: { apiVersion: events.up1x.dev/v1alpha1, kind: Source, spec: { type: cron, schedule: "0 3 * * *", timezone: UTC } } }
    - { id: second, template: { apiVersion: events.up1x.dev/v1alpha1, kind: Source, spec: { type: cron, schedule: "0 3 * * *", timezone: "${zone.status.outputs.name}" } } }
`)
	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/alarm]\nalarms: { wake: {} }\n")
	if found := w.unattended(); len(found) != 1 || found[0].Object != "Source/wake-first" {
		t.Errorf("check finds %+v, want Source/wake-first alone to stop with the kernel", found)
	}
	w.must("apply")
	if r := w.must("get", "sources"); !strings.Contains(r.stdout, "wake-first") || strings.Contains(r.stdout, "wake-second") {
		t.Errorf("sources = %s, want wake-first alone", r.stdout)
	}
	if r := w.must("get", "alarm/wake", "-o", "json"); !strings.Contains(r.stdout, "until it is: second") {
		t.Errorf("the Alarm says %s, want that second waits", r.stdout)
	}
}

// alarmPackage is a Package of the Composition Alarm, whose children, those of compose, are
// all without a converge, and of the Definitions of more.
func alarmPackage(compose, more string) string {
	return `package: { name: alarm, version: 1.0.0 }
---
apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: alarms.alarm.example.com }
spec:
  group: alarm.example.com
  names: { kind: Alarm, plural: alarms, singular: alarm }
  shorthand: alarms
  owner: { compose: true }
  versions: [{ name: v1, schema: { spec: { type: object, properties: { zone: { type: string } } } } }]
  compose:
` + compose + more
}

func TestAScheduleThatReadsTheUIDOfItsCompositionIsStoredAndWarnedOf(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("pkgs/alarm/up1x-package.yaml", alarmPackage(
		"    - { id: at, template: { apiVersion: events.up1x.dev/v1alpha1, kind: Source, spec: { type: file, path: \"${self.spec.zone}/${self.metadata.uid}\" } } }\n"+
			"    - { id: note, template: { apiVersion: exec.up1x.dev/v1alpha1, kind: Command, spec: { argv: [echo, \"${self.metadata.uid}\"] } } }\n", ""))
	const root = "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/alarm]\ncommands: { note: { argv: [\"true\"] } }\n"
	// The plugins validate no object of what the same apply installs.
	w.write("up1x.yaml", root)
	w.must("apply")
	w.write("up1x.yaml", root+"alarms: { wake: { zone: nowhere } }\n")
	if r := w.up1x(nil, "apply"); r.code != 2 || !strings.Contains(r.stderr, "Source/wake-at: plugin events refuses it") {
		t.Errorf("a path that is not absolute = %d %q, want the plugin to refuse it", r.code, r.stderr)
	}
	w.write("up1x.yaml", root+"alarms: { wake: { zone: /nowhere } }\n")
	if found := w.unattended(); !slices.ContainsFunc(found, func(f check.Finding) bool { return f.Code == "StopsWithKernel" && f.Object == "Source/wake-at" }) {
		t.Errorf("check finds %+v, want that Source/wake-at stops with the kernel", found)
	}
	r := w.must("apply")
	if !strings.Contains(r.stderr, "Source/wake-at works only while the kernel runs") {
		t.Errorf("the apply says %q, want the warning of Source/wake-at", r.stderr)
	}
	uid, _ := w.object("alarm/wake")["metadata"].(map[string]any)["uid"].(string)
	if out := w.must("get", "command/wake-note", "-o", "json").stdout; uid == "" || !strings.Contains(out, uid) {
		t.Errorf("the Command is %s, want the UID %q of its Alarm", out, uid)
	}
}

func TestAScheduleWithinWhatConvergesIsWarnedOfThoughItWaitsForAValue(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("pkgs/alarm/up1x-package.yaml", alarmPackage(
		"    - { id: at, template: { apiVersion: events.up1x.dev/v1alpha1, kind: Source, spec: { type: cron, schedule: \"0 3 * * *\", timezone: \"${self.spec.zone}\" } } }\n",
		`---
apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: sites.alarm.example.com }
spec:
  group: alarm.example.com
  names: { kind: Site, plural: sites, singular: site }
  shorthand: sites
  owner: { compose: true }
  versions: [{ name: v1, schema: { spec: { type: object } } }]
  compose:
    - { id: web, template: { apiVersion: runtime.up1x.dev/v1alpha1, kind: Service, spec: { backend: process, restart: never, command: [sleep, "3600"] } } }
    - { id: alarm, template: { apiVersion: alarm.example.com/v1, kind: Alarm, spec: { zone: "${web.status.outputs.host == 'x' ? 'UTC' : 'UTC'}" } } }
`))
	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/alarm]\nsites: { blog: {} }\n")
	if found := w.unattended(); len(found) != 1 || found[0].Object != "Source/blog-alarm-at" {
		t.Errorf("check finds %+v, want that Source/blog-alarm-at stops with the kernel", found)
	}
}
