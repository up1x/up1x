package policy_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/expr"
	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/manifest"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/overlay"
	"github.com/up1x/up1x/kernel/policy"
	"github.com/up1x/up1x/kernel/render"
)

func evaluate(t *testing.T, e *env, s policy.Subject, req policy.Request) policy.Decision {
	t.Helper()
	d, err := e.set.Evaluate(s, req)
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	return d
}

func prompts(d policy.Decision) []string {
	var out []string
	for _, o := range d.Obligations {
		out = append(out, o.Prompt)
	}
	return out
}

func TestIrreversibleWithoutPolicyNeedsTheOwner(t *testing.T) {
	t.Parallel()
	e := mustLoad(t, "")
	d := evaluate(t, e, e.subject(t, e.service(t, "web", nil), nil, "remove"), owner)
	if d.Denied || len(d.Obligations) != 1 {
		t.Fatalf("decision = %+v", d)
	}
	o := d.Obligations[0]
	if len(o.Policies) != 0 || !slices.Equal(o.From, []string{"group:owner"}) || o.Prompt != policy.PromptIrreversible || !o.SelfApprove || o.ExpiresIn != policy.DefaultExpiresIn {
		t.Errorf("obligation = %+v", o)
	}
	if d := evaluate(t, e, e.subject(t, e.service(t, "web", nil), nil, "deploy"), owner); d.Denied || len(d.Obligations) != 0 {
		t.Errorf("a reversible write = %+v", d)
	}
}

func TestRequireDoesNotDropTheIrreversibleDefault(t *testing.T) {
	t.Parallel()
	e := mustLoad(t, "policies:\n  - { name: finance, kind: Service, approve: finance }\n")
	d := evaluate(t, e, e.subject(t, e.service(t, "web", nil), nil, "remove"), owner)
	if got := prompts(d); len(got) != 2 || got[1] != policy.PromptIrreversible {
		t.Fatalf("prompts = %v", got)
	}
	if !slices.Equal(d.Obligations[0].From, []string{"group:finance"}) || !slices.Equal(d.Obligations[0].Policies, []string{"finance"}) {
		t.Errorf("require = %+v", d.Obligations[0])
	}
}

func TestAllowThatNamesTheActionDropsTheDefault(t *testing.T) {
	t.Parallel()
	e := mustLoad(t, "policies:\n  - { name: free, kind: Service, action: remove, allow: true }\n  - { name: kind-only, kind: Service, allow: true }\n")
	if d := evaluate(t, e, e.subject(t, e.service(t, "web", nil), nil, "remove"), owner); len(d.Obligations) != 0 {
		t.Errorf("decision = %+v", d)
	}
	e = mustLoad(t, "policies:\n  - { name: kind-only, kind: Service, allow: true }\n")
	if d := evaluate(t, e, e.subject(t, e.service(t, "web", nil), nil, "remove"), owner); len(d.Obligations) != 1 {
		t.Errorf("an allow of the kind alone freed an irreversible action: %+v", d)
	}
}

func TestInterfaceActionMatchesTheImplementor(t *testing.T) {
	t.Parallel()
	e := mustLoad(t, "policies:\n  - name: no-send\n    kind: notify.up1x.dev/Notifier\n    action: send\n    deny: no notifications\n")
	ch := kerneltest.Object(t, e.ws.Catalog, "telegram.example.dev/TelegramChannel", "ops", `{"chat": "x"}`)
	res, err := kerneltest.Render(t, e.renderer, render.Input{Object: ch, Owners: kerneltest.RootOwned(ch)})
	if err != nil {
		t.Fatal(err)
	}
	s, err := policy.SubjectOf(policy.Target{Object: ch, Result: res, DeclaredBy: render.FieldManagerRootFiles}, "send-message", &kinds.RunImplements{Interface: "notify.up1x.dev/v1", Action: "send"})
	if err != nil {
		t.Fatal(err)
	}
	if d := evaluate(t, e, s, owner); !d.Denied || d.DeniedBy != "no-send" {
		t.Errorf("decision = %+v", d)
	}
}

func TestMissingMapKeyInWhenDenies(t *testing.T) {
	t.Parallel()
	e := mustLoad(t, "policies:\n  - { name: by-team, kind: Service, if: \"object.metadata.labels['team'] == 'ops'\", allow: true }\n")
	_, err := e.set.Evaluate(e.subject(t, e.service(t, "web", nil), nil, "deploy"), owner)
	if _, ok := errors.AsType[*policy.Error](err); !ok {
		t.Fatalf("Evaluate = %v, want a *policy.Error", err)
	}
}

func TestLabelsWrittenThroughTheAPINeverAllow(t *testing.T) {
	t.Parallel()
	for _, root := range []string{
		"policies:\n  - { name: safe, kind: Service, action: remove, labels: { safe: \"true\" }, allow: true }\n",
		"policies:\n  - { name: safe, kind: Service, action: remove, if: \"object.metadata.labels[?'safe'].orValue('') == 'true'\", allow: true }\n",
	} {
		e := mustLoad(t, root)
		obj := e.service(t, "web", map[string]string{"safe": "true"})
		byAgent := kerneltest.RootOwned(obj)
		byAgent.Labels["safe"] = "api/agent"
		if d := evaluate(t, e, e.subject(t, obj, &byAgent, "remove"), owner); len(d.Obligations) != 1 {
			t.Errorf("%s: a label of the API freed the Run: %+v", root, d)
		}
		byPackage := kerneltest.OwnedBy(obj, "package/web")
		s := e.subject(t, obj, &byPackage, "remove")
		if d := evaluate(t, e, s, owner); len(d.Obligations) != 1 {
			t.Errorf("%s: a label of a Package freed the Run: %+v", root, d)
		}
		if d := evaluate(t, e, e.subject(t, obj, nil, "remove"), owner); len(d.Obligations) != 0 {
			t.Errorf("%s: a label of the root files did not free the Run: %+v", root, d)
		}
	}
}

func TestLabelsWrittenThroughTheAPIStillDeny(t *testing.T) {
	t.Parallel()
	e := mustLoad(t, "policies:\n  - { name: frozen, kind: Service, labels: { frozen: \"yes\" }, deny: frozen }\n")
	obj := e.service(t, "web", map[string]string{"frozen": "yes"})
	byAgent := kerneltest.RootOwned(obj)
	byAgent.Labels["frozen"] = "api/agent"
	if d := evaluate(t, e, e.subject(t, obj, &byAgent, "deploy"), owner); !d.Denied {
		t.Errorf("decision = %+v", d)
	}
}

func TestSpecWrittenThroughTheAPIIgnoresAllow(t *testing.T) {
	t.Parallel()
	e := mustLoad(t, "policies:\n  - { name: free, kind: Service, action: remove, allow: true }\n")
	obj := kerneltest.Object(t, e.ws.Catalog, "web.example.com/Service", "web", `{"image": "nginx", "env": {"X": "1"}}`)
	viaAPI := kerneltest.RootOwned(obj)
	viaAPI.Spec["env"] = "api/agent"
	if d := evaluate(t, e, e.subject(t, obj, &viaAPI, "remove"), owner); len(d.Obligations) != 1 {
		t.Errorf("env written through the API kept allow: %+v", d)
	}
	ov := policyOverlay(t, e, obj)
	if d := evaluate(t, e, ov, owner); len(d.Obligations) != 1 {
		t.Errorf("an Overlay of the API kept allow: %+v", d)
	}
}

// policyOverlay returns the subject of remove on obj patched by an Overlay
// written through the API.
func policyOverlay(t *testing.T, e *env, obj object.Object) policy.Subject {
	t.Helper()
	patch := overlay.Applied{Name: "agent-patch", Origin: overlay.OriginAPI, Spec: []string{"image"}}
	res, err := kerneltest.Render(t, e.renderer, render.Input{Object: obj, Owners: kerneltest.RootOwned(obj), Overlays: []overlay.Applied{patch}})
	if err != nil {
		t.Fatal(err)
	}
	s, err := policy.SubjectOf(policy.Target{Object: obj, Result: res, DeclaredBy: render.FieldManagerRootFiles}, "remove", nil)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// siteTree renders the Site shop, whose Database has no outputs yet, and
// returns the nodes of its converge: the parent and each child.
func siteTree(t *testing.T, e *env) []policy.Node {
	const name = "shop"
	t.Helper()
	site := kerneltest.Object(t, e.ws.Catalog, "shop.example.com/Site", name, `{"image": "nginx"}`)
	res, err := kerneltest.Render(t, e.renderer, render.Input{Object: site, Owners: kerneltest.RootOwned(site)})
	if err != nil {
		t.Fatalf("render the Site: %v", err)
	}
	parent, err := policy.SubjectOf(policy.Target{Object: site, Result: res, DeclaredBy: render.FieldManagerRootFiles}, render.LifecycleConverge, nil)
	if err != nil {
		t.Fatal(err)
	}
	nodes := []policy.Node{{Name: name, Subject: parent, Context: res}}
	for _, c := range res.Children {
		s, err := policy.ChildSubject(parent, c, "deploy")
		if err != nil {
			t.Fatal(err)
		}
		nodes = append(nodes, policy.Node{Name: c.ID, Subject: s, Context: c.Result})
	}
	return nodes
}

func TestNamesMatchTheSameDirectlyAndThroughAChild(t *testing.T) {
	t.Parallel()
	e := mustLoad(t, "")
	e2 := mustLoadPolicy(t, "names: [service/shop-web]", "require", "require: { input: { type: approval, from: [group:ops] } }")
	direct := evaluate(t, e2, e2.subject(t, e2.service(t, "shop-web", nil), nil, "deploy"), owner)
	tree, err := e2.set.EvaluateTree(siteTree(t, e2), owner)
	if err != nil {
		t.Fatal(err)
	}
	if len(direct.Obligations) != 1 || len(tree.Obligations) != 1 || !slices.Equal(direct.Obligations[0].From, tree.Obligations[0].From) {
		t.Errorf("direct %+v, through the child %+v", direct, tree)
	}
	if len(tree.Contexts) != 3 {
		t.Errorf("contexts = %v", tree.Contexts)
	}
	_ = e
}

func TestAllowOfTheParentNameDoesNotFreeAChild(t *testing.T) {
	t.Parallel()
	e := mustLoadPolicy(t, "names: [site/shop]", "allow", "")
	f := mustLoad(t, "policies:\n  - { name: ops, kind: Service, approve: ops }\n")
	f.set.Policies = append(f.set.Policies, e.set.Policies...)
	tree, err := f.set.EvaluateTree(siteTree(t, f), owner)
	if err != nil {
		t.Fatal(err)
	}
	if len(tree.Obligations) != 1 {
		t.Errorf("tree = %+v", tree)
	}
}

func TestDenyOfAChildDeniesTheTree(t *testing.T) {
	t.Parallel()
	e := mustLoad(t, "policies:\n  - { name: no-db, kind: Database, deny: no databases }\n")
	tree, err := e.set.EvaluateTree(siteTree(t, e), owner)
	if err != nil || !tree.Denied || tree.Node != "db" || tree.DeniedBy != "no-db" {
		t.Errorf("tree = %+v, %v", tree, err)
	}
}

// mustLoadPolicy loads a workspace with one Policy manifest named p whose
// match writes match, whose decision is decision, and with more fields.
func mustLoadPolicy(t *testing.T, match, decision, more string) *env {
	t.Helper()
	m := "apiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: p }\nspec:\n  match: { " + match + " }\n  decision: " + decision + "\n"
	if more != "" {
		m += "  " + more + "\n"
	}
	e, err := load(t, "", map[string]string{"policy-p.yaml": m})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return e
}

func TestPolicyOnAValueNotKnownYetNeedsRuntime(t *testing.T) {
	t.Parallel()
	e := mustLoad(t, "policies:\n  - { name: by-host, kind: Service, if: \"object.spec.host == 'db.local'\", approve: ops }\n")
	_, err := e.set.EvaluateTree(siteTree(t, e), owner)
	pe, ok := errors.AsType[*policy.Error](err)
	if !ok || pe.Reason != policy.ReasonPolicyNeedsRuntimeValue {
		t.Fatalf("EvaluateTree = %v, want %s", err, policy.ReasonPolicyNeedsRuntimeValue)
	}
}

func TestShortFormKindList(t *testing.T) {
	t.Parallel()
	e := mustLoad(t, "policies:\n  - { name: both, kind: [Service, Database], when: write, deny: no }\n")
	if d := evaluate(t, e, e.subject(t, e.service(t, "web", nil), nil, "deploy"), owner); !d.Denied {
		t.Error("Service not matched")
	}
	db := kerneltest.Object(t, e.ws.Catalog, "web.example.com/Database", "db", `{"size": 1}`)
	if d := evaluate(t, e, e.subject(t, db, nil, "deploy"), owner); !d.Denied {
		t.Error("Database not matched")
	}
}

func TestShortFormApproveOwnerAsksTheOwnerGroup(t *testing.T) {
	t.Parallel()
	e := mustLoad(t, "policies:\n  - { name: ask, kind: Service, approve: owner }\n")
	d := evaluate(t, e, e.subject(t, e.service(t, "web", nil), nil, "deploy"), owner)
	if len(d.Obligations) != 1 || !slices.Equal(d.Obligations[0].From, []string{"group:owner"}) {
		t.Errorf("decision = %+v", d)
	}
}

func TestWhenWriteMatchesAnIrreversibleAction(t *testing.T) {
	t.Parallel()
	e := mustLoad(t, "policies:\n  - { name: w, kind: Service, when: write, deny: no writes }\n")
	if d := evaluate(t, e, e.subject(t, e.service(t, "web", nil), nil, "remove"), owner); !d.Denied {
		t.Errorf("decision = %+v", d)
	}
	if d := evaluate(t, e, e.subject(t, e.service(t, "web", nil), nil, "status"), owner); d.Denied {
		t.Errorf("a read was denied: %+v", d)
	}
}

func TestShortFormErrors(t *testing.T) {
	t.Parallel()
	secret := "apiVersion: up1x.dev/v1alpha1\nkind: Secret\nmetadata: { name: s }\nspec: { source: store }\n"
	wantLoadError(t, "policies:\n  - file: ops/rules.yaml\n", map[string]string{"ops/rules.yaml": secret}, "Policies only")
	wantLoadError(t, "policies:\n  - { name: x, kind: Service, \"on\": write, deny: no }\n", nil, "on is not a key")
	wantLoadError(t, "policies:\n  - { name: x, kind: Service, color: red, deny: no }\n", nil, "unknown key")
	wantLoadError(t, "policies:\n  - { name: x, kind: Service, deny: no, allow: true }\n", nil, "exactly one")
	wantLoadError(t, "policies:\n  - { name: x, kind: Nope, deny: no }\n", nil, "Nope")
	wantLoadError(t, "policies:\n  - { name: x, kind: Service, action: fly, deny: no }\n", nil, "fly")
	wantLoadError(t, "policies:\n  - { name: x, kind: Service, via: email, deny: no }\n", nil, "/spec/match/surfaces/0")
}

func TestRequireOfTextOrFromAnAgentIsRefused(t *testing.T) {
	t.Parallel()
	e := mustLoad(t, "")
	for _, input := range []string{
		`{"type": "text", "from": ["group:owner"]}`,
		`{"type": "approval", "from": ["agent:budi"]}`,
	} {
		obj := object.Object{
			APIVersion: kinds.APIVersion, Kind: kinds.Policy, Metadata: object.Meta{Name: "p"},
			Spec: kerneltest.Map(t, `{"decision": "require", "require": {"input": `+input+`}}`),
		}
		if err := kinds.Validate(obj); err == nil {
			t.Errorf("the kind schema accepted %s", input)
		}
		src := policy.Sources{Project: e.ws.Project, Manifests: []manifest.Manifest{manifest.New(obj, manifest.Source{})}, Packages: e.ws.Packages}
		if _, err := policy.Load(e.ws.Catalog, src, expr.Options{}); err == nil {
			t.Errorf("Load accepted %s", input)
		}
	}
}

func TestPackageProposalIsActiveOnlyWhenReferred(t *testing.T) {
	t.Parallel()
	e := mustLoad(t, "")
	if d := evaluate(t, e, e.subject(t, e.service(t, "web", nil), nil, "remove"), owner); d.Denied {
		t.Error("a proposal not referred to is active")
	}
	e = mustLoad(t, "policies:\n  - package: web/no-remove\n")
	if d := evaluate(t, e, e.subject(t, e.service(t, "web", nil), nil, "remove"), owner); !d.Denied || d.DeniedBy != "web/no-remove" {
		t.Errorf("decision = %+v", d)
	}
	if e.set.Proposals["web/no-remove"] == "" {
		t.Error("the digest of the proposal is not kept")
	}
}

func TestAgentDefaultsPerProfile(t *testing.T) {
	t.Parallel()
	e := mustLoad(t, "")
	write := e.subject(t, e.service(t, "web", nil), nil, "deploy")
	irrev := e.subject(t, e.service(t, "web", nil), nil, "remove")
	root := e.subject(t, e.service(t, "web", nil), nil, "tune")
	if d := evaluate(t, e, write, agent); d.Denied || len(d.Obligations) != 0 {
		t.Errorf("local, agent write = %+v", d)
	}
	if d := evaluate(t, e, irrev, agent); d.Denied || len(d.Obligations) != 1 {
		t.Errorf("local, agent irreversible = %+v", d)
	}
	if d := evaluate(t, e, root, agent); d.Denied || len(d.Obligations) != 1 {
		t.Errorf("local, agent root = %+v", d)
	}

	s := mustLoad(t, "project: { name: shop, profile: serve }\n")
	if s.set.Project.Profile != kinds.ProfileServe {
		t.Fatalf("profile = %q", s.set.Project.Profile)
	}
	write = s.subject(t, s.service(t, "web", nil), nil, "deploy")
	irrev = s.subject(t, s.service(t, "web", nil), nil, "remove")
	if d := evaluate(t, s, write, agent); d.Denied || len(d.Obligations) != 1 || d.Obligations[0].SelfApprove {
		t.Errorf("serve, agent write = %+v", d)
	}
	if d := evaluate(t, s, irrev, agent); !d.Denied {
		t.Errorf("serve, agent irreversible = %+v", d)
	}
	f := mustLoad(t, "project: { name: shop, profile: serve }\npolicies:\n  - { name: bot, kind: Service, by: \"agent:budi\", when: irreversible, allow: true }\n")
	irrev = f.subject(t, f.service(t, "web", nil), nil, "remove")
	if d := evaluate(t, f, irrev, agent); d.Denied || len(d.Obligations) != 0 {
		t.Errorf("serve, agent irreversible with allow = %+v", d)
	}
}

func TestRequiresWithTheSameFromMerge(t *testing.T) {
	t.Parallel()
	e := mustLoad(t, "policies:\n"+
		"  - { name: a, kind: Service, approve: { from: [lead], quorum: 1, expiresIn: 4h } }\n"+
		"  - { name: b, kind: Service, approve: { from: [lead], quorum: 2, expiresIn: 1h } }\n")
	d := evaluate(t, e, e.subject(t, e.service(t, "web", nil), nil, "deploy"), owner)
	if len(d.Obligations) != 1 {
		t.Fatalf("obligations = %+v", d.Obligations)
	}
	o := d.Obligations[0]
	if o.Quorum != 2 || o.ExpiresIn != time.Hour || !slices.Equal(o.Policies, []string{"a", "b"}) {
		t.Errorf("merged = %+v", o)
	}
}

func TestDryRunIsJudgedAsRead(t *testing.T) {
	t.Parallel()
	e := mustLoad(t, "policies:\n  - { name: w, kind: Service, when: write, deny: no }\n  - { name: d, kind: Service, action: deploy, dryRun: true, approve: ops }\n")
	req := owner
	req.DryRun = true
	d := evaluate(t, e, e.subject(t, e.service(t, "web", nil), nil, "remove"), req)
	if d.Denied || len(d.Obligations) != 0 {
		t.Errorf("dry run of remove = %+v", d)
	}
	if d := evaluate(t, e, e.subject(t, e.service(t, "web", nil), nil, "deploy"), req); len(d.Obligations) != 1 {
		t.Errorf("a Policy for dry runs did not match: %+v", d)
	}
}

func TestDigestFollowsPoliciesAndProject(t *testing.T) {
	t.Parallel()
	a := mustLoad(t, "policies:\n  - { name: a, kind: Service, approve: ops }\n")
	b := mustLoad(t, "policies:\n  - { name: a, kind: Service, approve: lead }\n")
	c := mustLoad(t, "groups: { ops: [user:ani] }\npolicies:\n  - { name: a, kind: Service, approve: ops }\n")
	if a.set.Digest() == b.set.Digest() || a.set.Digest() == c.set.Digest() || a.set.Digest() == "" {
		t.Error("the digest did not follow the Policies or the groups")
	}
}

func TestAPolicyMayNameTheSurfaceOfATUI(t *testing.T) {
	t.Parallel()
	mustLoad(t, "policies:\n  - { name: x, kind: Service, when: write, via: tui, deny: no }\n")
}
