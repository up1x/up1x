package daemon_test

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/packages"
)

// released puts the Package dev of w in git, with script as the program of its release, and
// returns the host of that.
func (w *ws) released(script string) *kerneltest.ReleaseHost {
	t := w.t
	t.Helper()
	git, releases := kerneltest.NewGitHost(t), kerneltest.NewReleaseHost(t)
	pkg := map[string]string{}
	for name, content := range files {
		if p, ok := strings.CutPrefix(name, "pkgs/dev/"); ok {
			pkg["plugins/dev/"+p] = content
		}
	}
	git.Commit("acme/mono", pkg, "plugins/dev/v1.0.0")
	// Its author builds the release from a working copy that has the program.
	author, dist := &ws{t: t, dir: t.TempDir()}, filepath.Join(t.TempDir(), "dist")
	for name, content := range pkg {
		author.write(name, content)
	}
	author.write("plugins/dev/bin/plugin", script)
	built, err := packages.LoadFile(t.Context(), filepath.Join(author.dir, "plugins/dev"), "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := packages.WriteRelease(built, dist, runtime.GOOS, runtime.GOARCH); err != nil {
		t.Fatal(err)
	}
	releases.PublishFolder("acme/mono", "plugins/dev/v1.0.0", dist)
	w.write("up1x.yaml", strings.Replace(entry, "./pkgs/dev", "github.com/acme/mono//plugins/dev@^1", 1))
	return releases
}

func TestThePluginOfAReleaseRunsOnceItIsConfirmed(t *testing.T) {
	w := newWS(t)
	// The program is a script that leaves a trace and runs the test plugin,
	// which keeps its settings next to itself.
	ran := filepath.Join(t.TempDir(), "ran")
	releases := w.released("#!/bin/sh\necho ran >> '" + ran + "'\nexec '" + filepath.Join(w.dir, "pkgs/dev/bin/plugin") + "' \"$@\"\n")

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
