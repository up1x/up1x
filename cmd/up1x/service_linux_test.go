package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/storeloc"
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

// kernelService is a world that has been applied, with its kernel as a service of the
// systemd of the user and an up1x folder that UP1X_HOME names. It installs a unit of the
// user, so it runs only in the container of make test-systemd.
func kernelService(t *testing.T) (w *world, loc *storeloc.Location, svc *daemon.Service) {
	t.Helper()
	if os.Getenv("UP1X_TEST_SERVICES") != "1" {
		t.Skip("needs the container of make test-systemd")
	}
	w = newWorld(t)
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
	svc = daemon.NewService(loc.ID, daemon.ServiceOptions{Home: userHome})
	t.Cleanup(func() {
		_ = userServices(context.WithoutCancel(t.Context()), "systemctl", "--user", "disable", "--now", svc.Name+".service").Run()
		_ = os.Remove(svc.Path)
	})
	return w, loc, svc
}

func TestAServiceOfTheKernelUsesTheStoreOfTheCommandsThatUP1XHOMENames(t *testing.T) {
	w, loc, svc := kernelService(t)
	if want := filepath.Join(w.envValue("UP1X_HOME"), "stores", loc.ID); w.envValue("UP1X_HOME") == "" || loc.Dir != want {
		t.Fatalf("the store of the commands is %s, want %s", loc.Dir, want)
	}
	unit := svc.Name + ".service"
	name := runName(t, w.must("run", "command/hello").stderr)
	// Without this file the kernel finds its store by its environment alone, which is what
	// the unit gives it.
	if err := userServices(t.Context(), "systemctl", "--user", "stop", unit).Run(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(w.ws, storeloc.MetaFolder, storeloc.StorePathFile)); err != nil {
		t.Fatal(err)
	}
	if err := userServices(t.Context(), "systemctl", "--user", "start", unit).Run(); err != nil {
		t.Fatal(err)
	}
	var pid string
	var info daemon.Info
	if !eventually(func() bool {
		out, _ := userServices(t.Context(), "systemctl", "--user", "show", "--property=MainPID", "--value", unit).Output()
		pid = strings.TrimSpace(string(out))
		info, _, _ = daemon.ReadInfo(loc.Dir)
		return pid != "0" && strconv.Itoa(info.PID) == pid
	}) {
		log, _ := userServices(t.Context(), "journalctl", "--user", "-n", "20", "-u", unit).CombinedOutput()
		t.Fatalf("the kernel of the store %s is process %d, want %s, that of systemd\n%s", loc.Dir, info.PID, pid, log)
	}
	if logs := w.must("logs", name).stdout; !strings.Contains(logs, "hello from up1x") {
		t.Errorf("logs = %q, want those of the Run before", logs)
	}
	if info, _, err := daemon.ReadInfo(loc.Dir); err != nil || strconv.Itoa(info.PID) != pid {
		t.Errorf("the command was answered by process %d, %v; want %s, that of systemd", info.PID, err, pid)
	}
}

func TestAServiceOfTheKernelEndsForGoodOnceItsFolderIsGone(t *testing.T) {
	w, _, svc := kernelService(t)
	unit := svc.Name + ".service"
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
	w.lists("with the folder back", "running running")
	move(w.ws, away)
	w.lists("without the folder", "stopped stopped folder missing")
	if r := w.from(w.repo, "kernel", "install-service", "--uninstall", "-C", w.ws); r.code != 0 || svc.Installed() {
		t.Errorf("uninstall = %d %q %q, file there %v", r.code, r.stdout, r.stderr, svc.Installed())
	}
	if out, err := userServices(t.Context(), "systemctl", "--user", "is-enabled", unit).CombinedOutput(); err == nil {
		t.Errorf("after the uninstall the unit is %s", out)
	}
}
