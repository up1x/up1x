package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/storeloc"
)

// standInManager is a script in the place of launchctl, systemctl and loginctl: it notes
// its calls, and runs the kernel service of one workspace as they ask. It fails to load one
// while the file broken is there.
const standInManager = `#!/bin/sh
cd %q || exit 1
echo "$(basename "$0") $*" >>calls
runs() { [ -e pid ] && kill -0 "$(cat pid)" 2>/dev/null; }
start() {
	runs && return
	nohup %q kernel --service -C %q -f up1x.yaml </dev/null >>log 2>&1 &
	echo $! >pid
}
case "$(basename "$0") $*" in
loginctl*) echo yes ;;
*bootstrap* | *" restart "*)
	[ ! -e broken ] || { echo "the manager is broken" >&2; exit 5; }
	touch loaded
	start ;;
*kickstart* | *" start "*) [ -e loaded ] || exit 3; start ;;
*bootout* | *disable*)
	[ -e loaded ] || case "$*" in *disable*) exit 0 ;; *) exit 3 ;; esac
	rm loaded
	! runs || kill "$(cat pid)" ;;
*" print "*) [ -e loaded ] || exit 113
	! runs || printf '\tstate = running\n' ;;
*is-active*) runs || exit 3 ;;
esac
`

// standIn is where the stand-in for the service manager of a world keeps what it does.
type standIn struct {
	w   *world
	dir string
}

// withStandIn puts a stand-in for the service manager in front of the PATH of the commands
// of w, so that they install no service on the machine that runs the tests.
func (w *world) withStandIn() *standIn {
	w.t.Helper()
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		w.t.Skip("no user service manager")
	}
	m := &standIn{w: w, dir: w.t.TempDir()}
	bin := filepath.Join(m.dir, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		w.t.Fatal(err)
	}
	for _, name := range []string{"launchctl", "systemctl", "loginctl"} {
		if err := os.WriteFile(filepath.Join(bin, name), fmt.Appendf(nil, standInManager, m.dir, w.program, w.ws), 0o700); err != nil {
			w.t.Fatal(err)
		}
	}
	i := slices.IndexFunc(w.env, func(kv string) bool { return strings.HasPrefix(kv, "PATH=") })
	w.env[i] = "PATH=" + bin + string(filepath.ListSeparator) + strings.TrimPrefix(w.env[i], "PATH=")
	return m
}

// breaks makes the manager fail to load a service, or no longer.
func (m *standIn) breaks(broken bool) {
	m.w.t.Helper()
	p := filepath.Join(m.dir, "broken")
	err := os.Remove(p)
	if broken {
		err = os.WriteFile(p, nil, 0o600)
	}
	if err != nil {
		m.w.t.Fatal(err)
	}
}

// installed reports whether the file of the kernel service of the workspace is there, and
// whether the kernel that runs is that of the service.
func (m *standIn) installed() (file, runs bool) {
	m.w.t.Helper()
	loc, err := m.w.location()
	if err != nil {
		m.w.t.Fatal(err)
	}
	file = daemon.NewService(loc.ID, daemon.ServiceOptions{Home: m.w.envValue("HOME")}).Installed()
	c, err := daemon.Dial(m.w.t.Context(), loc)
	if err != nil {
		return file, false
	}
	defer func() { _ = c.Close() }()
	return file, c.Status.Service
}

const (
	asksForService = "Keep the kernel running as a service of your user, so that "
	installLater   = "up1x kernel install-service"
	stopsNight     = "warning: Source/night works only while the kernel runs"
)

// scheduled is an entry file with a cron Source and a Trigger for each of names, each with
// what follows a colon there as more fields of the Trigger.
func scheduled(names ...string) string {
	sources, triggers := "sources:\n", "triggers:\n"
	for _, n := range names {
		name, fields, _ := strings.Cut(n, ":")
		sources += "  " + name + ": { type: cron, schedule: \"0 3 * * *\", timezone: UTC }\n"
		triggers += "  " + name + ": { source: source/" + name + ", run: [{ target: host/local, action: probe }]" + fields + " }\n"
	}
	return "up1x: 1\nproject: { name: clock }\n" + sources + triggers
}

// answers runs an apply at a terminal that asks once about the kernel service for what,
// types answer, and returns the screen.
func (w *world) answers(what, answer string) string {
	w.t.Helper()
	p := w.onTerminal("apply")
	p.sees(asksForService + what + " goes on? [y/N] ")
	p.types(answer)
	if code := p.ends(); code != 0 {
		w.t.Errorf("apply = %d, want 0\n%s", code, p.screen())
	}
	if n := strings.Count(p.screen(), "[y/N]"); n != 1 {
		w.t.Errorf("the apply asks %d times, want once\n%s", n, p.screen())
	}
	return p.screen()
}

// asksNothing runs an apply at a terminal that asks nothing, and returns the screen.
func (w *world) asksNothing(args ...string) string {
	w.t.Helper()
	p := w.onTerminal(append([]string{"apply"}, args...)...)
	if code := p.ends(); code != 0 || strings.Contains(p.screen(), "[y/N]") {
		w.t.Errorf("apply %v = %d, want 0 and no question\n%s", args, code, p.screen())
	}
	return p.screen()
}

func TestOneYesKeepsTheScheduleOfTheExampleGoing(t *testing.T) {
	t.Parallel()
	w := newWorldOf(t, "events")
	m := w.withStandIn()
	screen := w.answers("Source/every-minute", "y\n")
	if file, runs := m.installed(); !file || !runs {
		t.Fatalf("service file %v, its kernel runs %v; want both\n%s", file, runs, screen)
	}
	if summary, question := strings.Index(screen, " created\r\n"), strings.Index(screen, asksForService); summary < 0 || question < summary {
		t.Errorf("the question comes before what the apply did:\n%s", screen)
	}
	if screen := w.asksNothing(); strings.Contains(screen, "works only while") {
		t.Errorf("an apply with the service warns:\n%s", screen)
	}
}

func TestANoToTheKernelServiceInstallsNothingAndSaysHowToDoItLater(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	m := w.withStandIn()
	w.write("up1x.yaml", scheduled("night", "noon"))
	// Two Sources are one question.
	screen := w.answers("Source/night, Source/noon", "\n")
	if _, after, _ := strings.Cut(screen, "[y/N]"); !strings.Contains(after, installLater) {
		t.Errorf("after a no the screen has %q, want the command", after)
	}
	if file, _ := m.installed(); file {
		t.Error("a no installs the service")
	}

	// What only changes is warned of, and asks nothing.
	w.write("up1x.yaml", strings.Replace(scheduled("night", "noon"), "0 3", "0 4", 1))
	if screen := w.asksNothing(); !strings.Contains(screen, stopsNight) || !strings.Contains(screen, installLater) {
		t.Errorf("a change says\n%s\nwant the warning and the command", screen)
	}
	// A new Trigger of a Source that does not change is a question, and so is one that
	// goes on again; one that is suspended is none.
	second := func(fields string) string {
		return "  again: { source: source/night, run: [{ target: host/local, action: probe }]" + fields + " }\n"
	}
	base := strings.Replace(scheduled("night", "noon"), "0 3", "0 4", 1)
	w.write("up1x.yaml", base+second(", suspend: true"))
	if screen := w.asksNothing(); strings.Contains(screen, "works only while") {
		t.Errorf("a suspended Trigger is warned of:\n%s", screen)
	}
	w.write("up1x.yaml", base+second(""))
	if screen := w.answers("Source/night", "n\n"); strings.Count(screen, "works only while") != 1 {
		t.Errorf("a Trigger that goes on again says\n%s\nwant one warning", screen)
	}
	w.write("up1x.yaml", base+strings.Replace(second(""), "again", "other", 1)+second(""))
	w.answers("Source/night", "n\n")
}

func TestNobodyIsAskedForTheKernelServiceWithoutATerminalOrWithOutput(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	m := w.withStandIn()
	w.write("up1x.yaml", scheduled("first"))
	w.must("apply")
	n := 0
	for name, apply := range map[string]func() string{
		"without a terminal": func() string { r := w.must("apply"); return r.stdout + r.stderr },
		"for a dry run":      func() string { return w.asksNothing("--dry-run") },
		"with -o json":       func() string { return w.asksNothing("-o", "json") },
		"for an agent": func() string {
			w.env = append(w.env, "UP1X_AGENT=1")
			defer func() { w.env = w.env[:len(w.env)-1] }()
			return w.asksNothing()
		},
	} {
		n++
		added := fmt.Sprintf("night%d", n)
		w.write("up1x.yaml", scheduled("first", added))
		if out := apply(); !strings.Contains(out, "Source/"+added+" works only while the kernel runs") || !strings.Contains(out, installLater) {
			t.Errorf("%s: the apply says\n%s\nwant the warning and the command", name, out)
		}
	}
	if file, _ := m.installed(); file {
		t.Error("the service is installed")
	}
}

func TestAKernelServiceThatFailsToInstallLeavesTheApplyAsItIs(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	m := w.withStandIn()
	m.breaks(true)
	w.write("up1x.yaml", scheduled("night"))
	screen := w.answers("Source/night", "y\n")
	// It may also fail once the service is loaded, as when the kernel does not answer.
	for _, text := range []string{"the manager is broken", "to try again: " + installLater, installLater + " --uninstall"} {
		if !strings.Contains(screen, text) {
			t.Errorf("the screen has\n%s\nwant %q", screen, text)
		}
	}
	if strings.Contains(screen, "is not installed") {
		t.Errorf("the screen has\n%s\nwhich may not be so", screen)
	}
	if file, _ := m.installed(); file {
		t.Error("the file of the service is left")
	}
	w.must("get", "trigger/night")
}

func TestTheLastScheduleThatGoesLeavesTheKernelServiceAndSaysHowToRemoveIt(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	m := w.withStandIn()
	w.write("up1x.yaml", scheduled("night", "noon"))
	w.answers("Source/night, Source/noon", "y\n")
	const left, remove = "is active any more", "if nothing else needs it, remove it with up1x kernel install-service --uninstall"
	const ofKernel = "triggers: { runs: { system: true, run: [{ target: host/local, action: probe }] } }\n"
	for _, tt := range []struct{ name, entry, want string }{
		{"one of two is suspended", scheduled("night", "noon:, suspend: true"), ""},
		{"the last one is suspended", scheduled("night:, suspend: true", "noon:, suspend: true"), "no Trigger "},
		{"nothing changes", scheduled("night:, suspend: true", "noon:, suspend: true"), ""},
		{"one goes on again", scheduled("night"), ""},
		{"the last Source goes, and a Trigger of up1x itself comes", "up1x: 1\nproject: { name: clock }\n" + ofKernel, "no Source "},
		{"all are deleted", "up1x: 1\nproject: { name: clock }\n", "no Trigger "},
	} {
		w.write("up1x.yaml", tt.entry)
		screen := w.asksNothing()
		if tt.want == "" && strings.Contains(screen, left) || tt.want != "" && (!strings.Contains(screen, tt.want+left) || !strings.Contains(screen, remove)) {
			t.Errorf("%s: the apply says\n%s\nwant %q", tt.name, screen, tt.want)
		}
	}
	if file, runs := m.installed(); !file || !runs {
		t.Errorf("service file %v, its kernel runs %v; want both still", file, runs)
	}
	// Without the service there is nothing to say.
	w.must("kernel", "install-service", "--uninstall")
	w.write("up1x.yaml", scheduled("night"))
	w.must("apply")
	w.write("up1x.yaml", "up1x: 1\nproject: { name: clock }\n")
	if screen := w.asksNothing(); strings.Contains(screen, left) {
		t.Errorf("without a service the apply says\n%s", screen)
	}
}

// from runs up1x with args in the folder dir.
func (w *world) from(dir string, args ...string) result {
	w.t.Helper()
	c := *w
	c.ws = dir
	return c.up1x(nil, args...)
}

// lists waits until up1x workspace list has want, as listed gives it: a kernel writes what
// it lists a moment after it changed.
func (w *world) lists(when string, want ...string) {
	w.t.Helper()
	if !eventually(func() bool { return slices.Equal(w.listed(), want) }) {
		w.t.Errorf("%s: the list has %q, want %q", when, w.listed(), want)
	}
}

// listed returns the kernel, the service and the problem that up1x workspace list, run in another folder,
// has for each store of the workspace, sorted.
func (w *world) listed() (out []string) {
	w.t.Helper()
	r := w.from(w.repo, "workspace", "list")
	head, rows, _ := strings.Cut(r.stdout, "\n")
	at := strings.Index(head, "KERNEL")
	if r.code != 0 || at < 0 {
		w.t.Fatalf("workspace list = %d %q %q", r.code, r.stdout, r.stderr)
	}
	for row := range strings.Lines(rows) {
		if strings.Contains(row, w.ws+" ") {
			out = append(out, strings.Join(strings.Fields(row[at:]), " "))
		}
	}
	slices.Sort(out)
	return out
}

func TestTheListOfWorkspacesShowsWhichHaveAKernelService(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	m := w.withStandIn()
	w.must("apply")
	w.lists("without a service", "running")
	w.must("kernel", "install-service")
	w.lists("with one", "running running")
	w.stopKernel()
	w.lists("with one that stopped", "stopped stopped")
	if _, runs := m.installed(); runs {
		t.Error("the list started the kernel")
	}
}

func TestStoppingTheKernelLeavesThatOfAServiceToItsManager(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	m := w.withStandIn()
	w.must("apply")
	w.must("kernel", "install-service")
	r := w.up1x(nil, "kernel", "stop")
	if r.code != 1 || !strings.Contains(r.stderr, "up1x kernel install-service --uninstall") {
		t.Errorf("kernel stop = %d %q %q, want it refused with what removes the service", r.code, r.stdout, r.stderr)
	}
	if file, runs := m.installed(); !file || !runs {
		t.Errorf("after the refusal the service is there: %v, runs: %v", file, runs)
	}
	w.must("kernel", "install-service", "--uninstall")
	if r := w.must("kernel", "stop"); !strings.Contains(r.stdout, "no kernel runs") {
		t.Errorf("kernel stop after the uninstall says %q", r.stdout)
	}
}

func TestAWorkspaceWithAKernelServiceIsNotRemoved(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	m := w.withStandIn()
	w.must("apply")
	w.must("kernel", "install-service")
	loc, err := w.location()
	if err != nil {
		t.Fatal(err)
	}
	refused := func(when string) {
		t.Helper()
		if r := w.up1x(nil, "workspace", "remove", "--force"); r.code != 2 || !strings.Contains(r.stderr, "up1x kernel install-service --uninstall") {
			t.Errorf("%s: workspace remove = %d %q %q, want it refused with what removes the service", when, r.code, r.stdout, r.stderr)
		}
		if _, err := os.Stat(loc.Database()); err != nil {
			t.Errorf("%s: %v", when, err)
		}
	}
	refused("with a service that runs")
	if file, runs := m.installed(); !file || !runs {
		t.Errorf("after the refusal the service is there: %v, runs: %v", file, runs)
	}
	w.stopKernel()
	refused("with one that stopped")
	w.must("kernel", "install-service", "--uninstall")
	p := w.onTerminal("workspace", "remove")
	p.sees("Remove it for good? [y/N] ")
	p.types("y\n")
	if code := p.ends(); code != 0 {
		t.Errorf("workspace remove = %d\n%s", code, p.screen())
	}
	if _, err := os.Stat(loc.Dir); !os.IsNotExist(err) {
		t.Errorf("the store is left: %v", err)
	}
}

func TestTheKernelServicesOfAFolderThatIsGoneAreRemovedByItsPath(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.withStandIn()
	entry := w.entry()
	installed := func() []string {
		t.Helper()
		var out []string
		for _, dir := range []string{"Library/LaunchAgents", ".config/systemd/user"} {
			files, _ := filepath.Glob(filepath.Join(w.envValue("HOME"), dir, "up1x-kernel-*"))
			for _, f := range files {
				out = append(out, strings.TrimSuffix(filepath.Base(f), filepath.Ext(f)))
			}
		}
		return out
	}
	// The folder is made, and goes, twice: each time it has a store of its own.
	for n := 1; n <= 2; n++ {
		w.write("up1x.yaml", entry)
		w.must("apply")
		w.must("kernel", "install-service")
		if got := installed(); len(got) != n {
			t.Fatalf("services = %q, want %d", got, n)
		}
		if err := os.RemoveAll(w.ws); err != nil {
			t.Fatal(err)
		}
		w.lists("without the folder", slices.Repeat([]string{"stopped stopped folder missing"}, n)...)
	}
	names := installed()
	r := w.from(w.repo, "kernel", "install-service", "--uninstall", "-C", w.ws)
	if r.code != 0 || len(installed()) != 0 {
		t.Errorf("uninstall = %d %q %q, with %q left", r.code, r.stdout, r.stderr, installed())
	}
	for _, name := range names {
		if !strings.Contains(r.stdout, "kernel service "+name+" removed\n") {
			t.Errorf("uninstall says %q, want %s named", r.stdout, name)
		}
	}
	// The stores stay, without a service.
	w.lists("after the uninstall", "stopped folder missing", "stopped folder missing")
	if r := w.from(w.repo, "kernel", "install-service", "--uninstall", "-C", w.ws); r.code != 0 || !strings.Contains(r.stdout, "no kernel service is installed") {
		t.Errorf("a second uninstall = %d %q %q", r.code, r.stdout, r.stderr)
	}
	if r := w.from(w.repo, "kernel", "install-service", "-C", w.ws); r.code == 0 {
		t.Errorf("install in a folder that is gone = %q", r.stdout)
	}
	if r := w.from(w.repo, "kernel", "install-service", "--uninstall", "-C", w.ws+"-other"); r.code == 0 {
		t.Errorf("uninstall of a folder that never was = %q", r.stdout)
	}
}

func TestAnUninstallAlsoRemovesTheServiceOfTheWorkspaceThatWasInTheFolderBefore(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.withStandIn()
	w.must("apply")
	w.must("kernel", "install-service")
	w.stopKernel()
	// As after git clean.
	if err := os.RemoveAll(filepath.Join(w.ws, ".up1x")); err != nil {
		t.Fatal(err)
	}
	w.must("apply")
	if r := w.must("kernel", "install-service", "--uninstall"); strings.Count(r.stdout, " removed\n") != 1 {
		t.Errorf("uninstall says %q, want the service of before removed", r.stdout)
	}
	w.lists("after the uninstall", "running", "stopped")
}

func TestAScheduleWithinACompositionThatGoesLeavesTheKernelService(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.withStandIn()
	w.write("pkgs/alarm/up1x-package.yaml", "package: { name: alarm, version: 1.0.0 }\ndefinitions: [\"defs/*.yaml\"]\n")
	w.write("pkgs/alarm/defs/alarm.yaml", `apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: alarms.alarm.example.com }
spec:
  group: alarm.example.com
  names: { kind: Alarm, plural: alarms, singular: alarm }
  shorthand: alarms
  owner: { compose: true }
  versions: [{ name: v1, served: true, storage: true, schema: { spec: { type: object, properties: { suspend: { type: boolean, default: false } } } } }]
  compose:
    - { id: at, template: { apiVersion: events.up1x.dev/v1alpha1, kind: Source, metadata: { name: at }, spec: { type: cron, schedule: "0 3 * * *", timezone: UTC, suspend: "${self.spec.suspend}" } } }
    - { id: ring, template: { apiVersion: events.up1x.dev/v1alpha1, kind: Trigger, metadata: { name: ring }, spec: { source: source/at, suspend: "${self.spec.suspend}", run: [{ target: host/local, action: probe }] } } }
    - { id: bell, template: { apiVersion: runtime.up1x.dev/v1alpha1, kind: Service, spec: { backend: process, restart: never, suspend: "${self.spec.suspend}", command: [sleep, "3600"] } } }
`)
	const head = "up1x: 1\nproject: { name: clock }\npackages: [./pkgs/alarm]\n"
	const left = "no Source or Trigger is active any more"
	w.write("up1x.yaml", head+"alarms: { wake: {} }\n")
	w.answers("Source/at", "y\n")
	if screen := w.asksNothing(); strings.Contains(screen, left) {
		t.Errorf("an apply that changes nothing says\n%s", screen)
	}
	w.write("up1x.yaml", head+"alarms: { wake: { suspend: true } }\n")
	if screen := w.asksNothing(); !strings.Contains(screen, left) {
		t.Errorf("suspending the Composition says\n%s\nwant %q", screen, left)
	}
	w.write("up1x.yaml", head+"alarms: { wake: {} }\n")
	w.asksNothing()
	w.write("up1x.yaml", head)
	if screen := w.asksNothing(); !strings.Contains(screen, left) {
		t.Errorf("deleting the Composition says\n%s\nwant %q", screen, left)
	}
}

func TestAScheduleOfACompositionThatNothingConvergesRunsAfterTheApply(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.withStandIn()
	w.write("pkgs/alarm/up1x-package.yaml", "package: { name: alarm, version: 1.0.0 }\ndefinitions: [\"defs/*.yaml\"]\n")
	definition := func(more string) {
		w.write("pkgs/alarm/defs/alarm.yaml", `apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: alarms.alarm.example.com }
spec:
  group: alarm.example.com
  names: { kind: Alarm, plural: alarms, singular: alarm }
  shorthand: alarms
  owner: { compose: true }
  versions: [{ name: v1, served: true, storage: true, schema: { spec: { type: object, properties: { suspend: { type: boolean, default: false } } } } }]
  compose:
    - { id: tick, template: { apiVersion: events.up1x.dev/v1alpha1, kind: Source, metadata: { name: tick }, spec: { type: cron, schedule: "* * * * * *", timezone: UTC, suspend: "${self.spec.suspend}" } } }
`+more)
	}
	const ring = `    - { id: ring, template: { apiVersion: events.up1x.dev/v1alpha1, kind: Trigger, metadata: { name: ring }, spec: { source: source/tick, suspend: "${self.spec.suspend}", run: [{ target: command/note, action: run }] } } }
`
	definition(ring)
	const head = "up1x: 1\nproject: { name: clock }\npackages: [./pkgs/alarm]\ncommands: { note: { argv: [\"true\"] } }\n"
	w.write("up1x.yaml", head+"alarms: { wake: {} }\n")
	w.answers("Source/tick", "n\n")
	if !eventually(func() bool { return len(w.triggerRuns("note")) > 0 }) {
		t.Fatal("the schedule made no Run")
	}
	quiet := func(when string) {
		t.Helper()
		// One that was due by then may still come.
		if !eventually(func() bool {
			n := len(w.triggerRuns("note"))
			time.Sleep(2500 * time.Millisecond)
			return len(w.triggerRuns("note")) == n
		}) {
			t.Errorf("the schedule goes on once %s", when)
		}
	}
	w.write("up1x.yaml", head+"alarms: { wake: { suspend: true } }\n")
	w.asksNothing()
	quiet("its Composition is suspended")

	n := len(w.triggerRuns("note"))
	w.write("up1x.yaml", head+"alarms: { wake: {} }\n")
	w.answers("Source/tick", "n\n")
	if !eventually(func() bool { return len(w.triggerRuns("note")) > n }) {
		t.Fatal("the schedule made no Run once its Composition is no longer suspended")
	}

	definition("")
	w.must("apply")
	if r := w.up1x(nil, "get", "trigger/ring"); r.code == 0 {
		t.Errorf("the Trigger that the Definition no longer has is still there: %s", r.stdout)
	}
	quiet("the Definition has no Trigger")

	w.write("up1x.yaml", head)
	w.asksNothing()
	quiet("its Composition is gone")
	if r := w.up1x(nil, "get", "source/tick"); r.code == 0 {
		t.Errorf("the Source is there without its Composition: %s", r.stdout)
	}
}

func TestTheRunOfATriggerInACompositionOfAnAgentIsNotAllowedByAPolicy(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("pkgs/alarm/up1x-package.yaml", "package: { name: alarm, version: 1.0.0 }\ndefinitions: [\"defs/*.yaml\"]\n")
	w.write("pkgs/alarm/defs/alarm.yaml", `apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: alarms.alarm.example.com }
spec:
  group: alarm.example.com
  names: { kind: Alarm, plural: alarms, singular: alarm }
  shorthand: alarms
  owner: { compose: true }
  versions: [{ name: v1, served: true, storage: true, schema: { spec: { type: object, properties: { target: { type: string } } } } }]
  compose:
    - { id: tick, template: { apiVersion: events.up1x.dev/v1alpha1, kind: Source, spec: { type: cron, schedule: "* * * * * *", timezone: UTC } } }
    - { id: ring, template: { apiVersion: events.up1x.dev/v1alpha1, kind: Trigger, spec: { source: "source/${self.metadata.name}-tick", run: [{ target: "${self.spec.target}", action: run }] } } }
`)
	w.write("up1x.yaml", `up1x: 1
project: { name: clock }
packages: [./pkgs/alarm]
commands: { mine: { argv: ["true"] }, theirs: { argv: ["true"] } }
alarms: { own: { target: command/mine } }
policies:
  - { name: notes, kind: Command, action: run, via: event, allow: true }
`)
	w.must("apply")
	w.agent().apply(`{"apiVersion":"alarm.example.com/v1","kind":"Alarm","metadata":{"name":"agents"},"spec":{"target":"command/theirs"}}`)
	phase := func(target string) string {
		runs := w.triggerRuns(target)
		if len(runs) == 0 {
			return ""
		}
		return phaseOf(runs[0])
	}
	if !eventually(func() bool { return phase("mine") == "Succeeded" }) {
		t.Errorf("the Run of the Trigger of the files is %q, want Succeeded", phase("mine"))
	}
	if !eventually(func() bool { return phase("theirs") == "AwaitingInput" }) {
		t.Errorf("the Run of the Trigger of the agent is %q, want it to wait for an approval", phase("theirs"))
	}
}

func TestAnUninstallBelowAWorkspaceRemovesItsServiceThoughTheFolderWasOneToo(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	m := w.withStandIn()
	w.must("apply")
	w.must("kernel", "install-service")
	below := filepath.Join(w.ws, "below")
	w.write("below/up1x.yaml", "up1x: 1\nproject: { name: below }\n")
	if r := w.from(below, "apply"); r.code != 0 {
		t.Fatalf("apply below = %d %q", r.code, r.stderr)
	}
	loc, err := storeloc.Find(below)
	if err != nil {
		t.Fatal(err)
	}
	c, err := daemon.Dial(t.Context(), loc)
	if err != nil {
		t.Fatal(err)
	}
	_ = c.Call(t.Context(), daemon.MethodShutdown, nil, nil)
	_ = c.Close()
	if err := os.Remove(filepath.Join(below, "up1x.yaml")); err != nil {
		t.Fatal(err)
	}
	r := w.from(below, "kernel", "install-service", "--uninstall")
	if file, _ := m.installed(); r.code != 0 || file || !strings.Contains(r.stdout, " removed\n") {
		t.Errorf("uninstall below = %d %q %q, service still there: %v", r.code, r.stdout, r.stderr, file)
	}
}

func TestTheLoginShellOfAKernelServiceStartsInTheWorkspace(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	dir := t.TempDir()
	shell, seen := filepath.Join(dir, "shell"), filepath.Join(dir, "seen")
	if err := os.WriteFile(shell, []byte("#!/bin/sh\npwd >"+seen+"\nprintf %s \"$PATH\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	runOnce(t, shell, seen)
	cmd := exec.CommandContext(context.WithoutCancel(t.Context()), w.program, "kernel", "--service", "-C", w.ws)
	cmd.Dir, cmd.Env = "/", append(slices.Clone(w.env), "SHELL="+shell)
	w.startService(cmd, make(chan int, 1))
	if !eventually(w.serves(builtVersion)) {
		t.Fatal("the kernel service does not run")
	}
	if got, err := os.ReadFile(seen); strings.TrimSpace(string(got)) != w.ws {
		t.Errorf("the login shell runs in %q %v, want %s, as that of a kernel that a command starts", got, err, w.ws)
	}
}
