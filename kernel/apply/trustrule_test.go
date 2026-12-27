package apply_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/lock"
	"github.com/up1x/up1x/kernel/store"
)

// rule makes config.yaml hold a rule named ci for the workspace of e, with more in it.
func (e *wsEnv) rule(more string) {
	e.t.Helper()
	text := "trust: [{ name: ci, path: '" + filepath.Dir(e.dir) + "/*', " + more + "allow: true }]\n"
	if err := os.WriteFile(filepath.Join(e.cfg.Path(), "config.yaml"), []byte(text), 0o600); err != nil {
		e.t.Fatal(err)
	}
}

// ruled returns the names of the rules that the audit log says an apply went by.
func (e *wsEnv) ruled() []string {
	e.t.Helper()
	var b bytes.Buffer
	if err := e.store.ExportAudit(e.t.Context(), &b, store.AuditFilter{}); err != nil {
		e.t.Fatal(err)
	}
	var out []string
	for line := range bytes.Lines(b.Bytes()) {
		var a store.AuditEntry
		if err := json.Unmarshal(line, &a); err != nil {
			e.t.Fatal(err)
		}
		if a.Trust != nil {
			if a.Trust.Agents != nil || a.Principal != owner.String() {
				e.t.Errorf("entry = %+v, want one of the owner about a rule", a)
			}
			out = append(out, a.Trust.Rule)
		}
	}
	return out
}

func (e *wsEnv) recorded() bool {
	e.t.Helper()
	_, ok, err := e.cfg.Lookup(e.dir)
	if err != nil {
		e.t.Fatal(err)
	}
	return ok
}

func TestARuleTrustsAWorkspaceWithoutAQuestion(t *testing.T) {
	e := newWorkspace(t, wsFiles(devEntry))
	e.rule("")
	if res := e.apply(apply.WorkspaceRequest{DryRun: true}); len(res.Changes) == 0 {
		t.Error("the dry run shows nothing")
	}
	if got := e.ruled(); got != nil {
		t.Errorf("a dry run left the entries %q", got)
	}
	e.apply(apply.WorkspaceRequest{})
	if got := e.ruled(); !slices.Equal(got, []string{"ci"}) || e.recorded() {
		t.Errorf("the audit log has the rules %q, and trust.yaml an entry: %t; want ci once, and none", got, e.recorded())
	}
	// Neither a lock file that changed outside up1x nor a new Package is asked about,
	// also when an agent applies.
	e.write(lock.File, strings.Replace(e.lockFile(), "version: 1.0.0", "version: 1.0.1", 1))
	e.apply(apply.WorkspaceRequest{})
	e.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/dev, ./pkgs/tool]\n")
	if res, err := e.try(apply.WorkspaceRequest{Principal: agent}); err != nil || res.NeedsConfirmation != nil {
		t.Errorf("the apply of an agent = %+v, %v; want it done", res, err)
	}
	if keys := e.keys(); !slices.Contains(keys, "Package/tool") {
		t.Errorf("the store holds %v, want the Package tool", keys)
	}
	// The trust ends with the rule.
	if err := os.Remove(filepath.Join(e.cfg.Path(), "config.yaml")); err != nil {
		t.Fatal(err)
	}
	_, err := e.try(apply.WorkspaceRequest{})
	refused(t, err, apply.ReasonWorkspaceNotTrusted)
}

func TestARuleOnlyTrustsThePackagesItNames(t *testing.T) {
	e, h := newGitWorkspace(t, "github.com/acme/webapp@^1")
	h.Commit("acme/webapp", gitPackage("webapp", "1.0.0", ""), "v1.0.0")
	h.Commit("evil/tool", gitPackage("tool", "1.0.0", ""), "v1.0.0")
	h.Commit("acme/blog", gitPackage("blog", "1.0.0", ""), "v1.0.0")
	e.rule("packages: ['github.com/acme/**'], ")
	e.apply(apply.WorkspaceRequest{})
	fetched := func() int {
		entries, err := os.ReadDir(filepath.Join(e.ws.Cache, "packages"))
		if err != nil {
			t.Fatal(err)
		}
		return len(entries)
	}
	if n := fetched(); n != 1 {
		t.Fatalf("the cache holds %d Packages, want 1", n)
	}

	e.write("up1x.yaml", gitEntry("github.com/acme/webapp@^1", "github.com/evil/tool@^1"))
	for _, who := range []apply.WorkspaceRequest{{}, {Principal: agent}} {
		_, err := e.try(who)
		ae := refused(t, err, apply.ReasonWorkspaceNotTrusted)
		if !strings.Contains(ae.Message, "up1x trust") || !strings.Contains(ae.Message, "a rule under trust in config.yaml") {
			t.Errorf("message = %q, want both ways to trust it", ae.Message)
		}
		want := apply.NotTrustedDetails{Workspace: e.dir, Packages: []string{"github.com/acme/webapp@^1", "github.com/evil/tool@^1"}}
		if diff := cmp.Diff(want, ae.Details, cmpopts.IgnoreFields(apply.NotTrustedDetails{}, "Digest")); diff != "" {
			t.Errorf("details (-want +got):\n%s", diff)
		}
	}
	if n := fetched(); n != 1 {
		t.Errorf("the cache holds %d Packages, want the one of the other source not fetched", n)
	}

	e.write("up1x.yaml", gitEntry("github.com/acme/webapp@^1", "github.com/acme/blog@^1"))
	e.apply(apply.WorkspaceRequest{})
	// Once the user trusts it themselves, the rule still answers for what is new.
	e.trust()
	before := len(e.ruled())
	e.apply(apply.WorkspaceRequest{})
	if got := e.ruled(); len(got) != before {
		t.Errorf("the audit log has the rules %q, want no more for what the user trusts", got)
	}
	e.write("up1x.yaml", gitEntry("github.com/acme/webapp@^1"))
	e.apply(apply.WorkspaceRequest{})
	e.write("up1x.yaml", gitEntry("github.com/acme/webapp@^1", "github.com/acme/blog@^1"))
	e.apply(apply.WorkspaceRequest{})
	if got := e.ruled(); len(got) != before+1 || !e.recorded() {
		t.Errorf("the audit log has the rules %q, want one more", got)
	}
}

func TestAWorkspaceCannotTrustItself(t *testing.T) {
	rule := func(dir string) string { return "trust: [{ name: me, path: '" + dir + "', allow: true }]\n" }
	for name, change := range map[string]func(e *wsEnv){
		"entry file": func(e *wsEnv) { e.write("up1x.yaml", devEntry+rule(e.dir)) },
		"Project": func(e *wsEnv) {
			e.write("up1x.yaml", "apiVersion: up1x.dev/v1alpha1\nkind: Project\nmetadata: { name: shop }\nspec:\n  "+rule(e.dir))
		},
		"included file": func(e *wsEnv) {
			e.write("up1x.yaml", devEntry+"include: [\"more/*.yaml\"]\n")
			e.write("more/trust.yaml", rule(e.dir))
		},
		"config.yaml in the workspace": func(e *wsEnv) {
			e.write(".up1x/config.yaml", rule(e.dir))
			e.write("config.yaml", rule(e.dir))
		},
	} {
		e := newWorkspace(t, wsFiles(devEntry))
		change(e)
		if res, err := e.try(apply.WorkspaceRequest{}); err == nil {
			t.Errorf("%s: Apply = %+v, want it refused", name, res)
		}
		if name != "config.yaml in the workspace" {
			if res, err := e.ws.Trust(t.Context(), apply.TrustRequest{Principal: owner}); err == nil {
				t.Errorf("%s: Trust = %+v, want an error", name, res)
			}
		}
		if e.recorded() || len(e.keys()) > 0 {
			t.Errorf("%s: trust.yaml has an entry: %t, and the store %v; want nothing", name, e.recorded(), e.keys())
		}
	}
	// Nor in a layer.
	e := newWorkspace(t, wsFiles(devEntry))
	e.write("up1x.prod.yaml", rule(e.dir))
	if res, err := e.try(apply.WorkspaceRequest{Layer: &apply.Layer{Name: "prod"}}); err == nil {
		t.Errorf("layer: Apply = %+v, want it refused", res)
	}
	e.trust()
	if res, err := e.try(apply.WorkspaceRequest{Layer: &apply.Layer{Name: "prod"}}); err == nil {
		t.Errorf("layer: Apply once it is trusted = %+v, want an error", res)
	}
}

func TestWhatARuleInstallsInATrustedWorkspaceEndsWithTheRule(t *testing.T) {
	const two = "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/dev, ./pkgs/tool]\n"
	e := newWorkspace(t, wsFiles(devEntry))
	e.trust()
	e.apply(apply.WorkspaceRequest{})
	rec, _, err := e.cfg.Lookup(e.dir)
	if err != nil {
		t.Fatal(err)
	}
	e.rule("")
	e.write("up1x.yaml", two)
	e.apply(apply.WorkspaceRequest{})
	if now, _, err := e.cfg.Lookup(e.dir); err != nil || now != rec {
		t.Errorf("trust.yaml has %+v, %v; want what the user trusted, %+v", now, err, rec)
	}
	e.apply(apply.WorkspaceRequest{})
	if err := os.Remove(filepath.Join(e.cfg.Path(), "config.yaml")); err != nil {
		t.Fatal(err)
	}
	_, err = e.try(apply.WorkspaceRequest{})
	refused(t, err, apply.ReasonWorkspaceNotTrusted)
	// What the user trusted themselves stays trusted.
	e.write("up1x.yaml", devEntry)
	e.trust()
	e.apply(apply.WorkspaceRequest{})
}

func TestATrustIsOnlyOfWhatTheUserWasShown(t *testing.T) {
	e, h := newGitWorkspace(t, "github.com/acme/webapp@^1")
	h.Commit("acme/webapp", gitPackage("webapp", "1.0.0", ""), "v1.0.0")
	h.Commit("evil/tool", gitPackage("tool", "1.0.0", ""), "v1.0.0")
	shown := func() apply.NotTrustedDetails {
		t.Helper()
		_, err := e.try(apply.WorkspaceRequest{})
		d, _ := refused(t, err, apply.ReasonWorkspaceNotTrusted).Details.(apply.NotTrustedDetails)
		if d.Digest == "" {
			t.Fatalf("details = %+v, want a digest", d)
		}
		return d
	}
	trust := func(expect string) error {
		found, err := e.ws.Fetch(t.Context(), apply.FetchRequest{Principal: owner, Trust: true, Expect: expect})
		if err != nil {
			return err
		}
		_, err = e.ws.Trust(t.Context(), apply.TrustRequest{Principal: owner, Fetched: found, Expect: expect})
		return err
	}
	first := shown()
	e.write("up1x.yaml", gitEntry("github.com/evil/tool@^1"))
	err := trust(first.Digest)
	d, _ := refused(t, err, apply.ReasonWorkspaceNotTrusted).Details.(apply.NotTrustedDetails)
	if len(d.Packages) != 1 || d.Packages[0] != "github.com/evil/tool@^1" || d.Digest == first.Digest {
		t.Errorf("details = %+v, want the Package that is there now", d)
	}
	if _, err := os.Stat(e.ws.Cache); err == nil || e.recorded() {
		t.Errorf("the cache is there: %v, and trust.yaml has an entry: %t; want nothing fetched or trusted", err == nil, e.recorded())
	}
	// A lock file that changed is another question too.
	e.write("up1x.yaml", gitEntry("github.com/acme/webapp@^1"))
	if got := shown(); got.Digest != first.Digest {
		t.Errorf("digest = %s, want that of the same files, %s", got.Digest, first.Digest)
	}
	e.write(lock.File, "schemaVersion: 1\npackages: []\n")
	refused(t, trust(first.Digest), apply.ReasonWorkspaceNotTrusted)
	if err := os.Remove(filepath.Join(e.dir, lock.File)); err != nil {
		t.Fatal(err)
	}
	// It is looked at again when the trust is written.
	found, err := e.ws.Fetch(t.Context(), apply.FetchRequest{Principal: owner, Trust: true, Expect: first.Digest})
	if err != nil {
		t.Fatal(err)
	}
	e.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\n")
	_, err = e.ws.Trust(t.Context(), apply.TrustRequest{Principal: owner, Fetched: found, Expect: first.Digest})
	refused(t, err, apply.ReasonWorkspaceNotTrusted)
	if e.recorded() {
		t.Error("trust.yaml has an entry for files that nobody was shown")
	}
	e.write("up1x.yaml", gitEntry("github.com/acme/webapp@^1"))
	if err := trust(first.Digest); err != nil {
		t.Errorf("Trust of what was shown: %v", err)
	}
	e.apply(apply.WorkspaceRequest{})
}

func TestThePasswordInThePackagesOfAnUntrustedWorkspaceIsNotRepeated(t *testing.T) {
	const password = "hunter2-token"
	e := newWorkspace(t, map[string]string{"up1x.yaml": gitEntry("git+https://me:" + password + "@example.com/y@main")})
	for name, do := range map[string]func() error{
		"Apply": func() error { _, err := e.try(apply.WorkspaceRequest{}); return err },
		"Fetch": func() error {
			_, err := e.ws.Fetch(t.Context(), apply.FetchRequest{Principal: owner, Trust: true, Expect: "sha256:other"})
			return err
		},
	} {
		ae := refused(t, do(), apply.ReasonInvalidSpec)
		if text := ae.Message + stringOf(t, ae.Details); strings.Contains(text, password) || !strings.Contains(text, "holds no password") || !strings.Contains(text, "up1x.yaml") {
			t.Errorf("%s: %s, want the place of the URL, without its password", name, text)
		}
	}
}
