package policy_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/expr"
	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/manifest"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/overlay"
	"github.com/up1x/up1x/kernel/policy"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/store"
)

func evaluate(t *testing.T, e *env, s policy.Subject, req policy.Request) policy.Decision {
	t.Helper()
	d, err := e.set.Evaluate(s, req)
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	return d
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

func TestARunAsksEachPartyOnce(t *testing.T) {
	t.Parallel()
	type ask = policy.Obligation
	policies := func(items ...[3]string) string {
		out := ""
		for _, it := range items {
			out += "---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: " + it[0] + " }\n" +
				"spec: { match: { kinds: [web.example.com/Service] }, decision: require, message: \"" + it[2] + "\", require: { input: { type: approval, " + it[1] + " } } }\n"
		}
		return out
	}
	for name, tt := range map[string]struct {
		policies      string
		local, server []ask
	}{
		"a require of the owner and the default": {
			policies([3]string{"mine", "from: [\"group:owner\"]"}),
			[]ask{{Policies: []string{"mine"}, From: []string{"group:owner"}, Quorum: 1, SelfApprove: true, ExpiresIn: 24 * time.Hour, Prompt: policy.PromptIrreversible}},
			[]ask{{Policies: []string{"mine"}, From: []string{"group:owner"}, Quorum: 1, ExpiresIn: 24 * time.Hour, Prompt: policy.PromptIrreversible}},
		},
		"a require of others, which does not drop the default": {
			policies([3]string{"money", "from: [\"group:finance\"], quorum: 2, expiresIn: 1h", "This costs."}),
			[]ask{{Policies: []string{"money"}, From: []string{"group:finance", "group:owner"}, Quorum: 2, SelfApprove: true, ExpiresIn: time.Hour, Prompt: "This costs."}},
			[]ask{
				{Policies: []string{"money"}, From: []string{"group:finance"}, Quorum: 2, ExpiresIn: time.Hour, Prompt: "This costs."},
				{From: []string{"group:owner"}, Quorum: 1, ExpiresIn: 24 * time.Hour, Prompt: policy.PromptIrreversible},
			},
		},
		"two requires of the owner": {
			policies([3]string{"a", "from: [\"group:owner\"], selfApprove: true", "First."}, [3]string{"b", "from: [\"group:owner\"], expiresIn: 2h", "Second."}),
			[]ask{{Policies: []string{"a", "b"}, From: []string{"group:owner"}, Quorum: 1, SelfApprove: true, ExpiresIn: 2 * time.Hour, Prompt: "First.\nSecond."}},
			[]ask{{Policies: []string{"a", "b"}, From: []string{"group:owner"}, Quorum: 1, ExpiresIn: 2 * time.Hour, Prompt: "First.\nSecond."}},
		},
	} {
		for _, server := range []bool{false, true} {
			e := mustLoad(t, tt.policies)
			want := tt.local
			if server {
				want = tt.server
				if err := e.set.OnServer(); err != nil {
					t.Fatal(err)
				}
			}
			s := e.subject(t, e.service(t, "web", nil), nil, "remove")
			d := evaluate(t, e, s, owner)
			if diff := cmp.Diff(want, d.Obligations); diff != "" {
				t.Errorf("%s, on a server %t (-want +got):\n%s", name, server, diff)
			}
			// A tree of the one node asks the same.
			tree, err := e.set.EvaluateTree([]policy.Node{{Name: ".", Subject: s}, {Name: "web", Subject: s}}, owner)
			if diff := cmp.Diff(want, tree.Obligations); err != nil || diff != "" {
				t.Errorf("%s in a tree, on a server %t: %v (-want +got):\n%s", name, server, err, diff)
			}
		}
	}
}

func TestTheProfileServeOfALocalKernelAsksOnceToo(t *testing.T) {
	t.Parallel()
	e := mustLoad(t, "project: { name: shop, profile: serve }\npolicies:\n  - { name: finance, kind: Service, approve: finance }\n")
	d := evaluate(t, e, e.subject(t, e.service(t, "web", nil), nil, "remove"), owner)
	if len(d.Obligations) != 1 || !slices.Equal(d.Obligations[0].From, []string{"group:finance", "group:owner"}) || d.Obligations[0].SelfApprove {
		t.Errorf("obligations = %+v, want one of both", d.Obligations)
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
	s, err := policy.SubjectOf(policy.Target{Object: ch, Result: res, Owners: kerneltest.RootOwned(ch)}, "send-message", &kinds.RunImplements{Interface: "notify.up1x.dev/v1", Action: "send"})
	if err != nil {
		t.Fatal(err)
	}
	if d := evaluate(t, e, s, owner); !d.Denied || d.DeniedBy != "no-send" {
		t.Errorf("decision = %+v", d)
	}
}

func TestMissingMapKeyInWhenDenies(t *testing.T) {
	t.Parallel()
	e := mustLoad(t, "policies:\n  - { name: by-team, kind: Service, when: \"object.metadata.labels['team'] == 'ops'\", allow: true }\n")
	_, err := e.set.Evaluate(e.subject(t, e.service(t, "web", nil), nil, "deploy"), owner)
	if _, ok := errors.AsType[*policy.Error](err); !ok {
		t.Fatalf("Evaluate = %v, want a *policy.Error", err)
	}
}

func TestNoPolicySeesWhetherItsTargetIsObserved(t *testing.T) {
	t.Parallel()
	const seen = "policies:\n  - { name: seen, kind: Service, when: \"'up1x.dev/ownership' in object.metadata.annotations || object.metadata.annotations != {'note': 'x'}\", %s }\n"
	for _, decision := range []string{"deny: seen", "allow: true"} {
		e := mustLoad(t, fmt.Sprintf(seen, decision))
		obj := e.service(t, "web", nil)
		obj.Metadata.Annotations = map[string]string{"note": "x", object.AnnotationOwnership: "observed"}
		if d := evaluate(t, e, e.subject(t, obj, nil, "remove"), owner); d.Denied || len(d.Obligations) != 1 {
			t.Errorf("%s: decision = %+v, want the annotation not seen", decision, d)
		}
	}
}

func TestLabelsWrittenThroughTheAPINeverAllow(t *testing.T) {
	t.Parallel()
	for _, root := range []string{
		"policies:\n  - { name: safe, kind: Service, action: remove, labels: { safe: \"true\" }, allow: true }\n",
		"policies:\n  - { name: safe, kind: Service, action: remove, when: \"object.metadata.labels[?'safe'].orValue('') == 'true'\", allow: true }\n",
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

func TestAnAllowFreesABuiltInObjectOnlyByItsName(t *testing.T) {
	t.Parallel()
	obj := kerneltest.Object(t, mustLoad(t, "").ws.Catalog, "web.example.com/Service", "web", `{"image": "nginx"}`)
	obj.Metadata.Labels = map[string]string{"safe": "true"}
	of := func(edit func(o *store.Owners)) *store.Owners {
		o := kerneltest.OwnedBy(obj, "package/web")
		if edit != nil {
			edit(&o)
		}
		return &o
	}
	const named = "names: [service/web], actions: [remove]"
	const byLabel = "when: \"object.metadata.labels[?'safe'].orValue('') == 'true'\""
	for name, tt := range map[string]struct {
		match, more string
		owners      *store.Owners
		free        bool
	}{
		"by its name":                               {match: named, owners: of(nil), free: true},
		"by the name of another":                    {match: "names: [service/api], actions: [remove]", owners: of(nil)},
		"by its kind":                               {match: "kinds: [web.example.com/Service], actions: [remove]", owners: of(nil)},
		"by its name and a label of the Package":    {match: named + ", labels: { safe: \"true\" }", owners: of(nil)},
		"by its name and such a label in when":      {match: named, more: byLabel, owners: of(nil)},
		"by its name and a label of the root files": {match: named + ", labels: { safe: \"true\" }", owners: of(func(o *store.Owners) { o.Labels["safe"] = render.FieldManagerRootFiles }), free: true},
		"by its name, with an env of the API":       {match: named, owners: of(func(o *store.Owners) { o.Spec["image"] = "api/agent" })},
		"by its name, declared through the API":     {match: named, owners: of(func(o *store.Owners) { o.Object = "api/agent" })},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := mustLoadPolicy(t, tt.match, "allow", tt.more)
			if d := evaluate(t, e, e.subject(t, obj, tt.owners, "remove"), owner); (len(d.Obligations) == 0) != tt.free || d.Denied {
				t.Errorf("decision = %+v, want it freed %v", d, tt.free)
			}
		})
	}
}

func TestAnAllowOfTheKindFreesABuiltInObjectWithoutASpec(t *testing.T) {
	t.Parallel()
	e := mustLoad(t, "policies:\n  - { name: free, kind: Service, action: remove, allow: true }\n")
	obj := kerneltest.Object(t, e.ws.Catalog, "web.example.com/Service", "web", `{}`)
	owners := kerneltest.OwnedBy(obj, "package/web")
	if d := evaluate(t, e, e.subject(t, obj, &owners, "remove"), owner); len(d.Obligations) != 0 {
		t.Errorf("decision = %+v, want it freed: the Package declares nothing of its spec", d)
	}
}

func TestAnAllowFreesTheChildrenOfABuiltInCompositionByTheirNames(t *testing.T) {
	t.Parallel()
	const irreversible = "traits: [{ kind: web.example.com/Service, action: deploy, set: { reversibility: irreversible } }]\n"
	for match, free := range map[string]bool{
		"names: [service/shop-web], actions: [deploy]":        true,
		"names: [site/shop], actions: [deploy]":               false,
		"kinds: [web.example.com/Service], actions: [deploy]": false,
	} {
		e, err := load(t, irreversible, map[string]string{"policy-p.yaml": "apiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: p }\nspec: { match: { " + match + " }, decision: allow }\n"})
		if err != nil {
			t.Fatal(err)
		}
		tree, err := e.set.EvaluateTree(siteTreeOf(t, e, "package/shop"), owner)
		// The parent, which is as irreversible, asks for itself.
		if _, asks := tree.Requires["web"]; err != nil || asks == free {
			t.Errorf("%s: tree = %+v, %v; want the child web freed %v", match, tree, err, free)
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
	s, err := policy.SubjectOf(policy.Target{Object: obj, Result: res, Owners: kerneltest.RootOwned(obj)}, "remove", nil)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// siteTree renders the Site shop, whose Database has no outputs yet, and
// returns the nodes of its converge: the parent and each child.
func siteTree(t *testing.T, e *env) []policy.Node {
	t.Helper()
	return siteTreeOf(t, e, render.FieldManagerRootFiles)
}

// siteTreeOf is siteTree of a Site that the field manager by declares.
func siteTreeOf(t *testing.T, e *env, by string) []policy.Node {
	const name = "shop"
	t.Helper()
	site := kerneltest.Object(t, e.ws.Catalog, "shop.example.com/Site", name, `{"image": "nginx"}`)
	res, err := kerneltest.Render(t, e.renderer, render.Input{Object: site, Owners: kerneltest.OwnedBy(site, by)})
	if err != nil {
		t.Fatalf("render the Site: %v", err)
	}
	parent, err := policy.SubjectOf(policy.Target{Object: site, Result: res, Owners: kerneltest.OwnedBy(site, by), FromCommandLine: by == "cli"}, render.LifecycleConverge, nil)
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
	e := mustLoad(t, "policies:\n  - { name: by-host, kind: Service, when: \"object.spec.host == 'db.local'\", approve: ops }\n")
	_, err := e.set.EvaluateTree(siteTree(t, e), owner)
	pe, ok := errors.AsType[*policy.Error](err)
	if !ok || pe.Reason != policy.ReasonPolicyNeedsRuntimeValue {
		t.Fatalf("EvaluateTree = %v, want %s", err, policy.ReasonPolicyNeedsRuntimeValue)
	}
}

func TestShortFormKindList(t *testing.T) {
	t.Parallel()
	e := mustLoad(t, "policies:\n  - { name: both, kind: [Service, Database], effect: write, deny: no }\n")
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

func TestEffectWriteMatchesAnIrreversibleAction(t *testing.T) {
	t.Parallel()
	e := mustLoad(t, "policies:\n  - { name: w, kind: Service, effect: write, deny: no writes }\n")
	if d := evaluate(t, e, e.subject(t, e.service(t, "web", nil), nil, "remove"), owner); !d.Denied {
		t.Errorf("decision = %+v", d)
	}
	if d := evaluate(t, e, e.subject(t, e.service(t, "web", nil), nil, "status"), owner); d.Denied {
		t.Errorf("a read was denied: %+v", d)
	}
}

func TestShortFormTakesAListOfEffectsAndReversibilities(t *testing.T) {
	t.Parallel()
	e := mustLoad(t, "policies:\n  - { name: e, kind: Service, effect: [none, write], deny: no }\n")
	r := mustLoad(t, "policies:\n  - { name: r, kind: Service, reversibility: [compensable, irreversible], deny: no }\n")
	for _, tt := range []struct {
		action                  string
		byEffect, reversibility bool
	}{{"status", false, false}, {"deploy", true, false}, {"remove", true, true}} {
		if d := evaluate(t, e, e.subject(t, e.service(t, "web", nil), nil, tt.action), owner); d.Denied != tt.byEffect {
			t.Errorf("%s: effect [none, write] denies %t, want %t", tt.action, d.Denied, tt.byEffect)
		}
		if d := evaluate(t, r, r.subject(t, r.service(t, "web", nil), nil, tt.action), owner); d.Denied != tt.reversibility {
			t.Errorf("%s: reversibility [compensable, irreversible] denies %t, want %t", tt.action, d.Denied, tt.reversibility)
		}
	}
}

func TestShortFormErrors(t *testing.T) {
	t.Parallel()
	secret := "apiVersion: up1x.dev/v1alpha1\nkind: Secret\nmetadata: { name: s }\nspec: { source: store }\n"
	wantLoadError(t, "policies:\n  - file: ops/rules.yaml\n", map[string]string{"ops/rules.yaml": secret}, "Policies only")
	wantLoadError(t, "policies:\n  - { name: x, kind: Service, \"on\": write, deny: no }\n", nil, "on is not a key of a policy; write a CEL condition under when")
	wantLoadError(t, "policies:\n  - { name: x, kind: Service, if: \"true\", deny: no }\n", nil, `unknown key "if"`)
	wantLoadError(t, "policies:\n  - { name: x, kind: Service, when: write, deny: no }\n", nil, "undeclared reference to 'write'")
	wantLoadError(t, "policies:\n  - { name: x, kind: Service, when: object.metadata.name, deny: no }\n", nil, "when gives a string, not a bool")
	wantLoadError(t, "policies:\n  - { name: x, kind: Service, when: true, deny: no }\n", nil, "when is a CEL condition")
	wantLoadError(t, "policies:\n  - { name: x, kind: Service, effect: irreversible, deny: no }\n", nil, "/spec/match/traits/effect/0")
	wantLoadError(t, "policies:\n  - { name: x, kind: Service, reversibility: [write], deny: no }\n", nil, "/spec/match/traits/reversibility/0")
	wantLoadError(t, "policies:\n  - { name: x, kind: Service, effect: [], deny: no }\n", nil, "effect is one value or a list of them")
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

func TestTheProfileSaysWhatARunAsksForWithoutAPolicy(t *testing.T) {
	t.Parallel()
	allow := func(name, by, more string) string {
		if by != "" {
			by = "principals: [\"" + by + "\"], "
		}
		return "---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: " + name + " }\nspec: { match: { " + by + more + " }, decision: allow }\n"
	}
	irreversible, root := "traits: { reversibility: [irreversible] }", "traits: { privilege: [root] }"
	// What an approval asks for: whom, and whether whoever asked for the Run
	// may give it.
	const none, denied, theOwner, anotherOwner, anyone = "", "denied", "group:owner self", "group:owner", " self"
	for name, tt := range map[string]struct {
		req          policy.Request
		action       string
		allow        string
		local, serve string
	}{
		"a user, write":                                     {owner, "deploy", "", none, none},
		"a user, irreversible":                              {owner, "remove", "", theOwner, anotherOwner},
		"a user, irreversible, allowed":                     {owner, "remove", allow("a", "", irreversible), none, none},
		"a user, root":                                      {owner, "tune", "", theOwner, anotherOwner},
		"a user, root, allowed":                             {owner, "tune", allow("a", "", root), none, none},
		"an agent, read":                                    {agent, "status", "", none, none},
		"an agent, write":                                   {agent, "deploy", "", none, anyone},
		"an agent, write, allowed for everyone":             {agent, "deploy", allow("a", "", "actions: [deploy]"), none, anyone},
		"an agent, write, allowed":                          {agent, "deploy", allow("a", "agent:budi", "actions: [deploy]"), none, none},
		"an agent, irreversible":                            {agent, "remove", "", theOwner, denied},
		"an agent, irreversible, allowed for everyone":      {agent, "remove", allow("a", "", irreversible), theOwner, denied},
		"an agent, irreversible, allowed":                   {agent, "remove", allow("a", "agent:budi", irreversible), none, none},
		"an agent, irreversible, allowed to another agent":  {agent, "remove", allow("a", "agent:siti", irreversible), theOwner, denied},
		"an agent, root":                                    {agent, "tune", "", theOwner, denied},
		"an agent, root, allowed by the name of the action": {agent, "tune", allow("a", "agent:budi", "actions: [tune]"), theOwner, denied},
		"an agent, root, allowed":                           {agent, "tune", allow("a", "agent:budi", root), none, none},
	} {
		for profile, want := range map[string]string{"local": tt.local, "serve": tt.serve} {
			t.Run(name+", "+profile, func(t *testing.T) {
				t.Parallel()
				e := mustLoad(t, "project: { name: shop, profile: "+profile+" }\n"+tt.allow)
				d := evaluate(t, e, e.subject(t, e.service(t, "web", nil), nil, tt.action), tt.req)
				got := none
				switch {
				case d.Denied:
					got = denied
				case len(d.Obligations) == 1:
					o := d.Obligations[0]
					got = strings.Join(o.From, ",")
					if o.SelfApprove {
						got += " self"
					}
					if o.Quorum != 1 || len(o.Policies) != 0 {
						t.Errorf("obligation = %+v, want a quorum of 1 and no Policy", o)
					}
				case len(d.Obligations) > 1:
					t.Fatalf("obligations = %+v, want one at most", d.Obligations)
				}
				if got != want {
					t.Errorf("asks for %q, want %q", got, want)
				}
			})
		}
	}
}

func TestAnOrchestratorIsDeniedOnlyByAPolicy(t *testing.T) {
	t.Parallel()
	const head = "---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: p }\nspec: { match: { kinds: [web.example.com/Service] }, "
	for _, profile := range []string{"local", "serve"} {
		for doc, denied := range map[string]bool{
			"": false,
			head + "decision: require, require: { input: { type: approval, from: [\"group:owner\"] } } }\n": false,
			head + "decision: deny }\n": true,
			head + "when: \"object.metadata.labels['none'] == 'x'\", decision: allow }\n": true,
		} {
			e := mustLoad(t, "project: { name: shop, profile: "+profile+" }\n"+doc)
			for _, action := range []string{"deploy", "remove", "tune"} {
				for _, req := range []policy.Request{owner, agent} {
					s := e.subject(t, e.service(t, "web", nil), nil, action)
					s.Orchestrates = true
					d, err := e.set.Evaluate(s, req)
					if d.Denied != denied || len(d.Obligations) != 0 || (err != nil && !denied) {
						t.Errorf("%s, %s of %s with %q = %+v (%v), want denied %t and no obligations", profile, action, req.Principal, doc, d, err, denied)
					}
				}
			}
		}
	}
	// An allow frees nothing that is asked of each step.
	e := mustLoad(t, "---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: p }\nspec: { match: { actions: [remove] }, decision: allow }\n")
	s := e.subject(t, e.service(t, "web", nil), nil, "remove")
	if !e.set.Frees(e.set.Policies[0], s, owner) {
		t.Error("the allow does not free the action")
	}
	if s.Orchestrates = true; e.set.Frees(e.set.Policies[0], s, owner) {
		t.Error("the allow frees an orchestrator, which asks for nothing")
	}
}

func TestTheProfileDeniesAnAgentNothingThatAnOrchestratorBringsToATree(t *testing.T) {
	t.Parallel()
	const allow = "---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: a }\nspec: { match: { principals: [\"agent:budi\"], kinds: [web.example.com/Service], actions: [remove] }, decision: allow }\n"
	const deny = "---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: d }\nspec: { match: { traits: { reversibility: [irreversible] } }, decision: deny }\n"
	for name, tt := range map[string]struct {
		policies string
		// orchestrates makes the web an orchestrator, whose traits, and those of
		// the Site, are irreversible either way.
		orchestrates bool
		leaf         string
		denied       bool
		node         string
	}{
		"an orchestrator":                          {orchestrates: true},
		"no orchestrator":                          {denied: true, node: "."},
		"no orchestrator, which a Policy allows":   {policies: allow, denied: true, node: "."},
		"an orchestrator that a Policy denies":     {policies: deny, orchestrates: true, denied: true, node: "."},
		"an orchestrator beside such a child":      {orchestrates: true, leaf: "remove", denied: true, node: "."},
		"an orchestrator beside a child that runs": {orchestrates: true, leaf: "deploy"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := mustLoad(t, "project: { name: shop, profile: serve }\n"+tt.policies)
			nodes := siteTree(t, e)[:1]
			nodes[0].Name = "."
			nodes[0].Subject.Traits = nodes[0].Subject.Traits.Heavier(kinds.Traits{Reversibility: kinds.Irreversible})
			web := e.subject(t, e.service(t, "web", nil), nil, "remove")
			web.Orchestrates = tt.orchestrates
			nodes = append(nodes, policy.Node{Name: "web", Subject: web})
			if tt.leaf != "" {
				nodes = append(nodes, policy.Node{Name: "leaf", Subject: e.subject(t, e.service(t, "leaf", nil), nil, tt.leaf)})
			}
			d, err := e.set.EvaluateTree(nodes, agent)
			if err != nil || d.Denied != tt.denied || d.Node != tt.node {
				t.Fatalf("decision = %+v (%v), want denied %t at %q", d, err, tt.denied, tt.node)
			}
			// What is irreversible still takes the approval of an owner.
			if !d.Denied && (len(d.Obligations) == 0 || !slices.Equal(d.Obligations[0].From, []string{"group:owner"})) {
				t.Errorf("obligations = %+v, want the approval of an owner", d.Obligations)
			}
		})
	}
}

func TestATreeAsksForEachApprovalThatTheProfileWants(t *testing.T) {
	t.Parallel()
	// The agent may remove, but only an owner lets anyone do it; its other
	// writes take the approval of anyone who may give it.
	e := mustLoad(t, "project: { name: shop, profile: serve }\n---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: a }\n"+
		"spec: { match: { principals: [\"agent:budi\"], kinds: [web.example.com/Service] }, decision: allow }\n")
	nodes := []policy.Node{
		{Name: "db", Subject: e.subject(t, kerneltest.Object(t, e.ws.Catalog, "web.example.com/Database", "db", ""), nil, "deploy")},
		{Name: "other", Subject: e.subject(t, kerneltest.Object(t, e.ws.Catalog, "web.example.com/Database", "other", ""), nil, "deploy")},
		{Name: "web", Subject: e.subject(t, e.service(t, "web", nil), nil, "remove")},
	}
	if err := e.set.OnServer(); err != nil {
		t.Fatal(err)
	}
	d, err := e.set.EvaluateTree(nodes, agent)
	if err != nil || d.Denied || len(d.Obligations) != 2 {
		t.Fatalf("decision = %+v (%v), want two approvals", d, err)
	}
	if a, b := d.Obligations[0], d.Obligations[1]; len(a.From) != 0 || !a.SelfApprove || !slices.Equal(b.From, []string{"group:owner"}) || b.SelfApprove {
		t.Errorf("obligations = %+v, want one of anyone and one of another owner", d.Obligations)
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
	e := mustLoad(t, "policies:\n  - { name: w, kind: Service, effect: write, deny: no }\n  - { name: d, kind: Service, action: deploy, dryRun: true, approve: ops }\n")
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
	mustLoad(t, "policies:\n  - { name: x, kind: Service, effect: write, via: tui, deny: no }\n")
}

func TestOnlyWhatAPersonTypesOnTheirMachineIsFreeOfAnAssumedApproval(t *testing.T) {
	t.Parallel()
	local, serve := mustLoad(t, ""), mustLoad(t, "project: { name: shop, profile: serve }\n")
	unwritten := kinds.Traits{Effect: kinds.EffectWrite, Privilege: kinds.PrivilegeUser, RunsPrograms: new(false)}
	free := 0
	for profile, e := range map[string]*env{"local": local, "serve": serve} {
		for who, req := range map[string]policy.Request{"a person": owner, "an agent": agent} {
			for _, byHand := range []bool{true, false} {
				for traits, set := range map[string]kinds.Traits{"unwritten": {}, "irreversible": {Reversibility: kinds.Irreversible}, "root": {Privilege: kinds.PrivilegeRoot}} {
					for writer, wrote := range map[string]struct {
						viaAPI, cli bool
						agents      []string
					}{
						"a person": {}, "an agent": {agents: []string{"agent:budi"}}, "a person through the API": {viaAPI: true},
						"a person at the command line": {viaAPI: true, cli: true}, "an agent at the command line": {viaAPI: true, cli: true, agents: []string{"agent:budi"}},
					} {
						s := e.subject(t, e.service(t, "web", nil), nil, "remove")
						s.Traits, s.APIContribution, s.FromCommandLine, s.Agents = unwritten.Heavier(set), wrote.viaAPI, wrote.cli, wrote.agents
						req.ByHand = byHand
						d := evaluate(t, e, s, req)
						// By hand, an agent is one that the user trusts as themselves, for
						// what the files declare alone.
						want := profile == "local" && byHand && traits == "unwritten" &&
							(writer == "a person" || writer == "a person at the command line" && who == "a person")
						if got := !d.Denied && len(d.Obligations) == 0; got != want {
							t.Errorf("%s, %s, by hand %t, %s, written by %s: free %t, want %t", profile, who, byHand, traits, writer, got, want)
						}
						if want {
							free++
						}
						// In a tree each node is judged so.
						tree, err := e.set.EvaluateTree([]policy.Node{{Name: ".", Subject: s}, {Name: "web", Subject: s}}, req)
						if got := !tree.Denied && len(tree.Obligations) == 0; err != nil || got != want {
							t.Errorf("a tree, %s, %s, by hand %t, %s, written by %s: free %t (%v), want %t", profile, who, byHand, traits, writer, got, err, want)
						}
					}
				}
			}
		}
	}
	if free != 3 {
		t.Errorf("%d combinations are free, want two of a person and one of an agent", free)
	}
	// To a Policy the action is irreversible all the same.
	e := mustLoad(t, "policies:\n  - { name: ask, kind: Service, reversibility: irreversible, approve: owner }\n")
	s := e.subject(t, e.service(t, "web", nil), nil, "remove")
	s.Traits = unwritten.Complete()
	req := owner
	req.ByHand = true
	if d := evaluate(t, e, s, req); len(d.Obligations) != 1 || !slices.Equal(d.Obligations[0].Policies, []string{"ask"}) {
		t.Errorf("a Policy that asks for what is irreversible gives %+v, want its approval", d)
	}
}

func TestAChildOfWhatAPersonAppliedAtTheCommandLineIsNotTheirsToType(t *testing.T) {
	t.Parallel()
	nodes := siteTreeOf(t, mustLoad(t, ""), "cli")
	if s := nodes[0].Subject; !s.APIContribution || !s.FromCommandLine {
		t.Errorf("the Composition = %t, %t, want it from the command line", s.APIContribution, s.FromCommandLine)
	}
	for _, n := range nodes[1:] {
		if s := n.Subject; !s.APIContribution || s.FromCommandLine {
			t.Errorf("the child %s = %t, %t, want it shaped by its parent, not by fields of its own", n.Name, s.APIContribution, s.FromCommandLine)
		}
	}
}

func TestAnAllowFreesNothingFromTheCommandLine(t *testing.T) {
	t.Parallel()
	e := mustLoad(t, "policies:\n  - { name: free, kind: Service, action: remove, allow: true }\n")
	s := e.subject(t, e.service(t, "web", nil), nil, "remove")
	req := owner
	req.ByHand = true
	if d := evaluate(t, e, s, req); len(d.Obligations) != 0 {
		t.Errorf("of the files = %+v, want it allowed", d)
	}
	s.APIContribution, s.FromCommandLine = true, true
	if d := evaluate(t, e, s, req); len(d.Obligations) != 1 {
		t.Errorf("from the command line = %+v, want an approval of what is irreversible", d)
	}
}

func TestAProgramFromAnAgentIsAskedAboutWhoeverRunsIt(t *testing.T) {
	t.Parallel()
	allow := func(match string) string {
		return "---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: a }\nspec: { match: { " + match + " }, decision: allow }\n"
	}
	const byName, byTrait = "actions: [deploy]", "traits: { runsPrograms: true }"
	budi := []string{"agent:budi"}
	// What an approval asks for, as TestTheProfileSaysWhatARunAsksForWithoutAPolicy has it.
	const none, theOwner, anyone = "", "group:owner self", " self"
	for name, tt := range map[string]struct {
		req policy.Request
		// target are the agents that wrote it, above those that wrote what makes the Run, and
		// inputs those that chose its inputs.
		target, above, inputs []string
		traits                kinds.Traits
		viaAPI                bool
		allow                 string
		local, serve          string
	}{
		"of a person":                                           {req: owner},
		"written by an agent":                                   {req: owner, target: budi, local: theOwner, serve: anyone},
		"made by what an agent wrote":                           {req: owner, above: budi, local: theOwner, serve: anyone},
		"chosen by an agent":                                    {req: owner, inputs: budi, local: theOwner, serve: anyone},
		"chosen by an agent that runs it":                       {req: agent, inputs: budi, local: theOwner, serve: anyone},
		"written by an agent that runs it":                      {req: agent, target: budi, local: theOwner, serve: anyone},
		"of a person, that an agent runs":                       {req: agent, serve: anyone},
		"no program":                                            {req: owner, target: budi, above: budi, inputs: budi, traits: kinds.Traits{RunsPrograms: new(false)}},
		"allowed by the name of the action, to nobody by name":  {req: agent, target: budi, allow: allow(byName), local: theOwner, serve: anyone},
		"allowed to the agent, for the kind alone":              {req: agent, target: budi, allow: allow("principals: [\"agent:budi\"], kinds: [web.example.com/Service]"), local: theOwner, serve: anyone},
		"allowed to the agent by the name of the action":        {req: agent, target: budi, allow: allow("principals: [\"agent:budi\"], " + byName)},
		"allowed to the agent by the trait":                     {req: agent, target: budi, allow: allow("principals: [\"agent:budi\"], " + byTrait)},
		"allowed by what the trait is not":                      {req: agent, target: budi, allow: allow("principals: [\"agent:budi\"], traits: { runsPrograms: false }"), local: theOwner, serve: anyone},
		"allowed to the agent, and a person runs it":            {req: owner, target: budi, allow: allow("principals: [\"agent:budi\"], " + byName), local: theOwner, serve: anyone},
		"allowed to both, and a person runs it":                 {req: owner, target: budi, allow: allow("principals: [\"agent:budi\", \"user:budi\"], " + byName)},
		"allowed to the agent, and another agent wrote it":      {req: agent, target: []string{"agent:budi", "agent:siti"}, allow: allow("principals: [\"agent:budi\"], " + byName), local: theOwner, serve: anyone},
		"allowed to the agent, and another agent is above it":   {req: agent, target: budi, above: []string{"agent:siti"}, allow: allow("principals: [\"agent:budi\"], " + byName), local: theOwner, serve: anyone},
		"allowed to the agent, which chose the inputs":          {req: agent, inputs: budi, allow: allow("principals: [\"agent:budi\"], " + byName)},
		"allowed to the agent, and another chose the inputs":    {req: agent, target: budi, inputs: []string{"agent:siti"}, allow: allow("principals: [\"agent:budi\"], " + byName), local: theOwner, serve: anyone},
		"allowed by the name of the action, with its inputs":    {req: agent, inputs: budi, allow: allow(byName), local: theOwner, serve: anyone},
		"allowed to the agent, and nobody knows who wrote it":   {req: agent, target: []string{policy.UnknownAgent}, allow: allow("principals: [\"agent:budi\"], " + byName), local: theOwner, serve: anyone},
		"allowed to the agent, and written through the API":     {req: agent, target: budi, viaAPI: true, allow: allow("principals: [\"agent:budi\"], " + byName), local: theOwner, serve: anyone},
		"allowed to the agent for one action, by another's Run": {req: agent, target: budi, allow: allow("principals: [\"agent:budi\"], actions: [status]"), local: theOwner, serve: anyone},
	} {
		for profile, want := range map[string]string{"local": tt.local, "serve": tt.serve} {
			t.Run(name+", "+profile, func(t *testing.T) {
				t.Parallel()
				e := mustLoad(t, "project: { name: shop, profile: "+profile+" }\n"+tt.allow)
				s := e.subject(t, e.service(t, "web", nil), nil, "deploy")
				if s.Agents, s.APIContribution = tt.target, tt.viaAPI; tt.traits.RunsPrograms != nil {
					s.Traits.RunsPrograms = tt.traits.RunsPrograms
				}
				req := tt.req
				req.Agents, req.InputAgents = tt.above, tt.inputs
				d := evaluate(t, e, s, req)
				tree, err := e.set.EvaluateTree([]policy.Node{{Name: "web", Subject: s}}, req)
				if err != nil {
					t.Fatal(err)
				}
				for _, d := range []policy.Decision{d, tree.Decision} {
					got := none
					if len(d.Obligations) == 1 {
						o := d.Obligations[0]
						if got = strings.Join(o.From, ","); o.SelfApprove {
							got += " self"
						}
					}
					if d.Denied || len(d.Obligations) > 1 || got != want {
						t.Errorf("decision = %+v, want it to ask for %q", d, want)
					}
				}
				req.DryRun = true
				if d := evaluate(t, e, s, req); d.Denied || len(d.Obligations) != 0 {
					t.Errorf("a dry run, which runs nothing, asks for %+v", d.Obligations)
				}
			})
		}
	}
}

func TestAPolicyReadsWhetherAnActionRunsPrograms(t *testing.T) {
	t.Parallel()
	for _, policies := range []string{
		"---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: p }\nspec: { match: { traits: { runsPrograms: true } }, decision: deny }\n",
		"---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: p }\nspec: { match: { kinds: [web.example.com/Service] }, when: action.traits.runsPrograms, decision: deny }\n",
	} {
		e := mustLoad(t, policies)
		for _, runs := range []bool{true, false} {
			s := e.subject(t, e.service(t, "web", nil), nil, "deploy")
			s.Traits.RunsPrograms = new(runs)
			if d := evaluate(t, e, s, owner); d.Denied != runs {
				t.Errorf("%s: an action that runs programs %t is denied %t", policies, runs, d.Denied)
			}
		}
	}
}

func TestAProgramFromAnAgentIsOneQuestionWithWhatElseIsAsked(t *testing.T) {
	t.Parallel()
	e := mustLoad(t, "policies:\n  - { name: ops, kind: Service, approve: owner }\n")
	s := e.subject(t, e.service(t, "web", nil), nil, "tune")
	s.Agents, s.Traits.RunsPrograms = []string{"agent:budi"}, new(true)
	d := evaluate(t, e, s, agent)
	if len(d.Obligations) != 1 || !slices.Equal(d.Obligations[0].Policies, []string{"ops"}) {
		t.Errorf("obligations of a root action = %+v, want one, with the Policy", d.Obligations)
	}
	// Alone, it says why it asks.
	e = mustLoad(t, "")
	s = e.subject(t, e.service(t, "web", nil), nil, "deploy")
	s.Agents = []string{"agent:budi"}
	if d := evaluate(t, e, s, owner); len(d.Obligations) != 1 || d.Obligations[0].Prompt != policy.PromptProgram {
		t.Errorf("obligations of a program = %+v, want one that says so", d.Obligations)
	}
	req := owner
	req.InputAgents = s.Agents
	s.Agents = nil
	if d := evaluate(t, e, s, req); len(d.Obligations) != 1 || d.Obligations[0].Prompt != policy.PromptInputs {
		t.Errorf("obligations of inputs = %+v, want one that says so", d.Obligations)
	}
}

func TestADecisionSaysAllItsCauses(t *testing.T) {
	t.Parallel()
	const policies = "policies:\n  - { name: ops, kind: Service, action: remove, approve: owner }\n" +
		"  - { name: free, kind: Service, action: remove, allow: true }\n  - { name: other, kind: Service, action: deploy, allow: true }\n"
	ids := func(d policy.Decision) string {
		var out []string
		for _, c := range d.Causes {
			out = append(out, strings.Trim(c.ID+" "+c.Policy+strings.Join(c.Agents, " "), " "))
		}
		return strings.Join(out, "\n")
	}
	e := mustLoad(t, policies)
	s := e.subject(t, e.service(t, "web", nil), nil, "remove")
	if got := ids(evaluate(t, e, s, owner)); got != "approval.policy ops" {
		t.Errorf("causes of what an allow frees but for a require =\n%s", got)
	}
	s.Agents, s.APIContribution, s.Traits.RunsPrograms = []string{"agent:budi", "agent:budi"}, true, new(true)
	want := "approval.irreversible\napproval.program agent:budi\napproval.policy ops\napproval.writer agent:budi\napproval.allow free"
	if got := ids(evaluate(t, e, s, owner)); got != want {
		t.Errorf("causes of what an agent wrote through the API =\n%s\nwant\n%s", got, want)
	}
	// In a tree, who chose the inputs of the Run is told once, and what is written of the
	// Composition besides what is only assumed of a child.
	assumed := s
	assumed.Traits.Reversibility = ""
	req := owner
	req.InputAgents = []string{"agent:siti"}
	tree, err := e.set.EvaluateTree([]policy.Node{{Name: ".", Subject: s}, {Name: "one", Subject: assumed}, {Name: "two", Subject: assumed}}, req)
	if err != nil {
		t.Fatal(err)
	}
	var told []string
	for _, c := range tree.Causes {
		if c.ID == policy.PromptInputs || c.ID == policy.PromptIrreversible {
			told = append(told, strings.TrimSpace(fmt.Sprint(c.ID, " ", c.Target, " ", c.Assumed)))
		}
	}
	if diff := cmp.Diff([]string{"approval.irreversible  false", "approval.inputs  false", "approval.irreversible Service/web true", "approval.irreversible Service/web true"}, told); diff != "" {
		t.Errorf("causes of a tree (-want +got):\n%s", diff)
	}
	// One that asks for nothing has none, whoever wrote it.
	d := e.subject(t, e.service(t, "web", nil), nil, "deploy")
	d.Agents, d.APIContribution, d.Traits.RunsPrograms = []string{"agent:budi"}, true, new(false)
	if got := evaluate(t, e, d, owner); len(got.Obligations) != 0 || got.Causes != nil {
		t.Errorf("decision = %+v, want no obligation and no cause", got)
	}
}
