package policy_test

import (
	"errors"
	"testing"

	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/policy"
	"github.com/up1x/up1x/kernel/render"
)

// The digest of the context of app, a child of the Box box in the Site shop,
// as what it refers to changes after the judgement. The field peer was not
// known then.
func TestContextDigestChangesWithWhatNoOtherRunChecks(t *testing.T) {
	t.Parallel()
	named := func(kind, name string) render.ObjectRef {
		return render.ObjectRef{APIVersion: "svc.example.com/v1", Kind: kind, Name: name}
	}
	var (
		shop, box, app = named("Site", "shop"), named("Box", "box"), named("App", "app")
		net, data      = named("Db", "net"), named("Person", "data")
		outside        = named("Db", "outside")
		byAgent        = render.Contribution{DeclaredBy: "api/agent"}
	)
	via := func(c render.Contribution, refs ...render.ObjectRef) render.Contribution {
		for _, ref := range refs {
			c = render.Contribution{Ref: new(ref), Via: new(c)}
		}
		return c
	}
	ref := func(path string, o render.ObjectRef, uid, digest string) render.Reference {
		return render.Reference{Via: render.ViaRef, Path: path, Object: o, UID: uid, Digest: digest, Missing: uid == ""}
	}
	slot := func(path string, o render.ObjectRef, uid, digest string) render.Reference {
		r := ref(path, o, uid, digest)
		r.Via = render.ViaSlot
		return r
	}
	// base is app as it was judged, before net existed.
	base := func() (*render.Result, policy.Tree) {
		res := &render.Result{Spec: map[string]any{"net": "db/net"}}
		res.References = []render.Reference{ref("/net", net, "", ""), ref("/out", outside, "u1", "d1"), ref("/data", data, "", ""), slot("/slot", net, "", "")}
		return res, policy.Tree{
			box: {Parent: shop}, app: {Parent: box}, net: {Parent: shop}, data: {Parent: box, Digest: "data1"},
		}
	}
	digest := func(change func(res *render.Result, tree policy.Tree)) string {
		t.Helper()
		res, tree := base()
		change(res, tree)
		d, err := policy.ContextDigest(app, "", res, []string{"/peer"}, tree)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	judged := digest(func(*render.Result, policy.Tree) {})
	shaped := func(c render.Contribution) func(*render.Result, policy.Tree) {
		return func(res *render.Result, _ policy.Tree) { res.APIContribution = []render.Contribution{c} }
	}
	peer := func(o render.ObjectRef) func(*render.Result, policy.Tree) {
		return func(res *render.Result, _ policy.Tree) {
			res.Spec["peer"] = "known now"
			res.References = append(res.References, ref("/peer", o, "u2", "d2"))
		}
	}
	tests := map[string]struct {
		change func(res *render.Result, tree policy.Tree)
		same   bool
	}{
		"a judged child exists": {func(res *render.Result, _ policy.Tree) { res.References[0] = ref("/net", net, "u2", "d2") }, true},
		"a judged child in a slot exists": {func(res *render.Result, _ policy.Tree) {
			res.References[3] = slot("/slot", net, "u2", "d2")
		}, false},
		"the unknown field is a slot that a judged child fills": {func(res *render.Result, _ policy.Tree) {
			res.References = append(res.References, slot("/peer", net, "u2", "d2"))
		}, false},
		"the unknown field names a judged child":             {peer(net), true},
		"the unknown field names a child not judged":         {peer(data), false},
		"the unknown field names an object outside":          {peer(outside), false},
		"a child not judged changes":                         {func(_ *render.Result, tree policy.Tree) { tree[data] = policy.TreeChild{Parent: box, Digest: "data2"} }, false},
		"an object outside changes":                          {func(res *render.Result, _ policy.Tree) { res.References[1].Digest = "d3" }, false},
		"an object outside is made again":                    {func(res *render.Result, _ policy.Tree) { res.References[1].UID = "u3" }, false},
		"the API shapes an object outside":                   {shaped(via(byAgent, outside)), false},
		"the API shapes what an object outside refers to":    {shaped(via(byAgent, named("Db", "far"), outside)), false},
		"the API shapes the parents":                         {shaped(via(byAgent, shop, box)), false},
		"the API shapes what the parents refer to":           {shaped(via(byAgent, outside, shop, box)), false},
		"the API shapes a child":                             {shaped(via(byAgent, shop, net)), true},
		"the API shapes a child that a parent refers to":     {shaped(via(byAgent, shop, net, box)), true},
		"the API shapes a child by way of an object outside": {shaped(via(byAgent, shop, net, outside)), true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if same := digest(tt.change) == judged; same != tt.same {
				t.Errorf("digest is the same: %t, want %t", same, tt.same)
			}
		})
	}
}

func TestAPendingValueIsNotJudgedAndStaysInTheObject(t *testing.T) {
	t.Parallel()
	e := mustLoad(t, "policies:\n  - { name: by-env, kind: Service, when: \"object.spec.env['0'] == 'old'\", approve: ops }\n")
	obj := kerneltest.Object(t, e.ws.Catalog, "web.example.com/Service", "web", `{"image": "nginx", "env": {"0": "old"}}`)
	s := e.subject(t, obj, nil, "deploy")
	if d, err := e.set.EvaluateTree([]policy.Node{{Name: "web", Subject: s}}, owner); err != nil || len(d.Obligations) != 1 {
		t.Fatalf("EvaluateTree = %+v, %v; want one approval by what is known", d, err)
	}
	_, err := e.set.EvaluateTree([]policy.Node{{Name: "web", Subject: s, Pending: []string{"/env/0"}}}, owner)
	if pe, ok := errors.AsType[*policy.Error](err); !ok || pe.Reason != policy.ReasonPolicyNeedsRuntimeValue {
		t.Errorf("EvaluateTree with the value pending = %v, want %s", err, policy.ReasonPolicyNeedsRuntimeValue)
	}
	if env, _ := s.Object.Spec["env"].(map[string]any); env["0"] != "old" {
		t.Errorf("env of the object = %v, want it as it was", env)
	}
}
