package apply_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/run"
)

// onBox is the action make of a Job, whose one step runs on the Node box.
const onBox = "    - { name: make, steps: [{ name: in, target: node/box, action: notify }] }\n"

// statusHost is the test of an object whose converge gives the output host.
func statusHost(host string) string {
	return `{"test": {"do": "status", "status": {"outputs": {"host": "` + host + `"}}}}`
}

// reads is the spec of a Node that reads the output host of the object ref.
func reads(ref string) string {
	return `{"test": {"do": "succeed", "note": "${refs['` + ref + `'].status.outputs.host}"}}`
}

// onlyRun returns the one converge of obj, once it settled, and fails unless it has one.
func (e *lcEnv) onlyRun(obj object.Object) run.Created {
	e.t.Helper()
	e.eventually("a converge of "+obj.Metadata.Name, func() bool { return len(e.runs(obj, run.LifecycleConverge)) > 0 })
	c := e.settled(e.runs(obj, run.LifecycleConverge)[0].Record.Object.Metadata.Name)
	if n := len(e.runs(obj, run.LifecycleConverge)); n != 1 {
		e.t.Errorf("%d converges of %s, want one", n, obj.Metadata.Name)
	}
	return c
}

func TestAConvergeWaitsForAnObjectThatRendersLater(t *testing.T) {
	t.Parallel()
	files := probedFiles("", "", onBox)
	files["pkgs/svc/defs/rack.yaml"] = composedKind("Rack", "racks", "test: { type: object, additionalProperties: true }, do: { type: string, default: status }",
		"    - { id: other, template: { apiVersion: svc.example.com/v1, kind: Db, spec: { test: \"${self.spec.test}\" } } }\n"+
			"    - { id: vm, template: { apiVersion: svc.example.com/v1, kind: Db, spec: { test: { do: \"${self.spec.do}\", status: { outputs: { host: \"${other.status.outputs.host}\" } } } } } }\n")
	for name, between := range map[string]string{"one between": "", "two between": "Db", "one between and a child of a Composition": "Rack"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newLifecycleEnvWith(t, files)
			file := filepath.Join(t.TempDir(), "go")
			kind := "Db"
			if between == "Rack" {
				kind = "Rack"
			}
			vm := e.object(kind, "vm", `{"test": {"do": "wait", "file": "`+file+`", "status": {"outputs": {"host": "10.0.0.7"}}}}`)
			objs := []object.Object{vm, e.object("Node", "box", reads("db/vm")), e.object("Job", "site", `{}`), e.object("App", "web", `{"box": "node/box"}`)}
			switch between {
			case "Rack":
				// The child is there, and gave nothing yet.
				e.converge(e.object("Rack", "vm", `{"test": {"do": "status", "status": {"outputs": {"host": "a"}}}, "do": "succeed"}`))
				objs[1] = e.object("Node", "box", reads("db/vm-vm"))
			case "Db":
				objs = append(objs, e.object("Db", "net", statusHost("${refs['db/vm'].status.outputs.host}")))
				objs[1] = e.object("Node", "box", reads("db/net"))
			}
			e.apply(objs...)
			for _, obj := range objs[2:4] {
				if c := e.runs(obj, run.LifecycleConverge)[0]; run.StateOf(c.Status).Condition != run.WaitingForRefs {
					t.Errorf("the converge of %s is %s %+v, want it to wait", obj.Metadata.Name, c.Status.Phase, c.Status.Conditions)
				}
			}
			touch(t, file)
			ended := map[string]run.Created{}
			for _, obj := range objs {
				if between == "Rack" && obj.Metadata.Name == "vm" {
					continue
				}
				c := e.onlyRun(obj)
				if ended[obj.Metadata.Name] = c; c.Status.Phase != kinds.PhaseSucceeded {
					t.Errorf("the converge of %s = %s %+v, want Succeeded", obj.Metadata.Name, c.Status.Phase, c.Status.Error)
				}
			}
			for _, name := range []string{"site", "web"} {
				if at(t, ended[name].Status.StartedAt).Before(at(t, ended["box"].Status.FinishedAt)) {
					t.Errorf("%s started at %s, before box converged at %s", name, ended[name].Status.StartedAt, ended["box"].Status.FinishedAt)
				}
			}
		})
	}
}

func TestAConvergeFailsOnceNothingLetsWhatItNeedsRender(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		vm, ref string
		says    func(vm string) string
	}{
		"what that reads fails": {`{"test": {"do": "fail"}}`, "db/vm", func(vm string) string {
			return "Node box, which it refers to, does not render, as the converge of Db vm ended Failed (Run " + vm + ")"
		}},
		"what that reads gives nothing": {`{}`, "db/vm", func(string) string {
			return "Node box, which it refers to, does not render: the objects it reads the outputs of have none yet: db/vm"
		}},
		"what that reads is not there": {`{}`, "db/none", func(string) string {
			return "Node box, which it refers to, does not render: the objects it reads the outputs of have none yet: db/none"
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newLifecycleEnvWith(t, probedFiles("", "", onBox))
			vm, site, web := e.object("Db", "vm", tt.vm), e.object("Job", "site", `{}`), e.object("App", "web", `{"box": "node/box"}`)
			e.apply(vm, e.object("Node", "box", reads(tt.ref)), site, web)
			want := tt.says(e.onlyRun(vm).Record.Object.Metadata.Name)
			for _, obj := range []object.Object{site, web} {
				c := e.onlyRun(obj)
				if c.Status.Phase != kinds.PhaseFailed || c.Status.Error.Reason != run.ReasonRefsFailed || c.Status.StartedAt != "" || c.Status.Error.Message != want {
					t.Errorf("the converge of %s = %s %+v, started %q; want %s: %s", obj.Metadata.Name, c.Status.Phase, c.Status.Error, c.Status.StartedAt, run.ReasonRefsFailed, want)
				}
			}
		})
	}
}

func TestAConvergeRunsItsStepsOnWhatUp1xOnlyReads(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, probedFiles("", "", onBox))
	box, site := e.object("Node", "box", `{}`), e.object("Job", "site", `{}`)
	box.Metadata.Annotations = map[string]string{object.AnnotationOwnership: string(object.Observed)}
	if res := e.apply(box, site); len(res.Runs) != 1 {
		t.Fatalf("apply made Runs %v, want one", res.Runs)
	}
	if c := e.onlyRun(site); c.Status.Phase != kinds.PhaseSucceeded || stepsRun(c) != "in Succeeded" {
		t.Errorf("make = %s %+v after %q, want its step to run", c.Status.Phase, c.Status.Error, stepsRun(c))
	}
}

func TestAConvergeByStepsWaitsForWhatConvergesTheChildThatItRunsStepsOn(t *testing.T) {
	t.Parallel()
	files := probedFiles("", "", onBox)
	files["pkgs/svc/defs/rack.yaml"] = composedKind("Rack", "racks", "test: { type: object, additionalProperties: true }, more: { type: object, additionalProperties: true }",
		"    - { id: first, template: { apiVersion: svc.example.com/v1, kind: Db, spec: { test: \"${self.spec.test}\" } } }\n"+
			"    - { id: box, template: { apiVersion: svc.example.com/v1, kind: Node, metadata: { name: box }, spec: { test: { do: \"${self.spec.more.do}\", note: \"${first.status.outputs.host}\" } } } }\n")
	for more, phase := range map[string]kinds.Phase{"succeed": kinds.PhaseSucceeded, "fail": kinds.PhaseFailed} {
		t.Run("one that ends "+string(phase), func(t *testing.T) {
			t.Parallel()
			e := newLifecycleEnvWith(t, files)
			file := filepath.Join(t.TempDir(), "go")
			rack := e.object("Rack", "r1", `{"test": {"do": "wait", "file": "`+file+`", "status": {"outputs": {"host": "a"}}}, "more": {"do": "`+more+`"}}`)
			site := e.object("Job", "site", `{}`)
			// The child is there, with what it gave, before the Rack converges again.
			e.converge(e.object("Rack", "r1", `{"test": {"do": "status", "status": {"outputs": {"host": "b"}}}, "more": {"do": "succeed"}}`))
			e.apply(rack, site)
			if c := e.runs(site, run.LifecycleConverge)[0]; run.StateOf(c.Status).Condition != run.WaitingForRefs {
				t.Errorf("the converge of site is %s, want it to wait", c.Status.Phase)
			}
			touch(t, file)
			was, c := e.settled(e.runs(rack, run.LifecycleConverge)[1].Record.Object.Metadata.Name), e.onlyRun(site)
			if was.Status.Phase != phase || c.Status.Phase != phase {
				t.Fatalf("the converge of the Rack = %s %+v and of the Job = %s %+v, want both %s", was.Status.Phase, was.Status.Error, c.Status.Phase, c.Status.Error, phase)
			}
		})
	}
}

func TestAConvergeWaitsForOutputsThatNothingHasRenderedWithYet(t *testing.T) {
	t.Parallel()
	const fill = "    - name: fill\n      inputs: { type: object, properties: { file: { type: string } } }\n      steps:\n" +
		"        - { name: give, target: node/vm, action: notify, with: { do: status, status: { outputs: { host: a } } } }\n" +
		"        - { name: wait, target: node/free, action: notify, with: { do: wait, file: \"${inputs.file}\" } }\n"
	files := probedFiles("", "", onBox)
	files["pkgs/svc/defs/node.yaml"] = strings.NewReplacer("do: { type: string, default: succeed }", "do: { type: string, default: succeed }, status: { type: object, additionalProperties: true }",
		"ok: { type: boolean }", "ok: { type: boolean }, resourceVersion: {}").Replace(files["pkgs/svc/defs/node.yaml"])
	files["pkgs/svc/defs/filler.yaml"] = strings.TrimSuffix(composedKind("Filler", "fillers", "note: { type: string }", ""), "  compose:\n") + "  actions:\n" + fill
	e := newLifecycleEnvWith(t, files)
	filler, box, site := e.object("Filler", "f", `{}`), e.object("Node", "box", reads("node/vm")), e.object("Job", "site", `{}`)
	for _, name := range e.apply(e.object("Node", "vm", `{}`), e.object("Node", "free", `{}`), filler, box).Runs {
		e.settled(name)
	}
	file := filepath.Join(t.TempDir(), "go")
	name, err := e.tryRequestWith(filler, "fill", map[string]any{"file": file})
	if err != nil {
		t.Fatal(err)
	}
	e.executor.Submit(name)
	e.eventually("the second step to run", func() bool { return exists(file + ".started") })
	// The outputs are there, and box renders with them once the action ended.
	e.apply(site)
	e.converge(e.object("Db", "other", `{}`))
	if c := e.runs(site, run.LifecycleConverge)[0]; run.StateOf(c.Status).Condition != run.WaitingForRefs {
		t.Errorf("the converge of site is %s %+v, want it to wait", c.Status.Phase, c.Status.Error)
	}
	touch(t, file)
	for _, obj := range []object.Object{box, site} {
		if c := e.onlyRun(obj); c.Status.Phase != kinds.PhaseSucceeded {
			t.Errorf("the converge of %s = %s %+v, want Succeeded", obj.Metadata.Name, c.Status.Phase, c.Status.Error)
		}
	}
}

func TestAConvergeThatWaitsForWhatRendersLaterGoesOnAfterTheKernelStopped(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, probedFiles("", "", onBox))
	file := filepath.Join(t.TempDir(), "go")
	vm := e.object("Db", "vm", `{"test": {"do": "wait", "file": "`+file+`", "status": {"outputs": {"host": "a"}}}}`)
	box, site := e.object("Node", "box", reads("db/vm")), e.object("Job", "site", `{}`)
	e.apply(vm, box, site)
	e.eventually("vm to converge", func() bool { return exists(file + ".started") })
	e.dies()
	touch(t, file)
	if c := e.runs(site, run.LifecycleConverge)[0]; run.StateOf(c.Status).Condition != run.WaitingForRefs {
		t.Fatalf("the converge of site is %s once the kernel stopped, want it to wait", c.Status.Phase)
	}
	e.restart()
	for _, obj := range []object.Object{vm, box, site} {
		if c := e.onlyRun(obj); c.Status.Phase != kinds.PhaseSucceeded {
			t.Errorf("the converge of %s = %s %+v, want Succeeded", obj.Metadata.Name, c.Status.Phase, c.Status.Error)
		}
	}
}
