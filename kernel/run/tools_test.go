package run_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/tools"
)

// toolsEnv runs Machines of a Package that lists tools, checked against a
// PATH of one folder that holds a docker that prints version.
func toolsEnv(t *testing.T, list, version string) *execEnv {
	t.Helper()
	dir := t.TempDir()
	if version != "" {
		script := "#!/bin/sh\necho 'Docker version " + version + ", build ce12230'\n"
		if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	f := machineFiles()
	if list != "" {
		f["pkgs/machines/up1x-package.yaml"] += "tools: " + list + "\n"
	}
	e := newExecEnvWith(t, execSetup{files: f, kinds: []string{"Machine"}, actions: execActionNames, tools: tools.New(tools.Options{Path: dir, Home: dir})})
	e.start()
	return e
}

func (r *routes) instances() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.gets
}

func TestAnActionWhoseToolIsTooOldFailsBeforeItsPluginIsAsked(t *testing.T) {
	e := toolsEnv(t, "[docker@>=24]", "23.0.1")
	name := e.submit(e.machine("m1", `{}`), "run", runOptions{inputs: map[string]any{"do": "succeed"}})
	c := e.awaitPhase(name, kinds.PhaseFailed)
	wantPhase(t, c, kinds.PhaseFailed, tools.ReasonVersionMismatch)
	if !strings.Contains(c.Status.Error.Message, "23.0.1") {
		t.Errorf("message = %q, want the version it read", c.Status.Error.Message)
	}
	if n := e.routes.instances(); n != 0 {
		t.Errorf("the plugin was asked for %d times, want never", n)
	}
}

func TestAnActionWhoseToolIsMissingFails(t *testing.T) {
	e := toolsEnv(t, "[docker]", "")
	name := e.submit(e.machine("m1", `{}`), "run", runOptions{inputs: map[string]any{"do": "succeed"}})
	wantPhase(t, e.awaitPhase(name, kinds.PhaseFailed), kinds.PhaseFailed, tools.ReasonMissing)
	if n := e.routes.instances(); n != 0 {
		t.Errorf("the plugin was asked for %d times, want never", n)
	}
}

func TestAnActionWhoseToolsMatchRuns(t *testing.T) {
	e := toolsEnv(t, "[docker@>=24]", "27.3.1")
	name := e.submit(e.machine("m1", `{}`), "run", runOptions{inputs: map[string]any{"do": "succeed"}})
	wantPhase(t, e.awaitPhase(name, kinds.PhaseSucceeded), kinds.PhaseSucceeded, "")
}

func TestAPackageWithoutToolsChecksNothing(t *testing.T) {
	// The PATH holds no program at all; nothing is looked up.
	e := toolsEnv(t, "", "")
	name := e.submit(e.machine("m1", `{}`), "run", runOptions{inputs: map[string]any{"do": "succeed"}})
	wantPhase(t, e.awaitPhase(name, kinds.PhaseSucceeded), kinds.PhaseSucceeded, "")
}

func TestARootActionWhoseToolIsMissingFailsBeforeRootIsAskedFor(t *testing.T) {
	r := &rootEnv{settings: run.PrivilegeSettings{Project: "shop", Owner: "budi", Cache: kinds.DefaultPrivilegeCache}}
	f := rootFiles("")
	f["pkgs/machines/up1x-package.yaml"] += "tools: [docker]\n"
	dir := t.TempDir()
	r.execEnv = newExecEnvWith(t, execSetup{
		files: f, kinds: []string{"Box", "Job", "Tool"}, actions: []string{"sudo", "peek", "rehearse"},
		privilege: func() run.PrivilegeSettings { return r.settings },
		tools:     tools.New(tools.Options{Path: dir, Home: dir}),
	})
	r.start()
	b := r.object("Box", "server", `{"address": "10.0.0.1", "become": {"nopasswd": true}}`)
	name := r.sudo(b, "", runOptions{inputs: map[string]any{"asks": false}})
	r.awaitPhase(name, kinds.PhaseAwaitingInput)
	r.approveAll(name)
	c := r.awaitPhase(name, kinds.PhaseFailed)
	wantPhase(t, c, kinds.PhaseFailed, tools.ReasonMissing)
	if strings.Contains(c.Status.Error.Message, "privilege: root") {
		t.Errorf("message = %q, want only the tool", c.Status.Error.Message)
	}
	if n := r.routes.roots(); n != 0 {
		t.Errorf("the instance that keeps root was asked for %d times, want never", n)
	}
}
