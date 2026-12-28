package apply_test

import (
	"context"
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
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/spec"
)

const (
	devItem    = "github.com/acme/dev@^1"
	updateYAML = "up1x: 1\nproject: { name: shop }\npackages: [\"" + devItem + "\"]\n" +
		"---\napiVersion: dev.example.com/v1\nkind: Host\nmetadata: { name: web }\nspec: { image: web }\n"
)

// updateEnv is a workspace whose Package dev comes from git, with the host of
// its repository and that of its releases.
type updateEnv struct {
	*wsEnv
	git      *kerneltest.GitHost
	releases *kerneltest.ReleaseHost
}

// newUpdateEnv applies a workspace at version 1.0.0 of dev, with the Host web
// of the root files and the Host api written through the API.
func newUpdateEnv(t *testing.T) *updateEnv {
	t.Helper()
	e := &updateEnv{git: kerneltest.NewGitHost(t), releases: kerneltest.NewReleaseHost(t)}
	e.wsEnv = newWorkspace(t, map[string]string{"up1x.yaml": updateYAML})
	e.ws.Cache, e.ws.Releases = filepath.Join(t.TempDir(), "cache"), e.releases
	e.release("1.0.0", nil)
	e.trust()
	in := e.applied(nil).Installed
	a := &apply.Applier{Store: e.store, Catalog: in.Catalog, Project: in.Project, Policies: in.Policies, Now: e.ws.Now}
	obj := kerneltest.Object(t, in.Catalog, "Host", "api", `{"image": "api"}`)
	obj.Metadata.UID = ""
	if _, err := a.Apply(t.Context(), apply.Request{FieldManager: "cli", Principal: owner, Surface: principal.CLI, Objects: []object.Object{obj}}); err != nil {
		t.Fatal(err)
	}
	return e
}

// release tags version of dev, with each text of edits in its manifest and the
// Definition of Host replaced, and publishes its program.
func (e *updateEnv) release(version string, edits map[string]string) {
	e.t.Helper()
	pkg := map[string]string{}
	for name, content := range files {
		if p, ok := strings.CutPrefix(name, "pkgs/dev/"); ok && !strings.HasPrefix(p, "bin/") {
			pkg[p] = strings.Replace(content, "version: 1.0.0", "version: "+version, 1)
		}
	}
	for from, to := range edits {
		found := false
		for _, name := range []string{"up1x-package.yaml", "defs/host.yaml"} {
			found = found || strings.Contains(pkg[name], from)
			pkg[name] = strings.Replace(pkg[name], from, to, 1)
		}
		if !found {
			e.t.Fatalf("dev has no %q", from)
		}
	}
	e.git.Commit("acme/dev", pkg, "v"+version)
	e.publish(version, "#!/bin/sh\n# "+version+"\n", kerneltest.System)
}

func (e *updateEnv) publish(version, program string, systems ...string) {
	e.t.Helper()
	e.releases.Release("acme/dev", "v"+version, "dev", version, kerneltest.Archive(e.t, kerneltest.Program("bin/plugin", program)), systems...)
}

// update asks for an update of the lock and returns what must be confirmed.
func (e *updateEnv) update(req apply.WorkspaceRequest) (*apply.WorkspaceResult, *apply.InstallTable) {
	e.t.Helper()
	req.Update = &apply.Update{}
	res, err := e.try(req)
	if err != nil {
		e.t.Fatalf("update: %v", err)
	}
	if res.NeedsConfirmation == nil {
		e.t.Fatalf("update = %+v, want a confirmation", res)
	}
	return res, res.NeedsConfirmation
}

func TestAnUpdateShowsHeavierTraitsBeforeTheLockAndConvergesWhatChanged(t *testing.T) {
	e := newUpdateEnv(t)
	before := e.lockFile()
	e.release("1.1.0", map[string]string{
		"reversibility: reversible": "reversibility: irreversible",
		"workdir: { type: string }": "workdir: { type: string, default: /srv }",
		"actions: true }":           "actions: true }, permissions: [privileged]",
		"{ effect: write, reversibility: irreversible, idempotent: true, privilege: user }": "{ effect: write, reversibility: irreversible, idempotent: true, privilege: root }",
	})

	// An apply keeps the locked version.
	if res := e.apply(apply.WorkspaceRequest{}); len(res.LockChanges) != 0 {
		t.Errorf("an apply changes the lock: %q", res.LockChanges)
	}

	res, table := e.update(apply.WorkspaceRequest{DryRun: true})
	matchesSchema(t, spec.InstallSchema(), table)
	p := table.Packages[0]
	if p.Change != apply.InstallChanged || p.Version != "1.1.0" || p.Was == nil || p.Was.Version != "1.0.0" {
		t.Fatalf("row = %+v, want dev from 1.0.0 to 1.1.0", p)
	}
	if len(p.Was.Permissions) != 0 || !slices.Equal(p.Permissions, []string{"privileged"}) {
		t.Errorf("permissions were %q, are %q; want privileged added", p.Was.Permissions, p.Permissions)
	}
	host := func(ks []apply.InstallKind) apply.InstallKind {
		i := slices.IndexFunc(ks, func(k apply.InstallKind) bool { return k.Kind == "dev.example.com/Host" })
		if i < 0 {
			t.Fatalf("kinds = %+v, want Host", ks)
		}
		return ks[i]
	}
	now, was := host(p.Kinds), host(p.Was.Kinds)
	if now.Actions[0].Traits.Reversibility != "irreversible" || was.Actions[0].Traits.Reversibility != "reversible" ||
		now.Actions[1].Traits.Privilege != "root" || was.Actions[1].Traits.Privilege != "user" {
		t.Errorf("Host was %s, is %s; want deploy irreversible and remove as root", stringOf(t, was), stringOf(t, now))
	}
	converges := map[string]bool{}
	for _, ch := range res.Changes {
		if ch.Converge != nil {
			converges[ch.Target.Name] = len(ch.Diff) == 1 && ch.Diff[0].Path == "/workdir" && ch.Converge.Traits.Reversibility == "irreversible"
		}
	}
	if len(converges) != 2 || !converges["web"] || !converges["api"] {
		t.Errorf("changes = %s, want a converge of web and api for the new workdir", stringOf(t, res.Changes))
	}
	if e.lockFile() != before {
		t.Error("the lock changed before the confirmation")
	}

	res = e.apply(apply.WorkspaceRequest{Update: &apply.Update{}, Confirm: table.Digest})
	if len(res.Runs) != 2 || !strings.Contains(e.lockFile(), "version: 1.1.0") {
		t.Errorf("update = %d Runs, lock %s; want two and 1.1.0", len(res.Runs), e.lockFile())
	}
	for _, n := range res.Runs {
		if err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
			c, err := run.Get(t.Context(), tx, n)
			if err == nil && c.Spec.CausedBy.Apply.ID != res.ApplyID {
				t.Errorf("Run %s is caused by %+v, want the apply %s", n, c.Spec.CausedBy, res.ApplyID)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	e.apply(apply.WorkspaceRequest{Locked: true, Offline: true})
}

func TestAnUpdateThatObjectsDoNotFitChangesNothing(t *testing.T) {
	e := newUpdateEnv(t)
	e.release("1.1.0", map[string]string{"image: { type: string }": "image: { type: integer }"})
	lockBefore, keys := e.lockFile(), e.keys()
	for _, dry := range []bool{true, false} {
		req := apply.WorkspaceRequest{Update: &apply.Update{}, DryRun: true}
		if !dry {
			res, err := e.try(apply.WorkspaceRequest{Update: &apply.Update{}})
			if err != nil || res.NeedsConfirmation == nil {
				t.Fatalf("update = %+v, %v; want a confirmation", res, err)
			}
			req = apply.WorkspaceRequest{Update: &apply.Update{}, Confirm: res.NeedsConfirmation.Digest}
		}
		_, err := e.try(req)
		ae := refused(t, err, apply.ReasonInvalidSpec)
		d, ok := ae.Details.(apply.InvalidDetails)
		if !ok {
			t.Fatalf("error = %v, want one that lists the objects", err)
		}
		var got []string
		for _, o := range d.Objects {
			got = append(got, o.Target.Name+" "+o.Problems[0].Field)
		}
		slices.Sort(got)
		if want := []string{"api /spec/image", "web /spec/image"}; !slices.Equal(got, want) {
			t.Errorf("objects = %q, want %q", got, want)
		}
	}
	if e.lockFile() != lockBefore || !slices.Equal(e.keys(), keys) {
		t.Error("a refused update changed the lock or the store")
	}
	if rec, err := e.record("up1x.dev/v1alpha1", "Package", "dev"); err != nil || rec.Object.Spec["version"] != "1.0.0" {
		t.Errorf("Package = %+v, %v; want 1.0.0", rec.Object.Spec, err)
	}
}

func TestAnUpdateThatSavesOnlyMakesNoRun(t *testing.T) {
	e := newUpdateEnv(t)
	e.release("1.1.0", map[string]string{"workdir: { type: string }": "workdir: { type: string, default: /srv }"})
	_, table := e.update(apply.WorkspaceRequest{})
	res := e.apply(apply.WorkspaceRequest{Update: &apply.Update{}, Confirm: table.Digest, SaveOnly: true})
	if len(res.Runs) != 0 || !strings.Contains(e.lockFile(), "version: 1.1.0") {
		t.Errorf("update = %v, lock %s; want no Run and 1.1.0", res.Runs, e.lockFile())
	}
	if rec, ok := e.host("web"); !ok || rec.Effective["workdir"] != "/srv" {
		t.Errorf("Host web = %+v, want the new default", rec.Effective)
	}
	if res := e.apply(apply.WorkspaceRequest{}); len(res.Runs) == 0 {
		t.Error("the next apply makes no Run")
	}
}

func TestAnUpdateWaitsForTheApplyBeforeIt(t *testing.T) {
	e := newUpdateEnv(t)
	e.release("1.1.0", nil)
	if err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Acquire(t.Context(), "workspace-apply", "other", time.Minute)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	type result struct {
		res *apply.WorkspaceResult
		err error
	}
	done := make(chan result, 1)
	go func() {
		res, err := e.ws.Apply(context.WithoutCancel(t.Context()), apply.WorkspaceRequest{Principal: owner, Owner: owner, Surface: principal.CLI, Update: &apply.Update{}, DryRun: true})
		done <- result{res, err}
	}()
	select {
	case r := <-done:
		t.Fatalf("the update ended while an apply held the workspace: %v", r.err)
	case <-time.After(300 * time.Millisecond):
	}
	e.write("up1x.yaml", updateYAML+"---\napiVersion: dev.example.com/v1\nkind: Host\nmetadata: { name: late }\nspec: { image: late }\n")
	if err := e.store.Tx(t.Context(), func(tx *store.Tx) error { return tx.Release(t.Context(), "workspace-apply", "other") }); err != nil {
		t.Fatal(err)
	}
	r := <-done
	if r.err != nil || !slices.ContainsFunc(r.res.Changes, func(c apply.Change) bool { return c.Target.Name == "late" }) {
		t.Errorf("update = %+v, %v; want it to read the files as they are after the wait", r.res, r.err)
	}
}

func TestAnUpdateConfirmsArchivesThatTheReleaseChanged(t *testing.T) {
	e := newUpdateEnv(t)
	before := e.lockFile()
	archive := "dev_1.0.0_" + kerneltest.System + ".tar.gz"
	e.publish("1.0.0", "#!/bin/sh\n# replaced\n", kerneltest.System, "plan9_mips")
	if res := e.apply(apply.WorkspaceRequest{}); len(res.LockChanges) != 0 {
		t.Errorf("an apply changes the lock: %q", res.LockChanges)
	}
	res, table := e.update(apply.WorkspaceRequest{})
	said := strings.Join(res.LockChanges, "\n")
	if !strings.Contains(said, "archive "+archive+" of Package dev: digest changes from") || !strings.Contains(said, "archive dev_1.0.0_plan9_mips.tar.gz of Package dev is added") {
		t.Errorf("changes of the lock = %s, want both archives", said)
	}
	if p := table.Packages[0]; p.Change != apply.InstallChanged {
		t.Errorf("row = %+v, want dev changed", p)
	}
	if e.lockFile() != before {
		t.Error("the lock changed before the confirmation")
	}
	_, err := e.try(apply.WorkspaceRequest{Principal: agent, Update: &apply.Update{}, Confirm: table.Digest})
	refused(t, err, apply.ReasonAgentCannotTrust)
	e.apply(apply.WorkspaceRequest{Update: &apply.Update{}, Confirm: table.Digest})
	if !strings.Contains(e.lockFile(), "plan9_mips") {
		t.Errorf("%s = %s, want the new archive", lock.File, e.lockFile())
	}
}

func TestAnUpdateOfOnePackageLeavesTheOthers(t *testing.T) {
	e, h := newGitWorkspace(t, webappItem, "github.com/acme/blog@^1")
	h.Commit("acme/webapp", gitPackage("webapp", "1.2.0", ""), "v1.2.0")
	h.Commit("acme/blog", gitPackage("blog", "1.0.0", ""), "v1.0.0")
	e.trust()
	e.apply(apply.WorkspaceRequest{})
	h.Commit("acme/webapp", gitPackage("webapp", "1.3.0", ""), "v1.3.0")
	h.Commit("acme/blog", gitPackage("blog", "1.1.0", ""), "v1.1.0")
	res, err := e.try(apply.WorkspaceRequest{Update: &apply.Update{Package: "blog"}})
	if err != nil || res.NeedsConfirmation == nil {
		t.Fatalf("update = %+v, %v; want a confirmation", res, err)
	}
	if p := res.NeedsConfirmation.Packages; p[0].Version != "1.2.0" || p[1].Version != "1.1.0" {
		t.Errorf("table = %+v, want blog alone updated", p)
	}
	_, err = e.try(apply.WorkspaceRequest{Update: &apply.Update{Package: "nope"}})
	if ae := refused(t, err, apply.ReasonInvalidSpec); !strings.Contains(ae.Message, "blog, webapp") {
		t.Errorf("message = %q, want the Packages of the lock", ae.Message)
	}
}

func TestAnUpdateShowsAPolicyProposalThatChanged(t *testing.T) {
	e, h := newGitWorkspace(t, webappItem)
	release := func(version, decision string) {
		pkg := gitPackage("webapp", version, "policies: [\"policies/*.yaml\"]\n")
		for _, name := range []string{"used", "unused"} {
			pkg["policies/"+name+".yaml"] = "apiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: " + name + " }\nspec:\n  match: { traits: { effect: [write] } }\n" + decision
		}
		h.Commit("acme/webapp", pkg, "v"+version)
	}
	release("1.2.0", "  decision: deny\n")
	e.write("up1x.yaml", gitEntry(webappItem)+"policies: [{ package: webapp/used }]\n")
	tr := e.trust()
	if ps := tr.Table.Packages[0].Proposals; len(ps) != 1 || ps[0].Name != "used" || ps[0].Change != apply.InstallAdded {
		t.Errorf("proposals = %+v, want used alone, added", ps)
	}
	matchesSchema(t, spec.InstallSchema(), tr.Table)
	e.apply(apply.WorkspaceRequest{})
	release("1.3.0", "  decision: deny\n  message: never\n")
	res, err := e.try(apply.WorkspaceRequest{Update: &apply.Update{}})
	if err != nil || res.NeedsConfirmation == nil {
		t.Fatalf("update = %+v, %v; want a confirmation", res, err)
	}
	if ps := res.NeedsConfirmation.Packages[0].Proposals; len(ps) != 1 || ps[0].Change != apply.InstallChanged || ps[0].Spec["message"] != "never" {
		t.Errorf("proposals = %+v, want used changed, as it is now", ps)
	}
}

// localDev is the entry of a workspace with the local Package dev and more.
func localDev(more string) string {
	return devEntry + more
}

// confirm applies the workspace and confirms its Packages.
func (e *wsEnv) confirm() *apply.WorkspaceResult {
	e.t.Helper()
	res, err := e.try(apply.WorkspaceRequest{})
	if err != nil || res.NeedsConfirmation == nil {
		e.t.Fatalf("apply = %+v, %v; want a confirmation", res, err)
	}
	return e.apply(apply.WorkspaceRequest{Confirm: res.NeedsConfirmation.Digest})
}

func TestWhatAPackageWasHasTheTraitsOfTheRootFiles(t *testing.T) {
	e := newWorkspace(t, wsFiles(localDev("traits: [{ kind: Host, action: deploy, set: { reversibility: irreversible, agentic: true } }]\n")))
	e.trust()
	e.apply(apply.WorkspaceRequest{})
	e.write("pkgs/dev/defs/host.yaml", strings.Replace(files["pkgs/dev/defs/host.yaml"], "idempotent: true, dryRun: true", "idempotent: false, dryRun: true", 1))
	res, err := e.try(apply.WorkspaceRequest{DryRun: true})
	if err != nil || res.NeedsConfirmation == nil || res.NeedsConfirmation.Packages[0].Was == nil {
		t.Fatalf("apply = %+v, %v; want a confirmation of a change", res, err)
	}
	was := res.NeedsConfirmation.Packages[0].Was.Kinds[1].Actions[0]
	if was.Traits.Reversibility != "irreversible" || !*was.Traits.Idempotent || !was.Agentic {
		t.Errorf("deploy was %s, want it as heavy as the root files make it, and idempotent", stringOf(t, was))
	}
}

func TestAnUpgradeMayDropAChildOfAComposition(t *testing.T) {
	site := strings.Replace(siteDefinition, ", host: \"${db.status.outputs.host}\"", "", 1)
	fs := siteFiles("---\napiVersion: svc.example.com/v1\nkind: Site\nmetadata: { name: shop }\nspec: { dbTest: {}, webTest: {} }\n")
	fs["pkgs/svc/defs/site.yaml"] = site
	e := newWorkspace(t, fs)
	e.trust()
	runs := e.applied(nil).Runs
	x := &runner{t: t, store: e.store, executor: startExecutor(t, e.store, e.current.Load, "svc", svcKinds, svcActions)}
	for _, n := range runs {
		x.executor.Submit(n)
		if c := x.settled(n); c.Status.Phase != kinds.PhaseSucceeded {
			t.Fatalf("converge of the Site = %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
		}
	}
	if keys := e.keys(); !slices.Contains(keys, "App/shop-web") {
		t.Fatalf("store = %v, want the child web", keys)
	}
	head, rest, _ := strings.Cut(site, "    - id: web\n")
	_, actions, _ := strings.Cut(rest, "  actions:\n")
	dropped := head + "  actions:\n" + actions
	dropped = strings.Replace(dropped, "        - { id: second, child: web, action: up }\n", "", 1)
	e.write("pkgs/svc/defs/site.yaml", dropped)
	e.confirm()

	// A Site that does not fit is told once, not again for each child.
	e.write("pkgs/svc/defs/site.yaml", strings.Replace(dropped, "dbTest: { type: object, additionalProperties: true }", "dbTest: { type: object, required: [size], additionalProperties: true }", 1))
	before, keys := e.lockFile(), e.keys()
	_, err := e.try(apply.WorkspaceRequest{DryRun: true})
	ae := refused(t, err, apply.ReasonInvalidSpec)
	if d, ok := ae.Details.(apply.InvalidDetails); !ok || len(d.Objects) != 1 || d.Objects[0].Target.Kind != "Site" {
		t.Errorf("details = %+v, want the Site alone", ae.Details)
	}
	if e.lockFile() != before || !slices.Equal(e.keys(), keys) {
		t.Error("a refused apply changed the lock or the store")
	}
}

func TestAnUpgradeThatDropsTheKindOfABuiltInPlansItsDeleteFirst(t *testing.T) {
	e := newWorkspace(t, wsFiles(devEntry))
	e.trust()
	e.applied(nil)
	e.write("pkgs/dev/defs/host.yaml", "")
	e.write("pkgs/dev/defs/command.yaml", strings.Replace(files["pkgs/dev/defs/command.yaml"], ", x-up1x-ref: { kind: dev.example.com/Host }", "", 1))
	e.write("pkgs/dev/up1x-package.yaml", strings.Replace(files["pkgs/dev/up1x-package.yaml"], "[Host, Command]", "[Command]", 1))
	before := e.lockFile()
	plan, err := e.try(apply.WorkspaceRequest{Update: &apply.Update{}, DryRun: true})
	if err != nil || plan.NeedsConfirmation == nil {
		t.Fatalf("plan = %+v, %v; want a confirmation", plan, err)
	}
	if len(plan.Changes) != 1 || plan.Changes[0].Target != hostRef("local") || plan.Changes[0].Prune == nil || len(plan.Warnings) != 1 {
		t.Errorf("plan = %s %q, want the delete of Host local and a warning", stringOf(t, plan.Changes), plan.Warnings)
	}
	if rec, _ := e.host("local"); rec.Object.Status["deletionRequested"] != nil {
		t.Error("the dry run asked for the delete")
	}
	_, err = e.try(apply.WorkspaceRequest{Update: &apply.Update{}, Confirm: plan.NeedsConfirmation.Digest})
	if d, ok := refused(t, err, apply.ReasonPackageInUse).Details.(apply.InUseDetails); !ok || len(d.Runs) != 1 || e.lockFile() != before {
		t.Errorf("update = %v, want one Run and the lock as it was", err)
	}

	// An object that is not a built-in one still blocks the plan.
	e2 := newWorkspace(t, wsFiles(localDev("---\napiVersion: dev.example.com/v1\nkind: Host\nmetadata: { name: mine }\nspec: {}\n")))
	e2.trust()
	e2.applied(nil)
	e2.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\n")
	_, err = e2.try(apply.WorkspaceRequest{DryRun: true})
	refused(t, err, apply.ReasonPackageInUse)
}

func TestAnUpgradeGoesWithTheRootFilesThatFitIt(t *testing.T) {
	command := func(field string) string {
		return localDev("---\napiVersion: dev.example.com/v1\nkind: Command\nmetadata: { name: c }\nspec: { host: host/local, " + field + ": hello }\n")
	}
	e := newWorkspace(t, wsFiles(command("run")))
	e.trust()
	e.apply(apply.WorkspaceRequest{})
	e.write("pkgs/dev/objects/local.yaml", "apiVersion: dev.example.com/v1\nkind: Host\nmetadata: { name: local }\nspec: { image: newer }\n")
	e.write("pkgs/dev/defs/command.yaml", strings.Replace(files["pkgs/dev/defs/command.yaml"], "run: { type: string }", "text: { type: string }", 1))
	before, keys := e.lockFile(), e.keys()

	// The root files still write the old field.
	_, err := e.try(apply.WorkspaceRequest{DryRun: true})
	if d, ok := refused(t, err, apply.ReasonInvalidSpec).Details.(apply.InvalidDetails); !ok || len(d.Objects) != 1 || d.Objects[0].Target.Name != "c" {
		t.Errorf("error = %v, want Command c once", err)
	}
	if e.lockFile() != before || !slices.Equal(e.keys(), keys) {
		t.Error("a refused apply changed the lock or the store")
	}
	e.write("up1x.yaml", command("text"))
	res := e.confirm()
	if !slices.ContainsFunc(res.Changes, func(c apply.Change) bool { return c.Target == hostRef("local") && c.Converge != nil }) {
		t.Errorf("changes = %s, want a converge of Host local", stringOf(t, res.Changes))
	}
}

func TestAnUpgradeShowsNoOtherTraitsOfACompositionThatStays(t *testing.T) {
	const nested = "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: farms.dev.example.com }\nspec:\n" +
		"  group: dev.example.com\n  names: { kind: Farm, plural: farms, singular: farm }\n  owner: { compose: true }\n" +
		"  versions: [{ name: v1, served: true, storage: true, schema: { spec: { type: object, properties: { tell: { type: string, x-up1x-ref: { interface: notify.up1x.dev/v1 } } } } } }]\n" +
		"  compose: [{ id: it, template: { apiVersion: dev.example.com/v1, kind: Host } }]\n" +
		"  actions:\n    - { name: up, calls: [{ id: a, child: it, action: deploy }] }\n" +
		"    - { name: heavy, traits: { privilege: root }, calls: [{ id: a, child: it, action: deploy }] }\n" +
		"    - { name: tell, calls: [{ id: a, child: it, action: deploy }, { id: b, slot: tell, action: send, with: { text: done } }] }\n"
	fs := wsFiles(localDev("traits: [{ kind: Host, action: deploy, set: { idempotent: false } }, { kind: Farm, action: up, set: { reversibility: irreversible } }]\n"))
	fs["pkgs/dev/defs/farm.yaml"] = nested
	fs["pkgs/dev/defs/estate.yaml"] = strings.NewReplacer("farms", "estates", "farm", "estate", "Farm", "Estate", "kind: Host }", "kind: Farm }",
		"action: deploy", "action: up").Replace(nested)
	e := newWorkspace(t, fs)
	e.trust()
	e.apply(apply.WorkspaceRequest{})
	e.write("pkgs/dev/up1x-package.yaml", strings.Replace(fs["pkgs/dev/up1x-package.yaml"], "version: 1.0.0", "version: 1.1.0", 1))
	res, err := e.try(apply.WorkspaceRequest{DryRun: true})
	if err != nil || res.NeedsConfirmation == nil || res.NeedsConfirmation.Packages[0].Was == nil {
		t.Fatalf("apply = %+v, %v; want a confirmation of a change", res, err)
	}
	byName := func(a, b apply.InstallKind) int { return strings.Compare(a.Kind, b.Kind) }
	p := res.NeedsConfirmation.Packages[0]
	now, was := slices.SortedFunc(slices.Values(p.Kinds), byName), slices.SortedFunc(slices.Values(p.Was.Kinds), byName)
	if a, b := stringOf(t, now), stringOf(t, was); a != b || !strings.Contains(a, "Estate") {
		t.Errorf("the kinds are\n%s\nand were\n%s\nwant the same", a, b)
	}
}
