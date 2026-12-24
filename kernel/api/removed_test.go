package api_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
)

func TestTheRunsThatDeleteTheBuiltInsOfAPackageGoOnWhenAnInstallFails(t *testing.T) {
	e := newEnv(t)
	c := e.connect("cli")
	write := func(name, content string) {
		t.Helper()
		p := filepath.Join(e.dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("pkgs/machines/up1x-package.yaml", files()["pkgs/machines/up1x-package.yaml"]+"objects: [{ path: objects/*.yaml, profiles: [local] }]\n")
	write("pkgs/machines/objects/m.yaml", "apiVersion: machines.example.com/v1\nkind: Machine\nmetadata: { name: builtin }\nspec: { size: 1 }\n")
	var plan, res apply.WorkspaceResult
	c.must(api.MethodApplyWorkspace, api.ApplyWorkspaceParams{}, &plan)
	c.must(api.MethodApplyWorkspace, api.ApplyWorkspaceParams{Confirm: plan.NeedsConfirmation.Digest}, &res)
	e.await(res.Runs[0], kinds.PhaseSucceeded)

	// A kernel that started since has nothing installed, and what it installs for
	// the Runs fails after it took it, as when the client goes away.
	e.mu.Lock()
	e.installed = nil
	e.mu.Unlock()
	e.server.Workspace.Current = nil
	install := e.server.Install
	e.server.Install = func(ctx context.Context, in *apply.Installed) error {
		return errors.Join(install(ctx, in), errors.New("the client went away"))
	}
	write("up1x.yaml", "up1x: 1\nproject: { name: shop }\n")
	err := c.call(api.MethodApplyWorkspace, api.ApplyWorkspaceParams{}, nil)
	je, ok := errors.AsType[*jsonrpc.Error](err)
	if !ok || je.Reason() != apply.ReasonPackageInUse || !strings.Contains(je.Message, "the client went away") {
		t.Errorf("apply = %v, want %s that tells of the install too", err, apply.ReasonPackageInUse)
	}
	runs := e.lifecycleRuns(run.LifecycleDelete)
	if len(runs) != 1 {
		t.Fatalf("deletes = %v, want one", runs)
	}
	e.await(runs[0], kinds.PhaseSucceeded)
}

// lifecycleRuns returns the names of the Runs of the step lifecycle.
func (e *env) lifecycleRuns(lifecycle string) []string {
	e.t.Helper()
	page, err := e.store.List(e.t.Context(), store.ListOptions{APIVersion: kinds.APIVersion, Kind: kinds.Run, Labels: map[string]string{run.LabelLifecycle: lifecycle}})
	if err != nil {
		e.t.Fatal(err)
	}
	var out []string
	for _, rec := range page.Items {
		out = append(out, rec.Object.Metadata.Name)
	}
	return out
}
