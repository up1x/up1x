package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/storeloc"
)

// tickEvents returns the ids of the events of the Source tick in the event
// log, oldest first. A running kernel shares the store.
func (w *world) tickEvents() []string {
	w.t.Helper()
	loc, err := w.location()
	if err != nil {
		w.t.Fatal(err)
	}
	ctx := context.Background()
	st, err := store.Open(ctx, loc.Database(), store.Options{Workspace: loc.Workspace})
	if err != nil {
		w.t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	evs, _, err := st.EventsAfter(ctx, 0, "tick", 1000)
	if err != nil {
		w.t.Fatal(err)
	}
	var out []string
	for _, e := range evs {
		var ev struct {
			ID   string `json:"id"`
			Data struct {
				ScheduledTime string `json:"scheduledTime"`
			} `json:"data"`
		}
		if err := json.Unmarshal(e.JSON, &ev); err != nil {
			w.t.Fatal(err)
		}
		if !strings.HasSuffix(ev.ID, "/"+ev.Data.ScheduledTime) {
			w.t.Errorf("event %s is for %s, want the uid of the Source and its time as its id", ev.ID, ev.Data.ScheduledTime)
		}
		out = append(out, ev.ID)
	}
	return out
}

func TestACronSourceEmitsOnItsScheduleAndARestartedKernelEmitsNothingTwice(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	root := "up1x: 1\nproject: { name: clock }\nsources:\n  tick: "

	cron := root + "{ type: cron, schedule: \"* * * * * *\", timezone: UTC }\n"
	w.write("up1x.yaml", cron)
	w.must("apply")

	// A webhook needs up1x serve, and logtail is not supported yet: the
	// apply refuses both, saying why, once the Package is installed.
	for spec, want := range map[string]string{
		"{ type: webhook }": "needs up1x serve",
		"{ type: logtail }": "logtail is not supported yet",
	} {
		w.write("up1x.yaml", root+spec+"\n")
		if r := w.up1x(nil, "apply"); r.code == 0 || !strings.Contains(r.stderr+r.stdout, want) {
			t.Errorf("apply of %s = %d %q %q, want it refused saying %q", spec, r.code, r.stdout, r.stderr, want)
		}
	}
	w.write("up1x.yaml", cron)
	if !eventually(func() bool { return len(w.tickEvents()) >= 2 }) {
		t.Fatalf("events before the restart = %v, want one a second", w.tickEvents())
	}
	w.stopKernel()
	before := w.tickEvents()
	onSchedule(t, before)

	// Any command starts the kernel again, with its sources.
	w.must("get", "source/tick")
	if !eventually(func() bool { return len(w.tickEvents()) >= len(before)+2 }) {
		t.Fatalf("events after the restart = %v, want more than %v", w.tickEvents(), before)
	}
	w.stopKernel()
	after := w.tickEvents()
	onSchedule(t, after[len(before):])
	seen := map[string]bool{}
	for i, id := range after {
		if seen[id] || (i > 0 && id <= after[i-1]) {
			t.Fatalf("events = %v, want each time once and in order", after)
		}
		seen[id] = true
	}
}

// onSchedule fails the test unless two of the events, which a Source of every
// second emitted one after another, are no more than 3 seconds apart, as a busy
// machine may skip a time.
func onSchedule(t *testing.T, events []string) {
	t.Helper()
	var last time.Time
	for _, id := range events {
		at, err := time.Parse(time.RFC3339, id[strings.LastIndex(id, "/")+1:])
		if err != nil {
			t.Fatal(err)
		}
		if !last.IsZero() && at.Sub(last) <= 3*time.Second {
			return
		}
		last = at
	}
	t.Errorf("events = %v, want one a second", events)
}

// triggerRuns returns the Runs of command/<name>, as up1x get runs prints
// them.
func (w *world) triggerRuns(target string) []map[string]any {
	w.t.Helper()
	var list struct{ Items []map[string]any }
	if err := json.Unmarshal([]byte(w.must("get", "runs", "-o", "json").stdout), &list); err != nil {
		w.t.Fatal(err)
	}
	var out []map[string]any
	for _, r := range list.Items {
		spec, _ := r["spec"].(map[string]any)
		tgt, _ := spec["target"].(map[string]any)
		if tgt["name"] == target {
			out = append(out, r)
		}
	}
	return out
}

func TestASuspendedSourceEmitsNothingAndASuspendedTriggerRunsNothing(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	declare := func(source, trigger string) {
		t.Helper()
		w.write("up1x.yaml", "up1x: 1\nproject: { name: clock }\n"+
			"policies:\n  - { name: tick-runs-freely, kind: Command, action: run, when: \"object.metadata.name == 'noted'\", allow: true }\n"+
			"commands:\n  noted: { argv: [\"true\"] }\n"+
			"sources:\n  tick: { type: cron, schedule: \"* * * * * *\", timezone: UTC, concurrency: allow"+source+" }\n"+
			"triggers:\n  on-tick: { source: source/tick, run: [{ target: command/noted, action: run }]"+trigger+" }\n")
		w.must("apply")
	}
	w.write("up1x.yaml", "up1x: 1\nproject: { name: clock }\n")
	declare("", "")
	runs := func() int { return len(w.triggerRuns("noted")) }
	if !eventually(func() bool { return runs() > 0 }) {
		t.Fatal("no Run before anything is suspended")
	}

	declare("", ", suspend: true")
	time.Sleep(time.Second)
	was, events := runs(), len(w.tickEvents())
	if !eventually(func() bool { return len(w.tickEvents()) >= events+3 }) || runs() != was {
		t.Errorf("%d Runs after %d events, want still %d while the Trigger is suspended", runs(), len(w.tickEvents())-events, was)
	}
	skipped := w.tickEvents()

	declare(", suspend: true", "")
	time.Sleep(time.Second)
	events = len(w.tickEvents())
	time.Sleep(3 * time.Second)
	if got := len(w.tickEvents()); got != events {
		t.Errorf("%d events while the Source is suspended, want none", got-events)
	}

	declare("", "")
	was = runs()
	if !eventually(func() bool { return runs() > was }) {
		t.Fatal("no Run once both go on")
	}
	// No Run came later for an event that the Trigger passed over.
	made := map[string]bool{}
	for _, r := range w.triggerRuns("noted") {
		cause, _ := r["spec"].(map[string]any)["causedBy"].(map[string]any)
		made[fmt.Sprint(cause["event"])] = true
	}
	for _, id := range skipped[len(skipped)-2:] {
		if made["tick/"+id] {
			t.Errorf("a Run was made for %s, which came while the Trigger was suspended", id)
		}
	}
	if len(made) < 2 {
		t.Errorf("the Runs name the events %v, want those that made them", made)
	}

	// A Source that goes on emits the time it missed, which a Trigger that goes on
	// with it does not pass over.
	for range 3 {
		declare(", suspend: true", ", suspend: true")
		time.Sleep(time.Second)
		before := len(w.tickEvents())
		time.Sleep(2 * time.Second)
		declare(", missed: runOnce", "")
		if !eventually(func() bool { return len(w.tickEvents()) > before }) {
			t.Fatal("no event once the Source goes on")
		}
		first := "tick/" + w.tickEvents()[before]
		if !eventually(func() bool {
			for _, r := range w.triggerRuns("noted") {
				if cause, _ := r["spec"].(map[string]any)["causedBy"].(map[string]any); cause["event"] == first {
					return true
				}
			}
			return false
		}) {
			t.Fatalf("no Run for %s, the first event after both went on together", first)
		}
	}
}

func TestACronSourceTriggersACommandOncePerTimeAsThePrincipalWhoAppliedTheTrigger(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	entry := "up1x: 1\nproject: { name: clock }\n" +
		"policies:\n  - { name: tick-runs-freely, kind: Command, action: run, when: \"object.metadata.name == 'tick'\", allow: true }\n" +
		"commands:\n  tick:\n    argv: [sh, -c, 'echo \"tick at $UP1X_INPUT_AT\"']\n" +
		"    inputs: { type: object, properties: { at: { type: string } } }\n" +
		"sources:\n  every-second: { type: cron, schedule: \"* * * * * *\", timezone: UTC, concurrency: allow }\n"
	trigger := "triggers:\n  on-tick:\n    source: source/every-second\n" +
		"    run: [{ target: command/tick, action: run, with: { at: \"${event.data.scheduledTime}\" } }]\n"
	w.write("up1x.yaml", entry+trigger)
	w.must("apply")

	// What is not supported yet, a when on a field the events of the Source
	// lack, and a template on one, are refused at their field.
	for spec, want := range map[string]string{
		"    batch: { max: 10 }\n":             "batch is not supported yet",
		"    when: event.data.tidakAda == 1\n": "data.tidakAda",
		"    system: true\n":                   "not both",
	} {
		w.write("up1x.yaml", entry+trigger+spec)
		if r := w.up1x(nil, "apply"); r.code == 0 || !strings.Contains(r.stderr+r.stdout, want) {
			t.Errorf("apply with %q = %d %q %q, want it refused saying %q", spec, r.code, r.stdout, r.stderr, want)
		}
	}
	w.write("up1x.yaml", strings.Replace(entry+trigger, "${event.data.scheduledTime}", "${event.tidakAda}", 1))
	if r := w.up1x(nil, "apply"); r.code == 0 || !strings.Contains(r.stderr+r.stdout, "/spec/run/0/with/at") {
		t.Errorf("apply of a template on a missing attribute = %d %q %q, want it refused at /spec/run/0/with/at", r.code, r.stdout, r.stderr)
	}
	w.write("up1x.yaml", strings.Replace(entry, "concurrency: allow", "concurrency: replace", 1)+trigger)
	if r := w.up1x(nil, "apply"); r.code == 0 || !strings.Contains(r.stderr+r.stdout, "not supported yet") {
		t.Errorf("apply of concurrency replace = %d %q %q, want it refused", r.code, r.stdout, r.stderr)
	}
	w.write("up1x.yaml", entry+trigger)
	w.must("apply")

	spec := w.object("trigger/on-tick")["spec"].(map[string]any)
	if with := spec["run"].([]any)[0].(map[string]any)["with"].(map[string]any); with["at"] != "${event.data.scheduledTime}" {
		t.Errorf("with = %v, want the template kept as written", with)
	}
	var runs []map[string]any
	if !eventually(func() bool { runs = w.triggerRuns("tick"); return len(runs) >= 2 }) {
		t.Fatalf("Runs of command/tick = %d, want one a second", len(runs))
	}
	user := os.Getenv("USER")
	events := map[string]bool{}
	for _, r := range runs {
		s := r["spec"].(map[string]any)
		caused, _ := s["causedBy"].(map[string]any)
		ev, _ := caused["event"].(string)
		if s["principal"] != "user:"+user || s["surface"] != "event" || s["createdBy"] != "plugin:events" || s["onBehalfOf"] != "trigger.events.up1x.dev/on-tick" || !strings.HasPrefix(ev, "every-second/") {
			t.Errorf("Run spec = %v, want user:%s, surface event, plugin:events, trigger.events.up1x.dev/on-tick and an event of every-second", s, user)
		}
		if events[ev] {
			t.Errorf("two Runs for the event %s", ev)
		}
		events[ev] = true
	}
	name := runs[0]["metadata"].(map[string]any)["name"].(string)
	var logs string
	if !eventually(func() bool { logs = w.must("logs", name).stdout; return strings.Contains(logs, "tick at 20") }) {
		t.Errorf("logs = %q, want the time of the event in the input", logs)
	}

	// A Trigger an agent applies makes the Runs of the agent.
	w.write("up1x.yaml", entry+strings.Replace(trigger, "on-tick", "by-agent", 1))
	if r := w.up1x([]string{"UP1X_AGENT=1"}, "apply"); r.code != 0 {
		t.Fatalf("apply by an agent = %d %q %q", r.code, r.stdout, r.stderr)
	}
	var agentRuns []map[string]any
	if !eventually(func() bool {
		agentRuns = nil
		for _, r := range w.triggerRuns("tick") {
			if r["spec"].(map[string]any)["onBehalfOf"] == "trigger.events.up1x.dev/by-agent" {
				agentRuns = append(agentRuns, r)
			}
		}
		return len(agentRuns) > 0
	}) {
		t.Fatal("the Trigger of the agent made no Run")
	}
	for _, r := range agentRuns {
		if p := r["spec"].(map[string]any)["principal"]; p != "agent:"+user {
			t.Errorf("Run of the Trigger of an agent has principal %v, want agent:%s", p, user)
		}
	}
}

// eventually reports whether ok becomes true within a minute.
func eventually(ok func() bool) bool {
	for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		if ok() {
			return true
		}
	}
	return false
}

func TestAKernelServiceKeepsACronSourceMakingRunsWithNoClient(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", "up1x: 1\nproject: { name: clock }\n"+
		"policies:\n  - { name: tick-runs-freely, kind: Command, action: run, when: \"object.metadata.name == 'tock'\", allow: true }\n"+
		"commands:\n  tock: { argv: [\"true\"] }\n"+
		"sources:\n  every-second: { type: cron, schedule: \"* * * * * *\", timezone: UTC, concurrency: allow }\n"+
		"triggers:\n  on-tick:\n    source: source/every-second\n    run: [{ target: command/tock, action: run }]\n")
	w.stopKernel()
	// The kernel runs as its service manager would run it. The context of the
	// test ends before its cleanup, and would kill the kernel while that stops
	// it.
	cmd := exec.CommandContext(context.WithoutCancel(t.Context()), built.up1x, "kernel", "--service")
	cmd.Dir, cmd.Env = w.ws, w.env
	w.startService(cmd, make(chan int, 1))
	var loc *storeloc.Location
	if !eventually(func() bool {
		var err error
		if loc, err = w.location(); err != nil {
			return false
		}
		in, ok, _ := daemon.ReadInfo(loc.Dir)
		return ok && in.PID == cmd.Process.Pid
	}) {
		t.Fatal("the kernel service does not run")
	}
	w.must("apply")
	// No client is connected while the Source ticks: the Runs are read
	// from the store, which the kernel shares.
	st, err := store.Open(t.Context(), loc.Database(), store.Options{Workspace: loc.Workspace})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	runs := func() int {
		page, err := st.List(t.Context(), store.ListOptions{APIVersion: "up1x.dev/v1alpha1", Kind: "Run"})
		if err != nil {
			t.Fatal(err)
		}
		return len(page.Items)
	}
	before := runs()
	if !eventually(func() bool { return runs() >= before+2 }) {
		t.Errorf("Runs = %d with no client, %d before; want one a second", runs(), before)
	}
}

func TestDoctorReportsAnInstalledKernelServiceThatDoesNotRun(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("no user service manager")
	}
	w := started(t)
	w.stopKernel()
	loc, err := w.location()
	if err != nil {
		t.Fatal(err)
	}
	home := strings.TrimPrefix(w.env[0], "HOME=")
	svc := daemon.NewService(loc.ID, daemon.ServiceOptions{Home: home})
	if err := os.MkdirAll(filepath.Dir(svc.Path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(svc.Path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r := w.up1x(nil, "doctor")
	if !strings.Contains(r.stdout, "✓ kernel service "+svc.Name) || !strings.Contains(r.stdout, "! no kernel runs, though its service is installed") {
		t.Errorf("doctor = %q, want the service and that its kernel does not run", r.stdout)
	}
}

// failures is a workspace with the Trigger that the README of the Package events shows for
// Runs that failed, and a Command, a Workflow and a kind with steps that fail. script is what
// the Command that the Trigger runs does.
func failures(t *testing.T, script string) *world {
	t.Helper()
	var recipe string
	for _, block := range blocks(t, "plugins/events/README.md", "yaml") {
		if strings.Contains(block, "system: true") {
			recipe = block
		}
	}
	const prints = `script: echo "$UP1X_INPUT_TEXT"`
	for _, part := range []string{"commands:\n", "policies:\n", prints} {
		if strings.Count(recipe, part) != 1 {
			t.Fatalf("the recipe of the README has %q %d times, want once:\n%s", part, strings.Count(recipe, part), recipe)
		}
	}
	w := newWorld(t)
	w.write("pkgs/backup/up1x-package.yaml", backupPackage)
	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/backup]\nbackups: { site: { folder: site } }\n"+
		"workflows:\n  night: { steps: [{ target: command/backup, action: run }] }\n"+
		"  weekly: { steps: [{ target: backup/site, action: spoil }] }\n"+
		strings.NewReplacer(
			prints, script,
			"commands:\n", "commands:\n  backup: { argv: [\"false\"] }\n  last: { argv: [\"false\"] }\n",
			"policies:\n", "policies:\n  - { name: others, kind: [Command, Backup, Host], action: [run, spoil, exec], when: \"object.metadata.name != 'notify'\", allow: true }\n",
		).Replace(recipe))
	w.must("check")
	w.must("apply")
	return w
}

// fails runs target, and returns the name of its Run, which failed.
func (w *world) fails(target string) string {
	w.t.Helper()
	r := w.up1x(nil, "run", target)
	if r.code != 1 {
		w.t.Fatalf("run %s = %d %q %q, want it to fail", target, r.code, r.stdout, r.stderr)
	}
	_, name, _ := strings.Cut(target, "/")
	return runNameOf(w.lastRunOf(name))
}

// told returns the texts that the Trigger of failures gave to its Command, sorted, once one of
// them is about the Run last. The Trigger handles events in their order, so none is to come for
// what failed before last.
func (w *world) told(last string) (texts []string) {
	w.t.Helper()
	if !eventually(func() bool {
		texts = nil
		for _, r := range w.triggerRuns("notify") {
			in, _ := r["spec"].(map[string]any)["inputs"].(map[string]any)
			texts = append(texts, fmt.Sprint(in["text"]))
		}
		return slices.ContainsFunc(texts, func(s string) bool { return strings.HasSuffix(s, last) })
	}) {
		w.t.Fatalf("told %q, want of %s too", texts, last)
	}
	slices.Sort(texts)
	return texts
}

func TestTheTriggerOfTheReadmeTellsOnceOfEachRunThatFailed(t *testing.T) {
	t.Parallel()
	w := failures(t, `script: echo "$UP1X_INPUT_TEXT"`)
	command := w.fails("command/backup")
	flat := w.fails("workflow/night")
	nested := w.fails("workflow/weekly")
	last := w.fails("command/last")
	want := []string{
		"Command/backup failed: up1x logs " + command,
		"Command/last failed: up1x logs " + last,
		"Workflow/night failed: up1x logs " + flat,
		"Workflow/weekly failed: up1x logs " + nested,
	}
	if diff := cmp.Diff(want, w.told(last)); diff != "" {
		t.Errorf("told (-want +got):\n%s", diff)
	}
	// Each of them ran, and nobody was asked.
	var printed []string
	for _, r := range w.triggerRuns("notify") {
		name := runNameOf(r)
		if !eventually(func() bool { return w.runStatus(name)["phase"] == "Succeeded" }) {
			t.Fatalf("the Run %s of notify is %v, want it to succeed", name, w.runStatus(name))
		}
		log, _ := document(t, "json", w.must("logs", name, "-o", "json"))["log"].(string)
		printed = append(printed, strings.TrimSuffix(log, "\n"))
	}
	slices.Sort(printed)
	if diff := cmp.Diff(want, printed); diff != "" {
		t.Errorf("notify printed (-want +got):\n%s", diff)
	}
	w.must("logs", command)
}

func TestTheTriggerOfTheReadmeDoesNotTellThatItsOwnCommandFailed(t *testing.T) {
	t.Parallel()
	w := failures(t, "script: exit 3")
	first := w.fails("command/backup")
	w.told(first)
	if !eventually(func() bool { return w.runStatus(runNameOf(w.triggerRuns("notify")[0]))["phase"] == "Failed" }) {
		t.Fatal("the Command that tells did not fail")
	}
	last := w.fails("command/last")
	want := []string{"Command/backup failed: up1x logs " + first, "Command/last failed: up1x logs " + last}
	if diff := cmp.Diff(want, w.told(last)); diff != "" {
		t.Errorf("told (-want +got):\n%s", diff)
	}
}
