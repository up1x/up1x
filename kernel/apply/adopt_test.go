package apply_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
)

// adoptFiles are siteFiles whose Db adopts with its converge, up, and whose
// App adopts with its delete, down.
func adoptFiles() map[string]string {
	f := siteFiles("")
	const lc = "lifecycle: { converge: up, delete: down }"
	f["pkgs/svc/defs/db.yaml"] = strings.Replace(f["pkgs/svc/defs/db.yaml"], lc, "lifecycle: { converge: up, delete: down, adopt: up }", 1)
	f["pkgs/svc/defs/app.yaml"] = strings.Replace(f["pkgs/svc/defs/app.yaml"], lc, "lifecycle: { converge: up, delete: down, adopt: down }", 1)
	return f
}

func (e *lcEnv) adopt(req apply.AdoptRequest, objs ...object.Object) (*apply.AdoptResult, error) {
	req.Principal, req.Surface = upik, principal.CLI
	for _, o := range objs {
		req.Targets = append(req.Targets, render.ObjectRef{APIVersion: o.APIVersion, Kind: o.Kind, Name: o.Metadata.Name})
	}
	res, err := e.applier.Adopt(e.t.Context(), req)
	if err == nil {
		e.submit(res.Runs)
	}
	return res, err
}

func reasonOf(err error) string {
	if ae, ok := errors.AsType[*apply.Error](err); ok {
		return ae.Reason
	}
	return ""
}

func TestAnAdoptWhoseActionIsAlsoTheConvergeOrTheDeleteIsAnAdopt(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, adoptFiles())
	db, app := e.object("Db", "main", `{}`), e.object("App", "solo", `{}`)
	for _, name := range e.apply(db, app).Runs {
		e.settled(name)
	}
	res, err := e.adopt(apply.AdoptRequest{}, db, app)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range res.Runs {
		if c := e.settled(name); c.Status.Phase != kinds.PhaseSucceeded || c.Lifecycle() != run.LifecycleAdopt {
			t.Errorf("Run %s of %s = %s, lifecycle %q; want Succeeded, adopt", name, c.Spec.Action, c.Status.Phase, c.Lifecycle())
		}
	}
	for _, o := range []object.Object{db, app} {
		rec, ok := e.lookup(o)
		if !ok {
			t.Fatalf("%s %s is gone after its adopt", o.Kind, o.Metadata.Name)
		}
		if got := rec.Object.Status[apply.StatusOwnership]; got != string(object.Adopted) {
			t.Errorf("ownership of %s = %v, want adopted", o.Kind, got)
		}
	}
}

func TestAnAdoptLeavesTheChildrenOfACompositionToTheirParent(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, adoptFiles())
	for _, name := range e.apply(e.site("{"+dbGivesHost+`, "webTest": {}}`, nil)).Runs {
		e.settled(name)
	}
	child, ok := e.child("Db", "db")
	if !ok {
		t.Fatal("the Site has no child Db")
	}
	_, err := e.adopt(apply.AdoptRequest{}, child.Object)
	if reasonOf(err) != apply.ReasonNoAdopt || !strings.Contains(err.Error(), "Site shop") {
		t.Errorf("adopt of a child = %v, want %s naming its parent", err, apply.ReasonNoAdopt)
	}
	res, err := e.adopt(apply.AdoptRequest{FromScope: "old"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Runs) != 0 || !slices.ContainsFunc(res.Skipped, func(s apply.AdoptSkip) bool { return s.Target.Name == "shop-db" }) {
		t.Errorf("adopt from a scope = %+v, want the child skipped and no Run", res)
	}
}

func TestAnAdoptFromAScopeSkipsWhatCannotBeAdoptedAndAdoptsTheRest(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, adoptFiles())
	db := e.object("Db", "nohost", `{}`)
	late := e.object("App", "late", `{"host": "${refs['db/nohost'].status.outputs.host}"}`)
	seen := e.object("Db", "seen", `{}`)
	seen.Metadata.Ownership = object.Observed
	gone := e.object("Db", "gone", `{}`)
	for _, name := range e.apply(db, late, seen, gone).Runs {
		e.settled(name)
	}
	err := e.store.Tx(e.t.Context(), func(tx *store.Tx) error {
		rec, err := tx.Get(e.t.Context(), gone.Key())
		if err != nil {
			return err
		}
		rec.Object.Metadata.DeletionTimestamp = new(time.Now())
		_, err = tx.Update(e.t.Context(), rec, nil)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	res, err := e.adopt(apply.AdoptRequest{FromScope: "old"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Runs) != 1 || e.run(res.Runs[0]).Spec.Target.Name != "nohost" {
		t.Errorf("Runs = %v, want one of nohost", res.Runs)
	}
	var skipped []string
	for _, s := range res.Skipped {
		skipped = append(skipped, s.Target.Name)
	}
	slices.Sort(skipped)
	if want := []string{"gone", "late", "seen"}; !slices.Equal(skipped, want) {
		t.Errorf("skipped %v, want %v", res.Skipped, want)
	}
	for _, o := range []object.Object{seen, gone} {
		if _, err := e.adopt(apply.AdoptRequest{}, o); reasonOf(err) != apply.ReasonNoAdopt {
			t.Errorf("adopt of %s = %v, want %s", o.Metadata.Name, err, apply.ReasonNoAdopt)
		}
	}
	if _, err := e.adopt(apply.AdoptRequest{}, late); err == nil {
		t.Error("adopt of an object that does not render made a Run")
	}
	twice, err := e.adopt(apply.AdoptRequest{}, db, db)
	if err != nil || len(twice.Runs) != 1 {
		t.Errorf("adopt of one object named twice = %v %v, want one Run", twice, err)
	}
}

func TestAnObjectWhoseDeleteWaitsForItsApprovalIsNotAdopted(t *testing.T) {
	t.Parallel()
	f := adoptFiles()
	f["up1x.yaml"] += "---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: ask-down }\nspec:\n" +
		"  match: { kinds: [svc.example.com/Db], actions: [down] }\n" +
		"  decision: require\n  require: { input: { type: approval, from: [group:owner] } }\n"
	e := newLifecycleEnvWith(t, f)
	db := e.object("Db", "main", `{}`)
	for _, name := range e.apply(db).Runs {
		e.settled(name)
	}
	res, err := e.delete(db)
	if err != nil || len(res.Runs) != 1 {
		t.Fatalf("delete = %+v, %v, want one Run", res, err)
	}
	e.awaiting(res.Runs[0])
	if _, err := e.adopt(apply.AdoptRequest{}, db); reasonOf(err) != apply.ReasonNoAdopt {
		t.Errorf("adopt = %v, want %s", err, apply.ReasonNoAdopt)
	}
}

func TestAnAdoptThatChangesOutputsConvergesWhatReadsThem(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, adoptFiles())
	db := e.object("Db", "main", `{"test": {"do": "status", "status": {"outputs": {"host": "db.local"}}}}`)
	app := e.object("App", "solo", `{"host": "${refs['db/main'].status.outputs.host}"}`)
	e.converge(db, app)
	e.eventually("the converge of the App", func() bool {
		rec, _ := e.lookup(app)
		return converged(rec) > 0
	})
	got := e.settleWith(db, run.LifecycleAdopt, "db.elsewhere", app)
	if !slices.Equal(got.made, []string{"App/solo"}) || got.host != "db.elsewhere" {
		t.Errorf("an adopt with another host made converges of %v and gave the App host %v, want one of the App with db.elsewhere", got.made, got.host)
	}
	if got := e.settleWith(db, run.LifecycleAdopt, "db.local", app); got.made != nil {
		t.Errorf("an adopt with the same host made converges of %v, want none", got.made)
	}
}
