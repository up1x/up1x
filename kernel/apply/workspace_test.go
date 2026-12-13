package apply_test

import (
	"context"
	"encoding/json/v2"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/lock"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/store"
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
	if req.Principal.String() == "" {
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
	res, err := e.ws.Trust(e.t.Context(), owner)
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
	_, err := e.ws.Trust(t.Context(), agent)
	refused(t, err, apply.ReasonAgentCannotTrust)
	if _, ok, err := e.cfg.Lookup(e.dir); err != nil || ok {
		t.Errorf("trust record after an agent = %v, %v, want none", ok, err)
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
	res := e.apply(apply.WorkspaceRequest{})
	want := []apply.Prune{{Target: refFor(hostAPI, "Host", "local"), Reason: apply.PruneNotBuiltIn}}
	if !slices.EqualFunc(res.Prune, want, samePrune) {
		t.Errorf("prune = %+v, want %+v", res.Prune, want)
	}
}

func TestAnObjectNoLongerDeclaredIsPruned(t *testing.T) {
	e := newWorkspace(t, wsFiles(layeredEntry))
	e.trust()
	e.apply(apply.WorkspaceRequest{})
	e.write("up1x.yaml", devEntry)
	res := e.apply(apply.WorkspaceRequest{})
	want := []apply.Prune{{Target: refFor(hostAPI, "Host", "web"), Reason: apply.PruneNotDeclared}}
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
		_, err := e.ws.Apply(context.WithoutCancel(t.Context()), apply.WorkspaceRequest{Principal: owner, Owner: owner})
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

func refFor(apiVersion, kind, name string) render.ObjectRef {
	return render.ObjectRef{APIVersion: apiVersion, Kind: kind, Name: name}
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
	e := newWorkspace(t, files)
	tr := e.trust()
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
