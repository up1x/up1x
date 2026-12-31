package apply_test

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/policy"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/run"
)

// openNode gives the Node of jobFiles, besides notify, the actions exec, which leaves open
// whether it can be undone and run again, as exec of a Host does, grow, which cannot be
// undone on a Node of a size over 5, wipe, which never can, and exec-root.
func openNode(files map[string]string) map[string]string {
	def := files["pkgs/svc/defs/node.yaml"]
	head, notify, _ := strings.Cut(def, "    - name: notify\n")
	body, _, _ := strings.Cut(notify, "      traits:")
	def = head + "    - name: notify\n" + notify
	for _, a := range []struct{ name, traits string }{
		{"exec", "{ effect: write, privilege: user, runsPrograms: true }"},
		{"grow", "{ effect: write, privilege: user, runsPrograms: true }\n      traitsWhen: [{ when: \"has(self.spec.size) && self.spec.size > 5\", set: { reversibility: irreversible } }]"},
		{"wipe", "{ effect: write, reversibility: irreversible, idempotent: false, privilege: user, runsPrograms: true }"},
		{"exec-root", "{ effect: write, reversibility: reversible, idempotent: true, privilege: root, runsPrograms: true }"},
	} {
		def += "    - name: " + a.name + "\n" + body + "      traits: " + a.traits + "\n"
	}
	files["pkgs/svc/defs/node.yaml"] = def
	files["pkgs/svc/up1x-package.yaml"] = strings.Replace(files["pkgs/svc/up1x-package.yaml"], "actions: true }", "actions: true }, permissions: [privileged]", 1)
	return files
}

// teamKind is the Definition of a Team, whose field host names a Node, with actions.
func teamKind(actions string) string {
	def := strings.TrimSuffix(composedKind("Team", "teams", "host: { type: string, x-up1x-ref: { kind: svc.example.com/Node } }", ""), "  compose:\n")
	return strings.Replace(def, "plural: teams", "plural: teams, singular: team", 1) + "  actions:\n" + actions
}

// judged is a Job with the actions actions beside a Team with team, and more in up1x.yaml.
type judged struct {
	*lcEnv
	job object.Object
}

func newJudgedEnv(t *testing.T, more, team, actions string) judged {
	t.Helper()
	files := openNode(jobFiles("host: { type: string, x-up1x-ref: { kind: svc.example.com/Node } }, size: { type: integer }", "", actions))
	if team == "" {
		team = "    - { name: tidy, steps: [{ target: node/box, action: notify }] }\n"
	}
	files["pkgs/svc/defs/team.yaml"] = teamKind(team)
	if strings.HasPrefix(more, "project:") {
		line, rest, _ := strings.Cut(more, "\n")
		files["up1x.yaml"], more = strings.Replace(files["up1x.yaml"], "project: { name: shop }", line, 1), rest
	}
	files["up1x.yaml"] = strings.Replace(files["up1x.yaml"], "packages: [./pkgs/svc]\n", "packages: [./pkgs/svc]\n"+more, 1)
	e := newLifecycleEnvWith(t, files)
	j := judged{lcEnv: e, job: e.object("Job", "shop", `{"host": "node/box"}`)}
	j.save(e.object("Node", "box", `{}`), e.object("Node", "far", `{}`), e.object("Team", "all", `{"host": "node/box"}`), j.job)
	return j
}

// save stores objs, as a person has them in the files, and runs nothing.
func (e judged) save(objs ...object.Object) {
	e.t.Helper()
	if _, err := e.try(apply.Request{Objects: objs, SaveOnly: true}); err != nil {
		e.t.Fatal(err)
	}
}

// ask asks for go of the Job for by, and returns the Run once it was judged.
func (e judged) ask(by principal.Principal, inputs map[string]any) run.Created {
	e.t.Helper()
	return e.askFor(by, e.job, "go", inputs)
}

func (e judged) askFor(by principal.Principal, obj object.Object, action string, inputs map[string]any) run.Created {
	e.t.Helper()
	name, err := e.tryRequestBy(by, obj, action, inputs)
	if err != nil {
		e.t.Fatal(err)
	}
	e.executor.Submit(name)
	var c run.Created
	e.eventually("run "+name+" to be judged", func() bool {
		c = e.run(name)
		return len(c.Status.Obligations) > 0 || c.Status.Phase.Final()
	})
	return c
}

// causes returns why c asks for an approval, each as <target> <ID> <Policy>, with
// assumed for what nobody says can be undone.
func (e judged) causes(c run.Created) []string {
	e.t.Helper()
	data, err := json.Marshal(e.plan(c.Record.Object.Metadata.Name)[run.PlanWhy])
	if err != nil {
		e.t.Fatal(err)
	}
	var causes []policy.Cause
	if err := json.Unmarshal(data, &causes); err != nil {
		e.t.Fatal(err)
	}
	var out []string
	for _, c := range causes {
		id := strings.TrimPrefix(c.ID, "approval.")
		if c.Assumed {
			id = "assumed"
		}
		out = append(out, strings.TrimSpace(c.Target+" "+id+" "+c.Policy))
	}
	return out
}

// wantAsked checks why c asks for an approval, or with nothing in causes that it ran.
func (e judged) wantAsked(c run.Created, causes ...string) {
	e.t.Helper()
	if len(causes) == 0 {
		if c.Status.Phase != kinds.PhaseSucceeded || len(c.Status.Obligations) > 0 {
			e.t.Errorf("%s = %s %+v for %v, want Succeeded without an approval", c.Spec.Action, c.Status.Phase, c.Status.Error, e.causes(c))
		}
		return
	}
	if len(c.Status.Obligations) == 0 {
		e.t.Fatalf("%s = %s %+v, want an approval for %v", c.Spec.Action, c.Status.Phase, c.Status.Error, causes)
	}
	if diff := cmp.Diff(causes, e.causes(c)); diff != "" {
		e.t.Errorf("the approval is asked for (-want +got):\n%s", diff)
	}
	if n := len(e.childRuns(c.Record.Object.Metadata.Name)); n > 0 {
		e.t.Errorf("%d steps ran before the approval", n)
	}
}

var claude = principal.Agent(upik.Name)

func TestTheKindSaysOfItsStepsOnlyWhatTheirActionsLeaveOpen(t *testing.T) {
	t.Parallel()
	const undone = "traits: { reversibility: reversible }"
	step := func(action string) string { return "steps: [{ target: node/box, action: " + action + " }]" }
	goes := func(more ...string) string { return "    - { name: go, " + strings.Join(more, ", ") + " }\n" }
	tidies := func(more ...string) string { return "    - { name: tidy, " + strings.Join(more, ", ") + " }\n" }
	for name, tt := range map[string]struct {
		more, team, actions string
		inputs              map[string]any
		causes              []string
	}{
		"nobody says it":  {actions: goes(step("exec")), causes: []string{"agent", "Node/box assumed"}},
		"the kind does":   {actions: goes(undone, step("exec"))},
		"that it is not":  {actions: goes("traits: { reversibility: irreversible }", step("exec")), causes: []string{"agent", "Node/box irreversible"}},
		"the action does": {actions: goes(undone, step("wipe")), causes: []string{"agent", "Node/box irreversible"}},
		"the root files do": {
			more:    "traits: [{ kind: Node, action: exec, set: { reversibility: irreversible } }]\n",
			actions: goes(undone, step("exec")), causes: []string{"agent", "Node/box irreversible"},
		},
		"the root files do of the kind": {
			more:    "traits: [{ kind: Job, action: go, set: { reversibility: irreversible } }]\n",
			actions: goes(undone, step("exec")), causes: []string{"agent", "Node/box irreversible"},
		},
		"the target is too large to undo it": {actions: goes(undone, "steps: [{ target: node/large, action: grow }]"), causes: []string{"agent", "Node/large irreversible"}},
		"the target is small":                {actions: goes(undone, step("grow"))},
		"the kind does of some objects": {
			actions: goes(undone, "traitsWhen: [{ when: self.metadata.name == 'shop', set: { reversibility: irreversible } }]", step("exec")),
			causes:  []string{"agent", "Node/box irreversible"},
		},
		"that it is no root": {actions: goes("traits: { reversibility: reversible, privilege: user }", step("exec-root")), causes: []string{"agent", "Node/box root"}},
		"that it runs no program": {
			actions: goes("inputs: { type: object, properties: { do: { type: string } } }", "traits: { reversibility: reversible, runsPrograms: false }", "steps: [{ target: node/box, action: exec, with: { do: \"${inputs.do}\" } }]"),
			inputs:  map[string]any{"do": "succeed"}, causes: []string{"inputs"},
		},
		"the kind above it": {
			actions: goes(undone, "steps: [{ target: team/all, action: tidy }]"), team: tidies(step("exec")),
			causes: []string{"Node/box assumed", "agent"},
		},
		"both kinds": {actions: goes(undone, "steps: [{ target: team/all, action: tidy }]"), team: tidies(undone, step("exec"))},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newJudgedEnv(t, tt.more, tt.team, tt.actions)
			e.save(e.object("Node", "large", `{"size": 9}`))
			e.wantAsked(e.ask(claude, tt.inputs), tt.causes...)
		})
	}
}

func TestAStepThatTheKindSaysCanRunAgainDoesSoAfterTheKernelDied(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		traits, action string
		again          bool
	}{
		"the kind says so":                     {"traits: { idempotent: true }, ", "exec", true},
		"nobody says it":                       {"", "exec", false},
		"its action says that it does not":     {"traits: { idempotent: true }, ", "notify", false},
		"the kind says that of another object": {"traits: { idempotent: true }, traitsWhen: [{ when: self.metadata.name == 'shop', set: { idempotent: false } }], ", "exec", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			file := filepath.Join(t.TempDir(), "go")
			e := newJudgedEnv(t, "", "", "    - { name: go, "+tt.traits+"steps: [{ name: one, target: node/box, action: "+tt.action+", with: { do: wait, file: \""+file+"\" } }] }\n")
			name := e.begin(e.job, nil, file)
			e.dies()
			touch(t, file)
			e.restart()
			one := e.childRuns(name)[0].Record.Object.Metadata.Name
			if !tt.again {
				e.eventually("the step to await a person", func() bool { return run.StateOf(e.run(one).Status).Awaiting == run.AwaitingUnknown })
				return
			}
			c := e.settled(name)
			if got := e.run(one).Status.Attempt; c.Status.Phase != kinds.PhaseSucceeded || got != 2 {
				t.Errorf("go = %s %+v, with the attempt %d of its step, want Succeeded with 2", c.Status.Phase, c.Status.Error, got)
			}
		})
	}
}

func TestARetryKeepsTheStepsOfWhichTheKindSaysMore(t *testing.T) {
	t.Parallel()
	tries := filepath.Join(t.TempDir(), "tries")
	e := newJudgedEnv(t, "", "    - { name: tidy, steps: [{ target: node/box, action: exec }] }\n",
		"    - name: go\n      traits: { reversibility: reversible, idempotent: true }\n      steps:\n        - { name: one, target: node/box, action: exec }\n"+
			"        - { name: in, target: team/all, action: tidy }\n        - { name: two, target: node/box, action: exec, with: { do: flaky, succeedAt: 2, file: \""+tries+"\" } }\n")
	old := e.runWith(e.job, "go", `{}`)
	if got, want := stepsRun(old), "one Succeeded, in Succeeded, two Failed"; got != want {
		t.Fatalf("steps = %s, want %s", got, want)
	}
	if got := e.run(old.Status.Calls[0].Run).Status.Traits; got.Reversibility != kinds.Reversible || !*got.Idempotent || got.Privilege != kinds.PrivilegeUser || !*got.RunsPrograms {
		t.Errorf("the traits of the step are %+v, want those that the kind gives it", got)
	}
	c := e.wantRetried(old.Record.Object.Metadata.Name, false, kinds.PhaseSucceeded)
	if c.Status.Calls[0].Run != old.Status.Calls[0].Run || c.Status.Calls[1].Run != old.Status.Calls[1].Run {
		t.Errorf("the retry ran %+v, want the first two steps of the Run before", c.Status.Calls)
	}
}

func TestFinallyRunsWithWhatTheKindSaysOfItAlsoAfterTheSpecChanged(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "go")
	e := newJudgedEnv(t, "", "", "    - name: go\n      traits: { reversibility: reversible, idempotent: true }\n"+
		"      traitsWhen: [{ when: \"has(self.spec.size)\", set: { reversibility: irreversible, idempotent: false } }]\n"+
		"      steps: [{ name: one, target: node/box, action: exec, with: { do: wait, file: \""+file+"\" } }]\n      finally: [{ name: undo, target: node/box, action: exec }]\n")
	name := e.begin(e.job, nil, file)
	e.save(e.object("Job", "shop", `{"host": "node/box", "size": 9}`))
	touch(t, file)
	c := e.settled(name)
	if got, want := stepsRun(c), "one Succeeded, undo Succeeded"; got != want {
		t.Fatalf("go = %s %+v after %s, want %s", c.Status.Phase, c.Status.Error, got, want)
	}
	if got := e.run(c.Status.Calls[1].Run).Status.Traits; got.Reversibility != kinds.Reversible || !*got.Idempotent {
		t.Errorf("the traits of the step of finally are %+v, want those that were judged", got)
	}
}

// freeing is the allow of go of the Job for the agent.
const freeing = "policies: [{ name: free, kind: Job, action: go, by: agent:upik, allow: true }]\n"

func TestAnAllowOfAnActionOfAKindFreesItsStepsAndNothingElse(t *testing.T) {
	t.Parallel()
	const both = "    - { name: go, steps: [{ target: node/box, action: exec }, { target: node/box, action: wipe }] }\n"
	policies := func(more string) string { return strings.Replace(freeing, "]", ", "+more+"]", 1) }
	named := func(match string) string {
		return freeing + "---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: named }\nspec: { match: { " + match + " }, decision: allow }\n"
	}
	inTeam := func(action string) string {
		return "    - { name: tidy, steps: [{ name: in, target: node/box, action: " + action + " }] }\n"
	}
	const callsTeam = "    - { name: go, steps: [{ target: team/all, action: tidy }] }\n"
	for name, tt := range map[string]struct {
		more, team, actions string
		by                  principal.Principal
		causes              []string
		change              func(e judged)
	}{
		"its steps":       {more: freeing, actions: both},
		"without it":      {actions: both, causes: []string{"agent", "Node/box assumed", "Node/box irreversible"}},
		"of its object":   {more: strings.TrimPrefix(named("names: [Job/shop], actions: [go], principals: [\"agent:upik\"]"), freeing), actions: both},
		"of another one":  {more: strings.TrimPrefix(named("names: [Job/other], actions: [go], principals: [\"agent:upik\"]"), freeing), actions: both, causes: []string{"agent", "Node/box assumed", "Node/box irreversible"}},
		"the steps below": {more: freeing, team: inTeam("wipe"), actions: callsTeam},
		"not a root step": {more: freeing, actions: "    - { name: go, steps: [{ target: node/box, action: exec }, { target: node/box, action: exec-root }] }\n", causes: []string{"agent", "Node/box root"}},
		"not one below":   {more: freeing, team: inTeam("exec-root"), actions: callsTeam, causes: []string{"agent", "Team/all root", "Node/box root"}},
		"not one that it names by its trait": {
			more:    "policies: [{ name: free, kind: Job, action: go, by: agent:upik, allow: true }]\n---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: root }\nspec: { match: { kinds: [svc.example.com/Job], traits: { privilege: [root] }, principals: [\"agent:upik\"] }, decision: allow }\n",
			actions: "    - { name: go, steps: [{ target: node/box, action: exec-root }] }\n", causes: []string{"Node/box root", "agent"},
		},
		"with a require of the step": {
			more: policies("{ name: look, kind: Node, action: exec, approve: owner }"), actions: both, causes: []string{"Node/box policy look"},
		},
		"of any agent":        {more: strings.Replace(freeing, "by: agent:upik, ", "", 1), actions: both, causes: []string{"agent"}},
		"of the kind alone":   {more: strings.Replace(freeing, "action: go, ", "", 1), actions: both, causes: []string{"Node/box assumed", "Node/box irreversible"}},
		"of the step alone":   {more: "policies: [{ name: free, kind: Node, action: [exec, wipe], by: agent:upik, allow: true }]\n", actions: both, causes: []string{"irreversible", "agent"}},
		"of a person instead": {more: strings.Replace(freeing, "agent:upik", "user:upik", 1), actions: both, causes: []string{"agent", "Node/box assumed", "Node/box irreversible"}},
		"with a field that the agent wrote": {
			more: freeing, actions: both, causes: []string{"agent", "allow free", "Node/box assumed", "Node/box program", "Node/box writer", "Node/box irreversible"},
			change: func(e judged) {
				if _, err := e.try(apply.Request{Objects: []object.Object{e.object("Job", "shop", `{"size": 1}`)}, FieldManager: "mcp", Surface: principal.MCP, Principal: claude, SaveOnly: true}); err != nil {
					e.t.Fatal(err)
				}
			},
		},
		"with a target of a step that the agent wrote": {
			more: freeing, actions: strings.ReplaceAll(both, "node/box", "node/far"), causes: []string{"Node/far assumed", "Node/far program", "agent", "Node/far writer", "Node/far allow free", "Node/far irreversible"},
			change: func(e judged) {
				if _, err := e.try(apply.Request{Objects: []object.Object{e.object("Node", "far", `{"size": 1}`)}, FieldManager: "mcp", Surface: principal.MCP, Principal: claude, SaveOnly: true}); err != nil {
					e.t.Fatal(err)
				}
			},
		},
		"of a person, with a target that an agent changed in the files": {
			more: strings.Replace(freeing, "by: agent:upik, ", "", 1), actions: both, by: upik, causes: []string{"Node/box program", "Node/box writer"},
			change: func(e judged) {
				if _, err := e.try(apply.Request{Objects: []object.Object{e.object("Node", "box", `{"size": 1}`)}, Principal: claude, SaveOnly: true}); err != nil {
					e.t.Fatal(err)
				}
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newJudgedEnv(t, tt.more, tt.team, tt.actions)
			if tt.change != nil {
				tt.change(e)
			}
			by := tt.by
			if by == (principal.Principal{}) {
				by = claude
			}
			e.wantAsked(e.ask(by, nil), tt.causes...)
		})
	}
	t.Run("not the action of the step by itself", func(t *testing.T) {
		t.Parallel()
		e := newJudgedEnv(t, freeing, "", both)
		e.wantAsked(e.askFor(claude, e.object("Node", "box", `{}`), "exec", nil), "assumed", "inputs", "agent")
	})
	t.Run("not a deny of the target of a step", func(t *testing.T) {
		t.Parallel()
		e := newJudgedEnv(t, policies("{ name: never, kind: Node, action: wipe, deny: not here }"), "", both)
		c := e.ask(claude, nil)
		if c.Status.Phase != kinds.PhaseDenied || len(e.childRuns(c.Record.Object.Metadata.Name)) != 0 {
			t.Errorf("go = %s %+v after %q, want it Denied before any step", c.Status.Phase, c.Status.Error, stepsRun(c))
		}
	})
}

func TestTheProfileServeLetsAnAgentRunWhatAnAllowOfTheKindNames(t *testing.T) {
	t.Parallel()
	const serve = "project: { name: shop, profile: serve }\n"
	for name, tt := range map[string]struct {
		more, action string
		want         kinds.Phase
	}{
		"with the allow":              {serve + freeing, "wipe", kinds.PhaseSucceeded},
		"without it":                  {serve, "wipe", kinds.PhaseDenied},
		"with it, and a step of root": {serve + freeing, "exec-root", kinds.PhaseDenied},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newJudgedEnv(t, tt.more, "", "    - { name: go, steps: [{ target: node/box, action: "+tt.action+" }] }\n")
			c := e.ask(claude, nil)
			if c.Status.Phase != tt.want || len(c.Status.Obligations) > 0 {
				t.Errorf("go = %s %+v, want %s without an approval", c.Status.Phase, c.Status.Error, tt.want)
			}
		})
	}
}

func TestTheRightToRunAnActionOfAKindHoldsForTheTargetsThatTheKindNames(t *testing.T) {
	t.Parallel()
	const (
		onJob  = `{"kinds": ["svc.example.com/Job"], "verbs": ["run"], "actions": ["go"]}`
		onNode = `{"kinds": ["svc.example.com/Node"], "verbs": ["run"], "actions": ["notify"], "when": "object.metadata.name == 'box'"}`
	)
	steps := func(target, action string) string {
		return "    - { name: go, steps: [{ target: node/far, action: notify }, { target: " + target + ", action: " + action + " }] }\n"
	}
	const ofTeam = "    - { name: tidy, steps: [{ target: \"${self.spec.host}\", action: notify }] }\n"
	for name, tt := range map[string]struct {
		rules, team, actions string
		want                 kinds.Phase
	}{
		"written in the kind":                                  {rules: onJob, actions: steps("node/box", "notify"), want: kinds.PhaseSucceeded},
		"chosen in the spec, with run on it":                   {rules: onJob + "," + onNode, actions: steps(`"${self.spec.host}"`, "notify"), want: kinds.PhaseSucceeded},
		"chosen in the spec":                                   {rules: onJob, actions: steps(`"${self.spec.host}"`, "notify"), want: kinds.PhaseDenied},
		"chosen in the spec of the object that the kind names": {rules: onJob, team: ofTeam, actions: steps("team/all", "tidy"), want: kinds.PhaseDenied},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newJudgedEnv(t, "", tt.team, tt.actions)
			kerneltest.Grant(t, e.store, "user:upik", tt.rules)
			c := e.ask(upik, nil)
			if c.Status.Phase != tt.want {
				t.Errorf("go = %s %+v, want %s", c.Status.Phase, c.Status.Error, tt.want)
			}
			if n := len(e.childRuns(c.Record.Object.Metadata.Name)); tt.want == kinds.PhaseDenied && n > 0 {
				t.Errorf("%d steps ran", n)
			}
		})
	}
	t.Run("a child of the kind", func(t *testing.T) {
		t.Parallel()
		e := newLifecycleEnvWith(t, jobFiles("", "    - { id: app, template: { apiVersion: svc.example.com/v1, kind: App, spec: {} } }\n",
			"    - { name: go, steps: [{ target: compose/app, action: down }] }\n"))
		job := e.object("Job", "shop", `{}`)
		if _, err := e.try(apply.Request{Objects: []object.Object{job}, SaveOnly: true}); err != nil {
			t.Fatal(err)
		}
		kerneltest.Grant(t, e.store, "user:upik", onJob)
		if c := e.runWith(job, "go", `{}`); c.Status.Phase != kinds.PhaseSucceeded {
			t.Errorf("go = %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
		}
	})
}

func TestAPolicyThatReadsWhatAStepGivesFailsTheRunBeforeAnyStep(t *testing.T) {
	t.Parallel()
	e := newJudgedEnv(t, "policies: [{ name: reads, kind: Node, action: notify, when: \"'args' in run.inputs && run.inputs.args[0] == 'prod'\", deny: not there }]\n", "",
		"    - { name: go, steps: [{ name: one, target: node/box, action: notify, with: { outputs: { text: prod } } }, { target: node/box, action: notify, with: { args: [\"${steps.one.outputs.text}\"] } }] }\n")
	c := e.ask(upik, nil)
	if c.Status.Phase != kinds.PhaseFailed || c.Status.Error.Reason != policy.ReasonPolicyNeedsRuntimeValue || len(e.childRuns(c.Record.Object.Metadata.Name)) != 0 {
		t.Errorf("go = %s %+v after %q, want it to fail with %s before any step", c.Status.Phase, c.Status.Error, stepsRun(c), policy.ReasonPolicyNeedsRuntimeValue)
	}
}

func TestTheApprovalOfStepsShowsEachOfThem(t *testing.T) {
	t.Parallel()
	const actions = "    - name: go\n      inputs: { type: object, properties: { script: { type: string, default: a }, skip: { type: boolean, default: false } } }\n      steps:\n" +
		"        - { name: one, target: node/box, action: notify, when: true, with: { outputs: { ok: true }, args: [\"${inputs.script}\"] } }\n" +
		"        - { name: no, target: node/box, action: exec, when: inputs.skip }\n" +
		"        - { target: node/box, action: exec, when: steps.one.outputs.ok, with: { args: [\"${inputs.script}\", \"${steps.one.outputs.text}\"] } }\n" +
		"        - { name: in, target: team/all, action: tidy }\n" +
		"      finally:\n        - { target: node/box, action: exec, when: steps.one.phase == 'Failed' }\n"
	e := newJudgedEnv(t, "", "    - { name: tidy, steps: [{ name: hold, target: node/box, action: exec }] }\n", actions)
	c := e.ask(claude, nil)
	e.wantAsked(c, "inputs", "agent", "Node/box assumed", "Team/all assumed")
	type node struct {
		Name, Step, When string
		Finally          bool
		Inputs, Spec     map[string]any
		Policies         []string
	}
	nodes := func(c run.Created) (out []node) {
		t.Helper()
		data, err := json.Marshal(e.plan(c.Record.Object.Metadata.Name)["nodes"])
		if err == nil {
			err = json.Unmarshal(data, &out)
		}
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	asked := []string{""}
	want := []node{
		{Name: "one", Step: "one", Inputs: map[string]any{"do": "succeed", "outputs": map[string]any{"ok": true}, "args": []any{"a"}}},
		{Name: "step-3", Step: "step-3", When: "steps.one.outputs.ok", Inputs: map[string]any{"do": "succeed", "args": []any{"a", map[string]any{"up1x.dev/unknown": []any{"steps.one"}}}}, Policies: asked},
		{Name: "in", Step: "in", Spec: map[string]any{"host": "node/box"}, Policies: asked},
		{Name: "in/hold", Step: "hold", Inputs: map[string]any{"do": "succeed"}, Policies: asked},
		{Name: "finally-1", Step: "finally-1", When: "steps.one.phase == 'Failed'", Finally: true, Inputs: map[string]any{"do": "succeed"}, Policies: asked},
	}
	if diff := cmp.Diff(want, nodes(c)); diff != "" {
		t.Errorf("the approval shows (-want +got):\n%s", diff)
	}
	// Each of them is cut by itself, and the digest is that of all of it.
	digest := func(end string) string {
		t.Helper()
		c := e.ask(claude, map[string]any{"script": strings.Repeat("x", 300<<10) + end})
		cut := 0
		for i, n := range nodes(c) {
			args, _ := n.Inputs["args"].([]any)
			if len(args) > 0 && strings.HasSuffix(args[0].(string), "more bytes are left out here") {
				cut++
			}
			if n.Step != want[i].Step || n.When != want[i].When || n.Finally != want[i].Finally {
				t.Errorf("node %d is %+v, want the step %+v", i, n, want[i])
			}
		}
		if cut != 2 {
			t.Errorf("%d steps have their inputs cut, want the two long ones", cut)
		}
		in, _ := e.lookup(object.Object{APIVersion: kinds.APIVersion, Kind: kinds.Input, Metadata: object.Meta{Name: c.Record.Object.Metadata.Name + "-0"}})
		d, _ := in.Object.Spec["digest"].(string)
		return d
	}
	if a, b := digest("a"), digest("b"); a == "" || a == b {
		t.Errorf("the digests of two scripts that show alike are %q and %q", a, b)
	}
}

func TestARunThatAPersonTypesOfAKindThatSaysNothingIsNotAsked(t *testing.T) {
	t.Parallel()
	e := newJudgedEnv(t, "", "", "    - { name: go, steps: [{ target: node/box, action: exec }] }\n    - { name: say, traits: { reversibility: irreversible }, steps: [{ target: node/box, action: exec }] }\n")
	e.wantAsked(e.ask(upik, nil))
	e.wantAsked(e.askFor(upik, e.job, "say", nil), "Node/box irreversible")
	if got := slices.Compact(e.causes(e.askFor(claude, e.job, "say", nil))); len(got) != 2 {
		t.Errorf("an agent is asked for %v, want why once", got)
	}
}
