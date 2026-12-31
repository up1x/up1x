package api_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
)

// markedMachine is a Machine whose resource is the file at path, marked
// with the fencingScope scope.
func (e *env) markedMachine(name, scope string) (object.Object, string) {
	e.t.Helper()
	path := filepath.Join(e.t.TempDir(), name)
	if err := os.WriteFile(path, []byte(scope), 0o600); err != nil {
		e.t.Fatal(err)
	}
	m := machine(name)
	m.Spec["test"] = map[string]any{"do": "mark", "file": path}
	return m, path
}

func (e *env) mark(path string) string {
	e.t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		e.t.Fatal(err)
	}
	return string(data)
}

// ownership returns status.ownership of the Machine name.
func (c *client) ownership(name string) any {
	c.t.Helper()
	var o object.Object
	c.must(api.MethodGet, api.GetParams{APIVersion: machineAPI, Kind: "Machine", Name: name}, &o)
	return o.Status[apply.StatusOwnership]
}

func machineRef(name string) render.ObjectRef {
	return render.ObjectRef{APIVersion: machineAPI, Kind: "Machine", Name: name}
}

func TestAnAdoptTakesOverAResourceAnotherStoreMarkedAndTheNextConvergeSucceeds(t *testing.T) {
	e := newEnv(t)
	e.applyWorkspace()
	c := e.connect("cli")
	m, path := e.markedMachine("m1", "other-store")
	var res apply.Result
	c.must(api.MethodApply, api.ApplyParams{Objects: []object.Object{m}}, &res)
	failed := e.await(res.Runs[0], kinds.PhaseFailed)
	if failed.Status.Error == nil || jsonrpc.Code(failed.Status.Error.Code) != jsonrpc.CodeConflict {
		t.Fatalf("converge of a resource of another Store = %+v, want a Conflict", failed.Status.Error)
	}
	if got := c.ownership("m1"); got != nil {
		t.Errorf("ownership before the adopt = %v, want none", got)
	}

	var adopted apply.AdoptResult
	c.must(api.MethodAdopt, api.AdoptParams{Targets: []render.ObjectRef{machineRef("m1")}}, &adopted)
	if len(adopted.Runs) != 1 {
		t.Fatalf("adopt made %v, want one Run", adopted.Runs)
	}
	done := e.await(adopted.Runs[0], kinds.PhaseSucceeded)
	if done.Spec.Action != "adopt" || done.Status.Lease == nil {
		t.Errorf("the Run of the adopt = %+v, want the action adopt holding the lease", done)
	}
	e.awaitSettled(adopted.Runs[0])
	if got := c.ownership("m1"); got != string(object.Adopted) {
		t.Errorf("ownership after the adopt = %v, want adopted", got)
	}
	if got := e.mark(path); got != done.Status.Lease.FencingScope {
		t.Errorf("mark after the adopt = %q, want the fencingScope of this Store %q", got, done.Status.Lease.FencingScope)
	}

	var again apply.Result
	c.must(api.MethodApply, api.ApplyParams{Objects: []object.Object{m}}, &again)
	if len(again.Runs) != 1 {
		t.Fatalf("apply after the adopt made %v, want the converge again", again.Runs)
	}
	e.await(again.Runs[0], kinds.PhaseSucceeded)
}

func TestAPolicyThatDeniesTheAdoptDeniesTheRunAndLeavesTheMark(t *testing.T) {
	e := newEnv(t)
	policy := "---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: no-adopt }\nspec:\n" +
		"  match: { kinds: [" + machineGroup + "/Machine], actions: [adopt] }\n  decision: deny\n"
	if err := os.WriteFile(filepath.Join(e.dir, "up1x.yaml"), []byte(files()["up1x.yaml"]+policy), 0o600); err != nil {
		t.Fatal(err)
	}
	e.applyWorkspace()
	c := e.connect("cli")
	m, path := e.markedMachine("m1", "other-store")
	c.must(api.MethodApply, api.ApplyParams{Objects: []object.Object{m}, SaveOnly: true}, &apply.Result{})
	var adopted apply.AdoptResult
	c.must(api.MethodAdopt, api.AdoptParams{Targets: []render.ObjectRef{machineRef("m1")}}, &adopted)
	e.await(adopted.Runs[0], kinds.PhaseDenied)
	e.awaitSettled(adopted.Runs[0])
	if got := e.mark(path); got != "other-store" {
		t.Errorf("mark after a denied adopt = %q, want it unchanged", got)
	}
	if got := c.ownership("m1"); got != nil {
		t.Errorf("ownership after a denied adopt = %v, want none", got)
	}
}

func TestTheAPITellsThatAnObjectIsObserved(t *testing.T) {
	e := newEnv(t)
	e.applyWorkspace()
	c := e.connect("cli")
	m := machine("m1")
	m.Metadata.Annotations = map[string]string{object.AnnotationOwnership: string(object.Observed)}
	var res apply.Result
	c.must(api.MethodApply, api.ApplyParams{Objects: []object.Object{m}}, &res)
	if len(res.Runs) != 0 {
		t.Errorf("api/apply of an observed Machine made the Runs %v, want none", res.Runs)
	}
	var o object.Object
	c.must(api.MethodGet, api.GetParams{APIVersion: machineAPI, Kind: "Machine", Name: "m1"}, &o)
	if !o.Metadata.Observed() || o.Status[apply.StatusOwnership] != "observed" {
		t.Errorf("api/get = %+v with the status %v, want it observed", o.Metadata, o.Status)
	}
	old := map[string]any{"apiVersion": machineAPI, "kind": "Machine", "metadata": map[string]any{"name": "m2", "ownership": "observed"}, "spec": map[string]any{}}
	if err := c.call(api.MethodApply, map[string]any{"objects": []any{old}}, &res); err == nil || !strings.Contains(err.Error(), "ownership") {
		t.Errorf("api/apply with metadata.ownership = %v, want an unknown field", err)
	}
}

func TestOwnershipAdoptedCannotBeWrittenAndComesOnlyFromAnAdopt(t *testing.T) {
	e := newEnv(t)
	e.applyWorkspace()
	c := e.connect("cli")
	m := machine("m1")
	m.Metadata.Annotations = map[string]string{object.AnnotationOwnership: string(object.Adopted)}
	if err := c.call(api.MethodApply, api.ApplyParams{Objects: []object.Object{m}}, &apply.Result{}); code(err) != jsonrpc.CodeInvalidInput {
		t.Errorf("api/apply with ownership adopted = %v, want invalid input", err)
	}
	var res apply.Result
	c.must(api.MethodApply, api.ApplyParams{Objects: []object.Object{machine("m1")}}, &res)
	e.await(res.Runs[0], kinds.PhaseSucceeded)
	e.awaitSettled(res.Runs[0])
	if got := c.ownership("m1"); got != nil {
		t.Errorf("ownership after a converge = %v, want none", got)
	}
}

func TestAnAdoptFromAScopeMakesARunPerObjectThatCanAdoptAndSkipsTheOthers(t *testing.T) {
	e := newEnv(t)
	e.applyWorkspace()
	c := e.connect("cli")
	m1, p1 := e.markedMachine("m1", "old-store")
	m2, p2 := e.markedMachine("m2", "third-store")
	disk := object.Object{APIVersion: machineAPI, Kind: "Disk", Metadata: object.Meta{Name: "d1"}, Spec: map[string]any{"size": int64(1)}}
	c.must(api.MethodApply, api.ApplyParams{Objects: []object.Object{m1, m2, disk}, SaveOnly: true}, &apply.Result{})

	var res apply.AdoptResult
	c.must(api.MethodAdopt, api.AdoptParams{FromScope: "old-store"}, &res)
	if len(res.Runs) != 2 {
		t.Fatalf("adopt from a scope made %v, want two Runs", res.Runs)
	}
	if len(res.Skipped) != 1 || res.Skipped[0].Target.Kind != "Disk" || res.Skipped[0].Message == "" {
		t.Errorf("skipped = %+v, want the Disk with a message", res.Skipped)
	}
	phases := map[string]kinds.Phase{}
	for _, name := range res.Runs {
		r := e.runOf(name)
		if r.Spec.FromScope != "old-store" {
			t.Errorf("Run %s has fromScope %q, want old-store", name, r.Spec.FromScope)
		}
		want := kinds.PhaseSucceeded
		if r.Spec.Target.Name == "m2" {
			want = kinds.PhaseFailed
		}
		phases[r.Spec.Target.Name] = e.await(name, want).Status.Phase
		e.awaitSettled(name)
	}
	if got := c.ownership("m2"); got != nil {
		t.Errorf("ownership after an adopt that failed = %v, want none", got)
	}
	if len(phases) != 2 {
		t.Errorf("the Runs target %v, want m1 and m2", phases)
	}
	if e.mark(p1) == "old-store" {
		t.Error("the mark of the old Store stays after the adopt from it")
	}
	if got := e.mark(p2); got != "third-store" {
		t.Errorf("mark of a third Store = %q, want it left as it is", got)
	}
	if err := c.call(api.MethodAdopt, api.AdoptParams{Targets: []render.ObjectRef{{APIVersion: machineAPI, Kind: "Disk", Name: "d1"}}}, &res); reason(err) != apply.ReasonNoAdopt {
		t.Errorf("adopt of a Disk = %v, want %s", err, apply.ReasonNoAdopt)
	}
	if err := c.call(api.MethodAdopt, api.AdoptParams{}, &res); code(err) != jsonrpc.CodeInvalidInput {
		t.Errorf("adopt of nothing = %v, want invalid input", err)
	}
}

func TestTheAdoptCannotBeRunThroughTheAPI(t *testing.T) {
	e := newEnv(t)
	e.applyWorkspace()
	c := e.connect("cli")
	c.saveMachines("m1")
	err := c.call(api.MethodRun, api.RunParams{Target: api.Ref{APIVersion: machineAPI, Kind: "Machine", Name: "m1"}, Action: "adopt"}, &api.RunResult{})
	if code(err) != jsonrpc.CodeDenied || reason(err) != run.ReasonLifecycleAction {
		t.Errorf("api/run of the adopt = %v, want -32010 %s", err, run.ReasonLifecycleAction)
	}
}

// awaitSettled waits until the outcome of the Run named name is written
// into its target.
func (e *env) awaitSettled(name string) {
	e.t.Helper()
	for range 3000 {
		if !e.runOf(name).Unsettled() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	e.t.Fatalf("Run %s is not settled", name)
}
