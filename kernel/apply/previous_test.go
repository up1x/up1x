package apply_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/kinds"
)

// ofGit is a workspace whose files no longer have the Package dev, from git,
// which brings the Host local, and which a kernel applies that starts after
// that. serve is that of the Workspace. It returns the files before.
func ofGit(t *testing.T, serve bool) (e *updateEnv, before string) {
	t.Helper()
	e = &updateEnv{git: kerneltest.NewGitHost(t), releases: kerneltest.NewReleaseHost(t), wsEnv: newWorkspace(t, nil)}
	e.ws.Cache, e.ws.Releases = filepath.Join(t.TempDir(), "cache"), e.releases
	e.ws.Serve, e.ws.Owner = serve, owner.Name
	pkg := map[string]string{"objects/local.yaml": "apiVersion: dev.example.com/v1\nkind: Host\nmetadata: { name: local }\nspec: { image: local }\n"}
	for name, content := range files {
		if p, ok := strings.CutPrefix(name, "pkgs/dev/"); ok && !strings.HasPrefix(p, "bin/") {
			pkg[p] = content
		}
	}
	pkg["up1x-package.yaml"] += "objects: [{ path: objects/*.yaml }]\n"
	e.git.Commit("acme/dev", pkg, "v1.0.0")
	e.publish("1.0.0", "#!/bin/sh\n", kerneltest.System)
	// The kernel that deletes the Host judges by these Policies too.
	before = "up1x: 1\nproject: { name: shop, profile: local }\npackages: [\"" + devItem + "\"]\npolicies: [{ name: ask, kind: Host, action: remove, approve: owner }]\n" +
		"---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: calm }\nspec: { match: { kinds: [dev.example.com/Host], actions: [deploy] }, decision: allow }\n"
	e.write("up1x.yaml", before)
	e.trust()
	e.apply(apply.WorkspaceRequest{SaveOnly: true})
	e.write("up1x.yaml", "up1x: 1\nproject: { name: shop, profile: local }\n")
	return e, before
}

func TestAPackageFromGitTakenOutBeforeTheKernelStartsHasItsBuiltInsDeleted(t *testing.T) {
	for name, serve := range map[string]bool{"local": false, "server": true} {
		t.Run(name, func(t *testing.T) {
			e, _ := ofGit(t, serve)
			res := e.apply(apply.WorkspaceRequest{DryRun: true})
			if ch := change(t, res.Changes, "Host"); ch.Prune == nil {
				t.Errorf("dry run = %+v, want the Run that deletes the Host", ch)
			}
			_, err := e.try(apply.WorkspaceRequest{})
			d, _ := refused(t, err, apply.ReasonPackageInUse).Details.(apply.InUseDetails)
			if len(d.Runs) != 1 || d.Installed == nil || len(d.Installed.Packages) != 1 || d.Installed.Packages[0].Name() != "dev" || len(d.Installed.Policies.Policies) != 2 {
				t.Fatalf("details = %+v, want one Run and what it needs", d)
			}
			if want := map[bool]kinds.Profile{true: kinds.ProfileServe, false: kinds.ProfileLocal}[serve]; d.Installed.Policies.Project.Profile != want {
				t.Errorf("profile = %s, want %s", d.Installed.Policies.Project.Profile, want)
			}
		})
	}
}

func TestAPackageThatTheCacheLostNamesTheWayOut(t *testing.T) {
	e, before := ofGit(t, false)
	if err := os.Rename(e.ws.Cache, e.ws.Cache+"-gone"); err != nil {
		t.Fatal(err)
	}
	keys := e.keys()
	_, err := e.try(apply.WorkspaceRequest{})
	ae := refused(t, err, apply.ReasonPackageInUse)
	if d, _ := ae.Details.(apply.InUseDetails); len(d.Runs) != 0 || !strings.Contains(ae.Message, "put Package dev back in the files as it was, run up1x apply, and take it out again") {
		t.Errorf("error = %v with %+v, want no Run and the way out", err, ae.Details)
	}
	if got := e.keys(); !slices.Equal(got, keys) {
		t.Errorf("store = %v, want %v", got, keys)
	}
	if host, _ := e.host("local"); host.Object.Status["deletionRequested"] != nil {
		t.Error("the refused apply asked for the delete of the Host")
	}

	// The way out works.
	after, err := os.ReadFile(filepath.Join(e.dir, "up1x.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	e.write("up1x.yaml", before)
	e.apply(apply.WorkspaceRequest{SaveOnly: true})
	e.write("up1x.yaml", string(after))
	_, err = e.try(apply.WorkspaceRequest{})
	if d, _ := refused(t, err, apply.ReasonPackageInUse).Details.(apply.InUseDetails); len(d.Runs) != 1 {
		t.Errorf("after the way out: %v, want the Run that deletes the Host", err)
	}
}

func TestALocalPackageThatChangedSinceIsNotUsedToDeleteItsBuiltIns(t *testing.T) {
	e := takenOut(t, "apiVersion: svc.example.com/v1\nkind: Db\nmetadata: { name: main }\nspec: {}\n")
	e.ws.Current = nil
	e.write("pkgs/svc/bin/plugin", "#!/bin/sh\nexit 1\n")
	_, err := e.try(apply.WorkspaceRequest{})
	ae := refused(t, err, apply.ReasonPackageInUse)
	if d, _ := ae.Details.(apply.InUseDetails); len(d.Runs) != 0 || !strings.Contains(ae.Message, "changed since") {
		t.Errorf("error = %v with %+v, want no Run, as the Package changed", err, ae.Details)
	}
}
