package apply_test

import (
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
)

// teamFiles are pairFiles with a Composition Team, of which no child converges: a
// Person, lead, a Person, deputy, that reads what lead holds, and a Composition Card
// of another Person, holder. The children after them are those of more.
func teamFiles(more string) map[string]string {
	files := pairFiles(byName)
	files["pkgs/svc/defs/card.yaml"] = composedKind("Card", "cards", "email: { type: string }",
		"    - { id: holder, template: { apiVersion: svc.example.com/v1, kind: Person, spec: { email: \"${self.spec.email}\" } } }\n")
	files["pkgs/svc/defs/team.yaml"] = composedKind("Team", "teams", "email: { type: string }",
		"    - { id: deputy, template: { apiVersion: svc.example.com/v1, kind: Person, spec: { email: \"${lead.status.outputs.email}\" } } }\n"+
			"    - { id: card, template: { apiVersion: svc.example.com/v1, kind: Card, spec: { email: \"${deputy.status.outputs.email}\" } } }\n"+
			"    - { id: lead, template: { apiVersion: svc.example.com/v1, kind: Person, spec: { email: \"${self.spec.email}\" } } }\n"+more)
	return files
}

// people fails the test unless the children of the Team shop in it hold email.
func (e *lcEnv) people(email string, ids ...string) {
	e.t.Helper()
	for _, id := range ids {
		if p, ok := e.child("Person", id); !ok || p.Effective["email"] != email {
			e.t.Errorf("%s = %v, want it stored with %s", id, p.Effective, email)
		}
	}
}

func TestAnApplyWritesTheChildrenOfACompositionThatNothingConverges(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, teamFiles(""))
	team := func(email string) object.Object { return e.object("Team", "shop", `{"email": "`+email+`"}`) }

	if _, err := e.try(apply.Request{Objects: []object.Object{team("a@example.com")}, DryRun: true}); err != nil {
		t.Fatal(err)
	}
	if _, ok := e.child("Person", "lead"); ok {
		t.Fatal("a dry run wrote lead")
	}
	for _, email := range []string{"a@example.com", "b@example.com"} {
		res, err := e.try(apply.Request{Objects: []object.Object{team(email)}, SaveOnly: email != "a@example.com"})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Runs) != 0 {
			t.Errorf("Runs = %v, want none", res.Runs)
		}
		e.people(email, "lead", "deputy", "card-holder")
	}
	rec, _ := e.lookup(team("b@example.com"))
	if !render.ConditionTrue(rec.Object, render.ConditionReady) {
		t.Errorf("status of the Team = %v, want it Ready", rec.Object.Status)
	}

	versions := func() (out []string) {
		for _, c := range []struct{ kind, id string }{{"Person", "lead"}, {"Person", "deputy"}, {"Card", "card"}, {"Person", "card-holder"}} {
			child, _ := e.child(c.kind, c.id)
			out = append(out, child.Object.Metadata.ResourceVersion)
		}
		rec, _ := e.lookup(team(""))
		return append(out, rec.Object.Metadata.ResourceVersion)
	}
	before := strings.Join(versions(), " ")
	res := e.apply(team("b@example.com"))
	if after := strings.Join(versions(), " "); after != before || len(res.Runs) != 0 || res.Changes[0].Op != apply.OpNone {
		t.Errorf("apply again: versions %s, Runs %v, op %s; want %s, none and no change", after, res.Runs, res.Changes[0].Op, before)
	}

	// A Composition that an up1x stored without its children gets them all the same.
	lead, _ := e.child("Person", "lead")
	if err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		return tx.Delete(t.Context(), lead.Object.Key(), lead.Object.Metadata.ResourceVersion)
	}); err != nil {
		t.Fatal(err)
	}
	e.apply(team("b@example.com"))
	e.people("b@example.com", "lead", "deputy")

	if _, err := e.delete(team("")); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"lead", "deputy", "card-holder"} {
		if _, ok := e.child("Person", id); ok {
			t.Errorf("%s is still there without its Team", id)
		}
	}
}

func TestAChildThatWaitsForAValueIsWrittenOnceThatIsKnown(t *testing.T) {
	t.Parallel()
	files := teamFiles("")
	// A Tool has an action and nothing that converges it, so that is what gives its outputs.
	files["pkgs/svc/defs/tool.yaml"] = strings.NewReplacer("Node", "Tool", "nodes", "tools", "node", "tool",
		"  lifecycle: { converge: up, delete: down }\n", "").Replace(files["pkgs/svc/defs/node.yaml"])
	files["pkgs/svc/defs/team.yaml"] = composedKind("Team", "teams", "email: { type: string }",
		"    - { id: tool, template: { apiVersion: svc.example.com/v1, kind: Tool, spec: {} } }\n"+
			"    - { id: lead, template: { apiVersion: svc.example.com/v1, kind: Person, spec: { email: \"${tool.status.outputs.host}\" } } }\n")
	e := newLifecycleEnvWith(t, files)
	team := e.object("Team", "shop", `{}`)
	e.apply(team)
	rec, _ := e.lookup(team)
	ready := condition(rec, render.ConditionReady)
	if msg, _ := ready["message"].(string); ready["status"] != "False" || !strings.HasSuffix(msg, ": lead") {
		t.Errorf("Ready of the Team = %v, want False naming lead", ready)
	}
	if _, ok := e.child("Person", "lead"); ok {
		t.Error("lead is stored without its email")
	}
	tool, ok := e.child("Tool", "tool")
	if !ok {
		t.Fatal("tool is not stored")
	}

	// The plugin of the Tool writes its outputs outside a Run.
	err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		tool.Object.Status = map[string]any{"outputs": map[string]any{"host": "a.local"}}
		if _, err := tx.Update(t.Context(), tool, nil); err != nil {
			return err
		}
		s := &apply.Settler{Catalog: e.cat, Project: e.applier.Project, Policies: e.applier.Policies}
		_, err := s.OutputsChanged(t.Context(), tx, tool.Object.Key())
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	e.people("a.local", "lead")
	if rec, _ = e.lookup(team); !render.ConditionTrue(rec.Object, render.ConditionReady) {
		t.Errorf("status of the Team = %v, want it Ready", rec.Object.Status)
	}
}

func TestAChildThatTheDefinitionNoLongerHasIsForgottenByTheNextApply(t *testing.T) {
	t.Parallel()
	const extra = "    - { id: extra, template: { apiVersion: svc.example.com/v1, kind: Card, spec: { email: x@example.com } } }\n"
	e := newLifecycleEnvWith(t, teamFiles(extra))
	team := e.object("Team", "shop", `{"email": "a@example.com"}`)
	e.apply(team)
	e.people("x@example.com", "extra-holder")

	e.stop()
	next, _ := newEnvOn(t, e.store, teamFiles(""), nil)
	next.apply(team)
	if _, ok := next.child("Card", "extra"); ok {
		t.Error("extra is still there")
	}
	if _, ok := next.child("Person", "extra-holder"); ok {
		t.Error("the child of extra is still there")
	}
	next.people("a@example.com", "lead", "deputy", "card-holder")
}

func TestAnObjectOutsideGetsWhatAChildThatAnApplyWritesHolds(t *testing.T) {
	t.Parallel()
	files := teamFiles("")
	files["pkgs/svc/defs/person.yaml"] = strings.Replace(files["pkgs/svc/defs/person.yaml"], "properties: {",
		"properties: { boss: { type: string, x-up1x-ref: { kind: svc.example.com/Person } },", 1)
	e := newLifecycleEnvWith(t, files)
	reader := e.object("Person", "reader", `{"email": "${refs[\"person/shop-deputy\"].status.outputs.email}"}`)
	for _, email := range []string{"a@example.com", "b@example.com"} {
		e.apply(reader, e.object("Team", "shop", `{"email": "`+email+`"}`))
		if rec, _ := e.lookup(reader); rec.Effective["email"] != email {
			t.Errorf("reader = %v, want the email %s of deputy", rec.Effective, email)
		}
	}
}

func TestAChildOfACompositionWrittenThroughTheAPICountsAsWrittenThere(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, teamFiles(""))
	team := e.object("Team", "shop", `{"email": "a@example.com"}`)
	if _, err := e.try(apply.Request{Objects: []object.Object{team}, FieldManager: "mcp", Principal: agent, Surface: principal.MCP}); err != nil {
		t.Fatal(err)
	}
	lead, ok := e.child("Person", "lead")
	if !ok {
		t.Fatal("lead is not stored")
	}
	r, _, err := render.ReadRendered(lead)
	if err != nil || len(r.APIContribution) == 0 {
		t.Errorf("contribution of lead = %v, %v; want that of the write of its Team", r.APIContribution, err)
	}
	revs, err := e.store.Revisions(t.Context(), lead.Object.Key())
	if err != nil || len(revs) == 0 || revs[0].Author.Principal != agent.String() {
		t.Errorf("revisions of lead = %+v, %v; want the agent as author", revs, err)
	}
}

func TestTheApprovalOfAnActionStaysAsItIsOnceTheChildIsStored(t *testing.T) {
	t.Parallel()
	files := teamFiles("")
	files["up1x.yaml"] += "---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: ask-steps }\nspec:\n" +
		"  match: { kinds: [svc.example.com/Step], actions: [up] }\n  decision: require\n  require: { input: { type: approval, from: [group:owner] } }\n"
	files["pkgs/svc/defs/step.yaml"] = strings.NewReplacer("Node", "Step", "nodes", "steps", "node", "step",
		"  lifecycle: { converge: up, delete: down }\n", "").Replace(files["pkgs/svc/defs/node.yaml"])
	files["pkgs/svc/defs/team.yaml"] = composedKind("Team", "teams", "email: { type: string }",
		"    - { id: step, template: { apiVersion: svc.example.com/v1, kind: Step, spec: {} } }\n") +
		"  actions:\n    - { name: go, steps: [{ name: step, target: compose/step, action: up }] }\n"
	e := newLifecycleEnvWith(t, files)
	team := e.object("Team", "shop", `{}`)
	e.apply(team)
	name := e.request(team, "go")
	e.eventually("the Run to ask", func() bool { return e.inputsOf(name) == 1 })
	e.apply(team)
	e.approve(name)
	if c := e.settled(name); c.Status.Phase != kinds.PhaseSucceeded || len(c.Status.Obligations) != 1 {
		t.Errorf("Run = %s %+v with obligations %+v, want Succeeded with one approval", c.Status.Phase, c.Status.Error, c.Status.Obligations)
	}
}

func TestAChildThatWaitedForAValueIsWrittenAsWhoeverSetItsComposition(t *testing.T) {
	t.Parallel()
	files := teamFiles("")
	files["pkgs/svc/defs/tool.yaml"] = strings.NewReplacer("Node", "Tool", "nodes", "tools", "node", "tool",
		"  lifecycle: { converge: up, delete: down }\n", "").Replace(files["pkgs/svc/defs/node.yaml"])
	files["pkgs/svc/defs/team.yaml"] = composedKind("Team", "teams", "email: { type: string }",
		"    - { id: tool, template: { apiVersion: svc.example.com/v1, kind: Tool, spec: {} } }\n"+
			"    - { id: lead, template: { apiVersion: svc.example.com/v1, kind: Person, spec: { email: \"${tool.status.outputs.host}\" } } }\n")
	e := newLifecycleEnvWith(t, files)
	e.apply(object.Object{APIVersion: kinds.APIVersion, Kind: kinds.RoleBinding, Metadata: object.Meta{Name: "owner"}, Spec: kerneltest.Map(t, `{"role": "owner", "subjects": ["user:siti", "user:upik"]}`)},
		object.Object{APIVersion: kinds.APIVersion, Kind: kinds.RoleBinding, Metadata: object.Meta{Name: "dev"}, Spec: kerneltest.Map(t, `{"role": "dev", "subjects": ["user:budi"]}`)},
		object.Object{APIVersion: kinds.APIVersion, Kind: kinds.Role, Metadata: object.Meta{Name: "dev"}, Spec: kerneltest.Map(t, `{"rules": [{"kinds": ["svc.example.com/Team"], "verbs": ["apply"]}]}`)})
	e.applier.Serve = true
	if _, err := e.by(budi, e.object("Team", "shop", `{}`)); err != nil {
		t.Fatal(err)
	}
	tool, ok := e.child("Tool", "tool")
	if !ok {
		t.Fatal("tool is not stored")
	}
	// A Run on the Tool that siti, an owner, asked for gives the value.
	err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		tool.Object.Status = map[string]any{"outputs": map[string]any{"host": "a.local"}}
		if _, err := tx.Update(t.Context(), tool, nil); err != nil {
			return err
		}
		s := &apply.Settler{Catalog: e.cat, Project: e.applier.Project, Policies: e.applier.Policies, Serve: true}
		_, err := s.Settle(t.Context(), tx, run.Created{
			Spec: kinds.RunSpec{
				Target: kinds.ObjectRef{APIVersion: tool.Object.APIVersion, Kind: "Tool", Name: tool.Object.Metadata.Name, UID: tool.Object.Metadata.UID},
				Action: "up", Principal: siti.String(),
			},
			Status: kinds.RunStatus{Phase: kinds.PhaseSucceeded},
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	e.people("a.local", "lead")
	lead, _ := e.child("Person", "lead")
	revs, err := e.store.Revisions(t.Context(), lead.Object.Key())
	if err != nil || len(revs) == 0 || revs[0].Author.Principal != budi.String() {
		t.Errorf("revisions of lead = %+v, %v; want budi, who applied the Team, as author", revs, err)
	}
}
