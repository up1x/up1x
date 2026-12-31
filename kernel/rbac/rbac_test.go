package rbac_test

import (
	"errors"
	"fmt"
	"maps"
	"testing"

	"github.com/up1x/up1x/kernel/expr"
	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/rbac"
	"github.com/up1x/up1x/kernel/store"
)

const serviceAPI = "runtime.example.com/v1"

func rule(verbs []any, more map[string]any) map[string]any {
	r := map[string]any{"kinds": []any{"runtime.example.com/Service"}, "verbs": verbs}
	maps.Copy(r, more)
	return r
}

func list(items ...any) []any { return items }

// load stores a Role of each of roles and the bindings, each from the name of
// a Role to its subjects, and loads them.
func load(t *testing.T, roles, bindings map[string][]any) *rbac.Set {
	t.Helper()
	ctx := t.Context()
	var set *rbac.Set
	s := kerneltest.Store(t, store.Options{})
	err := s.Tx(ctx, func(tx *store.Tx) error {
		put := func(kind, name string, spec map[string]any) error {
			_, err := tx.Create(ctx, store.Record{Object: object.Object{
				APIVersion: kinds.APIVersion, Kind: kind, Metadata: object.Meta{Name: name, Namespace: object.DefaultNamespace}, Spec: spec,
			}}, nil)
			return err
		}
		if err := put(kinds.Project, "shop", map[string]any{"groups": map[string]any{"dev": list("user:ani", "agent:rudi", "user:siti", "agent:siti")}}); err != nil {
			return err
		}
		for name, rules := range roles {
			if err := put(kinds.Role, name, map[string]any{"rules": rules}); err != nil {
				return err
			}
		}
		for role, subjects := range bindings {
			if err := put(kinds.RoleBinding, "to-"+role, map[string]any{"role": role, "subjects": subjects}); err != nil {
				return err
			}
		}
		var err error
		set, err = rbac.Load(ctx, tx, nil, "", expr.Options{})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return set
}

func service(labels map[string]string) *object.Object {
	return &object.Object{APIVersion: serviceAPI, Kind: "Service", Metadata: object.Meta{Name: "web", Labels: labels}, Spec: map[string]any{"image": "web"}}
}

func ask(verb kinds.Verb, action string, obj, old *object.Object) rbac.Request {
	return rbac.Request{Verb: verb, Action: action, Target: object.Key{APIVersion: serviceAPI, Kind: "Service", Namespace: "default", Name: "web"}, Object: obj, Old: old}
}

const notProd = "object.metadata.labels[?'env'].orValue('') != 'prod'"

func TestARoleGrantsItsVerbsAndActionsWhereItsWhenIsTrue(t *testing.T) {
	t.Parallel()
	set := load(t, map[string][]any{
		"deployer": list(rule(list("get", "run"), map[string]any{"actions": list("deploy", "rollback"), "when": notProd})),
	}, map[string][]any{"deployer": list("user:budi", "group:dev")})
	dev, prod := service(map[string]string{"env": "dev"}), service(map[string]string{"env": "prod"})
	for name, tt := range map[string]struct {
		who  principal.Principal
		req  rbac.Request
		want bool
	}{
		"an action it names":                       {principal.User("budi"), ask(kinds.VerbRun, "deploy", dev, nil), true},
		"an object without the label":              {principal.User("budi"), ask(kinds.VerbRun, "deploy", service(nil), nil), true},
		"an object its when leaves out":            {principal.User("budi"), ask(kinds.VerbRun, "deploy", prod, nil), false},
		"an action it does not name":               {principal.User("budi"), ask(kinds.VerbRun, "delete", dev, nil), false},
		"a verb it does not name":                  {principal.User("budi"), ask(kinds.VerbCancel, "", dev, nil), false},
		"an object that does not exist":            {principal.User("budi"), ask(kinds.VerbGet, "", nil, nil), false},
		"a member of a group":                      {principal.User("ani"), ask(kinds.VerbGet, "", dev, nil), true},
		"an agent and its user that a group names": {principal.Agent("siti"), ask(kinds.VerbGet, "", dev, nil), true},
		"an agent whose user has no Role":          {principal.Agent("rudi"), ask(kinds.VerbGet, "", dev, nil), false},
		"the agent of a user it is bound to":       {principal.Agent("budi"), ask(kinds.VerbGet, "", dev, nil), false},
		"the agent of a member":                    {principal.Agent("ani"), ask(kinds.VerbGet, "", dev, nil), false},
		"the user of an agent that a group names":  {principal.User("rudi"), ask(kinds.VerbGet, "", dev, nil), false},
		"anyone else":                              {principal.User("eve"), ask(kinds.VerbGet, "", dev, nil), false},
	} {
		err := set.For(tt.who, principal.CLI).May(tt.req)
		if _, ok := errors.AsType[*rbac.Error](err); (err == nil) != tt.want || (err != nil && !ok) {
			t.Errorf("%s: %v, want granted %t", name, err, tt.want)
		}
	}
}

func TestAWhenThatFailsGrantsNothing(t *testing.T) {
	t.Parallel()
	for name, when := range map[string]string{
		"a key that is missing":     "object.metadata.labels['env'] == 'dev'",
		"one that does not compile": "object.metadata.",
		"an unknown variable":       "run.dryRun",
		"one that gives no bool":    "object.metadata.name",
		"a value that is not known": "object.spec.host != 'prod'",
		"a value of another type":   "object.spec.image > 3",
		"one that costs too much":   "[1,2,3,4,5,6,7,8,9,10].all(a, [1,2,3,4,5,6,7,8,9,10].all(b, [1,2,3,4,5,6,7,8,9,10].all(c, [1,2,3,4,5,6,7,8,9,10].all(d, [1,2,3,4,5,6,7,8,9,10].all(e, [1,2,3,4,5,6,7,8,9,10].all(f, a + b + c + d + e + f > 0))))))",
	} {
		set := load(t, map[string][]any{"dev": list(rule(list("get"), map[string]any{"when": when}))}, map[string][]any{"dev": list("user:budi")})
		obj := service(nil)
		obj.Spec["host"] = map[string]any{expr.UnknownKey: list("refs")}
		if err := set.For(principal.User("budi"), principal.CLI).May(ask(kinds.VerbGet, "", obj, nil)); err == nil {
			t.Errorf("%s: %q grants", name, when)
		}
	}
}

func TestAWhenReadsTheObjectBeforeTheApplyAndWhoApplies(t *testing.T) {
	t.Parallel()
	was := service(map[string]string{"env": "prod"})
	is := service(map[string]string{"env": "dev"})
	for when, want := range map[string]struct{ create, update bool }{
		"oldObject == null": {true, false},
		"oldObject != null && oldObject.metadata.labels['env'] == 'prod'":                                                {false, true},
		"principal.name == 'ani' && 'dev' in principal.groups && principal.type == 'user' && principal.surface == 'web'": {true, true},
		"project.name == 'shop' && project.profile == 'serve' && project.timezone == 'UTC'":                              {true, true},
	} {
		set := load(t, map[string][]any{"dev": list(rule(list("apply"), map[string]any{"when": when}))}, map[string][]any{"dev": list("user:ani")})
		j := set.For(principal.User("ani"), principal.Web)
		if got := j.May(ask(kinds.VerbApply, "", is, nil)) == nil; got != want.create {
			t.Errorf("%s: a create is granted %t, want %t", when, got, want.create)
		}
		if got := j.May(ask(kinds.VerbApply, "", is, was)) == nil; got != want.update {
			t.Errorf("%s: an update is granted %t, want %t", when, got, want.update)
		}
	}
}

func TestNoWhenSeesWhetherAnObjectIsObserved(t *testing.T) {
	t.Parallel()
	obj := service(nil)
	obj.Metadata.Annotations = map[string]string{"note": "x", object.AnnotationOwnership: "observed"}
	const unseen = "%[1]s.metadata.annotations == {'note': 'x'} && !('up1x.dev/ownership' in %[1]s.metadata.annotations)"
	when := fmt.Sprintf(unseen, "object") + " && " + fmt.Sprintf(unseen, "oldObject")
	set := load(t, map[string][]any{"dev": list(rule(list("apply"), map[string]any{"when": when}))}, map[string][]any{"dev": list("user:ani")})
	if err := set.For(principal.User("ani"), principal.Web).May(ask(kinds.VerbApply, "", obj, obj)); err != nil {
		t.Errorf("an apply is not granted (%v), want the annotation not seen", err)
	}
}

func TestTheBuiltInRoleOwnerHasEveryRight(t *testing.T) {
	t.Parallel()
	// A Role that takes the name of the built-in one changes nothing of it,
	// and nobody is an owner through the group of the owners.
	set := load(t, map[string][]any{"owner": list(rule(list("get"), nil))}, map[string][]any{"owner": list("user:siti", "group:owner")})
	owner := set.For(principal.User("siti"), principal.CLI)
	if err := owner.May(ask(kinds.VerbUse, "", nil, nil)); err != nil || !owner.IsOwner() {
		t.Errorf("the owner is refused: %v", err)
	}
	for _, p := range []principal.Principal{principal.Agent("siti"), principal.User("budi")} {
		if j := set.For(p, principal.CLI); j.IsOwner() || j.May(ask(kinds.VerbGet, "", service(nil), nil)) == nil {
			t.Errorf("%s has the rights of the owner", p)
		}
	}
	if got := set.OwnerName(principal.Agent("siti")); got != "siti" {
		t.Errorf("OwnerName of the agent of the owner = %q, want siti: Policies match it by group:owner", got)
	}
	if got := set.OwnerName(principal.User("budi")); got != "" {
		t.Errorf("OwnerName of budi = %q, want none", got)
	}
}

func TestAnObjectThatWaitsForOthersIsNotJudgedByItsOldLabels(t *testing.T) {
	t.Parallel()
	// Its status, which its plugin may write, says nothing of it.
	rec := store.Record{Object: *service(map[string]string{"env": "prod"}), Effective: map[string]any{"image": "web"}, Rendered: map[string]any{"waiting": true}}
	if obj, err := rbac.Effective(rec); err != nil || obj != nil {
		t.Errorf("Effective = %v, %v, want none", obj, err)
	}
	rec.Rendered = map[string]any{}
	if obj, err := rbac.Effective(rec); err != nil || obj == nil {
		t.Errorf("Effective of a rendered object = %v, %v", obj, err)
	}
}

func TestTheSideThatIsAnOwnerLeavesTheOtherToDecide(t *testing.T) {
	t.Parallel()
	dev := map[string][]any{"dev": list(rule(list("get"), nil))}
	for name, bindings := range map[string]map[string][]any{
		"the agent of an owner":        {"dev": list("agent:budi"), "owner": list("user:budi")},
		"an owner agent with its user": {"dev": list("user:budi"), "owner": list("agent:budi")},
	} {
		set := load(t, dev, bindings)
		j := set.For(principal.Agent("budi"), principal.CLI)
		if err := j.May(ask(kinds.VerbGet, "", service(nil), nil)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if j.May(ask(kinds.VerbDelete, "", service(nil), nil)) == nil || j.IsOwner() {
			t.Errorf("%s has more than the Role of the other side", name)
		}
	}
}

func TestAnAgentHasARightOnlyTogetherWithItsUser(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		subjects []any
		want     bool
	}{
		"only the agent": {list("agent:budi"), false},
		"only the user":  {list("user:budi"), false},
		"both":           {list("agent:budi", "user:budi"), true},
	} {
		set := load(t, map[string][]any{"dev": list(rule(list("get"), nil))}, map[string][]any{"dev": tt.subjects})
		j := set.For(principal.Agent("budi"), principal.CLI)
		if got := j.May(ask(kinds.VerbGet, "", service(nil), nil)) == nil; got != tt.want {
			t.Errorf("%s: granted %t, want %t", name, got, tt.want)
		}
		if got := j.Bound("list kinds") == nil; got != tt.want {
			t.Errorf("%s: bound %t, want %t", name, got, tt.want)
		}
		owners := load(t, nil, map[string][]any{"owner": tt.subjects})
		if got := owners.IsOwner(principal.Agent("budi")); got != tt.want {
			t.Errorf("%s: an owner %t, want %t", name, got, tt.want)
		}
	}
}

func TestAnApplyNeedsTheWhenBeforeAndAfter(t *testing.T) {
	t.Parallel()
	set := load(t, map[string][]any{"dev": list(rule(list("apply"), map[string]any{"when": notProd}))}, map[string][]any{"dev": list("user:budi")})
	j := set.For(principal.User("budi"), principal.CLI)
	dev, prod := service(map[string]string{"env": "dev"}), service(map[string]string{"env": "prod"})
	for name, tt := range map[string]struct {
		is, was *object.Object
		want    bool
	}{
		"a new one": {dev, nil, true}, "one that stays": {dev, dev, true},
		"one taken out": {dev, prod, false}, "one put in": {prod, dev, false},
	} {
		if got := j.May(ask(kinds.VerbApply, "", tt.is, tt.was)) == nil; got != tt.want {
			t.Errorf("%s: granted %t, want %t", name, got, tt.want)
		}
	}
}
