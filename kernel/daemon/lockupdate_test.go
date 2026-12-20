package daemon_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/kinds"
)

func TestARunEndsWithTheVersionItStartedWithAfterALockUpdate(t *testing.T) {
	w := newWS(t)
	ran, resume := filepath.Join(t.TempDir(), "ran"), filepath.Join(t.TempDir(), "resume")
	git, releases := kerneltest.NewGitHost(t), kerneltest.NewReleaseHost(t)
	release := func(version string) {
		pkg := map[string]string{}
		for name, content := range files {
			if p, ok := strings.CutPrefix(name, "pkgs/dev/"); ok {
				content = strings.Replace(content, "version: 1.0.0", "version: "+version, 1)
				pkg[p] = strings.Replace(content, "image: { type: string }", "image: { type: string }, test: { type: object, additionalProperties: true }", 1)
			}
		}
		git.Commit("acme/dev", pkg, "v"+version)
		// The program tells its version and its process, and runs the test
		// plugin, which keeps its settings next to itself.
		script := "#!/bin/sh\necho \"" + version + " $$\" >> '" + ran + "'\nexport PLUGIN_VERSION=" + version + "\nexec '" + filepath.Join(w.dir, "pkgs/dev/bin/plugin") + "' \"$@\"\n"
		releases.Release("acme/dev", "v"+version, "dev", version, kerneltest.Archive(t, kerneltest.Program("bin/plugin", script)), kerneltest.System)
	}
	release("1.0.0")
	host := func(name, test string) string {
		return "---\napiVersion: dev.example.com/v1\nkind: Host\nmetadata: { name: " + name + " }\nspec: { test: " + test + " }\n"
	}
	w.write("up1x.yaml", strings.Replace(entry, "./pkgs/dev", "github.com/acme/dev@^1", 1)+host("slow", "{ do: wait, file: "+resume+" }")+host("quick", "{ do: env }"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(t.TempDir(), "cache"))
	w.start(daemon.Options{Releases: releases})
	c, err := w.connect("1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	call := func(method string, params, result any) {
		t.Helper()
		if err := c.Call(t.Context(), method, params, result); err != nil {
			t.Fatalf("%s: %v", method, err)
		}
	}
	call(api.MethodHello, api.HelloParams{Surface: "cli"}, new(api.Hello))
	call(api.MethodTrust, api.TrustParams{}, nil)
	var res apply.WorkspaceResult
	call(api.MethodApplyWorkspace, api.ApplyWorkspaceParams{}, &res)
	i := slices.IndexFunc(res.Changes, func(ch apply.Change) bool { return ch.Target.Name == "slow" })
	if i < 0 || res.Changes[i].Converge == nil {
		t.Fatalf("changes = %+v, want a converge of slow", res.Changes)
	}
	slow := res.Changes[i].Converge.Name
	for _, name := range res.Runs {
		want := kinds.PhaseSucceeded
		if name == slow {
			want = kinds.PhaseRunning
		}
		w.await("the Runs of the first version", func() bool { return w.runOf(name).Status.Phase == want })
	}

	release("1.1.0")
	var plan, done apply.WorkspaceResult
	call(api.MethodUpdateLock, api.UpdateLockParams{DryRun: true}, &plan)
	if plan.NeedsConfirmation == nil {
		t.Fatalf("update = %+v, want a confirmation", plan)
	}
	if started, _ := os.ReadFile(ran); strings.Contains(string(started), "1.1.0") {
		t.Error("the new version ran before it was confirmed")
	}
	call(api.MethodUpdateLock, api.UpdateLockParams{Package: "dev", Confirm: plan.NeedsConfirmation.Digest}, &done)
	if len(done.Runs) != 0 {
		t.Errorf("update made %v, want no Run while no effective spec changes", done.Runs)
	}

	var quick api.RunResult
	call(api.MethodRun, api.RunParams{Target: api.Ref{APIVersion: "dev.example.com/v1", Kind: "Host", Name: "quick"}, Action: "deploy"}, &quick)
	w.await("a Run of the new version", func() bool { return w.runOf(quick.Run.Metadata.Name).Status.Phase == kinds.PhaseSucceeded })
	env, _ := w.runOf(quick.Run.Metadata.Name).Status.Outputs["env"].(map[string]any)
	if env["PLUGIN_VERSION"] != "1.1.0" {
		t.Errorf("the new Run ran with version %v, want 1.1.0", env["PLUGIN_VERSION"])
	}
	if p := w.runOf(slow).Status.Phase; p != kinds.PhaseRunning {
		t.Fatalf("the Run of the old version is %s, want Running", p)
	}
	started, err := os.ReadFile(ran)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Fields(string(started))
	if len(lines) != 4 || lines[0] != "1.0.0" || lines[2] != "1.1.0" {
		t.Fatalf("plugins started = %q, want each version once", started)
	}
	if err := os.WriteFile(resume, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	w.await("the Run of the old version", func() bool { return w.runOf(slow).Status.Phase == kinds.PhaseSucceeded })
	old := 0
	for _, r := range lines[1] {
		old = old*10 + int(r-'0')
	}
	w.await("the plugin of the old version to end", func() bool { return syscall.Kill(old, 0) != nil })
}
