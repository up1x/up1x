package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestAServiceOfTheMachineRunsAsRootOnceApproved writes units of the
// machine, so it runs only in the container of make test-systemd.
func TestAServiceOfTheMachineRunsAsRootOnceApproved(t *testing.T) {
	if os.Getenv("UP1X_TEST_SERVICES") != "1" {
		t.Skip("needs the container of make test-systemd")
	}
	const conf = "/etc/up1x-e2e/web.conf"
	w := newWorld(t)
	w.config("dev: { officialSources: [" + w.repo + "] }\nsudo: { nopasswd: [local] }\n")
	w.write("web.conf", "hello\n")
	head := "up1x: 1\nproject: { name: shop }\npackages: [../../plugins/runtime]\n"
	w.write("up1x.yaml", head+"services:\n  web:\n    backend: systemd\n    scope: system\n    restart: always\n"+
		"    config: { file: web.conf, path: "+conf+" }\n    command: [/bin/sh, -c, 'exec sleep 3600 <\"$0\"', \"{config}\"]\n")
	w.must("trust")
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
