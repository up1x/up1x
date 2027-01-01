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
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
)

// jobFiles are svcFiles with the kind Tool, whose action notify does what its inputs say,
// many at a time, as exec of a Host does, and is not idempotent, and the Composition Job
// with the properties props, the children compose and the actions actions.
func jobFiles(props, compose, actions string) map[string]string {
	files := svcFiles()
	files["pkgs/svc/defs/node.yaml"] = "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: nodes.svc.example.com }\nspec:\n" +
		"  group: svc.example.com\n  names: { kind: Node, plural: nodes, singular: node }\n  owner: { plugin: svc }\n" +
		"  versions: [{ name: v1, served: true, storage: true, schema: { spec: { type: object, properties: { size: { type: integer } } } } }]\n" +
		"  actions:\n    - name: notify\n      concurrency: none\n      timeout: 1m\n      maxTimeout: 1h\n" +
		"      inputs: { type: object, properties: { do: { type: string, default: succeed }, file: { type: string }, succeedAt: { type: integer }, outputs: { type: object, additionalProperties: true }, args: { type: array, items: { type: string } } } }\n" +
		"      outputs: { type: object, properties: { value: { type: integer }, text: { type: string }, ok: { type: boolean }, lines: { type: integer } } }\n" +
		"      traits: { effect: write, reversibility: reversible, idempotent: false, privilege: user, runsPrograms: false }\n"
	files["pkgs/svc/up1x-package.yaml"] = strings.Replace(files["pkgs/svc/up1x-package.yaml"], "[Db, App]", "[Db, App, Node]", 1)
	def := composedKind("Job", "jobs", props, compose)
	if compose == "" {
		def = strings.TrimSuffix(def, "  compose:\n")
	}
	files["pkgs/svc/defs/job.yaml"] = def + "  actions:\n" + actions
	return files
}

// newJobEnv is an lcEnv of jobFiles without children, with the Node box and the Job shop
// with spec.
func newJobEnv(t *testing.T, props, spec, actions string) (*lcEnv, object.Object) {
	t.Helper()
	e := newLifecycleEnvWith(t, jobFiles(props, "", actions))
	job := e.object("Job", "shop", spec)
	e.converge(e.object("Node", "box", `{}`), job)
	return e, job
}

// runWith asks for a Run of action on obj with inputs, as JSON, and returns it once it settled.
func (e *lcEnv) runWith(obj object.Object, action, inputs string) run.Created {
	e.t.Helper()
	var in map[string]any
	d := json.NewDecoder(strings.NewReader(inputs))
	d.UseNumber()
	if err := d.Decode(&in); err != nil {
		e.t.Fatal(err)
	}
	name, err := e.tryRequestWith(obj, action, in)
	if err != nil {
		e.t.Fatal(err)
	}
	e.executor.Submit(name)
	return e.settled(name)
}

func exists(file string) bool {
	_, err := os.Stat(file)
	return err == nil
}

// stepsRun returns the steps that c ran, each with its phase.
func stepsRun(c run.Created) string {
	var out []string
	for _, rc := range c.Status.Calls {
		out = append(out, rc.ID+" "+string(rc.Phase))
	}
	return strings.Join(out, ", ")
}

func TestStepsRunInOrderAndReadWhatTheOnesBeforeGave(t *testing.T) {
	t.Parallel()
	e, job := newJobEnv(t, "folder: { type: string }", `{"folder": "/srv"}`,
		"    - name: go\n      inputs: { type: object, properties: { more: { type: integer, default: 2 } } }\n      steps:\n"+
			"        - { name: size, target: node/box, action: notify, with: { outputs: { value: 40, text: big }, args: [\"${self.spec.folder}\", \"${self.metadata.name}\", \"${project.name}\", \"${self.dir}\"] } }\n"+
			"        - { name: sum, target: node/box, action: notify, with: { outputs: { value: \"${steps.size.outputs.value + inputs.more}\" }, args: [\"${steps.size.outputs.value}\", \"${steps.size.phase}\"] } }\n"+
			"        - { target: node/box, action: notify, with: { args: [\"${steps.sum.outputs.value}\"] } }\n"+
			"      outputs: { total: \"${steps.sum.outputs.value}\", note: \"${steps.size.outputs.text} it is\" }\n")
	c := e.runWith(job, "go", `{}`)
	if c.Status.Phase != kinds.PhaseSucceeded {
		t.Fatalf("go = %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
	}
	if diff := cmp.Diff(map[string]any{"total": json.Number("42"), "note": "big it is"}, c.Status.Outputs); diff != "" {
		t.Errorf("outputs (-want +got):\n%s", diff)
	}
	if got, want := stepsRun(c), "size Succeeded, sum Succeeded, step-3 Succeeded"; got != want {
		t.Errorf("steps = %s, want %s", got, want)
	}
	var args [][]any
	var names []string
	for _, child := range e.childRuns(c.Record.Object.Metadata.Name) {
		a, _ := child.Spec.Inputs["args"].([]any)
		args = append(args, a)
		names = append(names, child.Record.Object.Metadata.Labels[run.LabelStep])
		if child.Spec.Depth != c.Spec.Depth || child.Spec.CreatedBy != principal.Kernel {
			t.Errorf("child Run at depth %d created by %s, want the depth of its parent and the kernel", child.Spec.Depth, child.Spec.CreatedBy)
		}
	}
	if diff := cmp.Diff([]string{"size", "sum", "step-3"}, names); diff != "" {
		t.Errorf("labels (-want +got):\n%s", diff)
	}
	if dir, _ := args[0][3].(string); !filepath.IsAbs(dir) || !strings.HasSuffix(dir, "/objects/jobs.svc.example.com/shop") {
		t.Errorf("self.dir = %q, want the absolute path of the folder of the Job", dir)
	}
	args[0] = args[0][:3]
	if diff := cmp.Diff([][]any{{"/srv", "shop", "shop"}, {"40", "Succeeded"}, {"42"}}, args); diff != "" {
		t.Errorf("args (-want +got):\n%s", diff)
	}
}

func TestAStepThatGivesWhatItsTypeDoesNotAllowFailsTheRun(t *testing.T) {
	t.Parallel()
	e, job := newJobEnv(t, "", `{}`, "    - name: go\n      steps:\n"+
		"        - { name: size, target: node/box, action: notify, with: { outputs: { value: many } } }\n"+
		"        - { target: node/box, action: notify, with: { args: [\"${steps.size.outputs.value}\"] } }\n")
	c := e.runWith(job, "go", `{}`)
	if c.Status.Phase != kinds.PhaseFailed || c.Status.Error.Reason != run.ReasonCallFailed || stepsRun(c) != "size Failed" {
		t.Fatalf("go = %s %+v after %s, want it to fail at size", c.Status.Phase, c.Status.Error, stepsRun(c))
	}
	if msg := c.Status.Error.Message; !strings.HasPrefix(msg, "step size failed: ") || !strings.Contains(msg, "may already have taken effect") {
		t.Errorf("message = %q, want the step, and that it ran", msg)
	}
	if child := e.childRuns(c.Record.Object.Metadata.Name)[0]; child.Status.Error.Reason != run.ReasonInvalidOutput {
		t.Errorf("size failed for %s, want %s", child.Status.Error.Reason, run.ReasonInvalidOutput)
	}
}

func TestWhenTellsWhetherAStepRuns(t *testing.T) {
	t.Parallel()
	e, job := newJobEnv(t, "compress: { type: boolean }, level: { type: integer }, any: {}", `{"compress": true, "any": "yes"}`,
		"    - name: go\n      inputs: { type: object, properties: { big: { type: boolean, default: false }, ok: { type: boolean, default: true } } }\n      steps:\n"+
			"        - { name: spec, target: node/box, action: notify, when: self.spec.compress, with: { outputs: { ok: \"${inputs.ok}\" } } }\n"+
			"        - { name: input, target: node/box, action: notify, when: inputs.big }\n"+
			"        - { name: result, target: node/box, action: notify, when: steps.spec.outputs.ok }\n"+
			"        - { name: never, target: node/box, action: notify, when: false }\n"+
			"        - { name: always, target: node/box, action: notify, when: true }\n"+
			"    - { name: broken, steps: [{ name: first, target: node/box, action: notify }, { name: second, target: node/box, action: notify, when: self.spec.level > 3 }] }\n"+
			"    - { name: late, steps: [{ name: first, target: node/box, action: notify, with: { outputs: { value: 1 } } }, { name: second, target: node/box, action: notify, when: steps.first.outputs.ok }] }\n"+
			"    - { name: odd, steps: [{ name: first, target: node/box, action: notify, when: self.spec.any }] }\n")
	for inputs, want := range map[string]string{
		`{}`:                          "spec Succeeded, result Succeeded, always Succeeded",
		`{"big": true, "ok": false}`:  "spec Succeeded, input Succeeded, always Succeeded",
		`{"big": false, "ok": false}`: "spec Succeeded, always Succeeded",
	} {
		if c := e.runWith(job, "go", inputs); c.Status.Phase != kinds.PhaseSucceeded || stepsRun(c) != want {
			t.Errorf("go with %s = %s %+v after %s, want it to succeed after %s", inputs, c.Status.Phase, c.Status.Error, stepsRun(c), want)
		}
	}
	// One that cannot be told is no step to skip. When that shows before the first step, none runs.
	for action, want := range map[string]struct{ ran, msg string }{
		"broken": {"", "step second: when: no such key: level"},
		"late":   {"first Succeeded", "step second: when: no such key: ok; the steps that succeeded: [first]"},
		"odd":    {"", "step first: when gives yes, not a bool"},
	} {
		c := e.runWith(job, action, `{}`)
		if c.Status.Phase != kinds.PhaseFailed || c.Status.Error.Message != want.msg || stepsRun(c) != want.ran {
			t.Errorf("%s = %s %+v after %q, want it to fail: %s after %q", action, c.Status.Phase, c.Status.Error, stepsRun(c), want.msg, want.ran)
		}
	}
}

func TestAStepThatReadsWhatASkippedOneDidNotGiveIsSkippedToo(t *testing.T) {
	t.Parallel()
	e, job := newJobEnv(t, "", `{}`,
		"    - name: go\n      inputs: { type: object, properties: { run: { type: boolean, default: false } } }\n      steps:\n"+
			"        - { name: ask, target: node/box, action: notify, with: { outputs: { ok: \"${inputs.run}\" } } }\n"+
			"        - { name: a, target: node/box, action: notify, when: steps.ask.outputs.ok, with: { outputs: { value: 1, text: hi } } }\n"+
			"        - { name: b, target: node/box, action: notify, with: { outputs: { value: \"${steps.a.outputs.value + 1}\" } } }\n"+
			"        - { name: c, target: node/box, action: notify, when: steps.b.outputs.value == 2 }\n"+
			"        - { name: bare, target: node/box, action: notify, with: { args: [\"${steps.a.outputs.?value.orValue(7)}\"] } }\n"+
			"        - { name: has, target: node/box, action: notify, when: \"!has(steps.a.outputs.value)\" }\n"+
			"        - { name: phase, target: node/box, action: notify, when: steps.a.phase == 'Skipped' }\n"+
			"      outputs: { a: \"${steps.a.outputs.value}\", b: \"${steps.b.outputs.value}\", phase: \"${steps.b.phase}\", or: \"${steps.a.outputs.?text.orValue('none')}\" }\n")
	tests := map[string]struct {
		steps   string
		outputs map[string]any
	}{
		`{}`: {
			"ask Succeeded, bare Succeeded, has Succeeded, phase Succeeded", map[string]any{"phase": "Skipped", "or": "none"},
		},
		`{"run": true}`: {
			"ask Succeeded, a Succeeded, b Succeeded, c Succeeded, bare Succeeded",
			map[string]any{"a": json.Number("1"), "b": json.Number("2"), "phase": "Succeeded", "or": "hi"},
		},
	}
	for inputs, want := range tests {
		c := e.runWith(job, "go", inputs)
		if c.Status.Phase != kinds.PhaseSucceeded || stepsRun(c) != want.steps {
			t.Errorf("go with %s = %s %+v after %s, want it to succeed after %s", inputs, c.Status.Phase, c.Status.Error, stepsRun(c), want.steps)
		}
		if diff := cmp.Diff(want.outputs, c.Status.Outputs); diff != "" {
			t.Errorf("outputs with %s (-want +got):\n%s", inputs, diff)
		}
	}
}

func TestTheTimeoutOfAStepTakesThePlaceOfThatOfTheAction(t *testing.T) {
	t.Parallel()
	e, job := newJobEnv(t, "box: { type: string, x-up1x-ref: { kind: svc.example.com/Node } }", `{"box": "node/box"}`,
		"    - { name: go, steps: [{ target: \"${self.spec.box}\", action: notify, timeout: 10m }, { target: node/box, action: notify }] }\n")
	c := e.runWith(job, "go", `{}`)
	children := e.childRuns(c.Record.Object.Metadata.Name)
	if len(children) != 2 || children[0].Spec.TimeoutMs != 600_000 || children[1].Spec.TimeoutMs != 0 {
		t.Errorf("child Runs = %+v, want the first with 10 minutes and the second with those of its action", children)
	}
}

func TestATimeoutLongerThanWhatFillsASlotTakesIsRefusedBeforeAnyStep(t *testing.T) {
	t.Parallel()
	files := jobFiles("notifier: { type: string, x-up1x-ref: { interface: notify.example.com/v1 } }", "",
		"    - { name: go, steps: [{ target: node/box, action: notify }, { target: \"${self.spec.notifier}\", action: send, with: { text: hi }, timeout: 10m }] }\n")
	for name, content := range siteFiles("") {
		if strings.Contains(name, "notify") || strings.HasSuffix(name, "channel.yaml") || name == "up1x.yaml" {
			files[name] = content
		}
	}
	files["pkgs/svc/up1x-package.yaml"] = strings.Replace(files["pkgs/svc/up1x-package.yaml"], "Node]", "Node, Channel]", 1)
	files["pkgs/svc/defs/channel.yaml"] = strings.Replace(files["pkgs/svc/defs/channel.yaml"], "    - name: notify\n", "    - name: notify\n      maxTimeout: 5m\n", 1)
	e := newLifecycleEnvWith(t, files)
	job := e.object("Job", "shop", `{"notifier": "channel/ops"}`)
	e.converge(e.object("Node", "box", `{}`), e.object("Channel", "ops", `{}`), job)
	c := e.runWith(job, "go", `{}`)
	if c.Status.Phase != kinds.PhaseFailed || c.Status.Error.Reason != run.ReasonTimeoutTooLong || stepsRun(c) != "" {
		t.Errorf("go = %s %+v after %q, want it to fail with %s before any step", c.Status.Phase, c.Status.Error, stepsRun(c), run.ReasonTimeoutTooLong)
	}
}

func TestAStepWhoseTargetIsNotThereFails(t *testing.T) {
	t.Parallel()
	const actions = "    - { name: begin, steps: [{ name: wait, target: \"${self.spec.first}\", action: notify, with: { do: wait, file: \"${self.spec.file}\" } }, { name: last, target: \"${self.spec.box}\", action: notify }] }\n"
	const ref = "{ type: string, x-up1x-ref: { kind: svc.example.com/Node } }"
	t.Run("before the first step", func(t *testing.T) {
		t.Parallel()
		e, job := newJobEnv(t, "first: "+ref+", box: "+ref+", file: { type: string }", `{"first": "node/box", "file": "x"}`, actions)
		c := e.runWith(job, "begin", `{}`)
		if c.Status.Phase != kinds.PhaseFailed || c.Status.Error.Message != "step last: field box is empty" || stepsRun(c) != "" {
			t.Errorf("begin = %s %+v after %q, want it to fail before any step", c.Status.Phase, c.Status.Error, stepsRun(c))
		}
	})
	t.Run("once its turn comes", func(t *testing.T) {
		t.Parallel()
		file := filepath.Join(t.TempDir(), "go")
		e, job := newJobEnv(t, "file: { type: string }", `{"file": "`+file+`"}`,
			"    - { name: begin, steps: [{ name: wait, target: node/box, action: notify, with: { do: wait, file: \"${self.spec.file}\" } }, { name: last, target: node/other, action: notify }] }\n")
		other := e.object("Node", "other", `{}`)
		e.converge(other)
		name := e.request(job, "begin")
		e.eventually("the first step to run", func() bool { return exists(file + ".started") })
		rec, _ := e.lookup(other)
		if err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
			return tx.Delete(t.Context(), other.Key(), rec.Object.Metadata.ResourceVersion)
		}); err != nil {
			t.Fatal(err)
		}
		touch(t, file)
		c := e.settled(name)
		if c.Status.Phase != kinds.PhaseFailed || c.Status.Error.Message != "step last: its target is Node other, which does not exist; the steps that succeeded: [wait]" || stepsRun(c) != "wait Succeeded" {
			t.Errorf("begin = %s %+v after %q, want it to fail at last", c.Status.Phase, c.Status.Error, stepsRun(c))
		}
	})
}

func TestStepsGoOnAfterTheKernelStopped(t *testing.T) {
	t.Parallel()
	var halted atomic.Bool
	// The kernel stops as it is about to write the outcome of App desk, the target of the
	// step in the middle.
	files := jobFiles("", "    - { id: app, template: { apiVersion: svc.example.com/v1, kind: App, spec: {} } }\n",
		"    - name: go\n      steps:\n        - { name: no, target: node/box, action: notify, when: false }\n"+
			"        - { name: one, target: node/box, action: notify, with: { outputs: { value: 1 } } }\n        - { name: two, target: compose/app, action: up }\n"+
			"        - { name: three, target: node/box, action: notify, with: { outputs: { value: \"${steps.one.outputs.value + 2}\" } } }\n      outputs: { sum: \"${steps.three.outputs.value}\" }\n")
	e, stop := newStoppableEnv(t, files, func(c run.Created, halt func()) {
		if c.Spec.Target.Name == "shop-app" && halted.CompareAndSwap(false, true) {
			halt()
		}
	})
	job := e.object("Job", "shop", `{}`)
	if _, err := e.try(apply.Request{Objects: []object.Object{e.object("Node", "box", `{}`), job}, SaveOnly: true}); err != nil {
		t.Fatal(err)
	}
	name := e.request(job, "go")
	e.eventually("the kernel to stop", halted.Load)
	stop()
	e.restart()
	c := e.settled(name)
	if got, want := stepsRun(c), "one Succeeded, two Succeeded, three Succeeded"; c.Status.Phase != kinds.PhaseSucceeded || got != want {
		t.Fatalf("go = %s %+v after %s, want it to succeed after %s", c.Status.Phase, c.Status.Error, got, want)
	}
	if c.Status.Outputs["sum"] != json.Number("3") || len(e.childRuns(name)) != 3 {
		t.Errorf("outputs %v of %d child Runs, want sum 3 of 3: no step runs twice", c.Status.Outputs, len(e.childRuns(name)))
	}
}

func TestARetryRunsTheStepThatFailedAndThoseAfterIt(t *testing.T) {
	t.Parallel()
	tries := filepath.Join(t.TempDir(), "tries")
	e, job := newJobEnv(t, "file: { type: string }, note: { type: string }", `{"file": "`+tries+`"}`,
		"    - name: go\n      steps:\n        - { name: one, target: node/box, action: notify, with: { outputs: { value: 1 } } }\n"+
			"        - { name: no, target: node/box, action: notify, when: steps.one.outputs.value > 1 }\n"+
			"        - { name: two, target: node/box, action: notify, with: { do: flaky, file: \"${self.spec.file}\", succeedAt: 2, args: [\"${steps.one.outputs.value}\"] } }\n"+
			"        - { name: three, target: node/box, action: notify }\n"+
			"    - { name: other, steps: [{ name: one, target: node/box, action: notify, with: { do: fail } }] }\n")
	old := e.runWith(job, "go", `{}`)
	if got, want := stepsRun(old), "one Succeeded, two Failed"; got != want {
		t.Fatalf("steps = %s, want %s", got, want)
	}
	name := old.Record.Object.Metadata.Name
	c := e.wantRetried(name, false, kinds.PhaseSucceeded)
	if got, want := stepsRun(c), "one Succeeded, two Succeeded, three Succeeded"; got != want || c.Status.Calls[0].Run != old.Status.Calls[0].Run {
		t.Errorf("the retry ran %s, want %s with the first step of the Run before", got, want)
	}
	if n := len(e.childRuns(c.Record.Object.Metadata.Name)); n != 2 {
		t.Errorf("the retry made %d child Runs, want 2", n)
	}
	// Another spec may give the steps other inputs.
	old = e.runWith(job, "other", `{}`)
	e.converge(e.object("Job", "shop", `{"file": "`+tries+`", "note": "changed"}`))
	_, err := e.retry(old.Record.Object.Metadata.Name, false)
	wantConflict(t, err, run.ReasonSpecChanged)
}

func TestOnlyTheSameStepOfAParentIsARetry(t *testing.T) {
	t.Parallel()
	e, job := newJobEnv(t, "", `{}`, "    - { name: go, steps: [{ name: first, target: node/box, action: notify, with: { do: fail } }] }\n")
	parent := e.runWith(job, "go", `{}`).Record.Object.Metadata.Name
	box := e.object("Node", "box", `{}`)
	create := func(step string) error {
		return e.store.Tx(t.Context(), func(tx *store.Tx) error {
			rec, err := tx.Get(t.Context(), box.Key())
			if err != nil {
				return err
			}
			r, err := apply.NewRenderer(t.Context(), tx, e.cat, e.applier.Project)
			if err != nil {
				return err
			}
			res, err := r.Render(t.Context(), rec)
			if err != nil {
				return err
			}
			_, err = run.Create(t.Context(), tx, run.Request{
				Target: rec, Render: res, Action: "notify", Inputs: map[string]any{"do": "fail"}, Internal: parent + "/" + step, ParentRun: parent, Composed: true,
				Principal: upik, CreatedBy: principal.Kernel, Surface: principal.CLI, PolicyDigest: e.applier.Policies.Digest(),
			})
			return err
		})
	}
	if err := create("second"); err != nil {
		t.Errorf("another step with the same target, action and inputs = %v, want it to run", err)
	}
	if err := create("first/2"); err == nil || !strings.Contains(err.Error(), "is not idempotent") {
		t.Errorf("the step that failed, again = %v, want %s", err, run.ReasonRetryNotIdempotent)
	}
}

func TestStepsThatLeadBackToTheirOwnActionAreRefused(t *testing.T) {
	t.Parallel()
	files := jobFiles("", "", "    - { name: go, steps: [{ name: one, target: node/box, action: notify }, { name: round, target: tour/back, action: go }] }\n")
	files["pkgs/svc/defs/tour.yaml"] = strings.TrimSuffix(composedKind("Tour", "tours", "", ""), "  compose:\n") +
		"  actions: [{ name: go, steps: [{ name: again, target: job/shop, action: go }] }]\n"
	files["pkgs/svc/defs/tour.yaml"] = strings.Replace(files["pkgs/svc/defs/tour.yaml"], "plural: tours", "plural: tours, singular: tour", 1)
	files["pkgs/svc/defs/job.yaml"] = strings.Replace(files["pkgs/svc/defs/job.yaml"], "plural: jobs", "plural: jobs, singular: job", 1)
	e := newLifecycleEnvWith(t, files)
	job, tour := e.object("Job", "shop", `{}`), e.object("Tour", "back", `{}`)
	// Applied one after the other, neither apply sees the cycle.
	e.converge(e.object("Node", "box", `{}`), job)
	e.converge(tour)
	for _, obj := range []object.Object{job, tour} {
		c := e.runWith(obj, "go", `{}`)
		if c.Status.Phase != kinds.PhaseFailed || !strings.Contains(c.Status.Error.Message, "so it would never end") || stepsRun(c) != "" {
			t.Errorf("go of %s = %s %+v after %q, want it to fail before any step", obj.Kind, c.Status.Phase, c.Status.Error, stepsRun(c))
		}
	}
}

func TestNoStepRunsWithASpecThatWasNotJudged(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "go")
	e, job := newJobEnv(t, "file: { type: string }, command: { type: string }", `{"file": "`+file+`", "command": "ls"}`,
		"    - { name: begin, concurrency: none, steps: [{ name: wait, target: node/box, action: notify, with: { do: wait, file: \"${self.spec.file}\" } }, { name: last, target: node/box, action: notify, with: { args: [\"${self.spec.command}\"] } }] }\n")
	name := e.request(job, "begin")
	e.eventually("the first step to run", func() bool { return exists(file + ".started") })
	if _, err := e.try(apply.Request{Objects: []object.Object{e.object("Job", "shop", `{"file": "`+file+`", "command": "rm"}`)}, SaveOnly: true}); err != nil {
		t.Fatal(err)
	}
	touch(t, file)
	c := e.settled(name)
	if c.Status.Phase != kinds.PhaseFailed || !strings.Contains(c.Status.Error.Message, "the spec of Job shop changed since the Run was judged") || stepsRun(c) != "wait Succeeded" {
		t.Errorf("begin = %s %+v after %q, want it to fail at last", c.Status.Phase, c.Status.Error, stepsRun(c))
	}
}

func TestAChildWhoseStepIsSkippedIsJudgedAsOneThatNothingRuns(t *testing.T) {
	t.Parallel()
	// The App refers to the Db. A Run of the Db checks its spec again, and without one the
	// context of the App covers it.
	context := func(first string) string {
		e := newLifecycleEnvWith(t, jobFiles("",
			"    - { id: db, template: { apiVersion: svc.example.com/v1, kind: Db, spec: {} } }\n    - { id: app, template: { apiVersion: svc.example.com/v1, kind: App, spec: { db: \"db/${self.metadata.name}-db\" } } }\n",
			"    - { name: go, steps: ["+first+"{ name: app, target: compose/app, action: up }] }\n"))
		job := e.object("Job", "shop", `{}`)
		e.converge(job)
		c := e.runWith(job, "go", `{}`)
		if c.Status.Phase != kinds.PhaseSucceeded {
			t.Fatalf("go = %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
		}
		return c.Status.Contexts["app"].Digest
	}
	const db = "{ name: db, target: compose/db, action: up, when: "
	none, skipped, judged := context(""), context(db+"\"self.metadata.name == 'x'\" }, "), context(db+"true }, ")
	if skipped != none {
		t.Error("the context of what refers to a child changes with a step that is skipped")
	}
	if judged == none {
		t.Error("the context of what refers to a child with a Run of its own covers the spec of the child")
	}
}

func TestStepsOfAnInnerActionReadItsDefaultsAsTheyAreJudged(t *testing.T) {
	t.Parallel()
	files := jobFiles("", "    - { id: in, template: { apiVersion: svc.example.com/v1, kind: Team, spec: {} } }\n",
		"    - { name: go, steps: [{ name: all, target: compose/in, action: tell }], outputs: { said: \"${steps.all.outputs.said}\" } }\n")
	files["pkgs/svc/defs/team.yaml"] = strings.TrimSuffix(composedKind("Team", "teams", "", ""), "  compose:\n") +
		"  actions: [{ name: tell, inputs: { type: object, properties: { text: { type: string, default: hello } } }, steps: [{ name: it, target: node/box, action: notify, with: { outputs: { text: \"${inputs.text}\" } } }], outputs: { said: \"${steps.it.outputs.text}\" } }]\n"
	e := newLifecycleEnvWith(t, files)
	job := e.object("Job", "shop", `{}`)
	if _, err := e.try(apply.Request{Objects: []object.Object{e.object("Node", "box", `{}`), job}, SaveOnly: true}); err != nil {
		t.Fatal(err)
	}
	if c := e.runWith(job, "go", `{}`); c.Status.Phase != kinds.PhaseSucceeded || c.Status.Outputs["said"] != "hello" {
		t.Errorf("go = %s %+v with %v, want it to say hello", c.Status.Phase, c.Status.Error, c.Status.Outputs)
	}
}

func TestStepsOfTwoObjectsRunAtTheSameTimeOnOneTarget(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	e, _ := newJobEnv(t, "file: { type: string }", `{}`,
		"    - { name: begin, steps: [{ target: node/box, action: notify, with: { do: wait, file: \"${self.spec.file}\" } }] }\n")
	a := e.object("Job", "a", `{"file": "`+dir+`/a"}`)
	b := e.object("Job", "b", `{"file": "`+dir+`/b"}`)
	e.converge(a, b)
	runA, runB, second := e.request(a, "begin"), e.request(b, "begin"), ""
	e.eventually("both to run", func() bool { return exists(dir+"/a.started") && exists(dir+"/b.started") })
	second = e.request(a, "begin")
	e.eventually("the second Run on a to wait for the first", func() bool { return run.WaitsForRun(e.run(second).Status) == runA })
	touch(t, dir+"/a")
	touch(t, dir+"/b")
	for _, name := range []string{runA, runB, second} {
		if c := e.settled(name); c.Status.Phase != kinds.PhaseSucceeded {
			t.Errorf("run %s = %s %+v, want Succeeded", name, c.Status.Phase, c.Status.Error)
		}
	}
}

func TestAPolicyThatReadsWhatAStepGivesFailsTheRunBeforeItsSteps(t *testing.T) {
	t.Parallel()
	files := jobFiles("", "", "    - { name: go, steps: [{ name: one, target: node/box, action: notify, with: { outputs: { text: x } } }, { name: two, target: node/box, action: notify, with: { file: \"${steps.one.outputs.text}\" } }] }\n")
	files["up1x.yaml"] += "---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: no-x }\nspec:\n" +
		"  match: { kinds: [svc.example.com/Node], actions: [notify] }\n  when: \"has(run.inputs.file) && run.inputs.file == 'x'\"\n  decision: deny\n  message: no\n"
	e := newLifecycleEnvWith(t, files)
	job := e.object("Job", "shop", `{}`)
	e.converge(e.object("Node", "box", `{}`), job)
	c := e.runWith(job, "go", `{}`)
	if c.Status.Phase != kinds.PhaseFailed || c.Status.Error.Reason != run.ReasonPolicyNeedsRuntimeValue || stepsRun(c) != "" {
		t.Errorf("go = %s %+v after %q, want %s before any step", c.Status.Phase, c.Status.Error, stepsRun(c), run.ReasonPolicyNeedsRuntimeValue)
	}
}
