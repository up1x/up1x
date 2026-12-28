package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// waitFor fails the test unless ok becomes true within 20s.
func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%s did not happen", what)
		}
	}
}

func TestAProcessRunsInTheGroupOfThePluginAndIsRunAgainOnlyWhenItChanged(t *testing.T) {
	p, _ := unitPlugin(t)
	t.Cleanup(p.procs.stopAll)
	spec := map[string]any{"backend": backendProcess, "restart": "never", "config": withConfig("a"), "command": []any{"sh", "-c", `pwd; cat "$1"; exec sleep 300`, "sh", "{config}"}}
	r := unitRequest(spec)
	r.Workspace, _ = filepath.EvalSymlinks(t.TempDir())
	apply := func() observed {
		t.Helper()
		res, err := p.processApply(t.Context(), r)
		if err != nil {
			t.Fatal(err)
		}
		log, _ := res.Outputs["log"].(string)
		waitFor(t, "its output", func() bool {
			data, _ := os.ReadFile(log)
			return strings.Contains(string(data), r.Workspace+"\ncontent a")
		})
		return p.procs.get("web").state()
	}
	first := apply()
	if pgid, err := syscall.Getpgid(first.pid); !first.ready || err != nil || pgid != syscall.Getpgrp() {
		t.Errorf("state %+v, process group %d %v; want it running in that of the plugin, %d", first, pgid, err, syscall.Getpgrp())
	}
	if again := apply(); again.pid != first.pid {
		t.Errorf("the same spec ran it again: %d, then %d", first.pid, again.pid)
	}
	spec["env"] = map[string]any{"A": "1"}
	if changed := apply(); changed.pid == first.pid || syscall.Kill(first.pid, 0) == nil {
		t.Errorf("another spec left process %d, now %d", first.pid, changed.pid)
	}
	last := p.procs.get("web").state()
	if _, err := p.serviceRemove(t.Context(), r); err != nil || syscall.Kill(last.pid, 0) == nil || p.procs.get("web") != nil {
		t.Errorf("remove = %v, process %d still there", err, last.pid)
	}
}

func TestAProcessOfAnAgentIsMarkedAndThatAloneNeverRunsItAgain(t *testing.T) {
	p, _ := unitPlugin(t)
	t.Cleanup(p.procs.stopAll)
	spec := map[string]any{"backend": backendProcess, "restart": "never", "env": map[string]any{"UP1X_AGENT": "0", "A": "1"}, "command": []any{"sh", "-c", `echo "mark $UP1X_AGENT"; exec sleep 300`}}
	r := unitRequest(spec)
	r.Workspace = t.TempDir()
	apply := func(agent bool, want string) int {
		t.Helper()
		r.FromAgent = agent
		res, err := p.processApply(t.Context(), r)
		if err != nil {
			t.Fatal(err)
		}
		log, _ := res.Outputs["log"].(string)
		waitFor(t, "its output "+want, func() bool {
			data, _ := os.ReadFile(log)
			return strings.HasSuffix(string(data), want+"\n")
		})
		return p.procs.get("web").state().pid
	}
	first := apply(true, "mark 1")
	if again := apply(false, "mark 1"); again != first {
		t.Errorf("the same spec, applied by a person, ran it again: %d, then %d", first, again)
	}
	spec["env"] = map[string]any{"UP1X_AGENT": "0", "A": "2"}
	apply(false, "mark 0")
}

func TestAProcessThatEndsIsStartedAgainAsItsRestartPolicySays(t *testing.T) {
	for _, c := range []struct {
		restart, script string
		// end is the reason once it ended for good, empty when it is
		// started again.
		end string
	}{{"never", "exit 0", "Exited"}, {"never", "exit 1", "Failed"}, {"never", "kill -9 $$", "Failed"}, {"on-failure", "exit 0", "Exited"}, {"on-failure", "exit 1", ""}, {"always", "exit 0", ""}} {
		pr := &process{argv: []string{"sh", "-c", c.script}, log: filepath.Join(t.TempDir(), "log"), restart: c.restart}
		if err := pr.launch(); err != nil {
			t.Fatal(err)
		}
		if c.end == "" {
			waitFor(t, "a restart", func() bool { return pr.state().restarts > 0 })
			pr.stop()
			continue
		}
		<-pr.done
		if s := pr.state(); s.reason != c.end || s.ready || s.repair {
			t.Errorf("%s after %s: %+v, want %s and no repair", c.restart, c.script, s, c.end)
		}
	}
}

func TestAProcessThatTheKernelTookWithItIsConvergedAgain(t *testing.T) {
	k := &kernelFake{}
	p := k.plugin(newFake())
	o := service(map[string]any{"type": "Ready", "status": "True", "reason": "Running"})
	o.Status["backend"] = backendProcess
	if err := p.serviceReconcile(t.Context(), o); err != nil {
		t.Fatal(err)
	}
	if len(k.statuses) != 1 || readyOf(k.statuses[0])["reason"] != "KernelRestarted" || readyOf(k.statuses[0])["status"] != "False" {
		t.Errorf("statuses = %v, want Ready False KernelRestarted", k.statuses)
	}
	if len(k.runs) != 1 || k.runs[0].Action != "apply" {
		t.Errorf("runs = %v, want one apply", k.runs)
	}
}

func TestWithoutDockerAProcessRunsAndAContainerFails(t *testing.T) {
	p, _ := unitPlugin(t)
	t.Cleanup(p.procs.stopAll)
	p.docker = runDocker
	r := unitRequest(map[string]any{"backend": backendProcess, "restart": "never", "command": []any{"/bin/sleep", "300"}})
	r.Workspace = t.TempDir()
	t.Setenv("PATH", t.TempDir())
	if _, err := p.processApply(t.Context(), r); err != nil || !p.procs.get("web").state().ready {
		t.Errorf("converge of a process = %v", err)
	}
	if _, err := p.ensureService(t.Context(), unitRequest(map[string]any{"backend": backendDocker, "image": "x"}), objects(), false); reasonOf(err) != "DockerMissing" {
		t.Errorf("converge of a container = %v, want DockerMissing", err)
	}
}

func TestAProcessBeingAppliedIsNotTakenForOneThatTheKernelTookWithIt(t *testing.T) {
	k := &kernelFake{}
	p := k.plugin(newFake())
	o := service(nil)
	o.Status["backend"] = backendProcess
	done := p.procs.apply(o.Name())
	if err := p.serviceReconcile(t.Context(), o); err != nil || len(k.runs) != 0 || readyOf(k.statuses[0])["reason"] != "Starting" {
		t.Errorf("reconcile during an apply = %v, statuses %v, runs %v; want Starting and no Run", err, k.statuses, k.runs)
	}
	done()
	if err := p.serviceReconcile(t.Context(), o); err != nil || len(k.runs) != 1 {
		t.Errorf("reconcile after it = %v, runs %v; want one", err, k.runs)
	}
}

func TestAPluginWithoutAFolderOfStateSaysWhy(t *testing.T) {
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "tmp"))
	if _, err := stateFolder("web"); reasonOf(err) != "NoStateFolder" || !strings.Contains(err.Error(), "runs as root") {
		t.Errorf("stateFolder = %v, want NoStateFolder", err)
	}
}

func TestAnApplyRunsAProcessThatFailedAgain(t *testing.T) {
	p, _ := unitPlugin(t)
	t.Cleanup(p.procs.stopAll)
	r := unitRequest(map[string]any{"backend": backendProcess, "restart": "never", "command": []any{"sh", "-c", "exit 1"}})
	r.Workspace = t.TempDir()
	if _, err := p.processApply(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	first := p.procs.get("web")
	<-first.done
	if _, err := p.processApply(t.Context(), r); err != nil || p.procs.get("web") == first {
		t.Errorf("apply of a process that failed = %v, want it run again", err)
	}
}
