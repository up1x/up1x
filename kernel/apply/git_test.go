package apply_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/lock"
)

const webappItem = "github.com/acme/webapp@^1.2"

func gitEntry(items ...string) string {
	return "up1x: 1\nproject: { name: shop }\npackages: [\"" + strings.Join(items, `", "`) + "\"]\n"
}

// gitPackage is a Package without a plugin, with one data kind, in the
// group of its name.
func gitPackage(name, version, more string) map[string]string {
	return map[string]string{
		"up1x-package.yaml": "package: { name: " + name + ", version: " + version + " }\ndefinitions: [\"defs/*.yaml\"]\n" + more,
		"defs/page.yaml": "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: pages." + name + ".example.com }\nspec:\n" +
			"  group: " + name + ".example.com\n  names: { kind: Page, plural: pages, singular: page }\n  owner: { data: true }\n" +
			"  versions: [{ name: v1, served: true, storage: true, schema: { spec: { type: object } } }]\n",
	}
}

func newGitWorkspace(t *testing.T, items ...string) (*wsEnv, *kerneltest.GitHost) {
	t.Helper()
	h := kerneltest.NewGitHost(t)
	e := newWorkspace(t, map[string]string{"up1x.yaml": gitEntry(items...)})
	e.ws.Cache = filepath.Join(t.TempDir(), "cache")
	return e, h
}

func TestAPackageFromGitIsInstalledAndLockedAtItsCommit(t *testing.T) {
	e, h := newGitWorkspace(t, webappItem)
	h.Commit("acme/webapp", gitPackage("webapp", "1.1.0", ""), "v1.1.0")
	id := h.Commit("acme/webapp", gitPackage("webapp", "1.3.0", ""), "v1.3.0")

	// Nothing is fetched before the user trusts the workspace.
	_, err := e.try(apply.WorkspaceRequest{})
	refused(t, err, apply.ReasonWorkspaceNotTrusted)
	if _, err := os.Stat(e.ws.Cache); err == nil {
		t.Error("a Package was fetched for an untrusted workspace")
	}

	tr := e.trust()
	if p := tr.Table.Packages[0]; p.Version != "1.3.0" || p.Commit != id || p.Source != webappItem {
		t.Errorf("table = %+v, want version 1.3.0 at %s", p, id)
	}
	if !strings.Contains(e.lockFile(), "commit: "+id) {
		t.Errorf("%s = %s, want commit %s", lock.File, e.lockFile(), id)
	}
	e.apply(apply.WorkspaceRequest{})
	if keys := e.keys(); !slices.Contains(keys, "Package/webapp") || !slices.Contains(keys, "Definition/pages.webapp.example.com") {
		t.Errorf("store = %v, want the Package and its Definition", keys)
	}

	// A newer tag changes nothing, and neither does going offline.
	h.Commit("acme/webapp", gitPackage("webapp", "1.4.0", ""), "v1.4.0")
	e.apply(apply.WorkspaceRequest{Locked: true, Offline: true})
	if in, err := e.ws.Installed(t.Context()); err != nil || in.Packages[0].Version.String() != "1.3.0" {
		t.Errorf("Installed = %+v, %v; want 1.3.0", in, err)
	}
	e.ws.Cache = filepath.Join(t.TempDir(), "cache")
	if _, err := e.try(apply.WorkspaceRequest{Offline: true}); err == nil || !strings.Contains(err.Error(), "without --offline") {
		t.Errorf("offline without a cache = %v, want an error that names --offline", err)
	}
	// A kernel that starts fetches nothing, and says what is missing.
	_, err = e.ws.Installed(t.Context())
	if nie, ok := errors.AsType[*apply.NotInstalledError](err); !ok || nie.Cause == nil ||
		!strings.Contains(nie.Message, "no longer in the cache; run up1x apply") || strings.Contains(nie.Message, "changed") || !strings.Contains(nie.Cause.Error(), id) {
		t.Errorf("Installed without a cache = %#v, want an error that says so and names the commit", err)
	}
	e.apply(apply.WorkspaceRequest{Locked: true})
	if _, err := e.ws.Installed(t.Context()); err != nil {
		t.Errorf("Installed after the apply fetched again: %v", err)
	}
}

func TestALockedPackageWhoseCachedFilesChangedIsNotApplied(t *testing.T) {
	e, h := newGitWorkspace(t, webappItem)
	h.Commit("acme/webapp", gitPackage("webapp", "1.2.0", ""), "v1.2.0")
	e.trust()
	e.apply(apply.WorkspaceRequest{})
	before := e.lockFile()
	found, err := filepath.Glob(filepath.Join(e.ws.Cache, "packages/*/*/files/defs/page.yaml"))
	if err != nil || len(found) != 1 {
		t.Fatalf("cached files = %v, %v; want one", found, err)
	}
	data, err := os.ReadFile(found[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(found[0], append(data, "# changed\n"...), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.try(apply.WorkspaceRequest{}); err == nil || !strings.Contains(err.Error(), "does not have the digest that up1x.lock records") {
		t.Errorf("Apply = %v, want the changed files refused", err)
	}
	if e.lockFile() != before {
		t.Error("the lock changed")
	}
}

func TestAnApplyRefusesPackagesFetchedForOtherFiles(t *testing.T) {
	e, h := newGitWorkspace(t, webappItem)
	h.Commit("acme/webapp", gitPackage("webapp", "1.2.0", ""), "v1.2.0")
	h.Commit("acme/blog", gitPackage("blog", "0.1.0", ""), "v0.1.0")
	if _, err := e.ws.Fetch(t.Context(), apply.FetchRequest{Principal: owner}); err == nil {
		t.Error("Fetch of an untrusted workspace succeeded")
	}
	if _, err := e.ws.Fetch(t.Context(), apply.FetchRequest{Principal: agent, Trust: true}); err == nil {
		t.Error("Fetch for a trust by an agent succeeded")
	}
	if _, err := os.Stat(e.ws.Cache); err == nil {
		t.Error("a refused fetch fetched")
	}
	old, err := e.ws.Fetch(t.Context(), apply.FetchRequest{Principal: owner, Trust: true})
	if err != nil {
		t.Fatal(err)
	}
	e.trust()
	// The lock file now records the item, which it did not then.
	_, err = e.try(apply.WorkspaceRequest{Fetched: old})
	refused(t, err, apply.ReasonWorkspaceChanged)
	found, err := e.ws.Fetch(t.Context(), apply.FetchRequest{Principal: owner})
	if err != nil {
		t.Fatal(err)
	}
	e.apply(apply.WorkspaceRequest{Fetched: found})
	e.write("up1x.yaml", gitEntry(webappItem, "github.com/acme/blog@^0.1"))
	_, err = e.try(apply.WorkspaceRequest{Fetched: found})
	refused(t, err, apply.ReasonWorkspaceChanged)
}

func TestAMovedTagNeedsAConfirmationAgain(t *testing.T) {
	e, h := newGitWorkspace(t, webappItem)
	files := gitPackage("webapp", "1.2.0", "")
	first := h.Commit("acme/webapp", files, "v1.2.0")
	e.trust()
	e.apply(apply.WorkspaceRequest{})
	// The content stays the same: the commit alone is a change.
	second := h.Commit("acme/webapp", files, "v1.2.0")
	e.ws.Cache = filepath.Join(t.TempDir(), "cache")

	_, err := e.try(apply.WorkspaceRequest{Locked: true})
	refused(t, err, apply.ReasonLockOutdated)
	_, err = e.try(apply.WorkspaceRequest{Principal: agent})
	refused(t, err, apply.ReasonAgentCannotTrust)
	res, err := e.try(apply.WorkspaceRequest{})
	if err != nil {
		t.Fatal(err)
	}
	table := res.NeedsConfirmation
	if table == nil || table.Packages[0].Change != apply.InstallChanged || table.Packages[0].Commit != second {
		t.Fatalf("result = %+v, want a confirmation of commit %s", res, second)
	}
	if !slices.ContainsFunc(res.Warnings, func(w string) bool { return strings.Contains(w, "moved from commit "+first) }) {
		t.Errorf("warnings = %q, want one that the tag moved", res.Warnings)
	}
	e.apply(apply.WorkspaceRequest{Confirm: table.Digest})
	if !strings.Contains(e.lockFile(), second) {
		t.Errorf("%s = %s, want commit %s", lock.File, e.lockFile(), second)
	}
}

func TestANewPackageFromGitNeedsAConfirmation(t *testing.T) {
	e, h := newGitWorkspace(t, webappItem)
	h.Commit("acme/webapp", gitPackage("webapp", "1.2.0", ""), "v1.2.0")
	h.Commit("acme/blog", gitPackage("blog", "0.1.0", ""))
	e.trust()
	e.apply(apply.WorkspaceRequest{})
	e.write("up1x.yaml", gitEntry(webappItem, "git+https://github.com/acme/blog@main"))
	res, err := e.try(apply.WorkspaceRequest{})
	if err != nil || res.NeedsConfirmation == nil {
		t.Fatalf("Apply = %+v, %v; want a confirmation", res, err)
	}
	if !slices.ContainsFunc(res.Warnings, func(w string) bool { return strings.Contains(w, "follows main") }) {
		t.Errorf("warnings = %q, want one about the branch", res.Warnings)
	}
}

func TestPackagesThatNeedDifferentVersionsOfAnotherConflict(t *testing.T) {
	e, h := newGitWorkspace(t, "github.com/acme/webapp@^1", "github.com/acme/blog@^1", "github.com/acme/lib@^1")
	h.Commit("acme/lib", gitPackage("lib", "1.0.0", ""), "v1.0.0")
	h.Commit("acme/lib", gitPackage("lib", "2.0.0", ""), "v2.0.0")
	h.Commit("acme/webapp", gitPackage("webapp", "1.0.0", "dependencies: [lib@^1]\n"), "v1.0.0")
	h.Commit("acme/blog", gitPackage("blog", "1.0.0", "dependencies: [lib@^2]\n"), "v1.0.0")
	_, err := e.ws.Trust(t.Context(), apply.TrustRequest{Principal: owner})
	if err == nil || !strings.Contains(err.Error(), "dependency lib@^2 is not met") || strings.Contains(err.Error(), "dependency lib@^1 is not met") {
		t.Errorf("Trust = %v, want lib@^2 alone not met", err)
	}
}

func TestOnlyARepositoryOfUp1xUsesItsGroups(t *testing.T) {
	e, h := newGitWorkspace(t, "github.com/acme/motd@^0.1")
	// An official source of the user that happens to hold the cache covers
	// local Packages only.
	home := os.Getenv("HOME")
	e.ws.Cache = filepath.Join(home, "cache")
	if err := os.WriteFile(filepath.Join(e.cfg.Path(), "config.yaml"), []byte("dev: { officialSources: ["+home+"] }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	files := gitPackage("motd", "0.1.0", "")
	for name, content := range files {
		files[name] = strings.ReplaceAll(content, "motd.example.com", "motd.up1x.dev")
	}
	h.Commit("acme/motd", files, "v0.1.0")
	if _, err := e.ws.Trust(t.Context(), apply.TrustRequest{Principal: owner}); err == nil || !strings.Contains(err.Error(), "reserved for the official Packages") {
		t.Errorf("Trust = %v, want the group refused", err)
	}
	official := map[string]string{}
	for name, content := range files {
		official["plugins/motd/"+name] = content
	}
	h.Commit("up1x/up1x", official, "plugins/motd/v0.1.0")
	e.write("up1x.yaml", gitEntry("motd@^0.1"))
	if table := e.trust().Table.Packages; len(table) != 1 || table[0].Name != "motd" {
		t.Errorf("table = %+v, want the released Package", table)
	}
}

func TestACheckOfAPackageThatIsNotFetchedIsAnError(t *testing.T) {
	e, h := newGitWorkspace(t, webappItem)
	h.Commit("acme/webapp", gitPackage("webapp", "1.2.0", ""), "v1.2.0")
	h.Commit("acme/blog", gitPackage("blog", "1.0.0", ""), "v1.0.0")
	e.trust()
	if got := e.check(nil); len(got) != 0 {
		t.Errorf("check = %+v, want nothing", got)
	}
	refused := func(what string) {
		t.Helper()
		_, err := e.ws.Check(t.Context(), apply.CheckRequest{Owner: owner})
		if reasonOf(err) != apply.ReasonPackageNotFetched || !strings.Contains(err.Error(), "up1x apply") || strings.Contains(err.Error(), "--offline") {
			t.Errorf("Check of %s = %v, want PackageNotFetched and what to run", what, err)
		}
	}
	e.write("up1x.yaml", gitEntry(webappItem, "github.com/acme/blog@^1"))
	refused("a Package that the lock file does not have")
	e.write("up1x.yaml", gitEntry(webappItem))
	e.ws.Cache = filepath.Join(t.TempDir(), "empty")
	refused("a Package that is not in the cache")
	if _, err := os.Stat(e.ws.Cache); !os.IsNotExist(err) {
		t.Errorf("the check made the cache folder: %v", err)
	}
}

func TestAPreviewTellsOfAPackageThatIsNotFetchedRatherThanOfTheFiles(t *testing.T) {
	e, h := newGitWorkspace(t, webappItem)
	h.Commit("acme/webapp", gitPackage("webapp", "1.2.0", ""), "v1.2.0")
	e.trust()
	e.ws.Cache = filepath.Join(t.TempDir(), "empty")
	preview := func() *apply.Preview {
		t.Helper()
		p, err := e.ws.Preview(t.Context(), apply.CheckRequest{Owner: owner})
		if err != nil || p == nil || p.Installed == nil {
			t.Fatalf("Preview = %+v, %v, want the kinds of up1x at least", p, err)
		}
		return p
	}
	if p := preview(); p.FromFiles || reasonOf(p.Problem) != apply.ReasonPackageNotFetched || !strings.Contains(p.Problem.Error(), "up1x apply") {
		t.Errorf("the problem of files that are right = %v, want PackageNotFetched and what to run", p.Problem)
	}
	e.write("up1x.yaml", "up1x: 1\nproject: { name: shop\n")
	if p := preview(); reasonOf(p.Problem) != apply.ReasonInvalidSpec || !strings.Contains(p.Problem.Error(), "up1x.yaml:") {
		t.Errorf("the problem of a file that is no YAML = %v, want InvalidSpec and its place", p.Problem)
	}
}
