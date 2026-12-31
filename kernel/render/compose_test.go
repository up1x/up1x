package render_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/expr"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/render"
)

// stackFiles are testFiles with the Package notify, which brings the
// Interface Notifier and the kind Mailer that implements it, and the
// Package stack, which brings the Composition Site: a Database db and a
// Service web that reads the host db gives, a slot notifier, and the
// action deploy that calls web and then the notifier.
func stackFiles() map[string]string {
	files := maps.Clone(testFiles)
	files["up1x.yaml"] = "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/web, ./pkgs/org, ./pkgs/notify, ./pkgs/stack]\n"
	files["pkgs/notify/up1x-package.yaml"] = "package: { name: notify, version: 1.0.0 }\n" +
		"plugin: { type: exec, entry: bin/plugin, protocol: \"1\", roles: { kinds: [Mailer], actions: true }, permissions: [exec] }\n" +
		"definitions: [\"defs/*.yaml\"]\n"
	files["pkgs/notify/bin/plugin"] = "#!/bin/sh\n"
	files["pkgs/notify/defs/notifier.yaml"] = `apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: notifiers.notify.example.com }
spec:
  abstract: true
  group: notify.example.com
  names: { kind: Notifier, plural: notifiers }
  versions:
    - name: v1
      served: true
      storage: true
      schema: { status: { required: [ready], properties: { ready: { type: boolean } } } }
  actions:
    - name: send
      inputs: { required: [text], properties: { text: { type: string } } }
      traits: { effect: write, reversibility: reversible, privilege: user, runsPrograms: false }
`
	files["pkgs/notify/defs/mailer.yaml"] = `apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: mailers.notify.example.com }
spec:
  group: notify.example.com
  names: { kind: Mailer, plural: mailers, singular: mailer }
  owner: { plugin: notify }
  implements:
    - interface: notify.example.com/v1
      map: { status.outputs.ready: "self.status.conditions.exists(c, c.type == 'Ready' && c.status == 'True')" }
      actions: { send: mail }
  versions:
    - name: v1
      served: true
      storage: true
      schema:
        spec: { type: object, properties: { to: { type: string } } }
        status: { type: object, properties: { sent: { type: integer } } }
  actions:
    - name: mail
      inputs: { required: [text], properties: { text: { type: string } } }
      traits: { effect: write, reversibility: irreversible, privilege: user }
`
	files["pkgs/stack/up1x-package.yaml"] = "package: { name: stack, version: 1.0.0 }\ndefinitions: [\"defs/*.yaml\"]\n"
	files["pkgs/stack/defs/site.yaml"] = `apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: sites.stack.example.com }
spec:
  group: stack.example.com
  names: { kind: Site, plural: sites, singular: site }
  owner: { compose: true }
  versions:
    - name: v1
      served: true
      storage: true
      schema:
        spec:
          type: object
          properties:
            image: { type: string }
            size: { type: integer, default: 1 }
            notifier: { type: string, x-up1x-ref: { interface: notify.example.com/v1 } }
        status: { type: object, properties: { url: { type: string } } }
  compose:
    - id: db
      template:
        apiVersion: web.example.com/v1
        kind: Database
        metadata: { labels: { tier: data } }
        spec: { size: "${self.spec.size}" }
    - id: web
      template:
        apiVersion: web.example.com/v1
        kind: Service
        spec: { image: "${self.spec.image}", host: "${db.status.outputs.host}" }
  composeStatus:
    outputs: { url: "${web.status.outputs.url}" }
  actions:
    - name: deploy
      steps:
        - { name: up, target: compose/web, action: deploy }
        - { name: tell, target: "${self.spec.notifier}", action: send, with: { text: "up at ${steps.up.outputs.url}" } }
`
	return files
}

// site returns the Site shop with its spec and labels, declared by the
// root files.
func site(t *testing.T, cat *catalog.Catalog, spec string, labels map[string]string) object.Object {
	t.Helper()
	obj := newObject(t, cat, "Site", "shop", spec)
	obj.Metadata.Labels = labels
	return obj
}

// child returns the child id of res.
func child(t *testing.T, res *render.Result, id string) *render.Child {
	t.Helper()
	for _, c := range res.Children {
		if c.ID == id {
			return c
		}
	}
	t.Fatalf("no child %s among %d", id, len(res.Children))
	return nil
}

func TestCompositionRendersItsChildren(t *testing.T) {
	t.Parallel()
	cat := newCatalog(t, stackFiles())
	r := &render.Renderer{Catalog: cat, Project: render.Project{Name: "shop"}, Objects: newMemory(cat)}
	res := mustRender(t, r, site(t, cat, `{"image": "web:1"}`, map[string]string{"env": "prod", "tier": "front"}))

	db := child(t, res, "db")
	if db.Object.Metadata.Name != "shop-db" || db.Object.Kind != "Database" {
		t.Errorf("db is %s %s, want the Database shop-db", db.Object.Kind, db.Object.Metadata.Name)
	}
	if diff := cmp.Diff(map[string]any{"size": json.Number("1")}, db.Result.Spec); diff != "" {
		t.Errorf("spec of db (-want +got):\n%s", diff)
	}
	// The labels of the parent win over those of the template, and the
	// kernel names the parent.
	wantLabels := map[string]string{"env": "prod", "tier": "front", render.LabelParent: "site/shop"}
	if diff := cmp.Diff(wantLabels, db.Object.Metadata.Labels); diff != "" {
		t.Errorf("labels of db (-want +got):\n%s", diff)
	}
	if got := db.Result.Labels[render.LabelParent].Origin; !got.Kernel {
		t.Errorf("origin of %s = %+v, want the kernel", render.LabelParent, got)
	}
	if got := db.Result.Labels["env"].Origin.FieldManager; got != render.FieldManagerRootFiles {
		t.Errorf("origin of env = %q, want the root files through the parent", got)
	}
	refs := db.Object.Metadata.OwnerReferences
	if len(refs) != 1 || refs[0].Kind != "Site" || refs[0].Name != "shop" || refs[0].UID != "uid-shop" {
		t.Errorf("ownerReferences of db = %+v", refs)
	}

	// web reads the host that db gives, which db has not written yet.
	web := child(t, res, "web")
	attrs, unknown := expr.Unknown(web.Result.Spec["host"])
	if !unknown || !cmp.Equal(attrs, []string{"db"}) {
		t.Errorf("host of web = %v, want a value not known yet that depends on db", web.Result.Spec["host"])
	}
	if web.Result.Spec["image"] != "web:1" {
		t.Errorf("image of web = %v", web.Result.Spec["image"])
	}

	wantComposed := []render.ChildEntry{
		{ID: "db", Object: refOf(db.Object), Digest: db.Result.Digest},
		{ID: "web", Object: refOf(web.Object), Digest: web.Result.Digest},
	}
	if diff := cmp.Diff(wantComposed, res.Composed); diff != "" {
		t.Errorf("composed (-want +got):\n%s", diff)
	}
	if !slices.Contains(res.DependsOn, refOf(db.Object)) || !slices.Contains(res.DependsOn, refOf(web.Object)) {
		t.Errorf("DependsOn = %v, want the children", res.DependsOn)
	}
	// Neither kind has a converge, so web is not written before db gives the host.
	if res.Status == nil || res.Status.Ready.Status != object.ConditionFalse || !strings.HasSuffix(res.Status.Ready.Message, ": web") {
		t.Errorf("status = %+v, want it to wait for web", res.Status)
	}
	if res.Status != nil && res.Status.Outputs != nil {
		t.Errorf("outputs = %v, want none while web has written none", res.Status.Outputs)
	}
}

func TestChildOutputsDoNotChangeTheStableDigest(t *testing.T) {
	t.Parallel()
	cat := newCatalog(t, stackFiles())
	m := newMemory(cat)
	r := &render.Renderer{Catalog: cat, Project: render.Project{Name: "shop"}, Objects: m}
	shop := site(t, cat, `{"image": "web:1"}`, nil)
	before := mustRender(t, r, shop)

	m.putChild(t, "Database", "shop-db", map[string]any{"host": "db.local"})
	after := mustRender(t, r, shop)
	if got := child(t, after, "web").Result.Spec["host"]; got != "db.local" {
		t.Fatalf("host of web = %v, want db.local once db has written it", got)
	}
	if before.StableDigest != after.StableDigest {
		t.Error("the stable digest changed when db wrote its outputs")
	}
	if before.Digest == after.Digest {
		t.Error("the digest did not change when the effective spec of web did")
	}

	// A change of the spec of the parent changes both.
	changed := mustRender(t, r, site(t, cat, `{"image": "web:2"}`, nil))
	if changed.StableDigest == after.StableDigest || changed.Digest == after.Digest {
		t.Error("a change of the parent's spec did not change its digests")
	}
}

func TestATemplateGivesTextToAChildAndAnOutputThatTakeText(t *testing.T) {
	t.Parallel()
	files := stackFiles()
	site := strings.NewReplacer(
		`image: "${self.spec.image}"`, `image: "${self.spec.size}", env: { DB: "${db.status.outputs.port}", TAG: "${self.spec.image.split(':')[1]}" }`,
		`url: "${web.status.outputs.url}"`, `url: "${db.status.outputs.port}"`,
	).Replace(files["pkgs/stack/defs/site.yaml"])
	files["pkgs/stack/defs/site.yaml"] = site
	cat := newCatalog(t, files)
	m := newMemory(cat)
	r := &render.Renderer{Catalog: cat, Project: render.Project{Name: "shop"}, Objects: m}
	shop := newObject(t, cat, "Site", "shop", `{"image": "web:v1", "size": 3}`)
	before := mustRender(t, r, shop)
	m.putChild(t, "Database", "shop-db", map[string]any{"host": "db.local", "port": json.Number("5432")})
	res := mustRender(t, r, shop)
	spec := child(t, res, "web").Result.Spec
	if diff := cmp.Diff(map[string]any{"DB": "5432", "TAG": "v1"}, spec["env"]); diff != "" || spec["image"] != "3" {
		t.Errorf("spec of web = %v, want text", spec)
	}
	if got := res.Status.Outputs["url"]; got != "5432" {
		t.Errorf("output url = %v, want the text 5432", got)
	}
	if before.StableDigest != res.StableDigest {
		t.Error("the stable digest changed when db wrote its outputs")
	}
}

func TestCompositionStatusFollowsItsChildren(t *testing.T) {
	t.Parallel()
	cat := newCatalog(t, stackFiles())
	m := newMemory(cat)
	r := &render.Renderer{Catalog: cat, Project: render.Project{Name: "shop"}, Objects: m}
	shop := site(t, cat, `{"image": "web:1"}`, nil)
	m.putChild(t, "Database", "shop-db", map[string]any{"host": "db.local"}, readyTrue)
	m.putChild(t, "Service", "shop-web", map[string]any{"url": "http://shop"}, readyTrue)
	res := mustRender(t, r, shop)
	if res.Status.Ready.Status != object.ConditionTrue {
		t.Errorf("Ready = %+v, want True when every child is", res.Status.Ready)
	}
	if diff := cmp.Diff(map[string]any{"url": "http://shop"}, res.Status.Outputs); diff != "" {
		t.Errorf("outputs (-want +got):\n%s", diff)
	}

	// A child that is not ready keeps the parent from being ready.
	m.putChild(t, "Service", "shop-web", map[string]any{"url": "http://shop"}, map[string]any{"type": "Ready", "status": "False"})
	if res := mustRender(t, r, shop); res.Status.Ready.Status != object.ConditionFalse {
		t.Errorf("Ready = %+v, want False while web is not ready", res.Status.Ready)
	}
}

func TestAChildThatNeverReportsDoesNotHoldItsParent(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		// converge is set when the kind of web has one, and suspend is that of the Site.
		converge, suspend bool
		// db and web are the conditions Ready of the children, "" for none, by status
		// and reason, missing leaves web out, and unknown the host that db gives it.
		db, web          string
		missing, unknown bool
		want             string
	}{
		"a kind that never reports":                    {db: "True", want: "True"},
		"a kind that converges and has not reported":   {converge: true, db: "True", want: "False ChildrenNotReady"},
		"a child that is not there":                    {converge: true, db: "True", missing: true, want: "False ChildrenNotReady"},
		"a child that is not written yet":              {db: "True", missing: true, want: "True"},
		"a child that waits for a value":               {db: "True", unknown: true, missing: true, want: "False ChildrenNotReady"},
		"a stored child that waits for a value":        {db: "True", unknown: true, want: "False ChildrenNotReady"},
		"the other child is not ready":                 {db: "False Exited", want: "False ChildrenNotReady"},
		"one that never converges but reports":         {db: "True", web: "False Broken", want: "False ChildrenNotReady"},
		"stopped with its parent":                      {converge: true, suspend: true, db: "False Suspended", web: "False Suspended", want: "False Suspended"},
		"stopped with its parent, one is broken":       {converge: true, suspend: true, db: "False Suspended", web: "False Exited", want: "False ChildrenNotReady"},
		"stopped with its parent, one never reports":   {suspend: true, db: "False Suspended", want: "False Suspended"},
		"stopped by itself":                            {db: "False Suspended", want: "False ChildrenNotReady"},
		"stopped with its parent, which has not begun": {suspend: true, db: "True", want: "True"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			files := stackFiles()
			files["pkgs/stack/defs/site.yaml"] = strings.Replace(files["pkgs/stack/defs/site.yaml"], "            image: { type: string }\n", "            image: { type: string }\n            suspend: { type: boolean }\n", 1)
			if tt.converge {
				const def = "pkgs/web/defs/service.yaml"
				files[def] = strings.Replace(files[def], "  owner: { plugin: web }\n", "  owner: { plugin: web }\n  lifecycle: { converge: deploy }\n", 1)
			}
			cat := newCatalog(t, files)
			m := newMemory(cat)
			put := func(kind, name string, outputs map[string]any, ready string) {
				if ready == "" {
					m.putChild(t, kind, name, outputs)
					return
				}
				status, reason, _ := strings.Cut(ready, " ")
				m.putChild(t, kind, name, outputs, map[string]any{"type": "Ready", "status": status, "reason": reason})
			}
			host := map[string]any{"host": "db.local"}
			if tt.unknown {
				host = nil
			}
			put("Database", "shop-db", host, tt.db)
			if !tt.missing {
				put("Service", "shop-web", nil, tt.web)
			}
			r := &render.Renderer{Catalog: cat, Project: render.Project{Name: "shop"}, Objects: m}
			ready := mustRender(t, r, site(t, cat, fmt.Sprintf(`{"image": "web:1", "suspend": %t}`, tt.suspend), nil)).Status.Ready
			if got := strings.TrimSpace(string(ready.Status) + " " + ready.Reason); got != tt.want {
				t.Errorf("Ready = %s (%s), want %s", got, ready.Message, tt.want)
			}
		})
	}
}

func TestChangingOnlyAChildRaisesTheGenerationOfTheParent(t *testing.T) {
	t.Parallel()
	cat := newCatalog(t, stackFiles())
	s := openStore(t)
	r := render.Renderer{Catalog: cat, Project: render.Project{Name: "shop"}}
	shop := site(t, cat, `{"image": "web:1"}`, nil)
	rec := apply(t, s, r, render.Input{Object: shop, Owners: rootOwned(shop)}, shop)
	if rec.Object.Metadata.Generation != 1 || len(rec.Composed) != 2 {
		t.Fatalf("generation %d, composed %v", rec.Object.Metadata.Generation, rec.Composed)
	}
	// The same declaration changes nothing.
	if rec = apply(t, s, r, render.Input{Object: shop, Owners: rootOwned(shop)}, shop); rec.Object.Metadata.Generation != 1 {
		t.Fatalf("generation %d after the same apply, want 1", rec.Object.Metadata.Generation)
	}
	// An Overlay that targets only the parent's default size changes the
	// spec of db alone: the effective spec of the parent includes it.
	sized := site(t, cat, `{"image": "web:1", "size": 3}`, nil)
	in := render.Input{Object: sized, Owners: rootOwned(sized)}
	rec = apply(t, s, r, in, shop)
	if rec.Object.Metadata.Generation != 2 {
		t.Errorf("generation %d after the size of db changed, want 2", rec.Object.Metadata.Generation)
	}
}

func TestSlotUsersSeeTheOutputsOfTheInterface(t *testing.T) {
	t.Parallel()
	cat := newCatalog(t, stackFiles())
	mailer, err := cat.Kind("Mailer")
	if err != nil {
		t.Fatal(err)
	}
	iface, err := cat.Interface("notify.example.com/v1")
	if err != nil {
		t.Fatal(err)
	}
	im := mailer.Implementation(iface)
	self := map[string]any{
		"apiVersion": mailer.APIVersion(), "kind": "Mailer",
		"metadata": map[string]any{"name": "ops", "uid": "u", "labels": map[string]any{}, "annotations": map[string]any{}},
		"spec":     map[string]any{"to": "ops@example.com"},
		"status": map[string]any{
			"conditions": []any{map[string]any{"type": "Ready", "status": "True"}},
			"outputs":    map[string]any{"sent": json.Number("3")},
		},
	}
	got, err := im.Outputs(self)
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(map[string]any{"ready": true}, got); diff != "" {
		t.Errorf("outputs as the Interface shapes them (-want +got):\n%s", diff)
	}
}

func TestCompositionActionsDeriveTheirTraits(t *testing.T) {
	t.Parallel()
	cat := newCatalog(t, stackFiles())
	m := newMemory(cat)
	r := &render.Renderer{Catalog: cat, Project: render.Project{Name: "shop"}, Objects: m}

	// An empty slot counts as the heaviest traits of all.
	res := mustRender(t, r, site(t, cat, `{"image": "web:1"}`, nil))
	if diff := cmp.Diff(kinds.Worst(), res.Actions["deploy"].Traits); diff != "" {
		t.Errorf("traits of deploy with an empty slot (-want +got):\n%s", diff)
	}

	// With a Mailer in the slot, deploy is as heavy as the heavier of the
	// deploy of web and the mail of the Mailer.
	m.putRendered(t, "Mailer", "ops", map[string]render.Action{
		"mail": {Traits: kinds.Traits{Effect: kinds.EffectWrite, Reversibility: kinds.Irreversible, Idempotent: new(false), DryRun: new(false), Privilege: kinds.PrivilegeUser, RunsPrograms: new(true)}},
	})
	res = mustRender(t, r, site(t, cat, `{"image": "web:1", "notifier": "mailer/ops"}`, nil))
	want := kinds.Traits{Effect: kinds.EffectWrite, Reversibility: kinds.Irreversible, Idempotent: new(false), DryRun: new(false), Privilege: kinds.PrivilegeUser, RunsPrograms: new(true)}
	if diff := cmp.Diff(want, res.Actions["deploy"].Traits); diff != "" {
		t.Errorf("traits of deploy (-want +got):\n%s", diff)
	}
	if got := res.References; len(got) != 1 || got[0].Via != render.ViaSlot || got[0].Object.Name != "ops" {
		t.Errorf("references = %+v, want the slot notifier", got)
	}

	// The converge and delete of the parent derive from those of its
	// children; neither Service nor Database names any here.
	if res.Lifecycle != nil {
		t.Errorf("lifecycle = %v, want none, since no child converges or deletes", res.Lifecycle)
	}
}

func TestSlotRejectsAKindThatDoesNotImplementTheInterface(t *testing.T) {
	t.Parallel()
	cat := newCatalog(t, stackFiles())
	r := &render.Renderer{Catalog: cat, Project: render.Project{Name: "shop"}, Objects: newMemory(cat)}
	_, err := renderObject(t, r, site(t, cat, `{"image": "web:1", "notifier": "service/web"}`, nil))
	wantProblem(t, err, "/spec/notifier", "does not implement the Interface notify.example.com/v1")
}

func TestChildNamesThatAnotherObjectHasAreRejected(t *testing.T) {
	t.Parallel()
	cat := newCatalog(t, stackFiles())
	m := newMemory(cat)
	m.put(t, "Database", "shop-db", nil)
	r := &render.Renderer{Catalog: cat, Project: render.Project{Name: "shop"}, Objects: m}
	_, err := renderObject(t, r, site(t, cat, `{"image": "web:1"}`, nil))
	wantProblem(t, err, "/metadata/name", "another object already has that name")
}

func TestAPIContributionReachesTheChildren(t *testing.T) {
	t.Parallel()
	cat := newCatalog(t, stackFiles())
	r := &render.Renderer{Catalog: cat, Project: render.Project{Name: "shop"}, Objects: newMemory(cat)}
	shop := site(t, cat, `{"image": "web:1"}`, nil)
	owners := rootOwned(shop)
	owners.Spec["image"] = "mcp"
	p, err := r.Prepare(t.Context(), render.Input{Object: shop, Owners: owners})
	if err != nil {
		t.Fatal(err)
	}
	res, err := p.Render(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	web := child(t, res, "web")
	got := web.Result.APIContribution
	if len(got) != 1 || got[0].Ref == nil || got[0].Ref.Name != "shop" || got[0].Via == nil || got[0].Via.Field != "image" {
		t.Errorf("contribution of web = %+v, want the parent, through its field image", got)
	}
}

func TestCompositionLifecycleDerivesFromItsChildren(t *testing.T) {
	t.Parallel()
	files := stackFiles()
	// Service converges with deploy, which runs as root when its spec says
	// privileged; Database deletes irreversibly with drop.
	files["pkgs/web/defs/service.yaml"] = strings.Replace(files["pkgs/web/defs/service.yaml"],
		"  owner: { plugin: web }\n", "  owner: { plugin: web }\n  lifecycle: { converge: deploy }\n", 1)
	files["pkgs/web/defs/database.yaml"] = strings.Replace(files["pkgs/web/defs/database.yaml"],
		"  owner: { plugin: web }\n", "  owner: { plugin: web }\n  lifecycle: { delete: drop }\n  actions:\n    - { name: drop, traits: { effect: write, reversibility: irreversible, idempotent: true, privilege: user } }\n", 1)
	files["pkgs/stack/defs/site.yaml"] = strings.Replace(files["pkgs/stack/defs/site.yaml"],
		`spec: { image: "${self.spec.image}", host: "${db.status.outputs.host}" }`,
		`spec: { image: "${self.spec.image}", host: "${db.status.outputs.host}", privileged: "${self.spec.image == 'root'}" }`, 1)
	cat := newCatalog(t, files)
	r := &render.Renderer{Catalog: cat, Project: render.Project{Name: "shop"}, Objects: newMemory(cat)}

	res := mustRender(t, r, site(t, cat, `{"image": "web:1"}`, nil))
	converge := res.Lifecycle[render.LifecycleConverge]
	if converge.Privilege != kinds.PrivilegeUser || converge.Reversibility != kinds.Reversible {
		t.Errorf("converge = %+v, want the traits of deploy of web", converge)
	}
	del := res.Lifecycle[render.LifecycleDelete]
	if del.Reversibility != kinds.Irreversible {
		t.Errorf("delete = %+v, want the irreversible drop of db", del)
	}

	// The traitsWhen of a child follows the spec its template gives.
	res = mustRender(t, r, site(t, cat, `{"image": "root"}`, nil))
	if got := res.Lifecycle[render.LifecycleConverge].Privilege; got != kinds.PrivilegeRoot {
		t.Errorf("converge privilege = %s, want root once web is privileged", got)
	}
}

func TestCompositionOutputsThatFailMakeItNotReady(t *testing.T) {
	t.Parallel()
	cat := newCatalog(t, stackFiles())
	m := newMemory(cat)
	r := &render.Renderer{Catalog: cat, Project: render.Project{Name: "shop"}, Objects: m}
	m.putChild(t, "Database", "shop-db", map[string]any{"host": "db.local"}, readyTrue)
	// web has outputs, but not the url that composeStatus.outputs reads.
	m.putChild(t, "Service", "shop-web", map[string]any{}, readyTrue)
	res := mustRender(t, r, site(t, cat, `{"image": "web:1"}`, nil))
	ready := res.Status.Ready
	if ready.Status != object.ConditionFalse || ready.Reason != render.ReasonChildrenNotReady || !strings.Contains(ready.Message, "composeStatus.outputs") {
		t.Errorf("Ready = %+v, want False naming composeStatus.outputs", ready)
	}
	if res.Status.Outputs != nil {
		t.Errorf("outputs = %v, want none", res.Status.Outputs)
	}
}
