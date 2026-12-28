package apply_test

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/check"
	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/lock"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/tools"
	"github.com/up1x/up1x/kernel/userconfig"
	"github.com/up1x/up1x/spec"
)

const (
	hostAPI = "dev.example.com/v1"
	toolPkg = "pkgs/tool/up1x-package.yaml"
)

var owner = upik

// wsFiles are the files of a workspace with the dev Package, which creates
// the built-in Host local under the local profile only.
func wsFiles(entry string) map[string]string {
	out := maps.Clone(files)
	out["up1x.yaml"] = entry
	out["pkgs/dev/up1x-package.yaml"] += "objects: [{ path: objects/*.yaml, profiles: [local] }]\n"
	out["pkgs/dev/objects/local.yaml"] = "apiVersion: dev.example.com/v1\nkind: Host\nmetadata: { name: local }\nspec: { image: local }\n"
	out[toolPkg] = "package: { name: tool, version: 1.0.0 }\n"
	return out
}

const devEntry = "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/dev]\n"

// wsEnv is a workspace in a temporary folder, a store and a configuration
// folder of the user.
type wsEnv struct {
	t     *testing.T
	dir   string
	store *store.Store
	cfg   *userconfig.Folder
	ws    *apply.Workspace
	// current is what the workspace installed, for the Executor.
	current atomic.Pointer[apply.Installed]
}

func newWorkspace(t *testing.T, files map[string]string) *wsEnv {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := userconfig.Open(filepath.Join(t.TempDir(), "up1x"))
	if err != nil {
		t.Fatal(err)
	}
	s := kerneltest.Store(t, store.Options{})
	e := &wsEnv{t: t, dir: dir, store: s, cfg: cfg, ws: &apply.Workspace{Store: s, Config: cfg, Dir: dir, Now: func() time.Time { return now }}}
	for name, content := range files {
		e.write(name, content)
	}
	return e
}

// config makes config.yaml of the user hold text.
func (e *wsEnv) config(text string) {
	e.t.Helper()
	if err := os.MkdirAll(e.cfg.Path(), 0o700); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.cfg.Path(), "config.yaml"), []byte(text), 0o600); err != nil {
		e.t.Fatal(err)
	}
}

func (e *wsEnv) write(name, content string) {
	e.t.Helper()
	p := filepath.Join(e.dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		e.t.Fatal(err)
	}
	mode := os.FileMode(0o600)
	if strings.Contains(name, "/bin/") {
		mode = 0o700
	}
	if err := os.WriteFile(p, []byte(content), mode); err != nil {
		e.t.Fatal(err)
	}
}

func (e *wsEnv) try(req apply.WorkspaceRequest) (*apply.WorkspaceResult, error) {
	if req.Surface == "" {
		req.Surface = principal.CLI
	}
	if req.Principal == (principal.Principal{}) {
		req.Principal = owner
	}
	req.Owner = owner
	return e.ws.Apply(e.t.Context(), req)
}

func (e *wsEnv) apply(req apply.WorkspaceRequest) *apply.WorkspaceResult {
	e.t.Helper()
	res, err := e.try(req)
	if err != nil {
		e.t.Fatalf("Apply: %v", err)
	}
	if res.NeedsConfirmation != nil {
		e.t.Fatalf("Apply needs a confirmation of %+v", res.NeedsConfirmation.Packages)
	}
	return res
}

func (e *wsEnv) trust() *apply.TrustResult {
	e.t.Helper()
	res, err := e.ws.Trust(e.t.Context(), apply.TrustRequest{Principal: owner})
	if err != nil {
		e.t.Fatalf("Trust: %v", err)
	}
	return res
}

// keys returns the keys of every object in the store, as kind/name.
func (e *wsEnv) keys() []string {
	e.t.Helper()
	page, err := e.store.List(e.t.Context(), store.ListOptions{})
	if err != nil {
		e.t.Fatal(err)
	}
	var out []string
	for _, rec := range page.Items {
		if rec.Object.Kind == kinds.Run {
			continue
		}
		out = append(out, rec.Object.Kind+"/"+rec.Object.Metadata.Name)
	}
	slices.Sort(out)
	return out
}

func (e *wsEnv) record(apiVersion, kind, name string) (store.Record, error) {
	return e.store.Get(e.t.Context(), object.Key{APIVersion: apiVersion, Kind: kind, Namespace: object.DefaultNamespace, Name: name})
}

func (e *wsEnv) lockFile() string {
	e.t.Helper()
	data, err := os.ReadFile(filepath.Join(e.dir, lock.File))
	if err != nil {
		e.t.Fatal(err)
	}
	return string(data)
}

func TestApplyWorkspaceRefusesAnUntrustedWorkspace(t *testing.T) {
	e := newWorkspace(t, wsFiles(devEntry))
	_, err := e.try(apply.WorkspaceRequest{})
	ae := refused(t, err, apply.ReasonWorkspaceNotTrusted)
	if !strings.Contains(ae.Message, "up1x trust") {
		t.Errorf("message = %q, want one that names up1x trust", ae.Message)
	}
	if keys := e.keys(); len(keys) != 0 {
		t.Errorf("the store holds %v, want nothing before trust", keys)
	}
	if _, err := os.Stat(filepath.Join(e.dir, lock.File)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("%s exists before trust: %v", lock.File, err)
	}
}

func TestTrustWritesTheLockAndAnApplyInstallsTheWorkspace(t *testing.T) {
	e := newWorkspace(t, wsFiles(devEntry))
	tr := e.trust()
	if len(tr.Table.Packages) != 1 || tr.Table.Packages[0].Name != "dev" || tr.Table.Packages[0].Change != apply.InstallAdded {
		t.Fatalf("table = %+v, want the dev Package, added", tr.Table.Packages)
	}
	p := tr.Table.Packages[0]
	if len(p.Kinds) != 2 || p.Kinds[1].Kind != "dev.example.com/Host" || len(p.Objects) != 1 || p.Objects[0].Name != "local" || !p.Objects[0].Converge {
		t.Errorf("table of dev = %+v, want its kinds and the built-in Host local, which converges", p)
	}
	if !strings.Contains(e.lockFile(), "name: dev") {
		t.Errorf("%s = %q, want the dev Package", lock.File, e.lockFile())
	}

	res := e.apply(apply.WorkspaceRequest{})
	if res.ApplyID == "" || res.Installed == nil {
		t.Errorf("result = %+v, want an apply id and what it installed", res)
	}
	want := []string{"Definition/commands.dev.example.com", "Definition/hosts.dev.example.com", "Host/local", "Package/dev", "Plugin/dev", "Project/shop"}
	if keys := e.keys(); !slices.Equal(keys, want) {
		t.Errorf("store = %v, want %v", keys, want)
	}
	def, err := e.record(kinds.APIVersion, kinds.Definition, "hosts.dev.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if def.Object.Status["origin"] != "Package" || len(def.Object.Metadata.OwnerReferences) != 1 {
		t.Errorf("Definition = %+v, want origin Package and the Package as its owner", def.Object)
	}
	host, err := e.record(hostAPI, "Host", "local")
	if err != nil {
		t.Fatal(err)
	}
	if host.Owners.Object != "package/dev" {
		t.Errorf("Host local declared by %q, want package/dev", host.Owners.Object)
	}
	revs, err := e.store.Revisions(t.Context(), host.Object.Key())
	if err != nil || len(revs) == 0 || revs[0].Author.Principal != owner.String() {
		t.Errorf("revisions of Host local = %+v, %v, want one by the owner", revs, err)
	}

	// The next apply needs no trust again.
	e.apply(apply.WorkspaceRequest{})
}

func TestApplyWorkspaceConfirmsANewPackage(t *testing.T) {
	e := newWorkspace(t, wsFiles(devEntry))
	e.trust()
	e.apply(apply.WorkspaceRequest{})
	lockBefore := e.lockFile()
	e.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/dev, ./pkgs/tool]\n")

	res, err := e.try(apply.WorkspaceRequest{})
	if err != nil {
		t.Fatal(err)
	}
	table := res.NeedsConfirmation
	if table == nil || table.Digest == "" {
		t.Fatalf("result = %+v, want a confirmation", res)
	}
	changes := map[string]string{}
	for _, p := range table.Packages {
		changes[p.Name] = p.Change
	}
	if changes["dev"] != apply.InstallUnchanged || changes["tool"] != apply.InstallAdded {
		t.Errorf("table changes = %v, want dev unchanged and tool added", changes)
	}
	if _, err := e.record(kinds.APIVersion, kinds.Package, "tool"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Package tool is stored before the confirmation: %v", err)
	}
	if e.lockFile() != lockBefore {
		t.Error("the lock is written before the confirmation")
	}

	// An agent cannot confirm, even with the right digest.
	_, err = e.try(apply.WorkspaceRequest{Principal: agent, Confirm: table.Digest})
	refused(t, err, apply.ReasonAgentCannotTrust)
	// A confirmation of another table asks again.
	if res, err := e.try(apply.WorkspaceRequest{Confirm: "sha256:other"}); err != nil || res.NeedsConfirmation == nil {
		t.Errorf("Apply with a stale confirmation = %+v, %v, want a confirmation again", res, err)
	}

	e.apply(apply.WorkspaceRequest{Confirm: table.Digest})
	if _, err := e.record(kinds.APIVersion, kinds.Package, "tool"); err != nil {
		t.Errorf("Package tool after the confirmation: %v", err)
	}
	if !strings.Contains(e.lockFile(), "name: tool") {
		t.Errorf("%s = %q, want the tool Package", lock.File, e.lockFile())
	}
	// The trust record follows the lock that up1x wrote.
	e.apply(apply.WorkspaceRequest{})
}

func TestAnAgentCannotTrustAWorkspace(t *testing.T) {
	e := newWorkspace(t, wsFiles(devEntry))
	_, err := e.ws.Trust(t.Context(), apply.TrustRequest{Principal: agent})
	refused(t, err, apply.ReasonAgentCannotTrust)
	if _, ok, err := e.cfg.Lookup(e.dir); err != nil || ok {
		t.Errorf("trust record after an agent = %v, %v, want none", ok, err)
	}
}

func TestAPersonAloneChangesWhetherAgentsAreTrusted(t *testing.T) {
	e := newWorkspace(t, wsFiles(devEntry))
	// trusts returns what trust.yaml says, and checks that the Workspace says so too.
	trusts := func(when string, want bool) {
		t.Helper()
		if rec, _, err := e.cfg.Lookup(e.dir); err != nil || rec.Agents != want || e.ws.TrustsAgents() != want {
			t.Errorf("%s: the record %+v (%v) and TrustsAgents %t, want %t", when, rec, err, e.ws.TrustsAgents(), want)
		}
	}
	trust := func(by principal.Principal, surface principal.Surface, agents bool) (*apply.TrustResult, error) {
		return e.ws.Trust(t.Context(), apply.TrustRequest{Principal: by, Surface: surface, Agents: &agents})
	}
	trusts("before any trust", false)
	e.trust()
	trusts("trusted without a word of it", false)
	for _, surface := range []principal.Surface{principal.CLI, principal.MCP} {
		_, err := trust(agent, surface, true)
		refused(t, err, apply.ReasonAgentCannotTrust)
		trusts("an agent turned it on through "+string(surface), false)
	}

	if res, err := trust(owner, principal.CLI, true); err != nil || !res.Agents {
		t.Fatalf("Trust with agents = %+v, %v", res, err)
	}
	trusts("a person turned it on", true)
	// It stays as up1x writes the lock, and when the workspace is trusted again.
	e.apply(apply.WorkspaceRequest{})
	e.apply(apply.WorkspaceRequest{Principal: agent})
	trusts("applied", true)
	e.write("pkgs/dev/defs/host.yaml", strings.Replace(files["pkgs/dev/defs/host.yaml"], "workdir: { type: string }", "workdir: { type: string }\n            port: { type: integer }", 1))
	before := e.lockFile()
	res, err := e.try(apply.WorkspaceRequest{})
	if err != nil || res.NeedsConfirmation == nil {
		t.Fatalf("Apply of a changed Package = %+v, %v; want a confirmation", res, err)
	}
	if e.apply(apply.WorkspaceRequest{Confirm: res.NeedsConfirmation.Digest}); e.lockFile() == before {
		t.Fatal("the apply wrote no lock")
	}
	trusts("an apply wrote the lock", true)
	e.write(lock.File, strings.Replace(e.lockFile(), "version: 1.0.0", "version: 1.0.1", 1))
	if res := e.trust(); !res.Agents {
		t.Errorf("Trust without a word of it = %+v, want it to say that agents are trusted still", res)
	}
	trusts("trusted again", true)
	_, err = trust(agent, principal.CLI, false)
	refused(t, err, apply.ReasonAgentCannotTrust)
	trusts("an agent turned it off", true)

	if res, err := trust(owner, principal.CLI, false); err != nil || res.Agents {
		t.Errorf("Trust without agents = %+v, %v", res, err)
	}
	trusts("a person turned it off", false)
	// Each change is in the audit log, once.
	if _, err := trust(owner, principal.CLI, false); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	if err := e.store.ExportAudit(t.Context(), &log, store.AuditFilter{}); err != nil {
		t.Fatal(err)
	}
	var got []string
	for line := range strings.Lines(log.String()) {
		if strings.Contains(line, `"trust":`) {
			got = append(got, line)
		}
	}
	if len(got) != 2 || !strings.Contains(got[0], `"principal":"user:upik"`) || !strings.Contains(got[0], `"surface":"cli"`) || !strings.Contains(got[0], `"trust":{"agents":true}`) || !strings.Contains(got[1], `"trust":{"agents":false}`) {
		t.Errorf("the audit log says %q, want one entry that turned it on and one that turned it off", got)
	}
}

func TestATrustThatCannotReadTheRecordDoesNotTurnTheTrustOfAgentsOff(t *testing.T) {
	e := newWorkspace(t, wsFiles(devEntry))
	if _, err := e.ws.Trust(t.Context(), apply.TrustRequest{Principal: owner, Surface: principal.CLI, Agents: new(true)}); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(e.cfg.Path(), "trust.yaml")
	record, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	write := func(data []byte) {
		if err := os.WriteFile(file, data, 0o600); err != nil {
			t.Error(err)
		}
	}
	// It can be read again by the time that the new record is written, which asks for the time.
	write([]byte("{"))
	e.ws.Now = func() time.Time {
		write(record)
		return now
	}
	if res, err := e.ws.Trust(t.Context(), apply.TrustRequest{Principal: owner, Surface: principal.CLI}); err == nil {
		t.Errorf("Trust = %+v, want the error of the record that it could not read", res)
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != "{" {
		t.Errorf("trust.yaml is %s (%v), want nothing written", data, err)
	}
}

func TestTheTrustOfAgentsCountsForNothingWithTheProfileServe(t *testing.T) {
	e := newWorkspace(t, wsFiles(strings.Replace(devEntry, "name: shop }", "name: shop, profile: serve }", 1)))
	res, err := e.ws.Trust(t.Context(), apply.TrustRequest{Principal: owner, Surface: principal.CLI, Agents: new(true)})
	if err != nil || !slices.ContainsFunc(res.Warnings, func(w string) bool { return strings.Contains(w, "profile serve") }) {
		t.Errorf("Trust with agents = %+v, %v; want a warning that it counts for nothing", res, err)
	}
}

func TestALockChangedOutsideUp1xNeedsTrustAgain(t *testing.T) {
	e := newWorkspace(t, wsFiles(devEntry))
	e.trust()
	e.apply(apply.WorkspaceRequest{})
	e.write(lock.File, strings.Replace(e.lockFile(), "version: 1.0.0", "version: 1.0.1", 1))
	_, err := e.try(apply.WorkspaceRequest{})
	ae := refused(t, err, apply.ReasonWorkspaceNotTrusted)
	if !strings.Contains(ae.Message, "changed outside up1x") {
		t.Errorf("message = %q, want one that says the lock changed", ae.Message)
	}
	e.trust()
	e.apply(apply.WorkspaceRequest{})
}

func TestALockedApplyRefusesALockThatWouldChange(t *testing.T) {
	e := newWorkspace(t, wsFiles(devEntry))
	e.trust()
	e.apply(apply.WorkspaceRequest{})
	before := e.keys()
	e.write("pkgs/dev/defs/host.yaml", strings.Replace(files["pkgs/dev/defs/host.yaml"], "workdir: { type: string }", "workdir: { type: string }\n            port: { type: integer }", 1))

	_, err := e.try(apply.WorkspaceRequest{Locked: true})
	ae := refused(t, err, apply.ReasonLockOutdated)
	d, ok := ae.Details.(apply.LockDetails)
	if !ok || len(d.Changes) == 0 {
		t.Errorf("details = %#v, want the changes of the lock", ae.Details)
	}
	if keys := e.keys(); !slices.Equal(keys, before) {
		t.Errorf("store = %v, want it unchanged: %v", keys, before)
	}
	rec, err := e.record(kinds.APIVersion, kinds.Definition, "hosts.dev.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stringOf(t, rec.Object.Spec), "port") {
		t.Error("the Definition changed in a locked apply that was refused")
	}
}

const prodLayer = "apiVersion: up1x.dev/v1alpha1\nkind: Overlay\nmetadata: { name: prod-env }\nspec:\n  target: { kind: Host, name: web }\n  patch: { metadata: { labels: { env: prod } } }\n"

const layeredEntry = devEntry + "---\napiVersion: dev.example.com/v1\nkind: Host\nmetadata: { name: web }\nspec: { image: web }\n" +
	"---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: prod-approval }\nspec:\n  match: { kinds: [dev.example.com/Host], actions: [remove], labels: { env: prod } }\n  decision: deny\n"

func TestANewStoreNeedsTheLayerNamed(t *testing.T) {
	f := wsFiles(layeredEntry)
	f["up1x.prod.yaml"] = prodLayer
	e := newWorkspace(t, f)
	e.trust()
	_, err := e.try(apply.WorkspaceRequest{})
	ae := refused(t, err, apply.ReasonLayerRequired)
	if d, ok := ae.Details.(apply.LayerDetails); !ok || !slices.Equal(d.Layers, []string{"prod"}) {
		t.Errorf("details = %#v, want the layer prod", ae.Details)
	}
	if keys := e.keys(); len(keys) != 0 {
		t.Errorf("store = %v, want nothing", keys)
	}
	_, err = e.try(apply.WorkspaceRequest{Layer: &apply.Layer{Name: "staging"}})
	refused(t, err, apply.ReasonLayerNotFound)
	if res := e.apply(apply.WorkspaceRequest{Layer: &apply.Layer{None: true}}); res.Layer.To != "" {
		t.Errorf("layer = %+v, want none", res.Layer)
	}
	// Once the store records no layer, an apply goes on without one.
	e.apply(apply.WorkspaceRequest{})
}

func TestAnApplyKeepsTheStoredLayer(t *testing.T) {
	f := wsFiles(layeredEntry)
	f["up1x.prod.yaml"] = prodLayer
	e := newWorkspace(t, f)
	e.trust()
	e.apply(apply.WorkspaceRequest{Layer: &apply.Layer{Name: "prod"}})

	res := e.apply(apply.WorkspaceRequest{})
	if res.Layer != (apply.LayerChange{From: "prod", To: "prod"}) {
		t.Errorf("layer = %+v, want prod kept", res.Layer)
	}
	web, err := e.record(hostAPI, "Host", "web")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stringOf(t, web.Rendered["labels"]), "prod") {
		t.Errorf("rendered labels of web = %v, want env: prod from the layer", web.Rendered["labels"])
	}

	res = e.apply(apply.WorkspaceRequest{Layer: &apply.Layer{None: true}})
	if res.Layer != (apply.LayerChange{From: "prod"}) {
		t.Errorf("layer = %+v, want prod dropped", res.Layer)
	}
	var ch *apply.Change
	for i := range res.Changes {
		if res.Changes[i].Target.Kind == "Host" && res.Changes[i].Target.Name == "web" {
			ch = &res.Changes[i]
		}
	}
	if ch == nil || !slices.Equal(ch.DroppedLabels, []string{"env"}) || !slices.Equal(ch.UnmatchedPolicies, []string{"prod-approval"}) {
		t.Errorf("change of web = %+v, want the label env dropped and the Policy prod-approval unmatched", ch)
	}
	if _, err := e.record(kinds.APIVersion, kinds.Overlay, "prod-env"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("the Overlay of the dropped layer is still stored: %v", err)
	}
}

func TestChangingTheProfileToServePrunesTheLocalBuiltIns(t *testing.T) {
	e := newWorkspace(t, wsFiles(devEntry))
	e.trust()
	e.apply(apply.WorkspaceRequest{})
	e.write("up1x.yaml", "up1x: 1\nproject: { name: shop, profile: serve }\npackages: [./pkgs/dev]\n")
	e.trust()
	res := e.apply(apply.WorkspaceRequest{})
	want := []apply.Prune{{Target: hostRef("local"), Reason: apply.PruneNotBuiltIn}}
	if !slices.EqualFunc(res.Prune, want, samePrune) {
		t.Errorf("prune = %+v, want %+v", res.Prune, want)
	}
}

func TestAServerHasTheProfileServeWhateverItsFilesSay(t *testing.T) {
	// The Policy counts on finance, and the Role is in force, only on a server.
	entry := "up1x: 1\nproject: { name: shop, profile: local }\ngroups: { finance: [user:siti] }\npackages: [./pkgs/dev]\npolicies: [{ name: pay, kind: Host, approve: finance }]\n" +
		"---\napiVersion: up1x.dev/v1alpha1\nkind: RoleBinding\nmetadata: { name: owners }\nspec: { role: owner, subjects: [\"" + owner.String() + "\"] }\n"
	e := newWorkspace(t, wsFiles(entry))
	e.trust()
	profiles := func(in *apply.Installed) string {
		return in.Project.Profile + " " + string(in.Policies.Project.Profile)
	}
	if got := profiles(e.apply(apply.WorkspaceRequest{SaveOnly: true}).Installed); got != "local local" {
		t.Errorf("a local kernel has the profiles %s, want local", got)
	}
	if got := brief(e.check(nil)); !slices.ContainsFunc(got, func(f string) bool { return strings.Contains(f, check.ApprovalMerged) }) {
		t.Errorf("a local check = %q, want %s", got, check.ApprovalMerged)
	}

	e.ws.Serve = true
	e.trust()
	// The lock is the same, so files that a local kernel locked apply as they are.
	if got := profiles(e.apply(apply.WorkspaceRequest{SaveOnly: true, Locked: true}).Installed); got != "serve serve" {
		t.Errorf("a server has the profiles %s, want serve", got)
	}
	rec, err := e.record(kinds.APIVersion, kinds.Project, "shop")
	if err != nil || rec.Object.Spec["profile"] != "serve" {
		t.Errorf("the Project is %+v (%v), want the profile serve", rec.Object.Spec, err)
	}
	if got := brief(e.check(nil)); slices.ContainsFunc(got, func(f string) bool {
		return strings.Contains(f, check.ApprovalMerged) || strings.Contains(f, check.RoleNotInForce)
	}) {
		t.Errorf("a check on a server = %q, want neither %s nor %s", got, check.ApprovalMerged, check.RoleNotInForce)
	}
}

func TestAnotherProfileIsConfirmedOnlyForOtherBuiltInObjects(t *testing.T) {
	owners := "---\napiVersion: up1x.dev/v1alpha1\nkind: RoleBinding\nmetadata: { name: owners }\nspec: { role: owner, subjects: [\"" + owner.String() + "\"] }\n"
	entry := func(profile string) string {
		return "up1x: 1\nproject: { name: shop" + profile + " }\npackages: [./pkgs/dev]\n" + owners
	}
	serve := map[string]func(e *wsEnv){
		"a server":              func(e *wsEnv) { e.ws.Serve = true },
		"spec.profile of files": func(e *wsEnv) { e.write("up1x.yaml", entry(", profile: serve")) },
	}
	for how, change := range serve {
		for profiles, asks := range map[string]bool{"profiles: [serve]": true, "profiles: [local]": true, "profiles: [local, serve]": false} {
			t.Run(how+" and an object with "+profiles, func(t *testing.T) {
				files := wsFiles(entry(""))
				files["pkgs/dev/up1x-package.yaml"] = strings.Replace(files["pkgs/dev/up1x-package.yaml"], "profiles: [local]", profiles, 1)
				e := newWorkspace(t, files)
				e.trust()
				e.apply(apply.WorkspaceRequest{})
				change(e)
				res, err := e.try(apply.WorkspaceRequest{})
				if err != nil {
					t.Fatal(err)
				}
				if (res.NeedsConfirmation != nil) != asks || (asks && (len(res.Runs) != 0 || res.Installed != nil)) {
					t.Fatalf("confirmation = %+v with the Runs %v, want one: %t, and nothing made before", res.NeedsConfirmation, res.Runs, asks)
				}
				if !asks {
					return
				}
				// The table shows what the profile brings.
				if shown := len(res.NeedsConfirmation.Packages[0].Objects) == 1; shown != (profiles == "profiles: [serve]") {
					t.Errorf("table = %+v", res.NeedsConfirmation.Packages[0].Objects)
				}
				if _, err := e.try(apply.WorkspaceRequest{Principal: owner.AsAgent()}); reasonOf(err) != apply.ReasonAgentCannotTrust {
					t.Errorf("an apply by an agent = %v, want %s", err, apply.ReasonAgentCannotTrust)
				}
				e.apply(apply.WorkspaceRequest{Confirm: res.NeedsConfirmation.Digest})
				e.apply(apply.WorkspaceRequest{})
			})
		}
	}
}

func TestATrustOfBeforeTheProfileWasKeptIsThatOfALocalKernel(t *testing.T) {
	e := newWorkspace(t, wsFiles(devEntry))
	e.trust()
	rec, _, err := e.cfg.Lookup(e.dir)
	if err != nil || rec.Profile != "local" {
		t.Fatalf("record = %+v (%v), want the profile local", rec, err)
	}
	rec.Profile = ""
	if err := e.cfg.Record(rec, now); err != nil {
		t.Fatal(err)
	}
	e.apply(apply.WorkspaceRequest{})
	e.write("up1x.yaml", strings.Replace(devEntry, "name: shop", "name: shop, profile: serve", 1))
	res, err := e.try(apply.WorkspaceRequest{})
	if err != nil || res.NeedsConfirmation == nil {
		t.Errorf("apply with the profile serve = %+v (%v), want a confirmation", res, err)
	}
}

func TestAKernelOfTheOtherProfileInstallsTheStoreAnew(t *testing.T) {
	entry := devEntry + "---\napiVersion: up1x.dev/v1alpha1\nkind: RoleBinding\nmetadata: { name: owners }\nspec: { role: owner, subjects: [\"" + owner.String() + "\"] }\n"
	e := newWorkspace(t, wsFiles(entry))
	// From a local kernel to a server, and back.
	for _, profile := range []string{"local", "serve", "local"} {
		e.ws.Serve = profile == "serve"
		e.trust()
		if in, err := e.ws.Installed(t.Context()); err == nil {
			t.Errorf("a kernel with the profile %s starts with what the other installed: %+v", profile, in.Project)
		} else if _, ok := errors.AsType[*apply.NotInstalledError](err); !ok {
			t.Fatal(err)
		}
		in := e.apply(apply.WorkspaceRequest{SaveOnly: true}).Installed
		if _, err := e.record(hostAPI, "Host", "web"); err != nil {
			// The files do not declare it, so an apply renders it again only
			// when what is installed changed.
			a := &apply.Applier{Store: e.store, Catalog: in.Catalog, Project: in.Project, Policies: in.Policies, Now: e.ws.Now}
			web := kerneltest.Object(t, in.Catalog, "Host", "web", `{"image": "for-${project.profile}"}`)
			web.Metadata.UID = ""
			if _, err := a.Apply(t.Context(), apply.Request{FieldManager: "cli", Principal: owner, Surface: principal.CLI, SaveOnly: true, Objects: []object.Object{web}}); err != nil {
				t.Fatal(err)
			}
		}
		rec, err := e.record(hostAPI, "Host", "web")
		if err != nil || rec.Effective["image"] != "for-"+profile {
			t.Errorf("with the profile %s the Host is %+v (%v), want it rendered anew", profile, rec.Effective, err)
		}
		in, err = e.ws.Installed(t.Context())
		if err != nil {
			t.Fatalf("a kernel with the profile %s that starts again: %v", profile, err)
		}
		if in.Project.Profile != profile || string(in.Policies.Project.Profile) != profile {
			t.Errorf("it renders with %s and judges with %s, want %s", in.Project.Profile, in.Policies.Project.Profile, profile)
		}
	}
}

func TestMorePermissionsOfAPluginAreConfirmedAgain(t *testing.T) {
	const manifest = "pkgs/dev/up1x-package.yaml"
	for _, profile := range []string{"local", "serve"} {
		t.Run(profile, func(t *testing.T) {
			e := newWorkspace(t, wsFiles("up1x: 1\nproject: { name: shop, profile: "+profile+" }\npackages: [./pkgs/dev]\n"))
			e.trust()
			e.apply(apply.WorkspaceRequest{SaveOnly: true})
			more := strings.Replace(wsFiles(devEntry)[manifest], "actions: true }", "actions: true }, permissions: [host-env]", 1)
			e.write(manifest, more)
			res, err := e.try(apply.WorkspaceRequest{SaveOnly: true})
			if err != nil || res.NeedsConfirmation == nil {
				t.Fatalf("Apply = %+v, %v, want a confirmation", res, err)
			}
			table := res.NeedsConfirmation
			if p := table.Packages[0]; !slices.Equal(p.Permissions, []string{"host-env"}) || p.Was == nil || len(p.Was.Permissions) != 0 {
				t.Errorf("table = %+v, want host-env added", p)
			}
			_, err = e.try(apply.WorkspaceRequest{Principal: agent, SaveOnly: true, Confirm: table.Digest})
			refused(t, err, apply.ReasonAgentCannotTrust)
			e.apply(apply.WorkspaceRequest{SaveOnly: true, Confirm: table.Digest})
			rec, err := e.record(kinds.APIVersion, kinds.Plugin, "dev")
			if err != nil || !strings.Contains(fmt.Sprint(rec.Object.Spec["permissions"]), "host-env") {
				t.Errorf("the Plugin is %+v (%v), want host-env", rec.Object.Spec, err)
			}
		})
	}
}

func TestAnObjectNoLongerDeclaredIsPruned(t *testing.T) {
	e := newWorkspace(t, wsFiles(layeredEntry))
	e.trust()
	e.apply(apply.WorkspaceRequest{})
	e.write("up1x.yaml", devEntry)
	res := e.apply(apply.WorkspaceRequest{})
	want := []apply.Prune{{Target: hostRef("web"), Reason: apply.PruneNotDeclared}}
	if !slices.EqualFunc(res.Prune, want, samePrune) {
		t.Errorf("prune = %+v, want %+v", res.Prune, want)
	}
	if _, err := e.record(kinds.APIVersion, kinds.Policy, "prod-approval"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("the Policy no longer declared is still stored: %v", err)
	}
}

func TestApplyWorkspaceRefusesToRemoveAPackageInUse(t *testing.T) {
	e := newWorkspace(t, wsFiles(devEntry))
	e.trust()
	e.apply(apply.WorkspaceRequest{})
	e.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\n")
	_, err := e.try(apply.WorkspaceRequest{})
	ae := refused(t, err, apply.ReasonPackageInUse)
	if d, ok := ae.Details.(apply.InUseDetails); !ok || d.Package != "dev" || len(d.Objects) != 1 || d.Objects[0].Name != "local" {
		t.Errorf("details = %#v, want Host local of the dev Package", ae.Details)
	}
}

func TestRemovingAPackageDeletesItsBuiltInsThroughRunsFirst(t *testing.T) {
	e := newWorkspace(t, wsFiles(devEntry))
	e.trust()
	installed := e.apply(apply.WorkspaceRequest{}).Installed
	e.ws.Current = installed
	e.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\n")
	_, err := e.try(apply.WorkspaceRequest{})
	ae := refused(t, err, apply.ReasonPackageInUse)
	d, ok := ae.Details.(apply.InUseDetails)
	if !ok || len(d.Runs) != 1 {
		t.Fatalf("details = %#v, want the Run that deletes Host local", ae.Details)
	}
	host, err := e.record(hostAPI, "Host", "local")
	if err != nil {
		t.Fatal(err)
	}
	if host.Object.Status["deletionRequested"] != d.Runs[0] {
		t.Errorf("status of Host local = %v, want deletionRequested %s", host.Object.Status, d.Runs[0])
	}
	// Applying again while the Run waits makes no second Run.
	_, err = e.try(apply.WorkspaceRequest{})
	if again, _ := refused(t, err, apply.ReasonPackageInUse).Details.(apply.InUseDetails); len(again.Runs) != 1 || again.Runs[0] != d.Runs[0] {
		t.Errorf("runs on the second apply = %v, want %v", again.Runs, d.Runs)
	}
}

func TestConcurrentAppliesRunOneAfterTheOther(t *testing.T) {
	e := newWorkspace(t, wsFiles(devEntry))
	e.trust()
	e.apply(apply.WorkspaceRequest{})

	// Another apply holds the workspace.
	err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Acquire(t.Context(), "workspace-apply", "other", time.Minute)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := e.ws.Apply(context.WithoutCancel(t.Context()), apply.WorkspaceRequest{Principal: owner, Owner: owner, Surface: principal.CLI})
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("Apply ended while another held the workspace: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	// The files change before the other apply ends; the waiting one reads
	// them as they are then.
	e.write("up1x.yaml", devEntry+"---\napiVersion: dev.example.com/v1\nkind: Host\nmetadata: { name: late }\nspec: { image: late }\n")
	err = e.store.Tx(t.Context(), func(tx *store.Tx) error { return tx.Release(t.Context(), "workspace-apply", "other") })
	if err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if _, err := e.record(hostAPI, "Host", "late"); err != nil {
		t.Errorf("Host late, written while the apply waited: %v", err)
	}
}

func TestADryRunStoresNothing(t *testing.T) {
	e := newWorkspace(t, wsFiles(layeredEntry))
	e.trust()
	res, err := e.try(apply.WorkspaceRequest{DryRun: true})
	if err != nil || res.NeedsConfirmation != nil || len(res.Changes) == 0 {
		t.Fatalf("dry run = %+v, %v, want the changes", res, err)
	}
	if keys := e.keys(); len(keys) != 0 {
		t.Errorf("store after a dry run = %v, want nothing", keys)
	}
}

func hostRef(name string) render.ObjectRef {
	return render.ObjectRef{APIVersion: hostAPI, Kind: "Host", Name: name}
}

// samePrune compares the target and the reason of two prunes.
func samePrune(a, b apply.Prune) bool {
	return a.Target == b.Target && a.Reason == b.Reason
}

// stringOf returns v as JSON.
func stringOf(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestAnApplyWithoutChangesChangesNothing(t *testing.T) {
	e := newWorkspace(t, wsFiles(layeredEntry))
	e.trust()
	e.apply(apply.WorkspaceRequest{})
	res := e.apply(apply.WorkspaceRequest{})
	for _, ch := range res.Changes {
		if ch.Op != apply.OpNone {
			t.Errorf("change %+v, want none", ch)
		}
	}
	if len(res.Prune) != 0 || len(res.LockChanges) != 0 {
		t.Errorf("result = %+v, want no prune and no lock change", res)
	}
}

func TestTheInstallTableAndTheDiffMatchTheirSchemas(t *testing.T) {
	files := wsFiles(layeredEntry)
	files["up1x.prod.yaml"] = prodLayer
	files["pkgs/dev/up1x-package.yaml"] += "tools: [missing-tool, { name: go, version: \">=1.27\", versionArgs: [version] }]\n"
	e := newWorkspace(t, files)
	path := t.TempDir()
	e.ws.Tools = tools.New(tools.Options{Path: path, Home: path})
	tr := e.trust()
	if p := tr.Table.Packages[0]; len(p.Tools) != 2 || len(p.ToolProblems) != 2 {
		t.Fatalf("row = %+v, want two tools, both missing", p)
	}
	matchesSchema(t, spec.InstallSchema(), tr.Table)
	res := e.apply(apply.WorkspaceRequest{Layer: &apply.Layer{Name: "prod"}})
	matchesSchema(t, spec.DiffSchema(), apply.Result{Changes: res.Changes})
	res = e.apply(apply.WorkspaceRequest{Layer: &apply.Layer{None: true}})
	matchesSchema(t, spec.DiffSchema(), apply.Result{Changes: res.Changes})
}

func TestAChangedPolicyRewritesTheLockWithoutConfirmation(t *testing.T) {
	e := newWorkspace(t, wsFiles(layeredEntry))
	e.trust()
	e.apply(apply.WorkspaceRequest{})
	before := e.lockFile()
	e.write("up1x.yaml", strings.Replace(layeredEntry, "decision: deny", "decision: deny\n  message: no removal in prod", 1))
	res := e.apply(apply.WorkspaceRequest{})
	if res.NeedsConfirmation != nil || len(res.LockChanges) != 1 {
		t.Fatalf("result = %+v, want one lock change and no confirmation", res)
	}
	if e.lockFile() == before {
		t.Error("the lock is unchanged after the Policy changed")
	}
	e.apply(apply.WorkspaceRequest{})
}

// endPrune ends the delete Run that the prune of the Host named name made
// with events, and writes its outcome into the Host as the Executor does.
func (e *wsEnv) endPrune(name string, events ...run.Event) {
	e.t.Helper()
	ctx := e.t.Context()
	installed := e.ws.Current
	err := e.ws.Store.Tx(ctx, func(tx *store.Tx) error {
		host, err := tx.Get(ctx, hostRef(name).Key())
		if err != nil {
			return err
		}
		c, err := run.Get(ctx, tx, host.Object.Status["deletionRequested"].(string))
		if err != nil {
			return err
		}
		for _, ev := range events {
			if err := c.Advance(ev, "", "on purpose", time.Now()); err != nil {
				return err
			}
		}
		if err := c.Save(ctx, tx); err != nil {
			return err
		}
		if c, err = run.Get(ctx, tx, c.Record.Object.Metadata.Name); err != nil {
			return err
		}
		s := &apply.Settler{Catalog: installed.Catalog, Project: installed.Project, Policies: installed.Policies}
		_, err = s.Settle(ctx, tx, c)
		return err
	})
	if err != nil {
		e.t.Fatal(err)
	}
}

func TestNoPrunePutsThePruneOff(t *testing.T) {
	e := newWorkspace(t, wsFiles(layeredEntry))
	e.trust()
	e.apply(apply.WorkspaceRequest{})
	e.write("up1x.yaml", devEntry)
	for _, req := range []apply.WorkspaceRequest{{NoPrune: true}, {SaveOnly: true}} {
		res := e.apply(req)
		if res.PrunePostponed != 1 || len(res.Runs) != 0 {
			t.Errorf("%+v: postponed %d, runs %v; want 1 and none", req, res.PrunePostponed, res.Runs)
		}
	}
	if res := e.apply(apply.WorkspaceRequest{}); len(res.Runs) != 1 {
		t.Errorf("runs of the next apply = %v, want the delete of Host web", res.Runs)
	}
}

func TestRejectedPruneWaitsForRetryPrune(t *testing.T) {
	e := newWorkspace(t, wsFiles(layeredEntry))
	e.trust()
	e.ws.Current = e.apply(apply.WorkspaceRequest{}).Installed
	e.write("up1x.yaml", devEntry)
	e.ws.Current = e.apply(apply.WorkspaceRequest{}).Installed
	e.endPrune("web", run.PolicyObligations, run.InputRejected)
	res := e.apply(apply.WorkspaceRequest{})
	want := []apply.HeldPrune{{Target: hostRef("web"), Condition: apply.ConditionPruneRejected}}
	if !slices.Equal(res.Held, want) || len(res.Runs) != 0 {
		t.Errorf("held %+v, runs %v; want %+v and no Run", res.Held, res.Runs, want)
	}
	if res := e.apply(apply.WorkspaceRequest{RetryPrune: true}); len(res.Held) != 0 || len(res.Runs) != 1 {
		t.Errorf("with RetryPrune: held %+v, runs %v; want the delete proposed again", res.Held, res.Runs)
	}
}

func TestDeniedPruneIsJudgedAgainOnEachApply(t *testing.T) {
	entry := devEntry + "---\napiVersion: dev.example.com/v1\nkind: Host\nmetadata: { name: web, labels: { env: prod } }\nspec: { image: web }\n"
	deny := "---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: keep-prod }\nspec:\n  match: { kinds: [dev.example.com/Host], actions: [remove], labels: { env: prod } }\n  decision: deny\n"
	e := newWorkspace(t, wsFiles(entry+deny))
	e.trust()
	e.ws.Current = e.apply(apply.WorkspaceRequest{}).Installed
	e.write("up1x.yaml", devEntry+deny)
	e.ws.Current = e.apply(apply.WorkspaceRequest{}).Installed
	e.endPrune("web", run.PolicyDenied)
	res := e.apply(apply.WorkspaceRequest{})
	want := []apply.HeldPrune{{Target: hostRef("web"), Condition: apply.ConditionPruneDenied, Policy: "keep-prod"}}
	if !slices.Equal(res.Held, want) || len(res.Runs) != 0 {
		t.Errorf("held %+v, runs %v; want %+v and no Run", res.Held, res.Runs, want)
	}
	// Once the Policy is gone, the prune is proposed again.
	e.write("up1x.yaml", devEntry)
	if res := e.apply(apply.WorkspaceRequest{}); len(res.Held) != 0 || len(res.Runs) != 1 {
		t.Errorf("without the Policy: held %+v, runs %v; want the delete proposed", res.Held, res.Runs)
	}
}

func TestADeniedPruneOfACompositionIsJudgedByItsStoredChildren(t *testing.T) {
	const deny = "---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: keep-farms }\nspec:\n  match: { kinds: [dev.example.com/Farm] }\n  decision: deny\n"
	files := testedFiles(devEntry + "---\napiVersion: dev.example.com/v1\nkind: Farm\nmetadata: { name: web }\nspec: {}\n")
	files["pkgs/dev/defs/host.yaml"] = strings.Replace(files["pkgs/dev/defs/host.yaml"], "image: { type: string }", "image: { type: string, maxLength: 5 }", 1)
	files["pkgs/dev/defs/farm.yaml"] = "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: farms.dev.example.com }\nspec:\n" +
		"  group: dev.example.com\n  names: { kind: Farm, plural: farms, singular: farm }\n  owner: { compose: true }\n" +
		"  versions: [{ name: v1, served: true, storage: true }]\n  compose:\n" +
		"    - { id: first, template: { apiVersion: dev.example.com/v1, kind: Host, spec: { test: { do: status, status: { outputs: { addr: a } } } } } }\n" +
		"    - { id: second, template: { apiVersion: dev.example.com/v1, kind: Host, spec: { image: \"${first.status.outputs.addr}\" } } }\n"
	e := newWorkspace(t, files)
	e.trust()
	res := e.applied(nil)
	x := e.execute(res.Runs)
	for _, name := range res.Runs {
		if c := x.settled(name); c.Status.Phase != kinds.PhaseSucceeded {
			t.Fatalf("run %s = %s %+v, want Succeeded", c.Spec.Target.Name, c.Status.Phase, c.Status.Error)
		}
	}
	e.write("up1x.yaml", devEntry+deny)
	res = e.applied(x)
	if c := x.settled(res.Runs[0]); c.Status.Phase != kinds.PhaseDenied {
		t.Fatalf("delete = %s %+v, want Denied", c.Status.Phase, c.Status.Error)
	}
	// The Farm no longer renders, but what there is to delete is as it was.
	in := e.current.Load()
	writeOutputs(t, e.store, &apply.Settler{Catalog: in.Catalog, Project: in.Project, Policies: in.Policies}, hostRef("web-first").Key(), map[string]any{"addr": "too long"})
	res = e.applied(x)
	if len(res.Held) != 1 || res.Held[0].Policy != "keep-farms" || len(res.Runs) != 0 {
		t.Errorf("held %+v, runs %v; want the prune held by keep-farms", res.Held, res.Runs)
	}
}

// testedFiles are wsFiles of entry with a field test on a Host, which the
// test plugin follows.
func testedFiles(entry string) map[string]string {
	f := wsFiles(entry)
	f["pkgs/dev/defs/host.yaml"] = strings.Replace(f["pkgs/dev/defs/host.yaml"], "            workdir: { type: string }\n",
		"            workdir: { type: string }\n            test: { type: object, additionalProperties: true }\n", 1)
	return f
}

// execute runs the Runs of the store with what the workspace installed,
// until the test ends, and hands it the Runs named runs.
func (e *wsEnv) execute(runs []string) *runner {
	e.t.Helper()
	x := startExecutor(e.t, e.store, e.current.Load, "dev", []string{"Host", "Command"}, []string{"deploy", "remove"})
	for _, n := range runs {
		x.Submit(n)
	}
	return &runner{t: e.t, store: e.store, executor: x}
}

// applied applies the workspace, records what it installed as current, and
// hands its Runs to x when there is one.
func (e *wsEnv) applied(x *runner) *apply.WorkspaceResult {
	e.t.Helper()
	res := e.apply(apply.WorkspaceRequest{})
	e.ws.Current = res.Installed
	e.current.Store(res.Installed)
	if x != nil {
		for _, n := range res.Runs {
			x.executor.Submit(n)
		}
	}
	return res
}

func (e *wsEnv) host(name string) (store.Record, bool) {
	e.t.Helper()
	rec, err := e.record(hostAPI, "Host", name)
	if errors.Is(err, store.ErrNotFound) {
		return store.Record{}, false
	}
	if err != nil {
		e.t.Fatal(err)
	}
	return rec, true
}

func TestPruneWaitingForApprovalTakenBackByDeclaringAgain(t *testing.T) {
	e := newWorkspace(t, wsFiles(layeredEntry))
	e.trust()
	first := e.applied(nil)
	x := e.execute(first.Runs)
	for _, n := range first.Runs {
		x.settled(n)
	}
	e.write("up1x.yaml", devEntry)
	res := e.applied(x)
	if len(res.Runs) != 1 {
		t.Fatalf("prune made Runs %v, want the delete of Host web", res.Runs)
	}
	prune := res.Runs[0]
	x.awaiting(prune)
	if web, _ := e.host("web"); web.Object.Status["deletionRequested"] != prune {
		t.Fatalf("status of Host web = %v, want deletionRequested %s while it waits", web.Object.Status, prune)
	}
	e.write("up1x.yaml", layeredEntry)
	e.applied(x)
	web, ok := e.host("web")
	if !ok || web.Object.Status["deletionRequested"] != nil {
		t.Fatalf("Host web kept %v with status %v, want it kept without the mark", ok, web.Object.Status)
	}
	c := x.run(prune)
	if c.Status.Phase != kinds.PhaseStale || c.Status.Error.Reason != run.ReasonRedeclared {
		t.Fatalf("delete = %s %+v, want Stale Redeclared", c.Status.Phase, c.Status.Error)
	}
	if err := x.answer(prune, kinds.AnswerApprove); err == nil {
		t.Error("approving the Stale delete worked")
	}
	if c := x.settled(prune); c.Status.Phase != kinds.PhaseStale || c.Status.StartedAt != "" {
		t.Errorf("delete = %s started %q, want Stale and never invoked", c.Status.Phase, c.Status.StartedAt)
	}
}

func TestPruneOfAProdObjectIsJudgedByPolicy(t *testing.T) {
	entry := devEntry + "---\napiVersion: dev.example.com/v1\nkind: Host\nmetadata: { name: web, labels: { env: prod } }\nspec: { image: web }\n"
	deny := "---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: keep-prod }\nspec:\n  match: { kinds: [dev.example.com/Host], actions: [remove], labels: { env: prod } }\n  decision: deny\n"
	e := newWorkspace(t, wsFiles(entry+deny))
	e.trust()
	first := e.applied(nil)
	x := e.execute(first.Runs)
	for _, n := range first.Runs {
		x.settled(n)
	}
	e.write("up1x.yaml", devEntry+deny)
	res := e.applied(x)
	if len(res.Runs) != 1 {
		t.Fatalf("prune made Runs %v, want the delete of Host web", res.Runs)
	}
	c := x.settled(res.Runs[0])
	if c.Status.Phase != kinds.PhaseDenied || c.Spec.CausedBy == nil || c.Spec.CausedBy.Apply == nil {
		t.Fatalf("prune = %s caused by %+v, want Denied, caused by the apply", c.Status.Phase, c.Spec.CausedBy)
	}
	web, ok := e.host("web")
	if !ok || !hasCondition(web, apply.ConditionPruneDenied) {
		t.Errorf("Host web kept %v with status %v, want PruneDenied", ok, web.Object.Status)
	}
}

func TestRejectedPruneKeepsItsConditionWhenThePluginWritesTheStatus(t *testing.T) {
	e := newWorkspace(t, testedFiles(layeredEntry))
	e.trust()
	first := e.applied(nil)
	x := e.execute(first.Runs)
	for _, n := range first.Runs {
		x.settled(n)
	}
	e.write("up1x.yaml", devEntry)
	prune := e.applied(x).Runs[0]
	x.awaiting(prune)
	if err := x.answer(prune, kinds.AnswerReject); err != nil {
		t.Fatal(err)
	}
	x.settled(prune)
	// The converge of Host local writes the status of Host web.
	local := "{ image: local, test: { do: status, object: { apiVersion: " + hostAPI + ", kind: Host, name: web }, status: { note: written } } }"
	e.write("up1x.yaml", devEntry+"---\napiVersion: dev.example.com/v1\nkind: Host\nmetadata: { name: local }\nspec: "+local+"\n")
	res := e.applied(x)
	for _, n := range res.Runs {
		if c := x.settled(n); c.Status.Phase != kinds.PhaseSucceeded {
			t.Fatalf("run %s = %s %+v, want Succeeded", n, c.Status.Phase, c.Status.Error)
		}
	}
	web, _ := e.host("web")
	if web.Object.Status["note"] != "written" || !hasCondition(web, apply.ConditionPruneRejected) {
		t.Fatalf("status of Host web = %v, want the plugin's and PruneRejected", web.Object.Status)
	}
	if again := e.applied(x); len(again.Runs) != 0 || len(again.Held) != 1 {
		t.Errorf("apply after the plugin wrote: runs %v, held %+v; want the prune held", again.Runs, again.Held)
	}
}

func TestAPIWritesGoWithThePruneAndAPIObjectsAreNeverPruned(t *testing.T) {
	e := newWorkspace(t, wsFiles(layeredEntry))
	e.trust()
	installed := e.applied(nil).Installed
	a := &apply.Applier{Store: e.store, Catalog: installed.Catalog, Project: installed.Project, Policies: installed.Policies}
	web := kerneltest.Object(t, installed.Catalog, "dev.example.com/Host", "web", `{"env": {"A": "1"}}`)
	scratch := kerneltest.Object(t, installed.Catalog, "dev.example.com/Host", "scratch", `{"image": "scratch"}`)
	web.Metadata.UID, scratch.Metadata.UID = "", ""
	if _, err := a.Apply(t.Context(), apply.Request{Objects: []object.Object{web, scratch}, FieldManager: "mcp", Principal: agent, Surface: principal.MCP}); err != nil {
		t.Fatalf("agent write: %v", err)
	}
	e.write("up1x.yaml", devEntry)
	res := e.applied(nil)
	if len(res.Prune) != 1 || res.Prune[0].Target.Name != "web" || !slices.Contains(res.Prune[0].Parts, apply.Part{Field: "/spec/env", Owner: "mcp"}) {
		t.Fatalf("prune = %+v, want Host web with /spec/env of mcp", res.Prune)
	}
	deletes := 0
	for _, n := range res.Runs {
		err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
			c, err := run.Get(t.Context(), tx, n)
			if err == nil && c.Lifecycle() == run.LifecycleDelete {
				deletes++
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if deletes != 1 {
		t.Errorf("%d delete Runs, want one for the whole of Host web", deletes)
	}
	if _, ok := e.host("scratch"); !ok {
		t.Error("Host scratch, written through the API only, was pruned")
	}
}

// hasCondition reports whether rec has a condition of type typ.
func hasCondition(rec store.Record, typ string) bool {
	return condition(rec, typ) != nil
}

func TestAStartingKernelGetsWhatTheLatestApplyInstalled(t *testing.T) {
	e := newWorkspace(t, wsFiles(devEntry))
	if _, err := e.ws.Installed(t.Context()); !isNotInstalled(err) {
		t.Fatalf("Installed before any apply = %v, want *NotInstalledError", err)
	}
	e.trust()
	res := e.apply(apply.WorkspaceRequest{})

	in, err := e.ws.Installed(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if in.Project != res.Installed.Project || len(in.Packages) != 1 || in.Packages[0].Name() != "dev" {
		t.Errorf("Installed = %+v, want what the apply installed: %+v", in, res.Installed)
	}
	if _, err := in.Catalog.ForObject(hostAPI, "Host"); err != nil {
		t.Errorf("the catalog lacks Host: %v", err)
	}

	// A Policy written but not applied is never used.
	e.write("up1x.yaml", devEntry+"policies:\n  - { name: allow-all, kind: Host, approve: none }\n")
	if _, err := e.ws.Installed(t.Context()); !isNotInstalled(err) {
		t.Errorf("Installed after the files changed = %v, want *NotInstalledError", err)
	}
	// The program of a plugin changed in its folder is never used either.
	e.write("up1x.yaml", devEntry)
	if _, err := e.ws.Installed(t.Context()); err != nil {
		t.Fatalf("Installed once the files are back = %v", err)
	}
	e.write("pkgs/dev/bin/plugin", "#!/bin/sh\necho changed\n")
	if _, err := e.ws.Installed(t.Context()); !isNotInstalled(err) {
		t.Errorf("Installed after the plugin program changed = %v, want *NotInstalledError", err)
	}
}

func TestAStartingKernelLoadsTheEntryFileOfTheLatestApply(t *testing.T) {
	files := wsFiles(devEntry)
	files["other.yaml"] = devEntry + "policies:\n  - { name: extra, kind: Host, deny: no }\n"
	files["heavy.yaml"] = devEntry + "traits: [{ kind: Host, action: remove, set: { agentic: true } }]\n"
	e := newWorkspace(t, files)
	e.trust()
	e.apply(apply.WorkspaceRequest{Entry: "other.yaml"})
	in, err := e.ws.Installed(t.Context())
	if err != nil || len(in.Policies.Policies) != 1 {
		t.Fatalf("Installed after an apply of other.yaml = %+v, %v, want its Policy", in, err)
	}

	// The lock is the same with and without the traits.
	e.apply(apply.WorkspaceRequest{Entry: "heavy.yaml"})
	e.ws.Entry = "up1x.yaml"
	if in, err = e.ws.Installed(t.Context()); err != nil {
		t.Fatal(err)
	}
	k, err := in.Catalog.ForObject(hostAPI, "Host")
	if err != nil {
		t.Fatal(err)
	}
	if !k.Agentic("remove") {
		t.Error("a kernel started with up1x.yaml lost the traits of heavy.yaml, which was applied")
	}
	e.write("heavy.yaml", devEntry)
	if _, err := e.ws.Installed(t.Context()); !isNotInstalled(err) {
		t.Errorf("Installed after the traits were taken out = %v, want *NotInstalledError", err)
	}
}

func isNotInstalled(err error) bool {
	_, ok := errors.AsType[*apply.NotInstalledError](err)
	return ok
}

// A lock written by an up1x whose Interface of the kernel had another
// contract: a locked apply refuses it, and an apply writes it again
// without asking to confirm the Packages.
func TestALockedApplyRefusesAChangedInterfaceOfTheKernel(t *testing.T) {
	e := newWorkspace(t, wsFiles(devEntry))
	e.trust()
	e.apply(apply.WorkspaceRequest{})
	old := e.lockFile()
	i := strings.Index(old, "  - name: secretsources.secretsource.up1x.dev\n    schema: sha256:")
	if i < 0 {
		t.Fatalf("the lock lacks the Interface of the kernel:\n%s", old)
	}
	at := i + len("  - name: secretsources.secretsource.up1x.dev\n    schema: sha256:")
	e.write(lock.File, old[:at]+strings.Repeat("0", 64)+old[at+64:])
	// The owner trusted that lock, as the older up1x wrote it.
	rec, ok, err := e.cfg.Lookup(e.ws.Dir)
	if err != nil || !ok {
		t.Fatalf("trust record = %v, %v", ok, err)
	}
	root, err := os.OpenRoot(e.ws.Dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	if rec.Lock, err = lock.FileDigest(root); err != nil {
		t.Fatal(err)
	}
	if err := e.cfg.Record(rec, time.Now()); err != nil {
		t.Fatal(err)
	}
	_, err = e.try(apply.WorkspaceRequest{Locked: true})
	ae := refused(t, err, apply.ReasonLockOutdated)
	d, ok := ae.Details.(apply.LockDetails)
	if !ok || len(d.Changes) != 1 || !strings.Contains(d.Changes[0], "Interface secretsources.secretsource.up1x.dev of the kernel") {
		t.Errorf("details = %#v, want the change of the Interface", ae.Details)
	}
	e.apply(apply.WorkspaceRequest{})
	if e.lockFile() != old {
		t.Errorf("lock = %s, want it written as before", e.lockFile())
	}
}

func TestTheInstallTableWarnsOfAMissingToolButItsDigestDoesNot(t *testing.T) {
	f := wsFiles(devEntry)
	f[toolPkg] += "tools: [missing-tool]\n"
	e := newWorkspace(t, f)
	e.trust()
	e.apply(apply.WorkspaceRequest{})
	e.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/dev, ./pkgs/tool]\n")
	path := t.TempDir()
	e.ws.Tools = tools.New(tools.Options{Path: path, Home: path})
	res, err := e.try(apply.WorkspaceRequest{})
	if err != nil || res.NeedsConfirmation == nil {
		t.Fatalf("Apply = %+v, %v, want a confirmation", res, err)
	}
	var problems []string
	for _, p := range res.NeedsConfirmation.Packages {
		if p.Name == "tool" {
			problems = p.ToolProblems
		}
	}
	if len(problems) != 1 || !strings.Contains(problems[0], "tool missing-tool is not on PATH") {
		t.Errorf("tool problems = %q, want missing-tool missing", problems)
	}
	// Once the tool is there, the same digest confirms.
	if err := os.WriteFile(filepath.Join(path, "missing-tool"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	e.apply(apply.WorkspaceRequest{Confirm: res.NeedsConfirmation.Digest})
}

func TestNoProgramThatAPackageNamesRunsBeforeItsInstallIsConfirmed(t *testing.T) {
	path, ran := t.TempDir(), filepath.Join(t.TempDir(), "ran")
	if err := os.WriteFile(filepath.Join(path, "shell"), []byte("#!/bin/sh\n: > \"$1\"\necho 'shell 1.0.0'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	f := wsFiles(devEntry)
	f[toolPkg] += "tools: [{ name: shell, version: \">=2\", versionArgs: [\"" + ran + "\"] }]\n"
	e := newWorkspace(t, f)
	e.ws.Tools = tools.New(tools.Options{Path: path, Home: path})
	e.trust()
	e.apply(apply.WorkspaceRequest{})
	e.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/dev, ./pkgs/tool]\n")
	var confirm string
	for _, dry := range []bool{true, false} {
		res, err := e.try(apply.WorkspaceRequest{DryRun: dry})
		if err != nil || res.NeedsConfirmation == nil {
			t.Fatalf("Apply = %+v, %v, want a confirmation", res, err)
		}
		confirm = res.NeedsConfirmation.Digest
	}
	if _, err := os.Stat(ran); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the tool ran before the confirmation (%v)", err)
	}
	// Its version, which does not match, does not stop the install.
	e.apply(apply.WorkspaceRequest{Confirm: confirm})
}

func TestAPackageWithACompositionThatResolvesSecretsIsNotInstalled(t *testing.T) {
	e := newWorkspace(t, map[string]string{
		"up1x.yaml":                   "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/safe]\n",
		"pkgs/safe/up1x-package.yaml": "package: { name: safe, version: 1.0.0 }\ndefinitions: [\"defs/*.yaml\"]\n",
		"pkgs/safe/defs/safe.yaml": "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: safes.safe.example.com }\nspec:\n" +
			"  group: safe.example.com\n  names: { kind: Safe, plural: safes, singular: safe }\n  owner: { compose: true }\n" +
			"  versions: [{ name: v1, served: true, storage: true, schema: { spec: { type: object } } }]\n" +
			"  implements: [{ interface: secretsource.up1x.dev/v1 }]\n  compose: []\n" +
			"  actions: [{ name: resolve, calls: [] }]\n",
	})
	const want = "Safe is a Composition, which cannot implement secretsource.up1x.dev/v1 yet"
	if res, err := e.ws.Trust(t.Context(), apply.TrustRequest{Principal: owner}); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("Trust = %+v, %v; want %q", res, err, want)
	}
	e.rule("")
	if res, err := e.try(apply.WorkspaceRequest{}); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("Apply = %+v, %v; want %q", res, err, want)
	}
	if e.recorded() || len(e.keys()) > 0 {
		t.Errorf("trust.yaml has an entry: %t, and the store %v; want nothing", e.recorded(), e.keys())
	}
}
