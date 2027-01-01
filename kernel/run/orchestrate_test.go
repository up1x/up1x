package run_test

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/policy"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
)

// flowFiles are a Package whose plugin runs Steps and Flows: a Flow runs
// Steps as child Runs. The root file holds policies, more Policies.
func flowFiles(policies string) map[string]string {
	def := func(kind, plural, props, actions string) string {
		return "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: " + plural + ".flows.example.com }\nspec:\n" +
			"  group: flows.example.com\n  names: { kind: " + kind + ", plural: " + plural + ", singular: " + strings.ToLower(kind) + " }\n" +
			"  owner: { plugin: machines }\n" +
			"  versions:\n    - name: v1\n      served: true\n      storage: true\n" +
			"      schema:\n        spec: { type: object, properties: " + props + " }\n        status: { type: object }\n" + actions
	}
	return map[string]string{
		"up1x.yaml":                       "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/machines]\n" + policies,
		"pkgs/machines/up1x-package.yaml": "package: { name: machines, version: 1.0.0 }\nplugin: { type: exec, entry: bin/plugin, protocol: \"1\", roles: { kinds: [Step, Flow], actions: true }, permissions: [\"runs:create:flows.example.com/Step\", privileged] }\ndefinitions: [\"defs/*.yaml\"]\n",
		"pkgs/machines/bin/plugin":        "#!/bin/sh\n",
		"pkgs/machines/defs/step.yaml": def("Step", "steps", "{ test: { type: object }, peer: { type: string, x-up1x-ref: { kind: flows.example.com/Step } } }", `  actions:
    - name: do
      traits: { effect: write, reversibility: reversible, idempotent: true, privilege: user, runsPrograms: false }
    - name: once
      traits: { effect: write, reversibility: reversible, idempotent: false, privilege: user, runsPrograms: false }
    - name: wipe
      traits: { effect: write, reversibility: irreversible, idempotent: true, privilege: user, runsPrograms: false }
    - name: raise
      traits: { effect: write, reversibility: reversible, idempotent: true, privilege: root, runsPrograms: false }
    - name: look
      traits: { effect: read, reversibility: reversible, idempotent: true, privilege: user, runsPrograms: false }
`),
		"pkgs/machines/defs/flow.yaml": def("Flow", "flows", "{ test: { type: object }, timeout: { type: string } }", `  actions:
    - name: run
      orchestrates: true
      timeoutFrom: { path: spec.timeout, max: 1h }
`),
	}
}

// crewDefinition is a Composition of a Step, own, and a Flow, flow, whose action
// go calls the action first of own and then runs flow.
func crewDefinition(first string) string {
	return "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: crews.flows.example.com }\nspec:\n" +
		"  group: flows.example.com\n  names: { kind: Crew, plural: crews }\n  owner: { compose: true }\n" +
		"  versions: [{ name: v1, served: true, storage: true, schema: { spec: { type: object, properties: { flow: { type: object }, own: { type: object } } } } }]\n" +
		"  compose:\n    - { id: own, template: { apiVersion: flows.example.com/v1, kind: Step, spec: { test: \"${self.spec.own}\" } } }\n" +
		"    - { id: flow, template: { apiVersion: flows.example.com/v1, kind: Flow, spec: { test: \"${self.spec.flow}\" } } }\n" +
		"  actions:\n    - { name: go, steps: [{ name: first, target: compose/own, action: " + first + " }, { name: second, target: compose/flow, action: run }] }\n"
}

// newFlowEnv runs flowFiles on the test plugin, which names the calls of a
// Flow from its spec. The Executor is not started.
func newFlowEnv(t *testing.T, policies string) (*execEnv, *apply.Applier) {
	t.Helper()
	return newFlowEnvOf(t, flowFiles(policies))
}

// newServeFlowEnv is newFlowEnv with the security profile serve.
func newServeFlowEnv(t *testing.T, policies string) (*execEnv, *apply.Applier) {
	t.Helper()
	files := flowFiles(policies)
	files["up1x.yaml"] = strings.Replace(files["up1x.yaml"], "name: shop }", "name: shop, profile: serve }", 1)
	return newFlowEnvOf(t, files)
}

func newFlowEnvOf(t *testing.T, files map[string]string) (*execEnv, *apply.Applier) {
	t.Helper()
	return newFlowEnvTicking(t, files, 0)
}

// newFlowEnvTicking is newFlowEnvOf whose Executor has the Tick tick.
func newFlowEnvTicking(t *testing.T, files map[string]string, tick time.Duration) (*execEnv, *apply.Applier) {
	t.Helper()
	e := newExecEnvWith(t, execSetup{
		tick:  tick,
		files: files, kinds: []string{"Step", "Flow"}, actions: []string{"do", "once", "wipe", "raise", "look", "brief", "run"},
		permissions: []string{"runs:create:flows.example.com/Step", "runs:create:flows.example.com/Flow", "runs:create:flows.example.com/Crew"}, config: map[string]any{"calls": []any{"Flow"}},
	})
	a := &apply.Applier{Store: e.store, Catalog: e.ws.Catalog, Project: render.Project{Name: "shop"}, Policies: e.set, Validate: e.invoker.Validate}
	return e, a
}

// step stores a Step named name that does what test says.
func (e *execEnv) step(name, test string) store.Record {
	e.t.Helper()
	return e.objectOf("flows.example.com/Step", name, `{"test": `+test+`}`)
}

// flow applies, as by, the Flow f with spec and returns its record.
func (e *execEnv) flow(a *apply.Applier, by principal.Principal, spec string) (store.Record, error) {
	e.t.Helper()
	ctx := e.t.Context()
	obj := kerneltest.Object(e.t, e.ws.Catalog, "flows.example.com/Flow", "f", spec)
	obj.Metadata.UID = ""
	if _, err := a.Apply(ctx, apply.Request{Objects: []object.Object{obj}, FieldManager: "cli", Principal: by, SaveOnly: true}); err != nil {
		return store.Record{}, err
	}
	var rec store.Record
	err := e.store.Tx(ctx, func(tx *store.Tx) error {
		var err error
		rec, err = tx.Get(ctx, obj.Key())
		return err
	})
	return rec, err
}

// mustFlow is flow of the Flow f by user:budi that fails the test on an
// error.
func (e *execEnv) mustFlow(a *apply.Applier, spec string) store.Record {
	e.t.Helper()
	rec, err := e.flow(a, principal.User("budi"), spec)
	if err != nil {
		e.t.Fatal(err)
	}
	return rec
}

// steps returns the spec of a Flow that runs steps, each "<id>:<step>:<action>"
// or with ":<retries>" after, with test merged into spec.test.
func steps(test string, list ...string) string {
	var out []string
	for _, s := range list {
		parts := strings.Split(s, ":")
		item := `{"id": "` + parts[0] + `", "target": {"apiVersion": "flows.example.com/v1", "kind": "Step", "name": "` + parts[1] + `"}, "action": "` + parts[2] + `"`
		if len(parts) > 3 {
			item += `, "retries": ` + parts[3]
		}
		out = append(out, item+"}")
	}
	if test != "" {
		test = ", " + test
	}
	return `{"test": {"do": "orchestrate", "steps": [` + strings.Join(out, ", ") + `]` + test + `}}`
}

// waiting waits until the Run named name of an orchestrator waits for its
// children, and returns it.
func (e *execEnv) waiting(name string) run.Created {
	e.t.Helper()
	return e.await(name, "waiting for its children", func(s run.State) bool {
		return s.Phase == kinds.PhaseRunning && s.Condition == run.WaitingForChildren
	})
}

// children returns the child Runs of the Run named parent, oldest first.
func (e *execEnv) children(parent string) []run.Created {
	e.t.Helper()
	var out []run.Created
	err := e.store.Tx(e.t.Context(), func(tx *store.Tx) error {
		page, err := tx.List(e.t.Context(), store.ListOptions{APIVersion: kinds.APIVersion, Kind: kinds.Run})
		if err != nil {
			return err
		}
		for _, r := range page.Items {
			c, err := run.Decode(r)
			if err != nil {
				return err
			}
			if c.Spec.ParentRun == parent {
				out = append(out, c)
			}
		}
		return nil
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return out
}

func lines(t *testing.T, file string) int {
	t.Helper()
	data, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(data), "\n")
}

func TestAnOrchestratorGoesOnFromItsCheckpointAfterTheKernelRestarts(t *testing.T) {
	e, a := newFlowEnv(t, "")
	e.start()
	file := filepath.Join(t.TempDir(), "go")
	first := e.step("a", `{"do": "succeed"}`)
	second := e.step("b", `{"do": "wait", "file": "`+file+`"}`)
	f := e.mustFlow(a, steps("", "one:a:do", "two:b:do"))
	parent := e.submit(f, "run", runOptions{})
	c := e.waiting(parent)
	for c.Status.Waiting == nil || len(e.runsOn(second)) == 0 {
		time.Sleep(5 * time.Millisecond)
		c = e.waiting(parent)
	}
	// The kernel dies with the plugin, which ran the second step.
	inst, err := e.plugins.Get(t.Context(), "machines")
	if err != nil {
		t.Fatal(err)
	}
	inst.Kill("the kernel dies")
	<-inst.Gone()
	e.stop()
	e.restart()
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	c = e.await(parent, "Succeeded", func(s run.State) bool {
		// The second step runs again once its backoff is over.
		e.clock.add(time.Second)
		return s.Phase == kinds.PhaseSucceeded
	})
	want := map[string]any{"done": []any{"one"}, "tries": map[string]any{}}
	if got := c.Status.Outputs["checkpoint"]; !jsonEqual(got, want) {
		t.Errorf("the last invoke got checkpoint %v, want %v", got, want)
	}
	if c.Status.Attempt != 1 {
		t.Errorf("attempt = %d, want 1: going on after a wait is no new attempt", c.Status.Attempt)
	}
	ones := e.runsOn(first)
	if len(ones) != 1 || ones[0].Status.Attempt != 1 || ones[0].Status.Phase != kinds.PhaseSucceeded {
		t.Fatalf("runs of step one = %+v, want one Run that succeeded at its first attempt", ones)
	}
	s := ones[0].Spec
	if s.ParentRun != parent || s.Depth != 1 || s.Surface != string(principal.Orchestrator) || s.Principal != "user:budi" || s.IdempotencyKey != parent+"/one" {
		t.Errorf("child spec = %+v, want a child of %s at depth 1 on the surface orchestrator for user:budi with the key %s/one", s, parent, parent)
	}
	if twos := e.runsOn(second); len(twos) != 1 || twos[0].Status.Phase != kinds.PhaseSucceeded {
		t.Errorf("runs of step two = %+v, want one Run that succeeded", twos)
	}
	for _, c := range append(ones, e.get(parent)) {
		if got := c.Record.Object.Metadata.Labels[run.LabelChildOf]; got != c.Spec.ParentRun {
			t.Errorf("Run %s is labelled a child of %q, want %q", c.Record.Object.Metadata.Name, got, c.Spec.ParentRun)
		}
	}
}

func TestAnOrchestratorGoesOnWithoutATick(t *testing.T) {
	t.Parallel()
	e, a := newFlowEnvTicking(t, flowFiles(""), time.Hour)
	e.start()
	for _, name := range []string{"a", "b", "c"} {
		e.step(name, `{"do": "succeed"}`)
	}
	f := e.mustFlow(a, steps("", "one:a:do", "two:b:do", "three:c:do"))
	parent := e.submit(f, "run", runOptions{})
	e.awaitPhase(parent, kinds.PhaseSucceeded)
	if n := len(e.children(parent)); n != 3 {
		t.Errorf("%d steps ran, want 3", n)
	}
}

func TestAChildRunThatIsNoneOfTheCallsOfTheOrchestratorIsDenied(t *testing.T) {
	e, a := newFlowEnv(t, "")
	e.start()
	e.step("a", `{"do": "succeed"}`)
	b := e.step("b", `{"do": "succeed"}`)
	listed := `"calls": [{"apiVersion": "flows.example.com/v1", "kind": "Step", "name": "a", "action": "do"}]`
	f := e.mustFlow(a, steps(listed, "one:a:do", "two:b:do"))
	c := e.awaitPhase(e.submit(f, "run", runOptions{}), kinds.PhaseFailed)
	if c.Status.Error.Code != -32010 || c.Status.Error.Reason != run.ReasonCallNotListed {
		t.Errorf("error = %+v, want -32010 %s", c.Status.Error, run.ReasonCallNotListed)
	}
	if n := len(e.runsOn(b)); n != 0 {
		t.Errorf("step b has %d Runs, want none", n)
	}
}

func TestAnOrchestratorIsJudgedOnlyForDenyAndItsChildrenForEverything(t *testing.T) {
	policies := "---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: approve-all }\nspec:\n" +
		"  match: { kinds: [flows.example.com/Flow, flows.example.com/Step], actions: [run, do] }\n" +
		"  decision: require\n  require: { input: { type: approval, from: [group:owner] } }\n"
	e, a := newFlowEnv(t, policies)
	e.start()
	e.step("a", `{"do": "succeed"}`)
	f := e.mustFlow(a, steps("", "one:a:do"))
	parent := e.submit(f, "run", runOptions{})
	e.waiting(parent)
	kids := e.children(parent)
	if len(kids) != 1 {
		t.Fatalf("children = %d, want 1", len(kids))
	}
	child := e.await(kids[0].Record.Object.Metadata.Name, "awaiting its approval", func(s run.State) bool {
		return s.Phase == kinds.PhaseAwaitingInput && s.Awaiting == run.AwaitingObligations
	})
	if p := e.get(parent); len(p.Status.Obligations) != 0 {
		t.Errorf("the parent waits for %+v; it is judged only for a deny", p.Status.Obligations)
	}
	e.approve(child.Record.Object.Metadata.Name)
	e.awaitPhase(parent, kinds.PhaseSucceeded)
}

// eventuallyMade waits until the Run named name made a child.
func (e *execEnv) eventuallyMade(name string) {
	e.t.Helper()
	for deadline := time.Now().Add(time.Minute); len(e.children(name)) == 0 && e.get(name).Status.Phase == kinds.PhaseRunning; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			e.t.Fatalf("run %s made no child", name)
		}
	}
}

// flowPolicy is a Policy named name for a kind of flowFiles and agent:budi.
func flowPolicy(name, kind, match, decision string) string {
	return "---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: " + name + " }\nspec: { match: { kinds: [flows.example.com/" + kind +
		"], principals: [\"agent:budi\"], " + match + " }, decision: " + decision + " }\n"
}

func TestInTheServeProfileAnAgentRunsAnOrchestratorAndEachStepNeedsItsOwnAllow(t *testing.T) {
	allowDo := flowPolicy("do", "Step", "actions: [do]", "allow")
	for name, tt := range map[string]struct {
		policies string
		// action is that of the second step, and byAgent reports that an agent
		// applied the Flow and a person runs it.
		action  string
		byAgent bool
		denied  bool
	}{
		"irreversible, allowed":                   {allowDo + flowPolicy("wipe", "Step", "actions: [wipe]", "allow"), "wipe", false, false},
		"irreversible":                            {allowDo, "wipe", false, true},
		"irreversible, with an allow of the Flow": {allowDo + flowPolicy("flow", "Flow", "actions: [run]", "allow"), "wipe", false, true},
		"root":                              {allowDo, "raise", false, true},
		"irreversible, applied by an agent": {allowDo, "wipe", true, true},
	} {
		t.Run(name, func(t *testing.T) {
			e, a := newServeFlowEnv(t, tt.policies)
			e.start()
			file := filepath.Join(t.TempDir(), "effects")
			first := e.step("a", `{"do": "succeed"}`)
			second := e.step("b", `{"do": "flaky", "file": "`+file+`", "succeedAt": 1}`)
			by := principal.User("budi")
			if tt.byAgent {
				by = by.AsAgent()
			}
			f, err := e.flow(a, by, steps("", "one:a:do", "two:b:"+tt.action))
			if err != nil {
				t.Fatal(err)
			}
			want, stepWant, effects := kinds.PhaseSucceeded, kinds.PhaseSucceeded, 1
			if tt.denied {
				want, stepWant, effects = kinds.PhaseFailed, kinds.PhaseDenied, 0
			}
			parent := e.awaitPhase(e.submit(f, "run", runOptions{agent: !tt.byAgent}), want)
			if len(parent.Status.Obligations) != 0 {
				t.Errorf("the Run of the Flow waits for %+v, want nothing", parent.Status.Obligations)
			}
			if runs := e.runsOn(first); len(runs) != 1 || runs[0].Status.Phase != kinds.PhaseSucceeded {
				t.Errorf("runs of the first step = %+v, want one that succeeded", runs)
			}
			runs := e.runsOn(second)
			if len(runs) != 1 || runs[0].Status.Phase != stepWant || runs[0].Spec.Principal != "agent:budi" {
				t.Fatalf("runs of the second step = %+v, want one of agent:budi that is %s", runs, stepWant)
			}
			if e.ran(runs[0].Record.Object.Metadata.Name) == tt.denied || lines(t, file) != effects {
				t.Errorf("the second step took effect %d times, want %d", lines(t, file), effects)
			}
		})
	}
}

func TestInTheServeProfileAnAgentRunsACompositionWhoseOrchestratorIsJudgedStepByStep(t *testing.T) {
	allowDo := flowPolicy("do", "Step", "actions: [do]", "allow")
	allowWipe := flowPolicy("wipe", "Step", "actions: [wipe]", "allow")
	for name, tt := range map[string]struct {
		policies string
		// direct is the action of the child that the Composition calls itself,
		// before the Flow, whose second step is irreversible.
		direct string
		// parent and step are how the Run on the Composition and the second step
		// end; an empty step never runs.
		parent, step kinds.Phase
	}{
		"a step that is allowed":     {allowDo + allowWipe, "do", kinds.PhaseSucceeded, kinds.PhaseSucceeded},
		"a step that is not":         {allowDo, "do", kinds.PhaseFailed, kinds.PhaseDenied},
		"a child of its own that is": {allowDo, "wipe", kinds.PhaseDenied, ""},
	} {
		t.Run(name, func(t *testing.T) {
			files := flowFiles(tt.policies)
			files["up1x.yaml"] = strings.Replace(files["up1x.yaml"], "name: shop }", "name: shop, profile: serve }", 1)
			files["pkgs/machines/defs/crew.yaml"] = crewDefinition(tt.direct)
			e, _ := newFlowEnvOf(t, files)
			e.start()
			file, own := filepath.Join(t.TempDir(), "effects"), filepath.Join(t.TempDir(), "own")
			e.step("a", `{"do": "succeed"}`)
			second := e.step("b", `{"do": "flaky", "file": "`+file+`", "succeedAt": 1}`)
			flow := strings.TrimSuffix(strings.TrimPrefix(steps("", "one:a:do", "two:b:wipe"), `{"test": `), "}")
			crew := e.objectOf("flows.example.com/Crew", "c", `{"own": {"do": "flaky", "file": "`+own+`", "succeedAt": 1}, "flow": `+flow+`}`)
			name := e.submit(crew, "go", runOptions{agent: true})
			if tt.parent != kinds.PhaseDenied {
				// The irreversible step still takes the approval of an owner.
				e.awaitPhase(name, kinds.PhaseAwaitingInput)
				for i := range e.get(name).Status.Obligations {
					e.approveInput(name, i)
				}
			}
			e.awaitPhase(name, tt.parent)
			effects := 0
			if tt.parent != kinds.PhaseDenied {
				effects = 1
			}
			if n := lines(t, own); n != effects {
				t.Errorf("the child of the Composition took effect %d times, want %d", n, effects)
			}
			runs := e.runsOn(second)
			if tt.step == "" {
				if len(runs) != 0 {
					t.Errorf("runs of the second step = %+v, want none", runs)
				}
				return
			}
			if len(runs) != 1 || runs[0].Status.Phase != tt.step || runs[0].Spec.Principal != "agent:budi" {
				t.Fatalf("runs of the second step = %+v, want one of agent:budi that is %s", runs, tt.step)
			}
			if want := tt.step == kinds.PhaseSucceeded; e.ran(runs[0].Record.Object.Metadata.Name) != want || (lines(t, file) == 1) != want {
				t.Errorf("the second step took effect %d times, want it to: %t", lines(t, file), want)
			}
		})
	}
}

func TestAPolicyDeniesAnAgentTheRunOfAnOrchestrator(t *testing.T) {
	for _, deny := range []string{
		flowPolicy("no", "Flow", "actions: [run]", "deny"),
		// What a Policy matches are the traits that come from the steps.
		flowPolicy("no", "Flow", "traits: { reversibility: [irreversible] }", "deny"),
	} {
		e, a := newServeFlowEnv(t, flowPolicy("wipe", "Step", "actions: [wipe]", "allow")+deny)
		e.start()
		e.step("a", `{"do": "succeed"}`)
		f := e.mustFlow(a, steps("", "one:a:wipe"))
		c := e.awaitPhase(e.submit(f, "run", runOptions{agent: true}), kinds.PhaseDenied)
		if n := len(e.children(c.Record.Object.Metadata.Name)); n != 0 || !strings.Contains(c.Status.Error.Message, "denied by Policy no") {
			t.Errorf("the Run is %+v with %d children, want it denied by the Policy no without any", c.Status.Error, n)
		}
	}
}

func TestTheChildOfAnOrchestratorThatAnAgentAppliedIsAnAgents(t *testing.T) {
	e, a := newFlowEnv(t, "")
	e.start()
	e.step("a", `{"do": "succeed"}`)
	f, err := e.flow(a, principal.Agent("budi"), steps("", "one:a:do"))
	if err != nil {
		t.Fatal(err)
	}
	parent := e.submit(f, "run", runOptions{})
	e.awaitPhase(parent, kinds.PhaseSucceeded)
	if p := e.get(parent); p.Spec.Principal != "user:budi" {
		t.Errorf("the parent is for %s, want user:budi", p.Spec.Principal)
	}
	kids := e.children(parent)
	if len(kids) != 1 || kids[0].Spec.Principal != "agent:budi" {
		t.Errorf("children = %+v, want one for agent:budi", kids)
	}
}

func TestAStepThatRunsAProgramIsAskedAboutWhenAnAgentWroteTheSteps(t *testing.T) {
	for by, asks := range map[principal.Principal]bool{principal.User("budi"): false, principal.Agent("budi"): true} {
		e, a := newFlowEnv(t, "traits: [{ kind: Step, action: do, set: { runsPrograms: true } }]\n")
		e.start()
		e.step("a", `{"do": "succeed"}`)
		f, err := e.flow(a, by, steps("", "one:a:do"))
		if err != nil {
			t.Fatal(err)
		}
		// A person runs it.
		parent := e.submit(f, "run", runOptions{})
		if asks {
			e.await(parent, "waiting for its step", func(run.State) bool { return len(e.children(parent)) == 1 })
			step := e.children(parent)[0].Record.Object.Metadata.Name
			e.awaitPhase(step, kinds.PhaseAwaitingInput)
			if in := e.input(step + "-0"); in.Spec.Prompt != policy.PromptProgram {
				t.Errorf("the step asks with %q, want %s", in.Spec.Prompt, policy.PromptProgram)
			}
			e.approve(step)
		}
		e.awaitPhase(parent, kinds.PhaseSucceeded)
		if kids := e.children(parent); len(kids) != 1 || len(kids[0].Status.Obligations) > 0 != asks {
			t.Errorf("the steps that %s wrote = %+v, want one that is asked about: %t", by, kids, asks)
		}
	}
}

func TestAnOrchestratorGoesStaleWhenTheSpecOfATargetChangesBeforeItRuns(t *testing.T) {
	e, a := newFlowEnv(t, "")
	target := e.step("a", `{"do": "succeed"}`)
	f := e.mustFlow(a, steps("", "one:a:do"))
	parent := e.submit(f, "run", runOptions{})
	ctx := t.Context()
	err := e.store.Tx(ctx, func(tx *store.Tx) error {
		rec, err := tx.Get(ctx, target.Object.Key())
		if err != nil {
			return err
		}
		rec.Object.Spec = map[string]any{"test": map[string]any{"do": "fail"}}
		return e.write(ctx, tx, &rec, &store.Author{Principal: "user:budi", FieldManager: render.FieldManagerRootFiles})
	})
	if err != nil {
		t.Fatal(err)
	}
	e.start()
	e.awaitPhase(parent, kinds.PhaseStale)
	if n := len(e.runsOn(target)); n != 0 {
		t.Errorf("step a has %d Runs, want none", n)
	}
}

func TestAnOrchestratorPastTheBoundOfItsWholeRunFailsAndCancelsItsChild(t *testing.T) {
	e, a := newFlowEnv(t, "")
	e.start()
	b := e.step("b", `{"do": "hang"}`)
	// An invoke ends by the real clock, which must not reach the bound: only that of the
	// test does.
	f := e.mustFlow(a, strings.Replace(steps("", "one:b:do"), `{"test"`, `{"timeout": "1h", "test"`, 1))
	parent := e.submit(f, "run", runOptions{})
	e.waiting(parent)
	e.clock.add(2 * time.Hour)
	c := e.awaitPhase(parent, kinds.PhaseFailed)
	if c.Status.Error.Reason != run.ReasonTimeout {
		t.Errorf("error = %+v, want %s", c.Status.Error, run.ReasonTimeout)
	}
	kids := e.runsOn(b)
	if len(kids) != 1 {
		t.Fatalf("step b has %d Runs, want 1", len(kids))
	}
	e.awaitPhase(kids[0].Record.Object.Metadata.Name, kinds.PhaseCancelled)
}

func TestAStepThatRetriesAnActionThatIsNotIdempotentIsNotApplied(t *testing.T) {
	e, a := newFlowEnv(t, "")
	e.step("a", `{"do": "succeed"}`)
	obj := kerneltest.Object(t, e.ws.Catalog, "flows.example.com/Flow", "f", steps("", "one:a:once:2"))
	obj.Metadata.UID = ""
	_, err := a.Apply(t.Context(), apply.Request{Objects: []object.Object{obj}, FieldManager: "cli", Principal: principal.User("budi"), SaveOnly: true, DryRun: true})
	if ae, ok := errors.AsType[*apply.Error](err); !ok || !strings.Contains(ae.Message, "not idempotent") {
		t.Errorf("dry run = %v, want it refused as the apply is", err)
	}
	_, err = e.flow(a, principal.User("budi"), steps("", "one:a:once:2"))
	ae, ok := errors.AsType[*apply.Error](err)
	if !ok || ae.Reason != apply.ReasonInvalidSpec || !strings.Contains(ae.Message, "not idempotent") {
		t.Fatalf("apply = %v, want InvalidSpec for a retry of an action that is not idempotent", err)
	}
	if e.stored("Flow", "f") {
		t.Error("the Flow was stored")
	}
}

func TestAnOrchestratorThatRetriesAnActionThatIsNotIdempotentIsDenied(t *testing.T) {
	e, a := newFlowEnv(t, "")
	e.start()
	file := filepath.Join(t.TempDir(), "effects")
	once := e.step("c", `{"do": "flaky", "file": "`+file+`", "succeedAt": 2}`)
	f := e.mustFlow(a, steps(`"cheat": true`, "one:c:once"))
	c := e.awaitPhase(e.submit(f, "run", runOptions{}), kinds.PhaseFailed)
	if c.Status.Error.Code != -32010 || c.Status.Error.Reason != run.ReasonRetryNotIdempotent {
		t.Errorf("error = %+v, want -32010 %s", c.Status.Error, run.ReasonRetryNotIdempotent)
	}
	if n := len(e.runsOn(once)); n != 1 {
		t.Errorf("step c has %d Runs, want 1", n)
	}
	if n := lines(t, file); n != 1 {
		t.Errorf("the action took effect %d times, want once", n)
	}
}

// respec sets the spec of the Step name.
func (e *execEnv) respec(name string, spec map[string]any) {
	e.t.Helper()
	ctx := e.t.Context()
	if err := e.store.Tx(ctx, func(tx *store.Tx) error {
		obj := kerneltest.Object(e.t, e.ws.Catalog, "flows.example.com/Step", name, "")
		rec, err := tx.Get(ctx, obj.Key())
		if err != nil {
			return err
		}
		rec.Object.Spec = spec
		return e.write(ctx, tx, &rec, &store.Author{Principal: "user:budi", FieldManager: render.FieldManagerRootFiles})
	}); err != nil {
		e.t.Fatal(err)
	}
}

func TestAStepThatWentStaleIsRunAgainUnlessItMayHaveTakenEffect(t *testing.T) {
	// The action of the step dies in its first attempt. What its target refers
	// to, which the Flow does not name, changes before the second.
	const crash = `{"do": "crash", "untilAttempt": 2}`
	tests := map[string]struct {
		action, test string
		// invoked reports that the first attempt was.
		invoked, denied bool
	}{
		"not idempotent, invoked":     {action: "once", test: crash, invoked: true, denied: true},
		"not idempotent, not invoked": {action: "once", test: `{"do": "succeed"}`},
		"idempotent, invoked":         {action: "do", test: crash, invoked: true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			e, a := newFlowEnv(t, "")
			e.step("peer", `{}`)
			target := e.objectOf("flows.example.com/Step", "a", `{"peer": "step/peer", "test": `+tt.test+`}`)
			lease := store.ObjectKey(target.Object.Metadata.UID)
			inTx := func(fn func(tx *store.Tx) error) {
				if err := e.store.Tx(t.Context(), fn); err != nil {
					t.Fatal(err)
				}
			}
			// The step starts only once its orchestrator waits: the plugin, which crashes
			// in it, serves both.
			inTx(func(tx *store.Tx) error {
				_, err := tx.Acquire(t.Context(), lease, "someone", 0)
				return err
			})
			release := func() {
				inTx(func(tx *store.Tx) error { return tx.Release(t.Context(), lease, "someone") })
			}
			e.start()
			parent := e.submit(e.mustFlow(a, steps(`"cheat": true`, "one:a:"+tt.action)), "run", runOptions{})
			child := e.waiting(parent).Status.Waiting.Runs[0]
			e.awaitLock(child)
			if tt.invoked {
				release()
			}
			switch {
			case !tt.invoked:
			case tt.denied:
				e.await(child, "a question about its outcome", func(s run.State) bool { return s.Awaiting == run.AwaitingUnknown })
			default:
				e.await(child, "its second attempt", func(s run.State) bool {
					return s.Phase == kinds.PhaseRunning && e.get(child).Status.Attempt == 2
				})
			}
			e.respec("peer", map[string]any{"test": map[string]any{"do": "fail"}})
			switch {
			case !tt.invoked:
				release()
			case tt.denied:
				question := e.get(child).Status.Obligations[0].Input
				inTx(func(tx *store.Tx) error {
					_, err := run.Answer(t.Context(), tx, run.AnswerRequest{
						Input: question, By: principal.User("budi"), Surface: principal.CLI, Value: kinds.AnswerRetry, Owner: "budi", Now: e.clock.Now(),
					})
					return err
				})
				e.executor.Submit(child)
			}
			c := e.await(parent, "its end", func(s run.State) bool {
				// Each attempt after the first waits for its backoff.
				e.clock.add(time.Second)
				return s.Phase.Final()
			})
			wantPhase(t, e.get(child), kinds.PhaseStale, run.ReasonDigestChanged)
			runs := len(e.runsOn(target))
			if tt.denied {
				wantPhase(t, c, kinds.PhaseFailed, run.ReasonRetryNotIdempotent)
				if runs != 1 {
					t.Errorf("%d Runs of the step, want only the stale one", runs)
				}
				return
			}
			wantPhase(t, c, kinds.PhaseSucceeded, "")
			if runs != 2 {
				t.Errorf("%d Runs of the step, want one more after the stale one", runs)
			}
		})
	}
}

func TestAnIdempotentStepThatFailsTwiceAndThenSucceedsHasThreeRuns(t *testing.T) {
	e, a := newFlowEnv(t, "")
	e.start()
	file := filepath.Join(t.TempDir(), "tries")
	d := e.step("d", `{"do": "flaky", "file": "`+file+`", "succeedAt": 3}`)
	f := e.mustFlow(a, steps("", "one:d:do:2"))
	parent := e.submit(f, "run", runOptions{})
	e.awaitPhase(parent, kinds.PhaseSucceeded)
	runs := e.runsOn(d)
	if len(runs) != 3 {
		t.Fatalf("step d has %d Runs, want 3", len(runs))
	}
	var phases []string
	keys := map[string]bool{}
	for _, r := range runs {
		phases = append(phases, string(r.Status.Phase))
		keys[r.Spec.IdempotencyKey] = true
	}
	for _, k := range []string{parent + "/one", parent + "/one/1", parent + "/one/2"} {
		if !keys[k] {
			t.Errorf("keys = %v, want %s among them", keys, k)
		}
	}
	if strings.Count(strings.Join(phases, " "), "Failed") != 2 || !strings.Contains(strings.Join(phases, " "), "Succeeded") {
		t.Errorf("phases = %v, want two Failed and one Succeeded", phases)
	}
}

func TestADryRunOfAnOrchestratorShowsItsCallsWithTheirTraits(t *testing.T) {
	e, a := newFlowEnv(t, "")
	e.start()
	e.step("a", `{"do": "succeed"}`)
	e.step("c", `{"do": "succeed"}`)
	f := e.mustFlow(a, steps("", "one:a:do", "two:c:once", "three:c:wipe"))
	c := e.awaitPhase(e.submit(f, "run", runOptions{dryRun: true}), kinds.PhaseSucceeded)
	changes, _ := c.Status.Plan["changes"].([]any)
	if len(changes) != 3 {
		t.Fatalf("plan = %v, want three calls", c.Status.Plan)
	}
	if w, _ := c.Status.Plan["warnings"].([]any); len(w) != 1 || w[0] != "wipe of step/c cannot be undone" {
		t.Errorf("warnings = %v, want one, for the step that is irreversible", c.Status.Plan["warnings"])
	}
	second, _ := changes[1].(map[string]any)
	traits, _ := second["traits"].(map[string]any)
	if second["target"] != "step/c" || second["op"] != "call" || traits["idempotent"] != false {
		t.Errorf("second call = %v, want a call of step/c that is not idempotent", second)
	}
	if len(e.children(c.Record.Object.Metadata.Name)) != 0 {
		t.Error("a dry run made child Runs")
	}
	if got := c.Status.Traits.Idempotent; got == nil || *got {
		t.Errorf("the traits of the orchestrator are %+v, want the heaviest of its calls", c.Status.Traits)
	}
}

func TestAPluginMakesNoDryRunOfAComposition(t *testing.T) {
	t.Parallel()
	files := flowFiles("")
	files["pkgs/machines/defs/crew.yaml"] = crewDefinition("do")
	e, _ := newFlowEnvOf(t, files)
	e.start()
	crew := e.objectOf("flows.example.com/Crew", "c", `{"own": {"do": "succeed"}, "flow": {}}`)
	parent := e.submit(e.step("a", `{"do": "create", "create": {"target": {"apiVersion": "flows.example.com/v1", "kind": "Crew", "name": "c"}, "action": "go", "dryRun": true}}`), "do", runOptions{})
	c := e.awaitPhase(parent, kinds.PhaseSucceeded)
	if c.Status.Outputs["reason"] != run.ReasonNotSupported || len(e.children(parent)) != 0 || len(e.runsOn(crew)) != 0 {
		t.Errorf("run/create = %v with %d children and %d Runs, want %s and none", c.Status.Outputs, len(e.children(parent)), len(e.runsOn(crew)), run.ReasonNotSupported)
	}
}

// warnings returns the lines of the log of the Run named name that the kernel
// wrote.
func (e *execEnv) warnings(name string) []string {
	e.t.Helper()
	entries, _, err := e.store.ReadLog(e.t.Context(), e.get(name).Record.Object.Metadata.UID, 0, 100, 0)
	if err != nil {
		e.t.Fatal(err)
	}
	var out []string
	for line := range strings.SplitSeq(text(entries)+e.followedText(name), "\n") {
		if strings.HasPrefix(line, "up1x: ") {
			out = append(out, line)
		}
	}
	return out
}

func TestTheLogOfAnOrchestratorWarnsBeforeAStepThatCannotBeUndone(t *testing.T) {
	allow := strings.ReplaceAll(flowPolicy("wipe", "Step", "actions: [wipe]", "allow"), "agent:budi", "user:budi")
	for _, logs := range []string{"stored", "ephemeral"} {
		t.Run(logs, func(t *testing.T) {
			files := flowFiles(allow)
			files["pkgs/machines/defs/flow.yaml"] += "      logs: " + logs + "\n"
			e, a := newFlowEnvOf(t, files)
			e.start()
			dir := t.TempDir()
			file, sent := filepath.Join(dir, "go"), filepath.Join(dir, "sent")
			e.step("a", `{"do": "succeed"}`)
			e.step("b", `{"do": "wait", "file": "`+file+`"}`)
			e.step("c", `{"do": "flaky", "file": "`+sent+`", "succeedAt": 2}`)
			name := e.submit(e.mustFlow(a, steps("", "one:a:do", "two:b:wipe", "three:c:once")), "run", runOptions{})
			// The tool of the second step runs, with nobody asked.
			e.waitFor(file + ".started")
			want := []string{"up1x: step two runs wipe of Step b, which cannot be undone"}
			if got := e.warnings(name); !slices.Equal(got, want) {
				t.Errorf("warnings while the step runs = %q, want %q", got, want)
			}
			e.touch(file)
			// The invokes that follow replay the step.
			e.awaitPhase(name, kinds.PhaseFailed)
			if got := e.warnings(name); !slices.Equal(got, want) {
				t.Errorf("warnings = %q, want %q", got, want)
			}
			c, err := e.retry(name, false)
			if err != nil {
				t.Fatal(err)
			}
			c = e.awaitPhase(c.Record.Object.Metadata.Name, kinds.PhaseSucceeded)
			if got := e.warnings(c.Record.Object.Metadata.Name); len(got) != 0 {
				t.Errorf("warnings of the redrive, which reuses the step = %q, want none", got)
			}
		})
	}
}

func TestAChildOfAnOrchestratorThatOnlyReadsIsReplayedByItsKey(t *testing.T) {
	e, a := newFlowEnv(t, "")
	e.start()
	look := e.step("a", `{"do": "succeed"}`)
	e.step("b", `{"do": "succeed"}`)
	f := e.mustFlow(a, steps("", "one:a:look", "two:b:do"))
	e.awaitPhase(e.submit(f, "run", runOptions{}), kinds.PhaseSucceeded)
	if n := len(e.runsOn(look)); n != 1 {
		t.Errorf("step a has %d Runs, want 1: invoked again, the orchestrator gets the same child", n)
	}
}

func TestAWaitingThatIsNotForChildrenOfTheRunFailsIt(t *testing.T) {
	e, a := newFlowEnv(t, "")
	e.start()
	other := e.step("o", `{"do": "succeed"}`)
	stranger := e.submit(other, "do", runOptions{})
	for _, tc := range []struct {
		name, waiting, reason string
	}{
		{"nothing", `{}`, run.ReasonNothingToWaitFor},
		{"a time that is none", `{"wakeAt": "tomorrow"}`, run.ReasonInvalidWaiting},
		{"runs that are no list", `{"runs": 5}`, run.ReasonInvalidWaiting},
		{"a Run that does not exist", `{"runs": ["no-such-run"]}`, run.ReasonInvalidWaiting},
		{"a Run of another parent", `{"runs": ["` + stranger + `"]}`, run.ReasonInvalidWaiting},
	} {
		t.Run(tc.name, func(t *testing.T) {
			name := strings.ToLower(strings.ReplaceAll(tc.name, " ", "-"))
			obj := kerneltest.Object(t, e.ws.Catalog, "flows.example.com/Flow", name, `{"test": {"do": "orchestrate", "waiting": `+tc.waiting+`}}`)
			obj.Metadata.UID = ""
			if _, err := a.Apply(t.Context(), apply.Request{Objects: []object.Object{obj}, FieldManager: "cli", Principal: principal.User("budi"), SaveOnly: true}); err != nil {
				t.Fatal(err)
			}
			rec := e.objectRecord(obj.Key())
			c := e.awaitPhase(e.submit(rec, "run", runOptions{}), kinds.PhaseFailed)
			if c.Status.Error.Reason != tc.reason || c.Status.Error.Code != -32602 {
				t.Errorf("error = %+v, want -32602 %s", c.Status.Error, tc.reason)
			}
		})
	}
}

// objectRecord returns the stored record of key.
func (e *execEnv) objectRecord(key object.Key) store.Record {
	e.t.Helper()
	var rec store.Record
	err := e.store.Tx(e.t.Context(), func(tx *store.Tx) error {
		var err error
		rec, err = tx.Get(e.t.Context(), key)
		return err
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return rec
}

func TestAnInvokeOfAnOrchestratorGetsNoMoreTimeThanItsWholeRunHasLeft(t *testing.T) {
	e, a := newFlowEnv(t, "")
	e.start()
	f := e.mustFlow(a, `{"timeout": "1s", "test": {"do": "orchestrate", "steps": []}}`)
	c := e.awaitPhase(e.submit(f, "run", runOptions{}), kinds.PhaseSucceeded)
	if c.Spec.Action != "run" || c.Status.Outputs["deadline"] == nil {
		t.Fatalf("outputs = %v, want the deadline of the invoke", c.Status.Outputs)
	}
	deadline, err := time.Parse(time.RFC3339Nano, c.Status.Outputs["deadline"].(string))
	if err != nil {
		t.Fatal(err)
	}
	started, _ := time.Parse(time.RFC3339Nano, c.Status.StartedAt)
	if d := deadline.Sub(started); d > time.Second {
		t.Errorf("the invoke had %s, more than the 1s of the whole Run", d)
	}
}

func TestAChildOfAnOrchestratorGetsNoMoreTimeThanItsStepAllows(t *testing.T) {
	e, a := newFlowEnv(t, "")
	e.start()
	e.step("b", `{"do": "orchestrate", "steps": []}`)
	f := e.mustFlow(a, `{"test": {"do": "orchestrate", "steps": [{"id": "one", "target": {"apiVersion": "flows.example.com/v1", "kind": "Step", "name": "b"}, "action": "do", "timeoutMs": 1000}]}}`)
	parent := e.submit(f, "run", runOptions{})
	e.awaitPhase(parent, kinds.PhaseSucceeded)
	kids := e.children(parent)
	if len(kids) != 1 || kids[0].Spec.TimeoutMs != 1000 {
		t.Fatalf("children = %+v, want one bound to 1000ms", kids)
	}
	deadline, err := time.Parse(time.RFC3339Nano, kids[0].Status.Outputs["deadline"].(string))
	if err != nil {
		t.Fatal(err)
	}
	started, _ := time.Parse(time.RFC3339Nano, kids[0].Status.StartedAt)
	if d := deadline.Sub(started); d > time.Second {
		t.Errorf("the invoke of the child had %s, more than the 1s of its step", d)
	}
}

func TestAChildBoundLongerThanAWeekIsRefused(t *testing.T) {
	e, a := newFlowEnv(t, "")
	e.start()
	e.step("b", `{"do": "orchestrate", "steps": []}`)
	// So many milliseconds would overflow a time.Duration.
	f := e.mustFlow(a, `{"test": {"do": "orchestrate", "steps": [{"id": "one", "target": {"apiVersion": "flows.example.com/v1", "kind": "Step", "name": "b"}, "action": "do", "timeoutMs": 9007199254740991}]}}`)
	parent := e.submit(f, "run", runOptions{})
	c := e.awaitPhase(parent, kinds.PhaseFailed)
	if c.Status.Error.Code != -32602 || !strings.Contains(c.Status.Error.Message, "timeoutMs") || len(e.children(parent)) != 0 {
		t.Errorf("error = %+v, children %d, want timeoutMs refused and no child", c.Status.Error, len(e.children(parent)))
	}
}

func TestAnOrchestratorPastItsBoundWhileItAwaitsAnInputFails(t *testing.T) {
	e, a := newFlowEnv(t, "")
	e.start()
	// The invoke has that long too, by the real clock, so it is no less than a slow
	// machine needs.
	f := e.mustFlow(a, `{"timeout": "1m", "test": {"do": "ask", "input": {"type": "text", "prompt": "Why?"}}}`)
	parent := e.submit(f, "run", runOptions{})
	e.awaitPhase(parent, kinds.PhaseAwaitingInput)
	c := e.await(parent, "Failed", func(s run.State) bool {
		e.clock.add(time.Minute)
		return s.Phase == kinds.PhaseFailed
	})
	if c.Status.Error.Reason != run.ReasonTimeout {
		t.Errorf("error = %+v, want %s", c.Status.Error, run.ReasonTimeout)
	}
}

func TestAChildOfAnOrchestratorThatEndedIsCancelled(t *testing.T) {
	e, a := newFlowEnv(t, "")
	e.start()
	e.step("b", `{"do": "hang"}`)
	f := e.mustFlow(a, steps("", "one:b:do"))
	parent := e.submit(f, "run", runOptions{})
	c := e.waiting(parent)
	for c.Status.Waiting == nil {
		c = e.waiting(parent)
	}
	child := c.Status.Waiting.Runs[0]
	e.awaitPhase(child, kinds.PhaseRunning)
	// As a parent cancelled within an invoke ends, before it said what it
	// waits for.
	ctx := t.Context()
	err := e.store.Tx(ctx, func(tx *store.Tx) error {
		p, err := run.Get(ctx, tx, parent)
		if err != nil {
			return err
		}
		p.Status.Waiting, p.Status.Phase = nil, kinds.PhaseCancelled
		return p.Save(ctx, tx)
	})
	if err != nil {
		t.Fatal(err)
	}
	e.awaitPhase(child, kinds.PhaseCancelled)
}

func TestAnOrchestratorBeingCancelledMakesNoChild(t *testing.T) {
	e, a := newFlowEnv(t, "")
	e.start()
	e.step("b", `{"do": "succeed"}`)
	dir := t.TempDir()
	file, started := filepath.Join(dir, "created"), filepath.Join(dir, "started")
	f := e.mustFlow(a, `{"test": {"do": "createAfterCancel", "file": "`+file+`", "started": "`+started+`", "steps": [{"id": "one", "target": {"apiVersion": "flows.example.com/v1", "kind": "Step", "name": "b"}, "action": "do"}]}}`)
	parent := e.submit(f, "run", runOptions{})
	awaitFile(t, started)
	if _, err := e.executor.Cancel(t.Context(), parent); err != nil {
		t.Fatal(err)
	}
	e.awaitPhase(parent, kinds.PhaseCancelled)
	awaitFile(t, file)
	got, err := os.ReadFile(file)
	if err != nil || string(got) != run.ReasonParentEnding || len(e.children(parent)) != 0 {
		t.Errorf("run/create after cancel = %q %v, children %d, want %s and none", got, err, len(e.children(parent)), run.ReasonParentEnding)
	}
}

func TestAnOrchestratorWhoseSpecChangedWithinAnInvokeMakesNoChild(t *testing.T) {
	e, a := newFlowEnv(t, "")
	e.start()
	e.step("b", `{"do": "succeed"}`)
	dir := t.TempDir()
	file, when, started := filepath.Join(dir, "created"), filepath.Join(dir, "when"), filepath.Join(dir, "started")
	spec := func(extra string) string {
		return `{"test": {"do": "createAfterCancel", "when": "` + when + `", "started": "` + started + `", "file": "` + file + `"` + extra + `, "steps": [{"id": "one", "target": {"apiVersion": "flows.example.com/v1", "kind": "Step", "name": "b"}, "action": "do"}]}}`
	}
	f := e.mustFlow(a, spec(""))
	parent := e.submit(f, "run", runOptions{})
	awaitFile(t, started)
	// An agent writes the spec while the Run of the user runs.
	if _, err := e.flow(a, principal.Agent("budi"), spec(`, "changed": true`)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(when, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	e.awaitPhase(parent, kinds.PhaseSucceeded)
	got, err := os.ReadFile(file)
	if err != nil || string(got) != run.ReasonSpecChanged || len(e.children(parent)) != 0 {
		t.Errorf("run/create after the spec changed = %q %v, children %d, want %s and none", got, err, len(e.children(parent)), run.ReasonSpecChanged)
	}
}

func TestAnOrchestratorPastItsBoundBeforeAnInvokeFails(t *testing.T) {
	e, a := newFlowEnv(t, "")
	e.start()
	f := e.mustFlow(a, `{"timeout": "1s", "test": {"do": "crash", "untilAttempt": 3}}`)
	parent := e.submit(f, "run", runOptions{})
	// It never waits: each attempt crashes, and the next one, after its
	// backoff, finds the bound past.
	c := e.await(parent, "Failed", func(s run.State) bool {
		e.clock.add(time.Second)
		return s.Phase == kinds.PhaseFailed
	})
	if c.Status.Error.Reason != run.ReasonTimeout {
		t.Errorf("error = %+v, want %s", c.Status.Error, run.ReasonTimeout)
	}
}

func TestAnOrchestratorThatEndsWhileItWaitsCancelsTheRunsItWaitsFor(t *testing.T) {
	for _, how := range []string{"stale", "cancelled"} {
		t.Run(how, func(t *testing.T) {
			e, a := newFlowEnv(t, "")
			e.start()
			b := e.step("b", `{"do": "hang"}`)
			f := e.mustFlow(a, steps("", "one:b:do"))
			parent := e.submit(f, "run", runOptions{})
			c := e.waiting(parent)
			for c.Status.Waiting == nil {
				c = e.waiting(parent)
			}
			e.awaitPhase(c.Status.Waiting.Runs[0], kinds.PhaseRunning)
			want := kinds.PhaseCancelled
			if how == "stale" {
				want = kinds.PhaseStale
				ctx := t.Context()
				err := e.store.Tx(ctx, func(tx *store.Tx) error {
					rec, err := tx.Get(ctx, b.Object.Key())
					if err != nil {
						return err
					}
					rec.Object.Spec = map[string]any{"test": map[string]any{"do": "hang", "changed": true}}
					return e.write(ctx, tx, &rec, &store.Author{Principal: "user:budi", FieldManager: render.FieldManagerRootFiles})
				})
				if err != nil {
					t.Fatal(err)
				}
			} else if _, err := e.executor.Cancel(t.Context(), parent); err != nil {
				t.Fatal(err)
			}
			e.awaitPhase(parent, want)
			child := e.await(c.Status.Waiting.Runs[0], "final", func(s run.State) bool { return s.Phase.Final() })
			// The spec may change before the child, Running, is invoked.
			neverInvoked := how == "stale" && child.Status.Phase == kinds.PhaseStale && child.Status.Error.Reason == run.ReasonDigestChanged
			if child.Status.Phase != kinds.PhaseCancelled && !neverInvoked {
				t.Errorf("child = %+v, want Cancelled", child.Status)
			}
		})
	}
}

func TestAnOrchestratorWhoseCallsAreNotKnownAsksForThemBeforeItIsJudged(t *testing.T) {
	e, _ := newFlowEnv(t, "")
	target := e.step("a", `{"do": "succeed"}`)
	// Stored without an apply, as an object whose Package the same apply
	// installed or that waited for the outputs of others is: its plugin
	// has named no calls for it.
	f := e.objectOf("flows.example.com/Flow", "f", steps("", "one:a:do"))
	if r, _, _ := render.ReadRendered(f); r.CallsFor != "" {
		t.Fatalf("the Flow has calls %v already", r.Calls)
	}
	e.start()
	c := e.awaitPhase(e.submit(f, "run", runOptions{}), kinds.PhaseSucceeded)
	if c.Status.Traits.Privilege != kinds.PrivilegeUser {
		t.Errorf("traits = %+v, want those of the calls, with privilege user", c.Status.Traits)
	}
	if n := len(e.runsOn(target)); n != 1 {
		t.Errorf("step a has %d Runs, want 1", n)
	}
	if r, _, _ := render.ReadRendered(e.objectRecord(f.Object.Key())); len(r.Calls) != 1 || r.Calls[0].UID != target.Object.Metadata.UID {
		t.Errorf("the Flow keeps calls %+v, want the call of step a", r.Calls)
	}
}

func TestACallNamesItsTargetAsAReferenceDoes(t *testing.T) {
	e, a := newFlowEnv(t, "")
	e.start()
	target := e.step("a", `{"do": "succeed"}`)
	spec := func(call string) string {
		return `{"test": {"do": "orchestrate", "steps": [{"id": "one", "target": {"apiVersion": "flows.example.com/v1", "kind": "Step", "name": "a"}, "action": "do"}], "calls": [` + call + `]}}`
	}
	const call = `{"target": "step/a", "action": "do"}`
	wantCalls := func(f store.Record) {
		t.Helper()
		r, _, err := render.ReadRendered(e.objectRecord(f.Object.Key()))
		want := render.StaticCall{APIVersion: "flows.example.com/v1", Kind: "Step", Name: "a", Action: "do"}
		if err != nil || len(r.Calls) != 1 || r.Calls[0].StaticCall != want || r.Calls[0].UID != target.Object.Metadata.UID {
			t.Errorf("calls = %+v (%v), want the one of Step a", r.Calls, err)
		}
	}
	// An apply asks the plugin, and a Run does for an object that no apply asked about.
	f := e.mustFlow(a, spec(call))
	wantCalls(f)
	e.awaitPhase(e.submit(f, "run", runOptions{}), kinds.PhaseSucceeded)
	g := e.objectOf("flows.example.com/Flow", "g", spec(call))
	e.awaitPhase(e.submit(g, "run", runOptions{}), kinds.PhaseSucceeded)
	wantCalls(g)
	for name, tt := range map[string]struct{ call, msg string }{
		"no-kind": {`{"target": "stp/a", "action": "do"}`, "target stp/a: "},
		"no-name": {`{"target": "step", "action": "do"}`, "a target is <kind>/<name>"},
		"twice":   {`{"target": "step/a", "name": "a", "action": "do"}`, "also by kind and name"},
	} {
		if _, err := e.flow(a, principal.User("budi"), spec(tt.call)); err == nil || !strings.Contains(err.Error(), tt.msg) {
			t.Errorf("apply with the call %s: err = %v, want %q", tt.call, err, tt.msg)
		}
		f := e.objectOf("flows.example.com/Flow", name, spec(tt.call))
		if c := e.awaitPhase(e.submit(f, "run", runOptions{}), kinds.PhaseFailed); c.Status.Error.Reason != run.ReasonInvalidSpec || !strings.Contains(c.Status.Error.Message, tt.msg) {
			t.Errorf("run with the call %s: error = %+v, want %q", tt.call, c.Status.Error, tt.msg)
		}
	}
}

func TestAnOrchestratorWhoseCallsDoNotRenderFailsBeforeItIsJudged(t *testing.T) {
	e, _ := newFlowEnv(t, "")
	f := e.objectOf("flows.example.com/Flow", "f", `{"test": {"do": "orchestrate", "steps": [], "calls": [{"apiVersion": "flows.example.com/v1", "kind": "Nope", "name": "x", "action": "do"}]}}`)
	e.start()
	c := e.awaitPhase(e.submit(f, "run", runOptions{}), kinds.PhaseFailed)
	if c.Status.Error.Reason != run.ReasonInvalidSpec || c.Status.Error.Code != run.CodeInvalidInput {
		t.Errorf("error = %+v, want %s", c.Status.Error, run.ReasonInvalidSpec)
	}
}

func TestListedCallsWithoutALiteralTargetMatchTheirKindAndActionOnly(t *testing.T) {
	anyStep := `"calls": [{"apiVersion": "flows.example.com/v1", "kind": "Step", "name": "", "action": "do"}]`
	for _, tc := range []struct {
		name, step, action, key string
		code                    int
		reason                  string
	}{
		{"same kind and action", "a", "do", "", 0, ""},
		{"another action", "a", "once", "", -32010, run.ReasonCallNotListed},
		{"another kind", "g", "run", "", -32010, run.ReasonCallNotListed},
		{"a key without the parent", "a", "do", "elsewhere/one", -32016, run.ReasonInvalidKey},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, a := newFlowEnv(t, "")
			e.start()
			e.step("a", `{"do": "succeed"}`)
			kind := "Step"
			if tc.step == "g" {
				kind = "Flow"
				e.objectOf("flows.example.com/Flow", "g", `{"test": {"do": "succeed"}}`)
			}
			step := `{"id": "one", "target": {"apiVersion": "flows.example.com/v1", "kind": "` + kind + `", "name": "` + tc.step + `"}, "action": "` + tc.action + `"`
			if tc.key != "" {
				step += `, "key": "` + tc.key + `"`
			}
			f := e.mustFlow(a, `{"test": {"do": "orchestrate", "steps": [`+step+`}], `+anyStep+`}}`)
			want := kinds.PhaseSucceeded
			if tc.code != 0 {
				want = kinds.PhaseFailed
			}
			c := e.awaitPhase(e.submit(f, "run", runOptions{}), want)
			if tc.code != 0 && (c.Status.Error.Code != tc.code || c.Status.Error.Reason != tc.reason) {
				t.Errorf("error = %+v, want %d %s", c.Status.Error, tc.code, tc.reason)
			}
		})
	}
}

func TestACheckpointIsKeptMaskedAndWithinItsLimit(t *testing.T) {
	t.Parallel()
	e := newSecretEnv(t)
	w := e.world()
	c := e.invoke(e.start(w, "run", map[string]any{"do": "checkpoint", "refs": []any{ref("api-token", "value")}}))
	wantPhase(t, c, kinds.PhaseSucceeded, "")
	if got, _ := c.Status.Checkpoint["value"].(string); got == "" || strings.Contains(got, "tok-0123456789") {
		t.Errorf("checkpoint = %v, want the value of the secret masked", c.Status.Checkpoint)
	}
	for _, tc := range []struct {
		name   string
		inputs map[string]any
		code   string
		reason string
	}{
		{"too big", map[string]any{"checkpoint": map[string]any{"big": strings.Repeat("x", run.MaxCheckpoint)}}, "-32602", run.ReasonInvalidCheckpoint},
		// The token of a Run that ended is dead: nothing is kept for it.
		{"for a Run that ended", map[string]any{"stale": true, "checkpoint": map[string]any{"a": "b"}}, "-32010", "InvalidRunToken"},
	} {
		inputs := map[string]any{"do": "checkpoint"}
		maps.Copy(inputs, tc.inputs)
		c := e.invoke(e.start(w, "run", inputs))
		wantPhase(t, c, kinds.PhaseSucceeded, "")
		wantCreateRefused(t, c.Status.Outputs, tc.code, tc.reason)
		if c.Status.Checkpoint != nil {
			t.Errorf("%s: checkpoint = %v, want none", tc.name, c.Status.Checkpoint)
		}
	}
}

func TestAnOrchestratorWhoseBoundIsNoDurationDoesNotRender(t *testing.T) {
	e, a := newFlowEnv(t, "")
	_, err := e.flow(a, principal.User("budi"), `{"timeout": "soon", "test": {"do": "orchestrate", "steps": []}}`)
	ae, ok := errors.AsType[*apply.Error](err)
	if !ok || ae.Reason != apply.ReasonInvalidSpec || !strings.Contains(ae.Message, "/spec/timeout") {
		t.Fatalf("apply = %v, want InvalidSpec at /spec/timeout", err)
	}
}
