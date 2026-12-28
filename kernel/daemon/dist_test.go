package daemon_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/internal/kerneltest"
)

// newDistWS makes a workspace that has the Package dev from git, whose release the
// up1x in the archive for this system builds, which make dist wrote to the folder
// UP1X_TEST_DIST, and starts its kernel. change, when set, changes the archive of
// the plugin once its checksum is made.
func newDistWS(t *testing.T, change func(archive []byte)) *ws {
	t.Helper()
	dist := os.Getenv("UP1X_TEST_DIST")
	if dist == "" {
		t.Skip("UP1X_TEST_DIST does not name the folder that make dist wrote to")
	}
	archives, err := filepath.Glob(filepath.Join(dist, "up1x_*_"+kerneltest.System+".tar.gz"))
	if err != nil || len(archives) != 1 {
		t.Fatalf("%s has the archives %v of up1x for this system, %v; want one", dist, archives, err)
	}
	run := func(name string, args ...string) {
		t.Helper()
		if out, err := exec.CommandContext(t.Context(), name, args...).CombinedOutput(); err != nil {
			t.Fatalf("%s %v: %v\n%s", name, args, err, out)
		}
	}
	program, built := t.TempDir(), filepath.Join(t.TempDir(), "dist")
	run("tar", "-xzf", archives[0], "-C", program, "up1x")
	w := newWS(t)
	git, releases := kerneltest.NewGitHost(t), kerneltest.NewReleaseHost(t)
	run(filepath.Join(program, "up1x"), "package", "build", "-C", filepath.Join(w.dir, "pkgs/dev"), "-o", built)
	if change != nil {
		archive := filepath.Join(built, "dev_1.0.0_"+kerneltest.System+".tar.gz")
		data, err := os.ReadFile(archive)
		if err != nil {
			t.Fatal(err)
		}
		change(data)
		if err := os.WriteFile(archive, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	repo := map[string]string{}
	for name, content := range files {
		if p, ok := strings.CutPrefix(name, "pkgs/dev/"); ok {
			repo[p] = content
		}
	}
	git.Commit("acme/dev", repo, "v1.0.0")
	releases.PublishFolder("acme/dev", "v1.0.0", built)
	w.write("up1x.yaml", strings.Replace(entry, "./pkgs/dev", "github.com/acme/dev@^1", 1))
	w.start(daemon.Options{Releases: releases})
	return w
}

func TestAPluginThatTheReleasedUp1xArchivesInstalls(t *testing.T) {
	w := newDistWS(t, nil)
	if err := w.call(api.MethodTrust, api.TrustParams{}, nil); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(w.dir, "up1x.lock")); err != nil || !strings.Contains(string(data), "dev_1.0.0_"+kerneltest.System+".tar.gz") {
		t.Errorf("up1x.lock = %s, %v; want the archive", data, err)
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
