package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/daemon"
)

// TestAServiceOfTheMachineRunsAsRootOnceApproved writes units of the
// machine, so it runs only in the container of make test-systemd.
func TestAServiceOfTheMachineRunsAsRootOnceApproved(t *testing.T) {
	if os.Getenv("UP1X_TEST_SERVICES") != "1" {
		t.Skip("needs the container of make test-systemd")
	}
	const conf = "/etc/up1x-e2e/web.conf"
	w := newWorld(t)
	w.config("sudo: { nopasswd: [local] }\n")
	w.write("web.conf", "hello\n")
	head := "up1x: 1\nproject: { name: shop }\n"
	w.write("up1x.yaml", head+"services:\n  web:\n    backend: systemd\n    scope: system\n    restart: always\n"+
		"    config: { file: web.conf, path: "+conf+" }\n    command: [/bin/sh, -c, 'exec sleep 3600 <\"$0\"', \"{config}\"]\n")
	// approve approves the Run of action that the apply makes.
	approve := func(action string) {
		t.Helper()
		w.up1x(nil, "apply")
		run := w.runsOf("web", action)[0]
		for _, in := range w.inputs(runNameOf(run)) {
			if in.phase == "Pending" {
				w.answer(in.name, "approve")
			}
		}
		eventually(func() bool {
			run = w.runsOf("web", action)[0]
			return statusOf(run, "finishedAt") != ""
		})
		if phaseOf(run) != "Succeeded" {
			t.Fatalf("%s = %v\n%s", action, run["status"], w.must("logs", runNameOf(run)).stdout)
		}
	}
	approve("apply")
	pid := func() any { return w.object("service/web")["status"].(map[string]any)["pid"] }
	if !eventually(func() bool { return pid() != nil }) {
		t.Fatalf("status = %v, want a pid", w.object("service/web")["status"])
	}
	proc := fmt.Sprintf("/proc/%v", pid())
	status, err := os.ReadFile(filepath.Join(proc, "status"))
	if err != nil || !strings.Contains(string(status), "\nUid:\t0\t") {
		t.Errorf("the service does not run as root: %v\n%s", err, status)
	}
	// Only root can read the config, which may hold a password.
	if _, err := os.ReadFile(conf); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("read the config as the user = %v, want it denied", err)
	}
	if data, err := exec.CommandContext(t.Context(), "sudo", "-n", "cat", conf).Output(); string(data) != "hello\n" {
		t.Errorf("config = %q %v", data, err)
	}
	w.write("up1x.yaml", head)
	approve("remove")
	units, _ := filepath.Glob("/etc/systemd/system/up1x-*")
	if _, err := os.Stat(conf); err == nil || len(units) != 0 {
		t.Errorf("after the remove: config %v, units %v", err, units)
	}
	if _, err := os.Stat(proc); err == nil {
		t.Errorf("%s is still there", proc)
	}
}

// TestAServiceOfTheKernelEndsForGoodOnceItsFolderIsGone installs a unit of the user, so it
// runs only in the container of make test-systemd.
func TestAServiceOfTheKernelEndsForGoodOnceItsFolderIsGone(t *testing.T) {
	if os.Getenv("UP1X_TEST_SERVICES") != "1" {
		t.Skip("needs the container of make test-systemd")
	}
	w := newWorld(t)
	w.useHomeOf("systemd")
	for i, kv := range w.env {
		if strings.HasPrefix(kv, "XDG_RUNTIME_DIR=") {
			w.env[i] = "XDG_RUNTIME_DIR=" + userRuntimeDir
		}
	}
	w.must("apply")
	w.must("kernel", "install-service")
	loc, err := w.location()
	if err != nil {
		t.Fatal(err)
	}
	svc := daemon.NewService(loc.ID, daemon.ServiceOptions{Home: userHome})
	unit := svc.Name + ".service"
	t.Cleanup(func() {
		_ = userServices(context.WithoutCancel(t.Context()), "systemctl", "--user", "disable", "--now", unit).Run()
		_ = os.Remove(svc.Path)
	})
	show := func() string {
		out, err := userServices(t.Context(), "systemctl", "--user", "show", "--property=ActiveState,NRestarts,Result,ExecMainStatus", unit).Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(strings.Fields(string(out)), " ")
	}
	away := w.ws + ".away"
	move := func(from, to string) {
		t.Helper()
		if err := os.Rename(from, to); err != nil {
			t.Fatal(err)
		}
	}
	const ended = "ActiveState=inactive"
	move(w.ws, away)
	if !eventually(func() bool { return strings.Contains(show(), ended) }) {
		t.Errorf("the kernel that ran when its folder went: %s, want %s", show(), ended)
	}
	// What the next login does.
	_ = userServices(t.Context(), "systemctl", "--user", "restart", unit).Run()
	// systemd starts one that failed again after 5 seconds.
	time.Sleep(12 * time.Second)
	if got := show(); !strings.Contains(got, ended) || !strings.Contains(got, "NRestarts=0") || !strings.Contains(got, "Result=success") {
		log, _ := userServices(t.Context(), "journalctl", "--user", "-n", "20", "-u", unit).CombinedOutput()
		t.Errorf("the service without its folder is %s, want it ended and not started again\n%s", got, log)
	}

	// Once the folder is back, the next command there starts it.
	move(away, w.ws)
	w.must("get", "command/hello")
	if got := show(); !strings.Contains(got, "ActiveState=active") {
		t.Errorf("the service of the folder that is back is %s, want it active", got)
	}
	w.lists("with the folder back", "loaded running")
	move(w.ws, away)
	w.lists("without the folder", "folder missing stopped")
	if r := w.from(w.repo, "kernel", "install-service", "--uninstall", "-C", w.ws); r.code != 0 || svc.Installed() {
		t.Errorf("uninstall = %d %q %q, file there %v", r.code, r.stdout, r.stderr, svc.Installed())
	}
	if out, err := userServices(t.Context(), "systemctl", "--user", "is-enabled", unit).CombinedOutput(); err == nil {
		t.Errorf("after the uninstall the unit is %s", out)
	}
}
