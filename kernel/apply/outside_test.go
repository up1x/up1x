package apply_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/lock"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/userconfig"
)

// noLock checks that the workspace has no lock file.
func (e *wsEnv) noLock() {
	e.t.Helper()
	if _, err := os.Stat(filepath.Join(e.dir, lock.File)); !errors.Is(err, os.ErrNotExist) {
		e.t.Errorf("%s: %v, want none", lock.File, err)
	}
}

func TestAWorkspaceWithNothingFromOutsideIsAppliedWithoutTrust(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]map[string]string{
		"commands alone":  {"up1x.yaml": "up1x: 1\nproject: { name: shop }\ncommands: { hello: { argv: [echo, hi] } }\npolicies: [{ name: p, kind: Command, deny: no }]\n"},
		"a local Package": wsFiles(devEntry),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newWorkspace(t, tt)
			e.ws.Bundled = bundled(t)
			e.apply(apply.WorkspaceRequest{Locked: true})
			e.noLock()
			if !e.recorded() {
				t.Error("trust.yaml has no entry for a workspace that its owner applied")
			}
			// A kernel that starts loads it, and sees a file that changed since.
			if in, err := e.ws.Installed(t.Context()); err != nil || len(in.Packages) < len(e.ws.Bundled) {
				t.Errorf("Installed = %+v, %v", in, err)
			}
			e.write("up1x.yaml", tt["up1x.yaml"]+"---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: more }\nspec: { match: { actions: [run] }, decision: deny }\n")
			if _, err := e.ws.Installed(t.Context()); !isNotInstalled(err) {
				t.Errorf("Installed of a changed file = %v, want *NotInstalledError", err)
			}
		})
	}
}

func TestAChangedLocalPackageIsAppliedWithoutAQuestion(t *testing.T) {
	t.Parallel()
	e := newWorkspace(t, wsFiles(devEntry))
	e.apply(apply.WorkspaceRequest{SaveOnly: true})
	e.write("pkgs/dev/defs/host.yaml", strings.Replace(files["pkgs/dev/defs/host.yaml"], "workdir: { type: string }", "workdir: { type: string, default: /srv }", 1))
	if _, err := e.ws.Installed(t.Context()); !isNotInstalled(err) {
		t.Errorf("Installed = %v, want the change noticed", err)
	}
	res := e.apply(apply.WorkspaceRequest{SaveOnly: true, Locked: true})
	if !strings.Contains(stringOf(t, res.Changes), "/srv") {
		t.Errorf("changes = %s, want the new default of Host local", stringOf(t, res.Changes))
	}
	if rec, err := e.record(hostAPI, "Host", "local"); err != nil || rec.Effective["workdir"] != "/srv" {
		t.Errorf("Host local = %+v (%v), want the new default", rec.Effective, err)
	}
	e.noLock()
}

func TestAPackageFromOutsideIsAskedAboutAlone(t *testing.T) {
	e, h := newGitWorkspace(t, webappItem)
	h.Commit("acme/webapp", gitPackage("webapp", "1.2.0", ""), "v1.2.0")
	for name, content := range wsFiles(devEntry) {
		e.write(name, content)
	}
	e.ws.Bundled = bundled(t)
	e.apply(apply.WorkspaceRequest{SaveOnly: true})
	e.write("up1x.yaml", strings.Replace(devEntry, "[./pkgs/dev]", "[./pkgs/dev, \""+webappItem+"\"]", 1))
	res, err := e.try(apply.WorkspaceRequest{SaveOnly: true})
	if err != nil || res.NeedsConfirmation == nil {
		t.Fatalf("Apply = %+v, %v; want a confirmation", res, err)
	}
	if ps := res.NeedsConfirmation.Packages; len(ps) != 1 || ps[0].Name != "webapp" || ps[0].Change != apply.InstallAdded {
		t.Errorf("table = %+v, want webapp alone", ps)
	}
	e.apply(apply.WorkspaceRequest{SaveOnly: true, Confirm: res.NeedsConfirmation.Digest})
	if text := e.lockFile(); !strings.Contains(text, "name: webapp") || strings.Contains(text, "dev") || strings.Contains(text, "exec") {
		t.Errorf("%s = %s, want webapp alone", lock.File, text)
	}
	// Without it, there is nothing to lock.
	e.write("up1x.yaml", devEntry)
	if _, err := e.try(apply.WorkspaceRequest{SaveOnly: true, Locked: true}); reasonOf(err) != apply.ReasonLockOutdated {
		t.Errorf("a locked apply = %v, want %s", err, apply.ReasonLockOutdated)
	}
	e.apply(apply.WorkspaceRequest{SaveOnly: true})
	e.noLock()
}

func TestALockThatCameWithAPackageFromOutsideIsAskedAbout(t *testing.T) {
	e, h := newGitWorkspace(t, webappItem)
	h.Commit("acme/webapp", gitPackage("webapp", "1.2.0", ""), "v1.2.0")
	e.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\n")
	e.apply(apply.WorkspaceRequest{})
	// As git pull brings what another person has applied.
	other := newWorkspace(t, map[string]string{"up1x.yaml": gitEntry(webappItem)})
	other.ws.Cache = e.ws.Cache
	other.trust()
	e.write("up1x.yaml", gitEntry(webappItem))
	e.write(lock.File, other.lockFile())
	_, err := e.try(apply.WorkspaceRequest{})
	d, _ := refused(t, err, apply.ReasonWorkspaceNotTrusted).Details.(apply.NotTrustedDetails)
	if !d.LockChanged || !slices.Equal(d.Packages, []string{webappItem}) {
		t.Errorf("details = %+v, want the changed lock and the Package", d)
	}
}

func TestAnAgentIsNotTheFirstToApplyAWorkspace(t *testing.T) {
	t.Parallel()
	e := newWorkspace(t, wsFiles(devEntry))
	_, err := e.try(apply.WorkspaceRequest{Principal: agent})
	if ae := refused(t, err, apply.ReasonOwnerAppliesFirst); !strings.Contains(ae.Message, "up1x apply once") {
		t.Errorf("message = %q, want what the owner does", ae.Message)
	}
	if e.recorded() || len(e.keys()) > 0 {
		t.Errorf("trust.yaml has an entry: %t, and the store %v; want nothing", e.recorded(), e.keys())
	}
	if res, err := e.try(apply.WorkspaceRequest{Principal: agent, DryRun: true}); err != nil || len(res.Changes) == 0 {
		t.Errorf("a dry run of an agent = %+v, %v; want what would change", res, err)
	}
	e.apply(apply.WorkspaceRequest{})
	e.apply(apply.WorkspaceRequest{Principal: agent})

	// A rule of the user speaks for them, and is no entry of trust.yaml.
	ruled := newWorkspace(t, wsFiles(devEntry))
	ruled.rule("")
	ruled.apply(apply.WorkspaceRequest{Principal: agent})
	if ruled.recorded() {
		t.Error("the apply of an agent wrote to trust.yaml")
	}
	// Once the user applies it themselves, it holds without the rule.
	ruled.apply(apply.WorkspaceRequest{})
	ruled.config("")
	ruled.apply(apply.WorkspaceRequest{Principal: agent})
}

func TestAWorkspaceOfTheFirstAlphaGoesOn(t *testing.T) {
	t.Parallel()
	const digest = "sha256:0000000000000000000000000000000000000000000000000000000000000000"
	e := newWorkspace(t, map[string]string{
		"up1x.yaml": "up1x: 1\nproject: { name: shop }\npackages: [exec@^0.1.0-alpha.1]\ncommands: { hello: { argv: [echo, hi] } }\n",
		lock.File: "# up1x.lock is written by up1x. Do not edit it by hand.\nschemaVersion: 1\npolicies: " + digest + "\ninterfaces: [{ name: notifiers.notify.up1x.dev, schema: " + digest + " }]\n" +
			"packages:\n  - name: exec\n    source: exec@^0.1.0-alpha.1\n    version: 0.1.0-alpha.1\n    commit: 0123456789abcdef0123456789abcdef01234567\n    digest: " + digest + "\n",
	})
	e.ws.Bundled = bundled(t)
	root, err := os.OpenRoot(e.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	locked, err := lock.FileDigest(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.cfg.Record(userconfig.TrustRecord{Path: e.dir, Lock: locked, Sources: digest, Profile: "local", Agents: true}, now); err != nil {
		t.Fatal(err)
	}
	_, err = e.try(apply.WorkspaceRequest{})
	if ae := refused(t, err, apply.ReasonInvalidSpec); !strings.Contains(ae.Message, `up1x.yaml:3:12: exec is part of up1x, so it is not listed under packages; remove "exec@^0.1.0-alpha.1"`) {
		t.Errorf("message = %q, want the item with its line", ae.Message)
	}
	e.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\ncommands: { hello: { argv: [echo, hi] } }\n")
	res := e.apply(apply.WorkspaceRequest{})
	if !slices.ContainsFunc(res.LockChanges, func(c string) bool { return strings.Contains(c, "Package exec is part of up1x now") }) {
		t.Errorf("lock changes = %q, want that exec is part of up1x now", res.LockChanges)
	}
	e.noLock()
	if !e.ws.TrustsAgents() {
		t.Error("the trust of agents is gone")
	}
}

func TestTheFirstApplyOfTheOwnerCountsAlsoWhereARuleAppliesAlready(t *testing.T) {
	t.Parallel()
	e := newWorkspace(t, wsFiles(devEntry))
	e.rule("")
	e.apply(apply.WorkspaceRequest{})
	if !e.recorded() {
		t.Error("trust.yaml has no entry for a workspace that its owner applied")
	}
	e.config("")
	e.apply(apply.WorkspaceRequest{Principal: agent})
}

func TestAStoreOfTheFirstAlphaIsToldToBeAppliedAgain(t *testing.T) {
	t.Parallel()
	e := newWorkspace(t, wsFiles(devEntry))
	e.apply(apply.WorkspaceRequest{SaveOnly: true})
	// It recorded no digest of what it installed, nor which up1x that was.
	if err := e.store.Tx(t.Context(), func(tx *store.Tx) error { return tx.SetInstalledContent(t.Context(), "") }); err != nil {
		t.Fatal(err)
	}
	if _, err := e.ws.Installed(t.Context()); err == nil || !strings.Contains(err.Error(), "applied with an older up1x") || !strings.Contains(err.Error(), "run up1x apply") {
		t.Errorf("Installed = %v, want that an older up1x applied it", err)
	}
}
