package apply_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
)

// makes are the actions of a Job that converges by make, whose step one does what its spec
// says and gives it as the outputs, and that is deleted by drop, whose step ends as its spec
// says.
const makes = "    - name: make\n      steps:\n" +
	"        - { name: one, target: node/box, action: notify, with: { do: \"${self.spec.do}\", file: \"${self.spec.file}\", succeedAt: 2, outputs: { text: \"${self.spec.text}\" }, args: [\"${self.spec.note}\"] } }\n" +
	"      outputs: { text: \"${steps.one.outputs.text}\" }\n" +
	"    - { name: drop, steps: [{ name: gone, target: node/box, action: notify, with: { do: \"${self.spec.drop}\", file: \"${self.spec.file}\" } }] }\n"

const makesProps = "do: { type: string, default: succeed }, drop: { type: string, default: succeed }, file: { type: string, default: none }, text: { type: string, default: one }, note: { type: string, default: a }"

// convergeFiles are jobFiles of a Job with lifecycle, and an App that may refer to a Node.
func convergeFiles(props, compose, lifecycle, actions string) map[string]string {
	files := jobFiles(props, compose, actions)
	files["pkgs/svc/defs/job.yaml"] = strings.Replace(files["pkgs/svc/defs/job.yaml"], "  owner: { compose: true }\n", "  owner: { compose: true }\n  lifecycle: "+lifecycle+"\n", 1)
	files["pkgs/svc/defs/app.yaml"] = strings.Replace(files["pkgs/svc/defs/app.yaml"], "            host: { type: string }\n",
		"            host: { type: string }\n            box: { type: string, x-up1x-ref: { kind: svc.example.com/Node } }\n            job: { type: string, x-up1x-ref: { kind: svc.example.com/Job } }\n", 1)
	return files
}

const makeAndDrop = "{ converge: make, delete: drop }"

// newMakesEnv is an lcEnv of a Job of makes with spec, which the App web reads.
func newMakesEnv(t *testing.T, spec string) (e *lcEnv, job, app object.Object) {
	t.Helper()
	e = newLifecycleEnvWith(t, convergeFiles(makesProps, "", makeAndDrop, makes))
	job, app = e.object("Job", "shop", spec), e.object("App", "web", `{"host": "${refs['job/shop'].status.outputs.text}"}`)
	return e, job, app
}

// oneRun applies objs, which makes one Run, and returns that once it settled.
func (e *lcEnv) oneRun(objs ...object.Object) run.Created {
	e.t.Helper()
	res := e.apply(objs...)
	if len(res.Runs) != 1 {
		e.t.Fatalf("apply made Runs %v, want one", res.Runs)
	}
	return e.settled(res.Runs[0])
}

func ready(rec any) (status, reason any) {
	c, _ := rec.(map[string]any)
	return c["status"], c["reason"]
}

// wantStatus checks the outputs of obj and its condition Ready.
func (e *lcEnv) wantStatus(obj object.Object, outputs map[string]any, status, reason any) {
	e.t.Helper()
	rec, _ := e.lookup(obj)
	got, _ := rec.Object.Status["outputs"].(map[string]any)
	if diff := cmp.Diff(outputs, got); diff != "" {
		e.t.Errorf("status.outputs of %s (-want +got):\n%s", obj.Metadata.Name, diff)
	}
	if s, r := ready(condition(rec, render.ConditionReady)); s != status || r != reason {
		e.t.Errorf("Ready of %s = %v %v, want %v %v", obj.Metadata.Name, s, r, status, reason)
	}
}

func TestAnApplyConvergesByStepsAndWhatReadsTheOutputsFollows(t *testing.T) {
	t.Parallel()
	e, job, app := newMakesEnv(t, `{}`)
	text := func(s string) map[string]any { return map[string]any{"text": s} }
	c := e.oneRun(e.object("Node", "box", `{}`), job, app)
	if c.Status.Phase != kinds.PhaseSucceeded || c.Spec.Action != "make" || c.Lifecycle() != run.LifecycleConverge {
		t.Fatalf("%s = %s %+v, want the converge to succeed", c.Spec.Action, c.Status.Phase, c.Status.Error)
	}
	e.wantStatus(job, text("one"), "True", nil)
	rec, _ := e.lookup(job)
	if converged(rec) != rec.Object.Metadata.Generation {
		t.Errorf("convergedGeneration = %d, want %d", converged(rec), rec.Object.Metadata.Generation)
	}
	follows := func(n int, by run.Created, host string) {
		t.Helper()
		runs := e.runs(app, run.LifecycleConverge)
		if len(runs) != n {
			t.Fatalf("%d converges of the App, want %d", len(runs), n)
		}
		last := e.settled(runs[n-1].Record.Object.Metadata.Name)
		if rec, _ := e.lookup(app); last.Status.Phase != kinds.PhaseSucceeded || rec.Effective["host"] != host {
			t.Errorf("the App has %v after its converge %s, want %s", rec.Effective["host"], last.Status.Phase, host)
		}
		if last.Spec.CausedBy == nil || last.Spec.CausedBy.Run != by.Record.Object.Metadata.Name {
			t.Errorf("the converge of the App is caused by %+v, want the Run of the Job", last.Spec.CausedBy)
		}
	}
	follows(1, c, "one")
	if again := e.apply(job); len(again.Runs) != 0 {
		t.Errorf("apply again made Runs %v", again.Runs)
	}
	// The outputs stay as they are, and so does what reads them.
	first := c
	if c = e.oneRun(e.object("Job", "shop", `{"note": "b"}`)); c.Status.Phase != kinds.PhaseSucceeded {
		t.Fatalf("converge = %s %+v", c.Status.Phase, c.Status.Error)
	}
	follows(1, first, "one")
	c = e.oneRun(e.object("Job", "shop", `{"text": "two"}`))
	e.wantStatus(job, text("two"), "True", nil)
	follows(2, c, "two")
	// One that fails keeps what the last one that succeeded gave.
	if c := e.oneRun(e.object("Job", "shop", `{"text": "three", "do": "fail"}`)); c.Status.Phase != kinds.PhaseFailed {
		t.Fatalf("converge = %s, want Failed", c.Status.Phase)
	}
	e.wantStatus(job, text("two"), "False", apply.ReasonConvergeFailed)
	follows(2, c, "two")
}

func TestAFolderThatChangedConvergesTheKindThatReadsItByItsSteps(t *testing.T) {
	t.Parallel()
	const files = "site: { type: string, format: up1x-dir }, page: { type: string, format: up1x-file }"
	made := convergeFiles(files, "", "{ converge: make }", "    - name: make\n      steps:\n"+
		"        - { name: pack, when: \"has(self.spec.site) && self.spec.site.files > 0\", target: node/box, action: notify, with: { args: [\"${self.spec.site.path}\", \"${self.spec.site.digest}\", \"${self.spec.page.size}\"] } }\n"+
		"      finally: [{ name: tell, target: node/box, action: notify, with: { args: [\"${self.spec.page.path}\"] } }]\n"+
		"      outputs: { text: \"${self.spec.site.digest}\" }\n")
	made["pkgs/svc/defs/crew.yaml"] = composedKind("Crew", "crews", files,
		"    - { id: job, template: { apiVersion: svc.example.com/v1, kind: Job, spec: { site: \"${self.spec.site}\", page: \"${self.spec.page}\" } } }\n")
	for _, kind := range []string{"Job", "Crew"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			e := newLifecycleEnvWith(t, made)
			top := e.object(kind, "shop", `{"site": "./site", "page": "p.txt"}`)
			job := top
			if kind == "Crew" {
				job = e.object("Job", "shop-job", `{}`)
			}
			app := e.object("App", "web", `{"host": "${refs['job/`+job.Metadata.Name+`'].status.outputs.text}"}`)
			// converged checks what the steps of the converge read, and returns the digest.
			converged := func(c run.Created) string {
				t.Helper()
				if kind == "Crew" {
					c = e.run(c.Status.Calls[0].Run)
				}
				if c.Status.Phase != kinds.PhaseSucceeded || stepsRun(c) != "pack Succeeded, tell Succeeded" {
					t.Fatalf("make = %s %+v after %q, want it to succeed", c.Status.Phase, c.Status.Error, stepsRun(c))
				}
				rec, _ := e.lookup(job)
				site, _ := rec.Effective["site"].(map[string]any)
				digest, _ := site["digest"].(string)
				var args []any
				for _, child := range e.childRuns(c.Record.Object.Metadata.Name) {
					args = append(args, child.Spec.Inputs["args"].([]any)...)
				}
				if diff := cmp.Diff([]any{"./site", digest, "3", "p.txt"}, args); diff != "" {
					t.Errorf("args (-want +got):\n%s", diff)
				}
				e.wantStatus(job, map[string]any{"text": digest}, "True", nil)
				for _, c := range e.runs(app, run.LifecycleConverge) {
					e.settled(c.Record.Object.Metadata.Name)
				}
				return digest
			}
			e.files(map[string]string{"site/a": "a", "p.txt": "one"})
			first := converged(e.oneRun(e.object("Node", "box", `{}`), top, app))
			if again := e.apply(top); len(again.Runs) != 0 {
				t.Errorf("apply again made Runs %v", again.Runs)
			}
			e.files(map[string]string{"site/a": "b"})
			second := converged(e.oneRun(top))
			if second == first {
				t.Errorf("the digest is still %s", first)
			}
			// What reads the outputs follows the content.
			if rec, _ := e.lookup(app); rec.Effective["host"] != second {
				t.Errorf("the App has %v, want %s", rec.Effective["host"], second)
			}
		})
	}
}

func TestAnOutputThatTheStatusTakesAsTextIsText(t *testing.T) {
	t.Parallel()
	files := convergeFiles("", "", "{ converge: make }", "    - name: make\n      steps: [{ name: one, target: node/box, action: notify, with: { outputs: { value: 40, ok: true } } }]\n"+
		"      outputs: { size: \"${steps.one.outputs.value}\", ok: \"${steps.one.outputs.ok}\", of: { size: \"${steps.one.outputs.value}\" }, list: [\"${steps.one.outputs.value}\"], count: \"${steps.one.outputs.value}\" }\n")
	files["pkgs/svc/defs/job.yaml"] = strings.Replace(files["pkgs/svc/defs/job.yaml"], "schema: { spec:", "schema: { status: { type: object, properties: { size: { type: string }, ok: { type: string }, "+
		"of: { type: object, properties: { size: { type: string } } }, list: { type: array, items: { type: string } }, count: { type: integer } } }, spec:", 1)
	e := newLifecycleEnvWith(t, files)
	job, app := e.object("Job", "shop", `{}`), e.object("App", "web", `{"host": "${'v' + refs['job/shop'].status.outputs.size}"}`)
	c := e.oneRun(e.object("Node", "box", `{}`), job, app)
	if c.Status.Phase != kinds.PhaseSucceeded {
		t.Fatalf("converge = %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
	}
	want := map[string]any{"size": "40", "ok": "true", "of": map[string]any{"size": "40"}, "list": []any{"40"}, "count": json.Number("40")}
	e.wantStatus(job, want, "True", nil)
	if diff := cmp.Diff(want, c.Status.Outputs); diff != "" {
		t.Errorf("outputs of the Run (-want +got):\n%s", diff)
	}
}

func TestARetryOfAConvergeByStepsWritesTheStatus(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, convergeFiles(makesProps, "", makeAndDrop, strings.Replace(makes, "{ text: \"${steps.one.outputs.text}\" }", "{ phase: \"${steps.one.phase}\" }", 1)))
	job := e.object("Job", "shop", `{"do": "flaky", "file": "`+filepath.Join(t.TempDir(), "tries")+`"}`)
	c := e.oneRun(e.object("Node", "box", `{}`), job)
	e.wantStatus(job, nil, "False", apply.ReasonConvergeFailed)
	e.wantRetried(c.Record.Object.Metadata.Name, false, kinds.PhaseSucceeded)
	e.wantStatus(job, map[string]any{"phase": "Succeeded"}, "True", nil)
	if rec, _ := e.lookup(job); converged(rec) != rec.Object.Metadata.Generation {
		t.Errorf("convergedGeneration = %d, want %d", converged(rec), rec.Object.Metadata.Generation)
	}
}

func TestADeleteByStepsKeepsTheObjectUntilItSucceeds(t *testing.T) {
	t.Parallel()
	e, job, app := newMakesEnv(t, `{"drop": "fail"}`)
	c := e.oneRun(e.object("Node", "box", `{}`), job, app)
	for _, c := range e.runs(app, run.LifecycleConverge) {
		e.settled(c.Record.Object.Metadata.Name)
	}
	del := func(objs ...object.Object) []run.Created {
		t.Helper()
		res, err := e.delete(objs...)
		if err != nil {
			t.Fatal(err)
		}
		var out []run.Created
		for _, n := range res.Runs {
			out = append(out, e.settled(n))
		}
		return out
	}
	if runs := del(app, job); len(runs) != 2 || runs[1].Status.Phase != kinds.PhaseFailed || stepsRun(runs[1]) != "gone Failed" {
		t.Fatalf("deletes = %+v, want that of the Job, after the App, to fail at its step", runs)
	}
	rec, ok := e.lookup(job)
	if !ok || condition(rec, apply.ConditionDeletionBlocked) == nil || rec.Object.Status["deletionRequested"] != nil || rec.Object.Status["outputs"] == nil {
		t.Fatalf("the Job is there %t with status %v, want it blocked, with its outputs", ok, rec.Object.Status)
	}
	if c = e.oneRun(e.object("Job", "shop", `{}`)); c.Status.Phase != kinds.PhaseSucceeded {
		t.Fatalf("converge = %s %+v", c.Status.Phase, c.Status.Error)
	}
	if runs := del(job); len(runs) != 1 || runs[0].Status.Phase != kinds.PhaseSucceeded || runs[0].Spec.Action != "drop" {
		t.Errorf("deletes = %+v, want drop to succeed", runs)
	}
	if _, ok := e.lookup(job); ok {
		t.Error("the Job is still there")
	}
}

func TestADeleteWithoutStepsOnlyForgets(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, convergeFiles(makesProps, "", "{ converge: make }", makes))
	job := e.object("Job", "shop", `{}`)
	e.converge(e.object("Node", "box", `{}`), job)
	res, err := e.delete(job)
	if _, ok := e.lookup(job); err != nil || len(res.Runs) != 0 || ok {
		t.Errorf("delete = %+v, %v, still there %t; want it forgotten without a Run", res, err, ok)
	}
}

func TestAConvergeByStepsGoesOnWhereTheKernelStopped(t *testing.T) {
	t.Parallel()
	const actions = "    - { name: make, steps: [{ name: last, target: db/main, action: up }], outputs: { phase: \"${steps.last.phase}\" } }\n"
	for name, stopped := range map[string]string{"after the last step": "main", "before the outcome is in the object": "shop"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var halted atomic.Bool
			e, stop := newStoppableEnv(t, convergeFiles("", "", "{ converge: make }", actions), func(c run.Created, halt func()) {
				if c.Spec.Target.Name == stopped && (stopped == "shop" || c.Spec.ParentRun != "") && halted.CompareAndSwap(false, true) {
					halt()
				}
			})
			job := e.object("Job", "shop", `{}`)
			e.converge(e.object("Db", "main", `{}`))
			res := e.apply(job)
			e.eventually("the kernel to stop", halted.Load)
			stop()
			if c := e.run(res.Runs[0]); c.Status.Phase.Final() != (stopped == "shop") {
				t.Fatalf("the Run is %s once the kernel stopped", c.Status.Phase)
			}
			// The status comes with the end of the Run, or not at all.
			if rec, _ := e.lookup(job); (rec.Object.Status["outputs"] != nil) != (stopped == "shop") {
				t.Errorf("status = %v once the kernel stopped", rec.Object.Status)
			}
			e.restart()
			if c := e.settled(res.Runs[0]); c.Status.Phase != kinds.PhaseSucceeded || len(e.childRuns(res.Runs[0])) != 1 {
				t.Fatalf("make = %s %+v in %d steps, want it to succeed in one", c.Status.Phase, c.Status.Error, len(e.childRuns(res.Runs[0])))
			}
			e.wantStatus(job, map[string]any{"phase": "Succeeded"}, "True", nil)
			if rec, _ := e.lookup(job); converged(rec) != rec.Object.Metadata.Generation {
				t.Errorf("convergedGeneration = %d, want %d", converged(rec), rec.Object.Metadata.Generation)
			}
		})
	}
}

func TestAnObjectThatRendersAgainIsAsReadyAsItsLastConvergeLeftIt(t *testing.T) {
	t.Parallel()
	e, job, _ := newMakesEnv(t, `{"text": "${refs['db/main'].status.outputs.host}"}`)
	db := func(outputs string) object.Object {
		return e.object("Db", "main", `{"test": {"do": "status", "status": {"outputs": `+outputs+`}}}`)
	}
	e.converge(e.object("Node", "box", `{}`), db(`{"host": "a"}`))
	e.converge(job)
	e.converge(db(`{"other": "a"}`))
	e.wantStatus(job, map[string]any{"text": "a"}, "False", render.ReasonRenderFailed)
	e.converge(db(`{"host": "a"}`))
	e.wantStatus(job, map[string]any{"text": "a"}, "True", nil)
	if n := len(e.runs(job, run.LifecycleConverge)); n != 1 {
		t.Errorf("%d converges of the Job, want the first alone", n)
	}
}

func TestAConvergeDoesNotWaitForOutputsThatItsReferenceNeverHas(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, convergeFiles("box: { type: string, x-up1x-ref: { kind: svc.example.com/Node } }", "", "{ converge: make }",
		"    - { name: make, steps: [{ target: \"${self.spec.box}\", action: notify }] }\n"))
	// Nothing converges one that up1x only reads, so no step gives it outputs.
	read := e.object("Job", "read", `{"box": "node/box"}`)
	read.Metadata.Annotations = map[string]string{object.AnnotationOwnership: string(object.Observed)}
	res := e.apply(e.object("Node", "box", `{}`), read, e.object("App", "web", `{"box": "node/box", "job": "job/read"}`), e.object("Job", "shop", `{"box": "node/box"}`))
	if len(res.Runs) != 2 {
		t.Fatalf("apply made Runs %v, want one of the App and one of the Job", res.Runs)
	}
	for _, name := range res.Runs {
		if c := e.settled(name); c.Status.Phase != kinds.PhaseSucceeded {
			t.Errorf("converge of %s = %s %+v, want Succeeded", c.Spec.Target.Name, c.Status.Phase, c.Status.Error)
		}
	}
}

func TestAConvergeWaitsForTheOutputsThatAKindWithoutAConvergeNames(t *testing.T) {
	t.Parallel()
	files := convergeFiles("box: { type: string, x-up1x-ref: { kind: svc.example.com/Node } }", "", "{ converge: make }",
		"    - { name: make, steps: [{ target: node/box, action: notify }] }\n")
	files["pkgs/svc/defs/node.yaml"] = strings.NewReplacer("schema: { spec:", "schema: { status: { type: object, properties: { host: { type: string } } }, spec:",
		"do: { type: string, default: succeed }", "do: { type: string, default: succeed }, status: { type: object, additionalProperties: true }",
		"ok: { type: boolean }", "ok: { type: boolean }, resourceVersion: {}").Replace(files["pkgs/svc/defs/node.yaml"])
	e := newLifecycleEnvWith(t, files)
	box, web, shop := e.object("Node", "box", `{}`), e.object("App", "web", `{"box": "node/box"}`), e.object("Job", "shop", `{}`)
	if res := e.apply(box, web, shop); len(res.Runs) != 2 {
		t.Fatalf("apply made Runs %v, want one of the App and one of the Job", res.Runs)
	}
	// A step only runs on it, and reads nothing of it.
	if c := e.onlyRun(shop); c.Status.Phase != kinds.PhaseSucceeded {
		t.Errorf("converge of shop = %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
	}
	// The Executor looked at the App too once the Job converged.
	if c := e.runs(web, run.LifecycleConverge)[0]; run.StateOf(c.Status).Condition != run.WaitingForRefs {
		t.Errorf("converge of web = %s %+v, want it to wait for the outputs", c.Status.Phase, c.Status.Error)
	}
	if c := e.runWith(box, "notify", `{"do": "status", "status": {"outputs": {"host": "a"}}}`); c.Status.Phase != kinds.PhaseSucceeded {
		t.Fatalf("notify = %s %+v", c.Status.Phase, c.Status.Error)
	}
	if c := e.onlyRun(web); c.Status.Phase != kinds.PhaseSucceeded {
		t.Errorf("converge of web = %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
	}
}

func TestAConvergeByStepsThatWaitedRunsWithTheOutputsThatCame(t *testing.T) {
	t.Parallel()
	e, job, _ := newMakesEnv(t, `{"text": "${refs['db/main'].status.outputs.host}"}`)
	db := func(host string) object.Object {
		return e.object("Db", "main", `{"test": {"do": "status", "status": {"outputs": {"host": "`+host+`"}}}}`)
	}
	e.converge(e.object("Node", "box", `{}`), db("a"))
	e.converge(job)
	res := e.apply(db("b"), e.object("Job", "shop", `{"text": "${refs['db/main'].status.outputs.host}", "note": "b"}`))
	if len(res.Runs) != 2 || !res.Changes[1].Converge.WaitingForRefs {
		t.Fatalf("apply = %+v, want the converge of the Job to wait for that of the Db", res.Changes)
	}
	for _, name := range res.Runs {
		e.settled(name)
	}
	runs := e.runs(job, run.LifecycleConverge)
	if c := e.settled(runs[len(runs)-1].Record.Object.Metadata.Name); c.Status.Phase != kinds.PhaseSucceeded {
		t.Errorf("the last converge = %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
	}
	e.wantStatus(job, map[string]any{"text": "b"}, "True", nil)
}

func TestADeleteByStepsThatWaitedRunsWithTheDefaultsThatItsKindHasNow(t *testing.T) {
	t.Parallel()
	var halted atomic.Bool
	s := kerneltest.Store(t, store.Options{})
	e, stop := newEnvOn(t, s, convergeFiles(makesProps, "", makeAndDrop, makes), func(c run.Created, halt func()) {
		if c.Lifecycle() == run.LifecycleDelete && halted.CompareAndSwap(false, true) {
			halt()
		}
	})
	job, app := e.object("Job", "shop", `{}`), e.object("App", "web", `{"host": "${refs['job/shop'].status.outputs.text}"}`)
	e.converge(e.object("Node", "box", `{}`), job)
	e.converge(app)
	res, err := e.delete(job, app)
	if err != nil || len(res.Runs) != 2 {
		t.Fatalf("delete = %+v, %v", res, err)
	}
	e.eventually("the App to be deleted", halted.Load)
	stop()
	// The next kernel has another version of the Package.
	e, _ = newEnvOn(t, s, convergeFiles(makesProps+", more: { type: string, default: x }", "", makeAndDrop, makes), nil)
	e.submit(res.Runs)
	if c := e.settled(res.Runs[1]); c.Status.Phase != kinds.PhaseSucceeded {
		t.Errorf("delete of the Job = %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
	}
}

func TestTheChildrenOfAKindWithALifecycleBySteps(t *testing.T) {
	t.Parallel()
	const compose = "    - { id: box, template: { apiVersion: svc.example.com/v1, kind: Node, spec: { size: \"${self.spec.size}\" } } }\n" +
		"    - { id: owner, template: { apiVersion: svc.example.com/v1, kind: Person, spec: { email: \"${self.spec.email}\" } } }\n" +
		"    - { id: late, template: { apiVersion: svc.example.com/v1, kind: Node, spec: { size: \"${box.status.outputs.size}\" } } }\n"
	// The step has the name of a child, which is not what its context is of.
	const actions = "    - name: make\n      steps:\n        - { name: owner, target: compose/box, action: notify, with: { outputs: { value: 3 } } }\n" +
		"      outputs: { value: \"${steps.owner.outputs.value}\" }\n" +
		"    - { name: drop, steps: [{ name: one, target: compose/box, action: notify }, { name: none, target: compose/late, action: notify, with: { args: [\"${steps.one.phase}\"] } }], finally: [{ name: end, target: compose/late, action: notify }] }\n"
	files := convergeFiles("email: { type: string }, size: { type: integer, default: 1 }", compose, makeAndDrop, actions)
	files["pkgs/svc/defs/crew.yaml"] = composedKind("Crew", "crews", "email: { type: string }, size: { type: integer, default: 1 }",
		"    - { id: job, template: { apiVersion: svc.example.com/v1, kind: Job, spec: { email: \"${self.spec.email}\", size: \"${self.spec.size}\" } } }\n"+
			"    - { id: app, template: { apiVersion: svc.example.com/v1, kind: App, spec: { size: \"${job.status.outputs.value}\", test: { do: status, status: { conditions: [{ type: Ready, status: \"True\" }] } } } } }\n")
	for kind, person := range map[string]string{"Job": "shop-owner", "Crew": "shop-job-owner"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			e := newLifecycleEnvWith(t, files)
			top := e.object(kind, "shop", `{"email": "a@example.com"}`)
			c := e.oneRun(top)
			if c.Status.Phase != kinds.PhaseSucceeded {
				t.Fatalf("converge = %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
			}
			rec, _ := e.lookup(top)
			if s, r := ready(condition(rec, render.ConditionReady)); s != "True" || converged(rec) != rec.Object.Metadata.Generation {
				t.Errorf("Ready = %v %v at generation %d, converged %d", s, r, rec.Object.Metadata.Generation, converged(rec))
			}
			has := func(email string) {
				t.Helper()
				if rec, ok := e.lookup(e.object("Person", person, `{}`)); !ok || rec.Effective["email"] != email {
					t.Errorf("the child that no step runs is there %t with %v, want %s", ok, rec.Effective, email)
				}
			}
			has("a@example.com")
			if kind == "Crew" {
				if rec, _ := e.child("App", "app"); rec.Effective["size"] != json.Number("3") {
					t.Errorf("the App got %v, want what the steps beside it gave", rec.Effective)
				}
			}
			if again := e.apply(top); len(again.Runs) != 0 {
				t.Errorf("apply again made Runs %v", again.Runs)
			}
			if c := e.oneRun(e.object(kind, "shop", `{"email": "b@example.com"}`)); c.Status.Phase != kinds.PhaseSucceeded {
				t.Fatalf("converge = %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
			}
			has("b@example.com")
			// What was saved since changes nothing of what the delete takes. No step deletes a
			// child that was never written, as what it reads never came.
			if _, err := e.try(apply.Request{Objects: []object.Object{e.object(kind, "shop", `{"email": "b@example.com", "size": 2}`)}, SaveOnly: true}); err != nil {
				t.Fatal(err)
			}
			res, err := e.delete(top)
			if err != nil || len(res.Runs) != 1 {
				t.Fatalf("delete = %+v, %v; want one Run", res, err)
			}
			c = e.settled(res.Runs[0])
			if kind == "Crew" {
				c = e.run(c.Status.Calls[1].Run)
			}
			if c.Spec.Action != "drop" || c.Status.Phase != kinds.PhaseSucceeded || stepsRun(c) != "one Succeeded" {
				t.Errorf("%s = %s %+v after %q, want it to succeed after one", c.Spec.Action, c.Status.Phase, c.Status.Error, stepsRun(c))
			}
			for _, obj := range []object.Object{top, e.object("Person", person, `{}`), e.object("Node", strings.TrimSuffix(person, "owner")+"box", `{}`)} {
				if _, ok := e.lookup(obj); ok {
					t.Errorf("%s %s is still there", obj.Kind, obj.Metadata.Name)
				}
			}
		})
	}
}

func TestAnApplyAsksOnlyWhenNothingSaysThatTheConvergeCanBeUndone(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		action, traits string
		asks           bool
	}{
		"nobody says":            {action: "exec", asks: true},
		"the kind says":          {action: "exec", traits: ", traits: { reversibility: reversible }"},
		"the step says it never": {action: "wipe", traits: ", traits: { reversibility: reversible }", asks: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newLifecycleEnvWith(t, openNode(convergeFiles("", "", "{ converge: make }",
				"    - { name: make, steps: [{ target: node/box, action: "+tt.action+" }]"+tt.traits+" }\n")))
			res := e.apply(e.object("Node", "box", `{}`), e.object("Job", "shop", `{}`))
			if tt.asks {
				e.awaiting(res.Runs[0])
				return
			}
			if c := e.settled(res.Runs[0]); c.Status.Phase != kinds.PhaseSucceeded || len(c.Status.Obligations) > 0 {
				t.Errorf("make = %s %+v, want it to succeed without a question", c.Status.Phase, c.Status.Error)
			}
		})
	}
}

// keepsFile are the actions of a kind that counts its converges in a file in its folder, and
// says, but for bare, where that is.
const keepsFile = "    - { name: make, steps: [{ target: node/box, action: notify, with: { do: flaky, file: \"${self.dir}/tries\", succeedAt: 1 } }], outputs: { dir: \"${self.dir}\" } }\n" +
	"    - { name: bare, steps: [{ target: node/box, action: notify, with: { args: [\"${self.metadata.name}\"] } }] }\n" +
	"    - { name: tell, steps: [{ target: node/box, action: notify, when: false, with: { args: [\"${self.dir}\"] } }], outputs: { dir: \"${self.dir}\" } }\n"

func TestTheFolderOfAnObjectOutlivesIt(t *testing.T) {
	t.Parallel()
	files := convergeFiles("note: { type: string }", "", "{ converge: make }", keepsFile)
	files["pkgs/svc/defs/team.yaml"] = strings.NewReplacer("jobs", "teams", "Job", "Team").Replace(files["pkgs/svc/defs/job.yaml"])
	e := newLifecycleEnvWith(t, files)
	job, team := e.object("Job", "shop", `{}`), e.object("Team", "shop", `{}`)
	if _, err := e.try(apply.Request{Objects: []object.Object{e.object("Node", "box", `{}`), job}, SaveOnly: true}); err != nil {
		t.Fatal(err)
	}
	// Only what reads it makes it.
	if c := e.runWith(job, "bare", `{}`); c.Status.Phase != kinds.PhaseSucceeded || exists(filepath.Join(e.store.Workspace(), "objects")) {
		t.Errorf("bare = %s %+v, or it made a folder that it does not read", c.Status.Phase, c.Status.Error)
	}
	c := e.runWith(job, "tell", `{}`)
	dir, _ := c.Status.Outputs["dir"].(string)
	if info, err := os.Stat(dir); err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Fatalf("the folder %q that the outputs name is %v, %v; want one of mode 0700", dir, info, err)
	}
	tries := func(dir string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(dir, "tries"))
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(data))
	}
	if c := e.oneRun(job); c.Status.Outputs["dir"] != dir || tries(dir) != "run" {
		t.Fatalf("make = %s %+v in %v, and wrote %q", c.Status.Phase, c.Status.Error, c.Status.Outputs, tries(dir))
	}
	const first = "run"
	if _, err := e.delete(job); err != nil {
		t.Fatal(err)
	}
	if _, there := e.lookup(job); there || tries(dir) != first {
		t.Errorf("the Job is there %t, and its folder holds %q, want only what it held", there, tries(dir))
	}
	e.oneRun(e.object("Job", "shop", `{"note": "made again"}`))
	if tries(dir) == first {
		t.Error("the Job of the same name did not find what the one before left")
	}
	c = e.oneRun(team)
	if other, _ := c.Status.Outputs["dir"].(string); other == dir || tries(other) != first {
		t.Errorf("the Team of the same name keeps its files in %q, which holds %q; want a folder of its own", other, tries(other))
	}
}

func TestAStepWhoseFolderCannotBeMadeFails(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, convergeFiles("", "", "{ converge: make }", keepsFile))
	touch(t, filepath.Join(e.store.Workspace(), "objects"))
	c := e.oneRun(e.object("Node", "box", `{}`), e.object("Job", "shop", `{}`))
	if c.Status.Phase != kinds.PhaseFailed || !strings.HasPrefix(c.Status.Error.Message, "step step-1: make self.dir: ") {
		t.Errorf("make = %s %+v, want it to say what is in the way", c.Status.Phase, c.Status.Error)
	}
}

func TestNoNameLeadsOutOfTheFolderOfObjects(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, convergeFiles("", "", "{ converge: make }", keepsFile))
	for _, name := range []string{"..", ".", "../up", "a/../../up", "a/b", "/up", `..\up`, "a\x00b", "Shop"} {
		job := e.object("Job", "shop", `{}`)
		job.Metadata.Name = name
		if _, err := e.try(apply.Request{Objects: []object.Object{job}}); err == nil {
			t.Errorf("a Job named %q was applied", name)
		}
		if _, _, err := object.ParseAPIVersion(name + "/v1"); err == nil {
			t.Errorf("a kind may have the group %q", name)
		}
	}
}
