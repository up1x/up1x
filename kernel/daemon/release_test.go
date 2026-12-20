package daemon_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/kinds"
)

func TestThePluginOfAReleaseRunsOnceItIsConfirmed(t *testing.T) {
	w := newWS(t)
	// The program is a script that leaves a trace and runs the test plugin,
	// which keeps its settings next to itself.
	ran := filepath.Join(t.TempDir(), "ran")
	script := "#!/bin/sh\necho ran >> '" + ran + "'\nexec '" + filepath.Join(w.dir, "pkgs/dev/bin/plugin") + "' \"$@\"\n"
	git, releases := kerneltest.NewGitHost(t), kerneltest.NewReleaseHost(t)
	pkg := map[string]string{}
	for name, content := range files {
		if p, ok := strings.CutPrefix(name, "pkgs/dev/"); ok {
			pkg["plugins/dev/"+p] = content
		}
	}
	git.Commit("acme/mono", pkg, "plugins/dev/v1.0.0")
	archive := kerneltest.Archive(t, kerneltest.Program("bin/plugin", script))
	releases.Release("acme/mono", "plugins/dev/v1.0.0", "dev", "1.0.0", archive, kerneltest.System)
	w.write("up1x.yaml", strings.Replace(entry, "./pkgs/dev", "github.com/acme/mono//plugins/dev@^1", 1))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(t.TempDir(), "cache"))

	w.start(daemon.Options{Releases: releases})
	c, err := w.connect("1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	var h api.Hello
	if err := c.Call(t.Context(), api.MethodHello, api.HelloParams{Surface: "cli"}, &h); err != nil {
		t.Fatal(err)
	}
	if err := c.Call(t.Context(), api.MethodTrust, api.TrustParams{}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("the program ran before any apply")
	}
	if data, err := os.ReadFile(filepath.Join(w.dir, "up1x.lock")); err != nil || !strings.Contains(string(data), "name: dev_1.0.0_"+kerneltest.System+".tar.gz") {
		t.Errorf("up1x.lock = %s, %v; want the archive", data, err)
	}
	var res apply.WorkspaceResult
	if err := c.Call(t.Context(), api.MethodApplyWorkspace, map[string]any{"locked": true, "offline": true}, &res); err != nil || len(res.Runs) != 1 {
		t.Fatalf("apply = %+v, %v; want one Run", res, err)
	}
	w.await("the Run to succeed", func() bool { return w.runOf(res.Runs[0]).Status.Phase == kinds.PhaseSucceeded })
	if _, err := os.Stat(ran); err != nil {
		t.Errorf("the program of the release did not run: %v", err)
	}
}
