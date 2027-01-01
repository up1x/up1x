package apply_test

import (
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/plugins"
)

// planKind is the Definition of the kind Plan: that of Workflow, which up1x brings, under
// another name, so what holds for a Plan holds for a Workflow, and with a field for a Secret.
var planKind = func() string {
	i := slices.IndexFunc(plugins.All(), func(p plugins.Package) bool { return p.Name == "flow" })
	data, err := fs.ReadFile(plugins.All()[i].Files, "defs/workflow.yaml")
	if err != nil {
		panic(err)
	}
	return strings.NewReplacer(
		"flow.up1x.dev", "svc.example.com", "workflows", "plans", "workflow", "plan", "Workflow", "Plan", "name: v1alpha1", "name: v1",
		"          properties:\n", "          properties:\n            password: { type: object, x-up1x-ref: { kind: up1x.dev/Secret } }\n",
	).Replace(string(data))
}()

// planFiles gives files the kind Plan, with more in up1x.yaml.
func planFiles(files map[string]string, more string) map[string]string {
	files["pkgs/svc/defs/plan.yaml"] = planKind
	files["up1x.yaml"] = strings.Replace(files["up1x.yaml"], "packages: [./pkgs/svc]\n", "packages: [./pkgs/svc]\n"+more, 1)
	return files
}

// planned is an lcEnv with the kind Plan, the Nodes box and far, and a folder for the files
// that steps wait for.
type planned struct {
	*lcEnv
	dir string
}

// newPlanEnv returns a planned with more in up1x.yaml.
func newPlanEnv(t *testing.T, more string) planned {
	t.Helper()
	files := openNode(jobFiles("", "", "    - { name: go, steps: [{ target: node/box, action: notify }] }\n"))
	// The action again is notify, but may run again.
	def := files["pkgs/svc/defs/node.yaml"]
	head, body, _ := strings.Cut(def, "    - name: notify\n")
	body, rest, _ := strings.Cut(body, "    - name: exec\n")
	files["pkgs/svc/defs/node.yaml"] = head + "    - name: notify\n" + body + "    - name: again\n" + strings.Replace(body, "idempotent: false", "idempotent: true", 1) + "    - name: exec\n" + rest
	e := planned{newLifecycleEnvWith(t, planFiles(files, more)), t.TempDir()}
	e.converge(e.object("Node", "box", `{}`), e.object("Node", "far", `{}`))
	return e
}

// plan returns the Plan shop with spec, in which DIR is the folder of e, and applies it.
func (e planned) planOn(spec string) object.Object {
	e.t.Helper()
	obj := e.object("Plan", "shop", strings.ReplaceAll(spec, "DIR", e.dir))
	e.apply(obj)
	return obj
}

// goes asks for run of obj with inputs and returns the name of the Run.
func (e planned) goes(obj object.Object, inputs string) string {
	e.t.Helper()
	name, err := e.tryRequestWith(obj, "run", kerneltest.Map(e.t, inputs))
	if err != nil {
		e.t.Fatal(err)
	}
	e.executor.Submit(name)
	return name
}

// ends is goes that returns the Run once it ended.
func (e planned) ends(obj object.Object, inputs string) run.Created {
	e.t.Helper()
	return e.settled(e.goes(obj, inputs))
}

// stepRuns returns the child Runs of the Run named parent, in the order they were made.
func (e planned) stepRuns(parent string) []run.Created {
	e.t.Helper()
	page, err := e.store.List(e.t.Context(), store.ListOptions{APIVersion: kinds.APIVersion, Kind: kinds.Run, Labels: map[string]string{run.LabelChildOf: parent}})
	if err != nil {
		e.t.Fatal(err)
	}
	var out []run.Created
	for _, rec := range page.Items {
		c, err := run.Decode(rec)
		if err != nil {
			e.t.Fatal(err)
		}
		out = append(out, c)
	}
	slices.SortFunc(out, func(a, b run.Created) int {
		return strings.Compare(a.Record.Object.Metadata.Name, b.Record.Object.Metadata.Name)
	})
	return out
}

// ran returns the keys of the child Runs of parent without its name, each with its phase.
func (e planned) ran(parent string) string {
	e.t.Helper()
	var out []string
	for _, c := range e.stepRuns(parent) {
		out = append(out, strings.TrimPrefix(c.Spec.IdempotencyKey, parent+"/")+" "+string(c.Status.Phase))
	}
	return strings.Join(out, ", ")
}

// inputs returns the Inputs of the Run named name.
func (e planned) inputs(name string) []store.Record {
	e.t.Helper()
	page, err := e.store.List(e.t.Context(), store.ListOptions{APIVersion: kinds.APIVersion, Kind: kinds.Input, Labels: map[string]string{run.LabelRun: name}})
	if err != nil {
		e.t.Fatal(err)
	}
	return page.Items
}

// asked waits until the Run named name asks a person, and returns the Inputs.
func (e planned) asked(name string) []store.Record {
	e.t.Helper()
	e.eventually("run "+name+" to ask", func() bool {
		c := e.run(name)
		if c.Status.Phase.Final() {
			e.t.Fatalf("run = %s %+v after %s, want it to ask", c.Status.Phase, c.Status.Error, e.ran(name))
		}
		return len(c.Status.Obligations) > 0
	})
	return e.inputs(name)
}

// say answers each open question of the Run named name with value, or rejects it when that is "".
func (e planned) say(name, value string) {
	e.t.Helper()
	for _, ob := range e.run(name).Status.Obligations {
		if err := e.store.Tx(e.t.Context(), func(tx *store.Tx) error {
			_, err := run.Answer(e.t.Context(), tx, run.AnswerRequest{
				Input: ob.Input, By: upik, Surface: principal.CLI, Value: value, Reject: value == "", Owner: "upik", Now: time.Now(),
			})
			return err
		}); err != nil {
			e.t.Fatal(err)
		}
	}
	e.executor.Submit(name)
}

// refused checks that an apply of the Plan with spec is refused at field with msg.
func (e planned) refused(spec, field, msg string) {
	e.t.Helper()
	_, err := e.try(apply.Request{Objects: []object.Object{e.object("Plan", "shop", spec)}})
	if err == nil || !strings.Contains(err.Error(), "Plan/shop: "+field+": ") || !strings.Contains(err.Error(), msg) {
		e.t.Errorf("apply of %s: err = %v, want a problem at %s saying %q", spec, err, field, msg)
	}
}

// wantFailed checks that c failed with msg after the steps ran.
func (e planned) wantFailed(c run.Created, msg, ran string) {
	e.t.Helper()
	if got := e.ran(c.Record.Object.Metadata.Name); c.Status.Phase != kinds.PhaseFailed || !strings.Contains(c.Status.Error.Message, msg) || got != ran {
		e.t.Errorf("run = %s %+v after %q, want it to fail with %q after %q", c.Status.Phase, c.Status.Error, got, msg, ran)
	}
}

// wantDone checks that c succeeded after the steps ran.
func (e planned) wantDone(c run.Created, ran string) {
	e.t.Helper()
	if got := e.ran(c.Record.Object.Metadata.Name); c.Status.Phase != kinds.PhaseSucceeded || got != ran {
		e.t.Errorf("run = %s %+v after %q, want it to succeed after %q", c.Status.Phase, c.Status.Error, got, ran)
	}
}

// release is the release of the shop.
const release = `{
  "inputs": {"properties": {"version": {"type": "string"}}},
  "steps": [
    {"name": "build", "target": "node/box", "action": "again", "with": {"outputs": {"text": "shop:${inputs.version}"}}, "retry": {"max": 2}},
    {"name": "notes", "ask": {"type": "text", "prompt": "Notes for ${inputs.version}?"}},
    {"name": "deploy", "target": "node/box", "action": "notify", "with": {"do": "wait", "file": "DIR/deploy", "args": ["${steps.build.outputs.text}"]}},
    {"parallel": [
      {"name": "tell", "target": "node/box", "action": "notify", "with": {"do": "fail", "args": ["${inputs.version}: ${steps.notes.outputs.value}"]}, "continueOnError": true},
      {"name": "check", "target": "node/far", "action": "notify", "timeout": "10m"}
    ]}
  ],
  "outputs": {"url": "https://${steps.build.outputs.text}"}
}`

func TestTheStepsOfASpecAreTheCallsOfTheObject(t *testing.T) {
	t.Parallel()
	e := newPlanEnv(t, "")
	obj := e.planOn(release)
	rec, _ := e.lookup(obj)
	r, _, err := render.ReadRendered(rec)
	if err != nil {
		t.Fatal(err)
	}
	var got []render.StaticCall
	for _, c := range r.Calls {
		got = append(got, c.StaticCall)
	}
	const v = "svc.example.com/v1"
	want := []render.StaticCall{
		{APIVersion: v, Kind: "Node", Name: "box", Action: "again", Retry: true, Field: "/spec/steps/0"},
		{APIVersion: v, Kind: "Node", Name: "box", Action: "notify", Field: "/spec/steps/2"},
		{APIVersion: v, Kind: "Node", Name: "box", Action: "notify", Field: "/spec/steps/3/parallel/0"},
		{APIVersion: v, Kind: "Node", Name: "far", Action: "notify", TimeoutMs: 600_000, Field: "/spec/steps/3/parallel/1"},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("calls (-want +got):\n%s", diff)
	}
	// They are as heavy as the heaviest step, and what each is on is what the object depends on.
	if a := r.Actions["run"]; *a.Traits.Idempotent || a.Traits.Privilege != kinds.PrivilegeUser || a.CallsUnknown {
		t.Errorf("run = %+v, want the traits of its heaviest step, which is known", a)
	}
	if len(rec.DependsOn) != 2 {
		t.Errorf("it depends on %v, want both Nodes", rec.DependsOn)
	}
}

func TestAMistakeInTheStepsOfASpecIsRefusedWhereItIsWritten(t *testing.T) {
	t.Parallel()
	e := newPlanEnv(t, "")
	step := func(more string) string {
		return `{"inputs": {"properties": {"version": {"type": "string"}}}, "steps": [{"name": "a", "target": "node/box", "action": "notify"}, {"name": "b", ` + more + `}]}`
	}
	const at, ok = "/spec/steps/1", `"target": "node/box", "action": "notify", `
	for _, tt := range []struct{ step, field, msg string }{
		{`"target": "${inputs.kind}/web", "action": "run"`, at + "/target", "written literally"},
		{`"target": "node/${inputs.name}", "action": "run"`, at + "/target", "written literally"},
		{`"target": "node/box", "action": "${inputs.action}"`, at + "/action", "written literally"},
		{`"target": "box", "action": "run"`, at + "/target", "<kind>/<name>"},
		{`"target": "compose/box", "action": "run"`, at + "/target", "<kind>/<name>"},
		{`"target": "nod/box", "action": "notify"`, at + "/target", "nod"},
		{`"target": "node/box", "action": "notfy"`, at + "/action", `did you mean "notify"`},
		{`"target": "plan/shop", "action": "run"`, at + "/target", "never runs itself"},
		{`"action": "run"`, at, `missing required field "target"`},
		{`"ask": {"type": "approval", "prompt": "Deploy?"}`, at + "/ask/type", "write a Policy"},
		{`"ask": {"type": "secret", "prompt": "Deploy?"}`, at + "/ask/type", "text or choice"},
		{`"ask": {"type": "choice", "prompt": "Which?"}`, at + "/ask/options", "lists its options"},
		{`"ask": {"type": "text", "prompt": "Why?", "options": ["a"]}`, at + "/ask/options", "only a choice"},
		{`"ask": {"type": "text", "prompt": "Why?"}, "target": "node/box"`, at + "/target", "not both"},
		{`"ask": {"type": "text", "prompt": "Why?"}, "retry": {"max": 1}`, at + "/retry", "not both"},
		{`"ask": {"type": "text", "prompt": "Why ${steps.a.outputs.txt}?"}`, at + "/ask/prompt", "txt"},
		{`"ask": {"type": "text", "prompt": "${['red', 'blue']}"}`, at + "/ask/prompt", "got array, want string"},
		{`"ask": {"type": "text", "prompt": "${[inputs.version]}"}`, at + "/ask/prompt", "gives array, want string"},
		{ok + `"needs": ["c"]`, at + "/needs/0", `"c"`},
		{ok + `"needs": ["b"]`, at + "/needs/0", "not written before"},
		{ok + `"forEach": "${inputs.hosts}"`, at + "/forEach", "unknown field"},
		{ok + `"retry": {"max": 11}`, at + "/retry/max", ""},
		{ok + `"retry": {"max": 1}`, at + "/retry", "not idempotent"},
		{ok + `"when": "steps.a.phase"`, at + "/when", "not a bool"},
		{ok + `"timeout": "2h"`, at + "/timeout", "longer than 1h"},
		{ok + `"timeout": "500us"`, at + "/timeout", ""},
		{ok + `"timeout": "0s"`, at + "/timeout", ""},
		{ok + `"with": {"fil": "x"}`, at + "/with/fil", "fil"},
		{ok + `"with": {"file": "${steps.a.status}"}`, at + "/with/file", "status"},
		{ok + `"with": {"file": "${steps.a}"}`, at + "/with/file", "only its outputs and its phase"},
		{ok + `"with": {"outputs": "${steps['a']}"}`, at + "/with/outputs", "only its outputs and its phase"},
		{ok + `"with": {"file": "${steps}"}`, at + "/with/file", ""},
		{ok + `"with": {"file": "${steps[inputs.version].phase}"}`, at + "/with/file", ""},
		{ok + `"with": {"file": "${vars.x}"}`, at + "/with/file", "vars"},
		{ok + `"with": {"file": "${self.spec.timeout}"}`, at + "/with/file", "self"},
		{ok + `"with": {"file": "${inputs.versi}"}`, at + "/with/file", "versi"},
		{ok + `"with": {"file": "${steps.nope.phase}"}`, at + "/with/file", "nope"},
		{ok + `"with": {"file": "${steps.a.outputs.txt}"}`, at + "/with/file", "txt"},
		{ok + `"with": {"file": "${steps.b.phase}"}`, at + "/with/file", "runs later"},
	} {
		e.refused(step(tt.step), tt.field, tt.msg)
	}
	// Each of these is one that holds.
	for _, with := range []string{"${steps.a.outputs.text}", "${steps.a.phase}", "${steps['a'].outputs.text}", "${inputs.version}"} {
		e.planOn(step(ok + `"with": {"file": "` + with + `"}`))
	}
	e.refused(`{"steps": [{"name": "a", "target": "node/box", "action": "notify"}, {"name": "a", "target": "node/box", "action": "notify"}]}`, at+"/name", "two steps")
	e.refused(`{"steps": [{"name": "a", "target": "node/box", "action": "notify"}], "outputs": {"x": "${steps.b.phase}"}}`, "/spec/outputs/x", `b`)
	e.refused(`{"steps": [{"name": "a", "target": "node/box", "action": "notify"}], "outputs": {"x": "${steps.a}"}}`, "/spec/outputs/x", "only its outputs and its phase")
	e.refused(`{"steps": [{"target": "node/box", "action": "notify", "with": {"file": "${inputs.any}"}}]}`, "/spec/steps/0/with/file", "undefined field 'any'")
	e.refused(`{"steps": [{"target": "node/box", "action": "notify"}], "finally": [{"ask": {"type": "text", "prompt": "Why?"}}]}`, "/spec/finally/0/ask", "not supported yet")
	e.refused(`{"onFailure": "compensate", "steps": [{"target": "node/box", "action": "notify"}]}`, "/spec/onFailure", "stop")
}

func TestWhatAStepGivesIsCheckedAgainstTheInputsThatItsTargetWrites(t *testing.T) {
	t.Parallel()
	e := newPlanEnv(t, "")
	inner := func(name, inputs string) object.Object {
		return e.object("Plan", name, `{`+inputs+`"steps": [{"target": "node/box", "action": "notify"}]}`)
	}
	const takes = `"inputs": {"required": ["note"], "properties": {"note": {"type": "string"}, "count": {"type": "integer", "default": 1}, "password": {"type": "string", "minLength": 9, "x-up1x-sensitive": true}}, "additionalProperties": false}, `
	e.apply(inner("inner", takes), inner("none", ""))
	calls := func(target, with string) string {
		return `{"inputs": {"properties": {"version": {"type": "string"}, "n": {"type": "integer"}, "any": {}}}, "steps": [{"target": "plan/` + target + `", "action": "run"` + with + `}]}`
	}
	for _, tt := range []struct{ target, with, field, msg string }{
		{"inner", `, "with": {"nota": "x", "note": "y"}`, "/with/nota", `did you mean "note"`},
		{"inner", `, "with": {"count": 2}`, "/with", `missing required field "note"`},
		{"inner", ``, "", `missing required field "note"`},
		{"inner", `, "with": {"note": ["x"]}`, "/with/note", "string"},
		{"inner", `, "with": {"note": "x", "count": "${inputs.version}"}`, "/with/count", "the expression gives string, want integer"},
		{"none", `, "with": {"note": "x"}`, "/with", "takes no inputs"},
	} {
		e.refused(calls(tt.target, tt.with), "/spec/steps/0"+tt.field, tt.msg)
	}
	for _, with := range []string{
		`{"note": "${inputs.version}", "count": "${inputs.n}"}`, `{"note": "${inputs.n}"}`, `{"note": "${inputs.any}", "count": "${inputs.any}"}`,
		`{"note": "x", "password": {"secret": "db", "key": "value"}}`,
	} {
		e.planOn(calls("inner", `, "with": `+with))
	}
	e.planOn(calls("none", ""))
	// What is not there yet may take anything, until it is there.
	e.planOn(calls("later", `, "with": {"nota": "x"}`))
	if _, err := e.try(apply.Request{Objects: []object.Object{inner("later", takes)}}); err == nil || !strings.Contains(err.Error(), "/spec/steps/0/with/nota") {
		t.Errorf("apply of what takes other inputs than a step gives it: err = %v, want it refused", err)
	}
}

func TestTheReleaseAsksWaitsAndGoesOnPastAStepThatMayFail(t *testing.T) {
	t.Parallel()
	e := newPlanEnv(t, "")
	obj := e.planOn(release)
	name := e.goes(obj, `{"version": "1.2"}`)
	ins := e.asked(name)
	if len(ins) != 1 || ins[0].Object.Spec["prompt"] != "Notes for 1.2?" || ins[0].Object.Spec["type"] != "text" || ins[0].Object.Metadata.Labels[run.LabelStep] != "notes" {
		t.Fatalf("Inputs = %+v, want the question of notes", ins)
	}
	if got := e.ran(name); got != "build Succeeded" {
		t.Errorf("steps = %s, want only build before the answer", got)
	}
	e.say(name, "faster")
	e.begun(e.dir, "deploy")
	var c run.Created
	e.eventually("the Run to wait for deploy", func() bool {
		c = e.run(name)
		return c.Status.Waiting != nil
	})
	if runs := e.stepRuns(name); !slices.Equal(c.Status.Waiting.Runs, []string{runs[1].Record.Object.Metadata.Name}) || run.StateOf(c.Status).Condition != run.WaitingForChildren {
		t.Errorf("it waits for %+v, want deploy", c.Status.Waiting)
	}
	touch(t, filepath.Join(e.dir, "deploy"))
	c = e.settled(name)
	e.wantDone(c, "build Succeeded, deploy Succeeded, tell Failed, check Succeeded")
	if c.Status.Outputs["url"] != "https://shop:1.2" || len(e.inputs(name)) != 1 {
		t.Errorf("outputs = %v after %d questions, want the url after one", c.Status.Outputs, len(e.inputs(name)))
	}
	if diff := cmp.Diff([]any{"1.2: faster"}, e.stepRuns(name)[2].Spec.Inputs["args"]); diff != "" {
		t.Errorf("what tell got (-want +got):\n%s", diff)
	}
	for _, child := range e.stepRuns(name) {
		s := child.Spec
		if s.CreatedBy != principal.Kernel || s.Surface != string(principal.Orchestrator) || s.Depth != 1 || s.Principal != upik.String() {
			t.Errorf("step %s is made by %s for %s on %s at depth %d, want the kernel, the one who asked, orchestrator and 1", s.IdempotencyKey, s.CreatedBy, s.Principal, s.Surface, s.Depth)
		}
	}
}

func TestStepsOfASpecAreSkippedStoppedAndRetriedAsTheySay(t *testing.T) {
	t.Parallel()
	e := newPlanEnv(t, "")
	const on = `"target": "node/box", "action": "notify"`
	const fails = on + `, "with": {"do": "fail"}`
	for name, tt := range map[string]struct {
		spec, inputs string
		msg, ran     string
		outputs      map[string]any
	}{
		"a when that is false": {
			spec: `{"steps": [{"name": "a", ` + on + `, "when": false}, {"name": "b", ` + on + `, "when": "steps.a.phase == 'Skipped'"},
				{"name": "c", ` + on + `, "when": "steps.b.phase != 'Succeeded'"}], "outputs": {"a": "${steps.a.phase}"}}`,
			ran: "b Succeeded", outputs: map[string]any{"a": "Skipped"},
		},
		"the first of two fails": {
			spec: `{"steps": [{"parallel": [{"name": "a", ` + fails + `}, {"name": "b", ` + on + `}]}, {"name": "c", ` + on + `}]}`,
			msg:  "step a failed: failed on purpose", ran: "a Failed, b Succeeded",
		},
		"the retries are used up": {
			spec: `{"steps": [{"name": "a", "target": "node/box", "action": "again", "with": {"do": "fail"}, "retry": {"max": 1}}]}`,
			msg:  "step a failed", ran: "a Failed, a/1 Failed",
		},
		"the retries are used up of one that may fail": {
			spec: `{"steps": [{"name": "a", "target": "node/box", "action": "again", "with": {"do": "fail"}, "retry": {"max": 1}, "continueOnError": true}, {"name": "b", ` + on + `}]}`,
			ran:  "a Failed, a/1 Failed, b Succeeded",
		},
		"one that needs a skipped one": {
			spec: `{"steps": [{"name": "a", ` + on + `, "when": false}, {"name": "b", ` + on + `, "needs": ["a"]}]}`,
			ran:  "b Succeeded",
		},
		"another step on the same host after one that failed": {
			spec: `{"steps": [{"name": "a", ` + fails + `, "continueOnError": true}, {"name": "b", ` + on + `}]}`,
			ran:  "a Failed, b Succeeded",
		},
		"an expression that fails": {
			spec:   `{"inputs": {"properties": {"list": {"type": "array"}}}, "steps": [{"parallel": [{"name": "b", ` + on + `}, {"name": "a", ` + on + `, "with": {"file": "${inputs.list[3]}"}}]}]}`,
			inputs: `{"list": ["x"]}`, msg: "step a: with: ", ran: "",
		},
		"a target that is not there": {
			spec: `{"steps": [{"name": "a", ` + on + `}, {"name": "b", "target": "node/gone", "action": "notify", "continueOnError": true}, {"name": "c", ` + on + `}]}`,
			ran:  "a Succeeded, c Succeeded",
		},
		"functions on text": {
			spec: `{"inputs": {"properties": {"name": {"type": "string"}}}, "steps": [{"name": "a", ` + on + `, "with": {"outputs": {"text": " 12 kB\n"}}},
				{"name": "b", ` + on + `, "when": "steps.a.outputs.text.trim().split(' ')[1].lowerAscii() == 'kb'", "with": {"outputs": {"text": "${steps.a.outputs.text.trim().split(' ')[0]}-${inputs.name.replace('.', '-')}"}}}],
				"outputs": {"b": "${steps.b.outputs.text}"}}`,
			inputs: `{"name": "v1.2"}`, ran: "a Succeeded, b Succeeded", outputs: map[string]any{"b": "12-v1-2"},
		},
		"an expression past its cost": {
			spec:   `{"inputs": {"properties": {"text": {"type": "string"}}}, "steps": [{"name": "a", ` + on + `, "with": {"file": "${inputs.text.replace('a', inputs.text)}"}}]}`,
			inputs: `{"text": "` + strings.Repeat("a", 200_000) + `"}`, msg: "over the cost limit", ran: "",
		},
		"a step without a name, and one that reads what one gave that did not succeed": {
			spec: `{"steps": [{"name": "a", ` + fails + `, "continueOnError": true}, {` + on + `, "with": {"file": "${steps.a.outputs.text}"}}, {` + on + `}], "outputs": {"a": "${steps.a.outputs.text}"}}`,
			ran:  "a Failed, step-3 Succeeded",
		},
	} {
		obj := e.planOn(tt.spec)
		in := tt.inputs
		if in == "" {
			in = `{}`
		}
		t.Log(name)
		c := e.ends(obj, in)
		if tt.msg != "" {
			e.wantFailed(c, tt.msg, tt.ran)
			continue
		}
		e.wantDone(c, tt.ran)
		if diff := cmp.Diff(tt.outputs, c.Status.Outputs); diff != "" {
			t.Errorf("%s: outputs (-want +got):\n%s", name, diff)
		}
	}
}

func TestAFailedStepStopsTheRunOnceTheStepsRunningEnd(t *testing.T) {
	t.Parallel()
	e := newPlanEnv(t, "")
	obj := e.planOn(`{"steps": [{"name": "a", "target": "node/box", "action": "notify"},
		{"parallel": [{"name": "b", "target": "node/box", "action": "notify", "with": {"do": "fail"}}, {"name": "c", "target": "node/far", "action": "notify", "with": {"do": "wait", "file": "DIR/c"}},
			{"name": "p", "target": "node/box", "action": "notify", "needs": ["c"]}]},
		{"name": "d", "target": "node/box", "action": "notify"}]}`)
	name := e.goes(obj, `{}`)
	e.begun(e.dir, "c")
	e.eventually("b to fail", func() bool { return e.ran(name) == "a Succeeded, b Failed, c Running" })
	touch(t, filepath.Join(e.dir, "c"))
	c := e.settled(name)
	e.wantFailed(c, "step b failed: failed on purpose; the steps that succeeded: [a, c]", "a Succeeded, b Failed, c Succeeded")
	if diff := cmp.Diff(map[string]any{"failed": "b", "succeeded": []any{"a", "c"}}, c.Status.Error.Details); diff != "" {
		t.Errorf("details (-want +got):\n%s", diff)
	}
}

func TestAStepOfASpecIsRetriedWithANewKeyAfterItsBackoff(t *testing.T) {
	t.Parallel()
	for what, ends := range map[string]func(e planned){
		"by a kernel that started after the one before was killed": func(e planned) { e.dies() },
		"by a kernel that started after the one before was stopped": func(e planned) {
			e.executor.Drain()
			e.eventually("the Executor to end", e.executor.Ended)
			e.stop()
		},
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			e := newPlanEnv(t, "")
			obj := e.planOn(`{"steps": [{"name": "a", "target": "node/box", "action": "again", "with": {"do": "flaky", "file": "DIR/a", "succeedAt": 2}, "retry": {"max": 2, "backoff": "1h"}}]}`)
			e.stop()
			e.ahead()
			name := e.goes(obj, `{}`)
			e.eventually("the Run to wait for the next try", func() bool { w := e.run(name).Status.Waiting; return w != nil && w.WakeAt != "" })
			if !e.executor.Busy() {
				t.Error("the kernel may end for want of work, and nothing would make the next try")
			}
			ends(e)
			by, _ := e.ahead()
			e.executor.Submit(name)
			time.Sleep(200 * time.Millisecond)
			if got := e.ran(name); got != "a Failed" {
				t.Errorf("before the backoff passed the steps are %s", got)
			}
			by.Store(int64(time.Hour + time.Minute))
			e.executor.Submit(name)
			e.wantDone(e.settled(name), "a Failed, a/1 Succeeded")
		})
	}
}

func TestAQuestionIsAskedOnlyWhenNothingElseRuns(t *testing.T) {
	t.Parallel()
	e := newPlanEnv(t, "")
	obj := e.planOn(`{"inputs": {"properties": {"do": {"type": "string"}}}, "steps": [{"parallel": [
		{"name": "q", "ask": {"type": "choice", "prompt": "Where?", "options": ["staging", "prod"]}},
		{"name": "why", "ask": {"type": "text", "prompt": "Why?"}},
		{"name": "b", "target": "node/box", "action": "notify", "with": {"do": "${inputs.do}", "file": "DIR/b"}}]}], "outputs": {"env": "${steps.q.outputs.value}"}}`)
	name := e.goes(obj, `{"do": "wait"}`)
	e.begun(e.dir, "b")
	e.eventually("the Run to wait", func() bool { return e.run(name).Status.Waiting != nil })
	if n := len(e.inputs(name)); n != 0 {
		t.Fatalf("%d questions while b runs, want none", n)
	}
	touch(t, filepath.Join(e.dir, "b"))
	ins := e.asked(name)
	if len(ins) != 2 {
		t.Fatalf("Inputs = %v, want both questions at once", ins)
	}
	if diff := cmp.Diff(map[string]any{"enum": []any{"staging", "prod"}}, ins[0].Object.Spec["schema"]); diff != "" {
		t.Errorf("schema (-want +got):\n%s", diff)
	}
	e.say(name, "prod")
	c := e.settled(name)
	e.wantDone(c, "b Succeeded")
	if c.Status.Outputs["env"] != "prod" {
		t.Errorf("outputs = %v, want prod", c.Status.Outputs)
	}
	// After a step failed, nothing is asked.
	c = e.ends(obj, `{"do": "fail"}`)
	e.wantFailed(c, "step b failed", "b Failed")
	if n := len(e.inputs(c.Record.Object.Metadata.Name)); n != 0 {
		t.Errorf("%d questions after b failed, want none", n)
	}
}

func TestAKernelThatDiedGoesOnWithStepsAndQuestions(t *testing.T) {
	t.Parallel()
	e := newPlanEnv(t, "")
	obj := e.planOn(`{"steps": [
		{"parallel": [{"name": "a", "target": "node/box", "action": "again", "with": {"do": "wait", "file": "DIR/a"}}, {"name": "b", "target": "node/far", "action": "again", "with": {"do": "wait", "file": "DIR/b"}}]},
		{"name": "q", "ask": {"type": "text", "prompt": "Why?"}}, {"name": "c", "target": "node/box", "action": "notify", "with": {"args": ["${steps.q.outputs.value}"]}}]}`)
	name := e.goes(obj, `{}`)
	e.begun(e.dir, "a", "b")
	e.dies()
	touch(t, filepath.Join(e.dir, "a"))
	touch(t, filepath.Join(e.dir, "b"))
	e.restart(func(o *run.ExecutorOptions) { o.Backoff = func(int) time.Duration { return 0 } })
	e.asked(name)
	if got := e.ran(name); got != "a Succeeded, b Succeeded" {
		t.Errorf("steps = %s, want each of both once", got)
	}
	e.stop()
	e.restart()
	e.executor.Submit(name)
	time.Sleep(100 * time.Millisecond)
	if n := len(e.inputs(name)); n != 1 {
		t.Errorf("%d questions after the kernel started again, want one", n)
	}
	e.say(name, "because")
	e.wantDone(e.settled(name), "a Succeeded, b Succeeded, c Succeeded")
	if n := len(e.inputs(name)); n != 1 {
		t.Errorf("%d questions in all, want one", n)
	}
}
