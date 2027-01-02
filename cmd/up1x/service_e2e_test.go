package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/up1x/up1x/cmd/up1x/internal/bundled"
	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/secret"
)

// serviceWorld is a world with the Service web, whose program writes its PID to
// the file that pids reads and then sleeps. fields are more lines of its
// spec.
func serviceWorld(t *testing.T, name, fields string) (w *world, declare func(fields string)) {
	t.Helper()
	w = newWorld(t)
	declare = func(fields string) {
		w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\nservices:\n  "+name+":\n"+
			"    command: [/bin/sh, -c, 'echo $$ >>\"$0\"; exec sleep 3600', "+filepath.Join(w.ws, "pids")+"]\n"+fields)
	}
	declare(fields)
	return w, declare
}

// pids returns the PIDs that the program of the Service had, oldest first.
func (w *world) pids() []int {
	w.t.Helper()
	data, _ := os.ReadFile(filepath.Join(w.ws, "pids"))
	var out []int
	for f := range strings.FieldsSeq(string(data)) {
		pid, err := strconv.Atoi(f)
		if err != nil {
			w.t.Fatal(err)
		}
		out = append(out, pid)
	}
	return out
}

// startedTimes waits until the program of the Service has started n times, and
// returns its last PID.
func (w *world) startedTimes(n int) int {
	w.t.Helper()
	if !eventually(func() bool { return len(w.pids()) >= n }) {
		w.t.Fatalf("the program started %d times, want %d: %v", len(w.pids()), n, w.must("get", "services").stdout)
	}
	ps := w.pids()
	if len(ps) != n {
		w.t.Fatalf("the program started %d times, want %d", len(ps), n)
	}
	return ps[n-1]
}

// regexpScope finds the mark of the store in the file of a unit.
var regexpScope = regexp.MustCompile(`(?:X-Up1x-Scope=|<key>Up1xScope</key><string>)([^<\n]+)`)

func alive(pid int) bool { return syscall.Kill(pid, 0) == nil }

func (w *world) readyReason(ref string) string {
	w.t.Helper()
	st, _ := w.object(ref)["status"].(map[string]any)
	conds, _ := st["conditions"].([]any)
	for _, c := range conds {
		if m, _ := c.(map[string]any); m["type"] == "Ready" {
			return fmt.Sprint(m["status"], " ", m["reason"])
		}
	}
	return ""
}

func TestAProcessEndsWithTheKernelAndIsConvergedAgainWhenItStarts(t *testing.T) {
	w, _ := serviceWorld(t, "web", "    backend: process\n")
	w.must("apply")
	first := w.startedTimes(1)
	w.must("apply")
	w.stopKernel()
	if !eventually(func() bool { return !alive(first) }) {
		t.Fatalf("process %d outlives the kernel", first)
	}
	// Any command that starts the kernel brings it back, not only an apply.
	w.must("get", "service/web")
	second := w.startedTimes(2)
	if !eventually(func() bool { return w.readyReason("service/web") == "True Running" }) {
		t.Errorf("status = %v, want Ready", w.object("service/web")["status"])
	}
	if out, _ := w.object("service/web")["status"].(map[string]any)["outputs"].(map[string]any); !strings.HasSuffix(fmt.Sprint(out["log"]), "/services/web/output.log") {
		t.Errorf("outputs = %v, want the log of the process", out)
	}
	repaired := false
	for _, r := range w.runsOf("web", "apply") {
		repaired = repaired || r["spec"].(map[string]any)["surface"] == "controller"
	}
	if !repaired {
		t.Errorf("Runs = %v, want one of the controller", w.runsOf("web", "apply"))
	}
	// Without a client the kernel still stops as idle, and the process with
	// it.
	w.idleKernel()
	if third := w.startedTimes(3); alive(third) || alive(second) {
		t.Errorf("processes %d, %d outlive the idle kernel", second, third)
	}
	w.must("get", "service/web")
	fourth := w.startedTimes(4)
	// Its removal stops it.
	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\n")
	w.must("apply")
	if alive(fourth) {
		t.Errorf("process %d is still there after the prune", fourth)
	}
}

// The folders of the user who runs the tests, read before a test sets those
// of its world.
var userHome, userRuntimeDir = os.Getenv("HOME"), os.Getenv("XDG_RUNTIME_DIR")

// useHomeOf gives the commands of w the home folder that backend looks for units
// in: systemd reads that of the user who runs the tests, whatever HOME says. The up1x
// folder stays that of w, so nothing reaches the one of that user.
func (w *world) useHomeOf(backend string) {
	if backend != "systemd" {
		return
	}
	for i, kv := range w.env {
		switch name, _, _ := strings.Cut(kv, "="); name {
		case "HOME":
			w.env[i] = "HOME=" + userHome
		case "UP1X_HOME":
			w.env[i] = "UP1X_HOME=" + filepath.Dir(w.cfg)
		}
	}
}

// idleKernel stops the kernel and runs another, which no client calls,
// until it stops by itself as idle.
func (w *world) idleKernel() {
	w.t.Helper()
	w.stopKernel()
	for _, kv := range w.env {
		if k, v, _ := strings.Cut(kv, "="); k == "XDG_RUNTIME_DIR" || k == "HOME" || k == "UP1X_HOME" {
			w.t.Setenv(k, v)
		}
	}
	var err error
	if !eventually(func() bool {
		err = daemon.Run(w.t.Context(), daemon.Options{Dir: w.ws, Entry: "up1x.yaml", Version: builtVersion, Bundles: bundled.Packages(), Program: built.up1x, Idle: 2 * time.Second, Keyring: secret.NoKeyring{}})
		return !errors.Is(err, daemon.ErrRunning) // the kernel that stopped may still hold the store
	}) || err != nil {
		w.t.Fatal(err)
	}
}

// userServices returns the command of the service manager of the user.
func userServices(ctx context.Context, argv ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = append(os.Environ(), "HOME="+userHome, "XDG_RUNTIME_DIR="+userRuntimeDir)
	return cmd
}

// userManager skips the test where no service manager of the user answers,
// unless UP1X_TEST_SERVICES is 1, as in the continuous integration. It
// returns the backend of this system.
func userManager(t *testing.T) string {
	t.Helper()
	backend, argv := "launchd", []string{"launchctl", "print", "gui/" + strconv.Itoa(os.Getuid())}
	if runtime.GOOS == "linux" {
		backend, argv = "systemd", []string{"systemctl", "--user", "show-environment"}
	}
	if err := userServices(t.Context(), argv...).Run(); err != nil {
		if os.Getenv("UP1X_TEST_SERVICES") == "1" {
			t.Fatalf("%v: %v", argv, err)
		}
		t.Skipf("no service manager of the user: %v", err)
	}
	return backend
}

// unit returns the name of the unit of the Service name, and its
// file. The files of systemd are in the home of the user, where its manager reads
// them; those of launchd in that of the test.
func (w *world) unit(name string) (unit, file string) {
	w.t.Helper()
	st, _ := w.object("service/" + name)["status"].(map[string]any)
	unit, _ = st["unit"].(string)
	if unit == "" {
		w.t.Fatalf("status of %s = %v, want its unit", name, st)
	}
	home := w.envValue("HOME")
	if runtime.GOOS == "darwin" {
		return unit, filepath.Join(home, "Library", "LaunchAgents", unit+".plist")
	}
	return unit, filepath.Join(home, ".config", "systemd", "user", unit)
}

func TestAServiceOfTheUserStaysWhenItsWorkspaceIsRemovedByForce(t *testing.T) {
	backend := userManager(t)
	name := fmt.Sprintf("e2e-%d", time.Now().UnixNano()%1_000_000_000)
	w, _ := serviceWorld(t, name, "    backend: "+backend+"\n")
	w.useHomeOf(backend)
	t.Cleanup(func() { removeUnits(t, name, w.envValue("HOME")) })
	w.must("apply")
	pid := w.startedTimes(1)
	loc, err := w.location()
	if err != nil {
		t.Fatal(err)
	}
	if r := w.up1x(nil, "workspace", "remove"); r.code != 2 || !strings.Contains(r.stderr, "Service/"+name) {
		t.Errorf("workspace remove = %d %q %q, want it refused with the Service", r.code, r.stdout, r.stderr)
	}
	p := w.onTerminal("workspace", "remove", "--force")
	p.sees("Remove it for good? [y/N] ")
	p.types("y\n")
	if code := p.ends(); code != 0 || !strings.Contains(p.screen(), "Service/"+name) {
		t.Errorf("workspace remove --force = %d\n%s\nwant it to name the Service", code, p.screen())
	}
	if _, err := os.Stat(loc.Dir); !os.IsNotExist(err) {
		t.Errorf("the store is left: %v", err)
	}
	if !alive(pid) {
		t.Error("the program of the Service ended")
	}
}

func TestAServiceOfTheUserOutlivesTheKernelAndIsRestartedWithoutIt(t *testing.T) {
	backend := userManager(t)
	name := fmt.Sprintf("e2e-%d", time.Now().UnixNano()%1_000_000_000)
	fields := "    backend: " + backend + "\n    restart: always\n"
	w, declare := serviceWorld(t, name, fields)
	w.useHomeOf(backend)
	t.Cleanup(func() { removeUnits(t, name, w.envValue("HOME")) })
	w.must("apply")
	first := w.startedTimes(1)
	_, file := w.unit(name)

	// An apply without a change leaves it alone; a change runs it again.
	w.must("apply")
	if got := w.startedTimes(1); got != first || !alive(first) {
		t.Fatalf("the program runs as %d, want still %d", got, first)
	}
	declare(fields + "    env: { A: \"1\" }\n")
	w.must("apply")
	second := w.startedTimes(2)

	w.idleKernel()
	if !alive(second) {
		t.Fatal("the program ended with the idle kernel")
	}
	if err := syscall.Kill(second, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	third := w.startedTimes(3)
	if !eventually(func() bool { return w.readyReason("service/"+name) == "True Running" }) {
		t.Errorf("status = %v, want Ready", w.object("service/" + name)["status"])
	}

	// A unit that another store marked is left alone.
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	scope := regexpScope.FindStringSubmatch(string(data))
	if scope == nil {
		t.Fatalf("no mark in\n%s", data)
	}
	if err := os.WriteFile(file, []byte(strings.ReplaceAll(string(data), scope[1], "another-store")), 0o600); err != nil {
		t.Fatal(err)
	}
	declare(fields)
	if r := w.up1x(nil, "apply"); r.code == 0 || !alive(third) {
		t.Errorf("apply over the unit of another store = %d %s, program alive %v", r.code, r.stdout, alive(third))
	}
	if rs := w.runsOf(name, "apply"); failure(rs[len(rs)-1]) != "ScopeConflict" {
		t.Errorf("the last converge failed with %q, want ScopeConflict", failure(rs[len(rs)-1]))
	}
	if err := os.WriteFile(file, data, 0o600); err != nil {
		t.Fatal(err)
	}

	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\n")
	w.must("apply")
	if _, err := os.Stat(file); err == nil || alive(third) {
		t.Errorf("after the prune: file %v, program alive %v", err, alive(third))
	}
}

func TestAServiceOfTheUserThatEndedWhileNoKernelRanIsNotReadyInTheFirstStatus(t *testing.T) {
	backend := userManager(t)
	name := fmt.Sprintf("e2e-%d", time.Now().UnixNano()%1_000_000_000)
	w, _ := serviceWorld(t, name, "    backend: "+backend+"\n    restart: never\n")
	w.useHomeOf(backend)
	t.Cleanup(func() { removeUnits(t, name, w.envValue("HOME")) })
	w.must("apply")
	pid := w.startedTimes(1)
	if !eventually(func() bool { return w.readyReason("service/"+name) == "True Running" }) {
		t.Fatalf("status = %v, want Ready", w.object("service/" + name)["status"])
	}
	w.stopKernel()
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if !eventually(func() bool { return !alive(pid) }) {
		t.Fatal("the program does not end")
	}
	status := w.must("status").stdout
	if !regexp.MustCompile(`(?m)✗ not ready\n      service/` + name + ` `).MatchString(status) {
		t.Errorf("the first status after the program ended says\n%s\nwant it not Ready", status)
	}
}

func TestAServiceOfTheUserThatIsSuspendedStaysOffUntilItGoesOn(t *testing.T) {
	backend := userManager(t)
	name := fmt.Sprintf("e2e-%d", time.Now().UnixNano()%1_000_000_000)
	fields := "    backend: " + backend + "\n    restart: always\n"
	w, declare := serviceWorld(t, name, fields)
	w.useHomeOf(backend)
	t.Cleanup(func() { removeUnits(t, name, w.envValue("HOME")) })
	w.must("apply")
	first := w.startedTimes(1)
	unit, file := w.unit(name)

	declare(fields + "    suspend: true\n")
	w.must("apply")
	if alive(first) || w.readyReason("service/"+name) != "False Suspended" {
		t.Errorf("suspended: program alive %v, Ready %q; want it stopped and Suspended", alive(first), w.readyReason("service/"+name))
	}
	if _, err := os.Stat(file); err != nil {
		t.Errorf("its file: %v, want it kept", err)
	}
	// What a login does: launchd loads the files in the folder, and systemd
	// starts what is enabled.
	if backend == "launchd" {
		if err := userServices(t.Context(), "launchctl", "bootstrap", "gui/"+strconv.Itoa(os.Getuid()), file).Run(); err == nil {
			t.Error("launchd loads the file of the suspended service")
		}
	} else if out, err := userServices(t.Context(), "systemctl", "--user", "is-enabled", unit).Output(); err == nil || strings.TrimSpace(string(out)) != "disabled" {
		t.Errorf("is-enabled = %q %v, want disabled", out, err)
	}
	w.stopKernel()
	w.must("get", "service/"+name)
	if !eventually(func() bool { return w.readyReason("service/"+name) == "False Suspended" }) || len(w.pids()) != 1 {
		t.Errorf("after a restart of the kernel: Ready %q, %d starts; want it still stopped", w.readyReason("service/"+name), len(w.pids()))
	}

	declare(fields)
	w.must("apply")
	if second := w.startedTimes(2); !alive(second) {
		t.Error("the program does not run once resumed")
	}
	// It goes also while it is suspended.
	declare(fields + "    suspend: true\n")
	w.must("apply")
	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\n")
	w.must("apply")
	if _, err := os.Stat(file); err == nil {
		t.Error("its file is still there after the prune")
	}
}

// removeUnits removes every unit of the Service name, which only this test
// has, whatever the test left.
func removeUnits(t *testing.T, name, home string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	files, _ := filepath.Glob(filepath.Join(home, "Library", "LaunchAgents", "dev.up1x.*."+name+".plist"))
	for _, f := range files {
		_ = userServices(ctx, "launchctl", "bootout", "gui/"+strconv.Itoa(os.Getuid())+"/"+strings.TrimSuffix(filepath.Base(f), ".plist")).Run()
		_ = os.Remove(f)
	}
	files, _ = filepath.Glob(filepath.Join(home, ".config", "systemd", "user", "up1x-*-"+name+".service"))
	for _, f := range files {
		_ = userServices(ctx, "systemctl", "--user", "disable", "--now", filepath.Base(f)).Run()
		_ = os.Remove(f)
	}
}

func TestACompositionIsReadyAsItsServiceIsWhateverElseItHolds(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/app]\napps:\n  shop: {}\n")
	w.write("pkgs/app/up1x-package.yaml", "package: { name: app, version: 1.0.0 }\ndefinitions: [\"defs/*.yaml\"]\n")
	w.write("pkgs/app/defs/app.yaml", `apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: apps.app.example.com }
spec:
  group: app.example.com
  names: { kind: App, plural: apps, singular: app }
  shorthand: apps
  owner: { compose: true }
  versions: [{ name: v1, served: true, storage: true, schema: { spec: { type: object, properties: { suspend: { type: boolean, default: false } } } } }]
  compose:
    - id: web
      template:
        apiVersion: runtime.up1x.dev/v1alpha1
        kind: Service
        spec: { backend: process, restart: never, suspend: "${self.spec.suspend}", command: [/bin/sh, -c, "echo $$ >>pids; exec sleep 3600"] }
    - id: seed
      template: { apiVersion: exec.up1x.dev/v1alpha1, kind: Command, spec: { argv: [echo, seed] } }
`)
	w.must("apply")
	w.startedTimes(1)
	ready := func(want string) {
		t.Helper()
		if !eventually(func() bool { return w.readyReason("app/shop") == want }) {
			t.Errorf("Ready = %q, want %q: %s", w.readyReason("app/shop"), want, w.must("status").stdout)
		}
	}
	ready("True <nil>")
	w.must("stop", "app/shop")
	ready("False Suspended")
	if out := w.must("status").stdout; !strings.Contains(out, "- stopped\n      app/shop\n") || strings.Contains(out, "children not ready") {
		t.Errorf("status of what is stopped =\n%s", out)
	}
	w.must("start", "app/shop")
	w.startedTimes(2)
	ready("True <nil>")
}

func TestAServiceOfTheMachineAwaitsApproval(t *testing.T) {
	t.Parallel()
	backend := "launchd"
	if runtime.GOOS == "linux" {
		backend = "systemd"
	}
	w, _ := serviceWorld(t, "web", "    backend: "+backend+"\n    scope: system\n")
	w.up1x(nil, "apply")
	rs := w.runsOf("web", "apply")
	if len(rs) != 1 || phaseOf(rs[0]) != "AwaitingInput" {
		t.Fatalf("Runs = %v, want one awaiting approval", rs)
	}
	if tr, _ := rs[0]["status"].(map[string]any)["traits"].(map[string]any); tr["privilege"] != "root" {
		t.Errorf("traits = %v, want privilege root", tr)
	}
	if len(w.pids()) != 0 {
		t.Error("the program ran without approval")
	}
}
