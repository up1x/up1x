package apply_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
)

// chain returns the Person first with the spec first, the Person mid that reads
// its email, and the App solo whose host is the email of mid.
func (e *lcEnv) chain(first string) (from, mid, solo object.Object) {
	return e.object("Person", "first", first),
		e.object("Person", "mid", `{"email": "${refs['person/first'].status.outputs.email}"}`),
		e.object("App", "solo", `{"host": "${refs['person/mid'].status.outputs.email}"}`)
}

func TestAnObjectThatIsSentReadsWhatRendersAgainBeforeIt(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnv(t)
	first, mid, solo := e.chain(`{"email": "old@example.com"}`)
	e.settled(e.apply(first, mid, solo).Runs[0])

	// Nobody sends mid, through which solo reads first.
	first, _, _ = e.chain(`{"email": "new@example.com"}`)
	req := apply.Request{Objects: []object.Object{first, solo}, DryRun: true}
	dry, err := e.try(req)
	if err != nil {
		t.Fatal(err)
	}
	req.DryRun, req.Expect = false, dry.Digest
	res, err := e.try(req)
	if err != nil {
		t.Fatalf("the apply that the dry run showed is refused: %v", err)
	}
	for name, got := range map[string]*apply.Result{"dry run": dry, "apply": res} {
		var ops []string
		for _, ch := range got.Changes {
			ops = append(ops, string(ch.Op)+" "+ch.Target.Name)
		}
		if want := []string{"update first", "update solo", "update mid"}; !slices.Equal(ops, want) {
			t.Errorf("changes of the %s = %v, want %v", name, ops, want)
		} else if d := got.Changes[1].Diff; len(d) != 1 || d[0].Value != "new@example.com" || got.Changes[1].Converge == nil {
			t.Errorf("change of solo in the %s = %+v, want the new host and a converge", name, got.Changes[1])
		}
	}
	if len(res.Runs) != 1 {
		t.Fatalf("Runs = %v, want the converge of solo alone", res.Runs)
	}
	e.settled(res.Runs[0])
	if rec, _ := e.lookup(solo); rec.Effective["host"] != "new@example.com" {
		t.Errorf("host = %v, want the new one", rec.Effective["host"])
	}
	if n := len(e.runs(solo, run.LifecycleConverge)); n != 2 {
		t.Errorf("%d converges of solo, want one more", n)
	}
}

func TestAnUnchangedReaderRecoversWithWhatItReadsThroughAnObjectNobodySends(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnv(t)
	first, mid, solo := e.chain(`{"email": "old@example.com"}`)
	e.settled(e.apply(first, mid, solo).Runs[0])
	// The host of an App is a string.
	e.outputs(mid, map[string]any{"email": []any{"new@example.com"}})
	e.failsToRender(solo, "/spec/host")

	first, _, _ = e.chain(`{"email": "new@example.com"}`)
	res := e.apply(first, solo)
	if ch := res.Changes[1]; ch.Op != apply.OpUpdate || len(ch.Warnings) != 0 {
		t.Errorf("change of solo = %+v, want an update without a warning", ch)
	}
	rec, _ := e.lookup(solo)
	if rec.Effective["host"] != "new@example.com" || condition(rec, render.ConditionReady)["reason"] == render.ReasonRenderFailed {
		t.Errorf("solo has the host %v, status %v; want it to render with the new one", rec.Effective["host"], rec.Object.Status)
	}
	if len(res.Runs) != 1 {
		t.Fatalf("Runs = %v, want the converge of solo", res.Runs)
	}
	e.settled(res.Runs[0])
}

func TestAnObjectThatClosesACycleWithOneNobodySendsIsRefused(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnv(t)
	person := func(name, reads string) object.Object {
		return e.object("Person", name, `{"email": "${refs['person/`+reads+`'].status.outputs.email}"}`)
	}
	e.apply(person("a", "b"))
	_, err := e.try(apply.Request{Objects: []object.Object{person("b", "a")}})
	if ae := refused(t, err, apply.ReasonInvalidSpec); !strings.Contains(ae.Message, "in a cycle") {
		t.Errorf("message = %q, want the cycle", ae.Message)
	}
}

func TestOutputsReachObjectsThatAreStoredInACycle(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnv(t)
	db := e.object("Db", "main", `{}`)
	x, y := e.object("App", "x", `{"host": "${refs['db/main'].status.outputs.host}"}`), e.object("App", "y", `{"host": "${refs['db/main'].status.outputs.host}"}`)
	if _, err := e.try(apply.Request{Objects: []object.Object{db, x, y}, SaveOnly: true}); err != nil {
		t.Fatal(err)
	}
	if err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		for _, p := range [][2]object.Object{{x, y}, {y, x}} {
			rec, err := tx.Get(t.Context(), p[0].Key())
			if err != nil {
				return err
			}
			rec.DependsOn = append(rec.DependsOn, p[1].Key())
			if _, err := tx.Update(t.Context(), rec, nil); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	e.outputs(db, map[string]any{"host": "db.local"})
	for _, obj := range []object.Object{x, y} {
		if rec, _ := e.lookup(obj); rec.Effective["host"] != "db.local" {
			t.Errorf("host of %s = %v, want db.local", obj.Metadata.Name, rec.Effective["host"])
		}
	}
}
