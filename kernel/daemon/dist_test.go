package daemon_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/internal/kerneltest"
)

// newDistWS makes a workspace that requires every official plugin from the
// release that the archives in the folder UP1X_TEST_DIST make, as make dist
// writes them, and starts its kernel. change, when set, changes the archive of
// the exec plugin for this system once its checksum is made.
func newDistWS(t *testing.T, change func(archive []byte)) *ws {
	t.Helper()
	dist := os.Getenv("UP1X_TEST_DIST")
	if dist == "" {
		t.Skip("UP1X_TEST_DIST does not name the folder that make dist wrote to")
	}
	w := newWS(t)
	git, releases := kerneltest.NewGitHost(t), kerneltest.NewReleaseHost(t)
	repo, tags, requires := map[string]string{}, []string{}, []string{}
	for _, name := range []string{"events", "exec", "flow", "http", "runtime"} {
		folder := os.DirFS(filepath.Join("..", ".."))
		for _, pattern := range []string{"up1x-package.yaml", "defs/*", "objects/*"} {
			paths, err := fs.Glob(folder, "plugins/"+name+"/"+pattern)
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range paths {
				data, err := fs.ReadFile(folder, p)
				if err != nil {
					t.Fatal(err)
				}
				repo[p] = string(data)
			}
		}
		sums, err := filepath.Glob(filepath.Join(dist, name+"_*_checksums.txt"))
		if err != nil || len(sums) != 1 {
			t.Fatalf("%s has the checksum files %v of %s, %v; want one", dist, sums, name, err)
		}
		version := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(sums[0]), name+"_"), "_checksums.txt")
		tag := "plugins/" + name + "/v" + version
		tags, requires = append(tags, tag), append(requires, name+"@^"+version)
		assets, err := filepath.Glob(filepath.Join(dist, name+"_"+version+"_*"))
		if err != nil {
			t.Fatal(err)
		}
		for _, asset := range assets {
			data, err := os.ReadFile(asset)
			if err != nil {
				t.Fatal(err)
			}
			if change != nil && filepath.Base(asset) == "exec_"+version+"_"+kerneltest.System+".tar.gz" {
				change(data)
			}
			releases.Publish("up1x/up1x", tag, filepath.Base(asset), data)
		}
	}
	git.Commit("up1x/up1x", repo, tags...)
	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\npackages: ["+strings.Join(requires, ", ")+"]\n"+
		"policies:\n  - { name: hello-runs-freely, kind: Command, action: run, allow: true }\n"+
		"commands:\n  hello: { argv: [echo, hello] }\n")
	t.Setenv("XDG_CACHE_HOME", filepath.Join(t.TempDir(), "cache"))
	w.start(daemon.Options{Releases: releases})
	return w
}

func TestTheReleasedPluginsInstallAndRun(t *testing.T) {
	w := newDistWS(t, nil)
	if err := w.call(api.MethodTrust, api.TrustParams{}, nil); err != nil {
		t.Fatal(err)
	}
	var applied apply.WorkspaceResult
	if err := w.call(api.MethodApplyWorkspace, api.ApplyWorkspaceParams{}, &applied); err != nil {
		t.Fatal(err)
	}
	var res api.RunResult
	target := api.Ref{APIVersion: "exec.up1x.dev/v1alpha1", Kind: "Command", Name: "hello"}
	if err := w.call(api.MethodRun, api.RunParams{Target: target, Action: "run"}, &res); err != nil {
		t.Fatal(err)
	}
	w.awaitSucceeded(append(applied.Runs, res.Run.Metadata.Name)...)
	if out := w.runOf(res.Run.Metadata.Name).Status.Outputs; out["exitCode"] == nil {
		t.Errorf("outputs = %v, want the exit code of the command", out)
	}
}

func TestAReleasedArchiveThatChangedIsRefused(t *testing.T) {
	w := newDistWS(t, func(archive []byte) { archive[len(archive)/2] ^= 1 })
	err := w.call(api.MethodTrust, api.TrustParams{}, nil)
	if err == nil || !strings.Contains(err.Error(), kerneltest.System+".tar.gz has the checksum") {
		t.Errorf("trust = %v, want the checksum of the archive refused", err)
	}
	if _, err := os.Stat(filepath.Join(w.dir, "up1x.lock")); err == nil {
		t.Error("up1x.lock was written")
	}
}
