package api_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/internal/kerneltest"
)

func TestOtherCallsGoOnWhileAPackageIsFetched(t *testing.T) {
	h := kerneltest.NewGitHost(t)
	e := newEnv(t)
	e.server.Workspace.Cache = filepath.Join(t.TempDir(), "cache")
	e.applyWorkspace()
	h.Commit("acme/motd", map[string]string{"up1x-package.yaml": "package: { name: motd, version: 1.0.0 }\n"}, "v1.0.0")
	entry := strings.Replace(files()["up1x.yaml"], "packages: [", `packages: ["github.com/acme/motd@^1", `, 1)
	if err := os.WriteFile(filepath.Join(e.dir, "up1x.yaml"), []byte(entry), 0o600); err != nil {
		t.Fatal(err)
	}
	started, resume := filepath.Join(t.TempDir(), "started"), filepath.Join(t.TempDir(), "resume")
	kerneltest.WrapGit(t, "*ls-remote*", "touch '"+started+"'; while ! [ -e '"+resume+"' ]; do sleep 0.05; done")

	for _, method := range []string{api.MethodApplyWorkspace, api.MethodUpdateLock, api.MethodTrust} {
		c := e.connect("cli")
		done := make(chan error, 1)
		var res any
		go func() { done <- c.call(method, map[string]any{}, &res) }()
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			if _, err := os.Stat(started); err == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s fetches nothing", method)
			}
		}
		// api/apply waits for an apply of the workspace, but not for its fetch.
		e.connect("cli").saveMachines("m-" + strings.ToLower(filepath.Base(method)))
		select {
		case err := <-done:
			t.Fatalf("%s ended before its fetch: %v", method, err)
		default:
		}
		if err := os.WriteFile(resume, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Errorf("%s: %v", method, err)
		}
		for _, p := range []string{started, resume} {
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
		}
	}
}
