package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/kinds"
	kernelrun "github.com/up1x/up1x/kernel/run"
)

// stepsRoot is a workspace whose Workflows run steps that wait for a person: deploy asks
// for an approval when a Workflow runs it, and slow runs until the file named by gate is
// there.
func stepsRoot(gate string) string {
	return "up1x: 1\nproject: { name: shop }\n" +
		"policies:\n" +
		"  - { name: free, kind: Command, action: run, if: \"object.metadata.name != 'deploy'\", allow: true }\n" +
		"  - { name: ask, kind: Command, action: run, via: orchestrator, if: \"object.metadata.name == 'deploy'\", approve: owner }\n" +
		"commands:\n" +
		"  test: { argv: [echo, tested] }\n" +
		"  deploy: { argv: [echo, deployed] }\n" +
		"  slow: { script: \"while [ ! -e '" + gate + "' ]; do sleep 0.05; done\" }\n" +
		"  broken: { script: 'echo hidden >&2; exit 3' }\n" +
		"workflows:\n" +
		"  breaks:\n    steps:\n" +
		"      - { name: broken, target: command/broken, action: run }\n" +
		"  release:\n    steps:\n" +
		"      - { name: test, target: command/test, action: run }\n" +
		"      - { name: deploy, target: command/deploy, action: run }\n" +
		"    outputs: { deployed: \"${steps.deploy.phase}\" }\n" +
		"  both:\n    steps:\n      - parallel:\n" +
		"          - { name: slow, target: command/slow, action: run }\n" +
		"          - { name: deploy, target: command/deploy, action: run }\n" +
		"  outer:\n    steps:\n" +
		"      - { name: release, target: workflow/release, action: run }\n" +
		"  held:\n    steps:\n" +
		"      - { name: slow, target: command/slow, action: run }\n"
}

// withSteps is a world of stepsRoot, applied, and its gate.
func withSteps(t *testing.T) (w *world, gate string) {
	t.Helper()
	gate = filepath.Join(t.TempDir(), "gate")
	w = newWorld(t)
	w.write("up1x.yaml", stepsRoot(gate))
	w.must("apply")
	return w, gate
}

// stepAwaits is what a command says of the step deploy, up to the name of its Run.
const stepAwaits = "Command/deploy run awaits approval (run/…"

func TestAStepThatAwaitsAnApprovalEndsTheRunOfItsWorkflowWithoutATerminal(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		env      []string
		workflow string
	}{
		"in a script":                 {nil, "release"},
		"by an agent":                 {[]string{"UP1X_AGENT=1"}, "release"},
		"in a Workflow of a Workflow": {nil, "outer"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, _ := withSteps(t)
			r := w.up1x(tc.env, "run", tc.workflow)
			if tc.env != nil {
				// An agent is asked about for each program.
				if r.code != 4 || r.stdout != "" || !strings.Contains(r.stderr, " run awaits approval (run/…") {
					t.Errorf("run = %d %q %q, want 4 and what approves the step", r.code, r.stdout, r.stderr)
				}
				return
			}
			step := awaited(t, r)
			if r.stdout != "" || strings.Count(r.stderr, stepAwaits) != 1 || !strings.Contains(r.stderr, "Workflow/"+tc.workflow+" run Running (run/…") {
				t.Errorf("run = %q %q, want the step that awaits an approval once, and the Workflow", r.stdout, r.stderr)
			}
			if a := w.must("approve", step); a.stdout != "deployed\n" {
				t.Errorf("approve = %q %q, want the step to run", a.stdout, a.stderr)
			}
		})
	}
}

func TestAPersonAtTheTerminalIsAskedAboutAStepInPlace(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		workflow, answer string
		code             int
		want             string
	}{
		"yes":                     {"release", "y\n", 0, "Workflow/release run \x1b[32mSucceeded"},
		"no":                      {"release", "n\n", 1, "Workflow/release run \x1b[31mFailed"},
		"yes, two Workflows down": {"outer", "y\n", 0, "Workflow/outer run \x1b[32mSucceeded"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, _ := withSteps(t)
			p := w.onTerminal("run", tc.workflow)
			p.sees("[y/N]")
			for _, want := range []string{"run of Command/deploy, asked by ", "why: the Policy ask asks first", `argv: ["echo","deployed"]`} {
				if !strings.Contains(p.screen(), want) {
					t.Errorf("the question has no %q:\n%s", want, p.screen())
				}
			}
			p.types(tc.answer)
			if code := p.ends(); code != tc.code || !strings.Contains(p.screen(), tc.want) || strings.Count(p.screen(), "[y/N]") != 1 || strings.Contains(p.screen(), "awaits approval") {
				t.Errorf("run = %d, want %d after one question, and %q:\n%s", code, tc.code, tc.want, p.screen())
			}
		})
	}
}

func TestAnAgentAtATerminalIsNeverAskedAboutAStep(t *testing.T) {
	t.Parallel()
	w, _ := withSteps(t)
	w.env = append(w.env, "UP1X_AGENT=1")
	p := w.onTerminal("run", "release")
	if code := p.ends(); code != 4 || strings.Contains(p.screen(), "[y/N]") || !strings.Contains(p.screen(), " run awaits approval (run/…") {
		t.Errorf("run = %d, want 4, what approves the step, and no question:\n%s", code, p.screen())
	}
}

func TestACommandThatWaitsGoesOnOnceAStepIsApprovedElsewhere(t *testing.T) {
	t.Parallel()
	w, _ := withSteps(t)
	out := filepath.Join(t.TempDir(), "stdout")
	p := w.typing(exec.CommandContext(t.Context(), "sh", "-c", `exec "$0" run release --wait 1m </dev/null >"$1"`, built.up1x, out))
	// An answer that comes before the command has seen the question leaves it nothing to tell.
	p.sees(stepAwaits)
	w.must("approve", w.deployStep())
	code := p.ends()
	stdout, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if code != 0 || string(stdout) != "deployed: Succeeded\n" || strings.Count(p.screen(), stepAwaits) != 1 || !strings.Contains(p.screen(), "Workflow/release run ") {
		t.Errorf("run = %d %q, want what the Workflow gives:\n%s", code, stdout, p.screen())
	}
}

// deployStep returns the name of the Run of command/deploy, once it awaits an approval.
func (w *world) deployStep() string {
	w.t.Helper()
	var name string
	if !eventually(func() bool {
		for _, r := range w.runsOf("deploy", "run") {
			if phaseOf(r) == "AwaitingInput" {
				name = runNameOf(r)
			}
		}
		return name != ""
	}) {
		w.t.Fatal("no step awaits an approval")
	}
	return name
}

func TestACommandWaitsForTheStepsThatStillRunBesidesOneThatAwaitsAnApproval(t *testing.T) {
	t.Parallel()
	w, gate := withSteps(t)
	// Without a terminal as its input it asks nothing.
	p := w.typing(exec.CommandContext(t.Context(), "sh", "-c", `exec "$0" run both </dev/null`, built.up1x))
	p.sees(stepAwaits)
	time.Sleep(time.Second)
	const ends = "Workflow/both run Running (run/…"
	if strings.Contains(p.screen(), ends) {
		t.Errorf("the command ends while a step runs:\n%s", p.screen())
	}
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if code := p.ends(); code != 4 || strings.Count(p.screen(), stepAwaits) != 1 || !strings.Contains(p.screen(), ends) {
		t.Errorf("run = %d, want 4 once the other step ended, and the approval told once:\n%s", code, p.screen())
	}
}

func TestACommandSaysWhichRunAStepWaitsFor(t *testing.T) {
	t.Parallel()
	w, gate := withSteps(t)
	first, second := make(chan result, 1), make(chan result, 1)
	go func() { first <- w.up1x(nil, "run", "slow") }()
	if !eventually(func() bool { runs := w.runsOf("slow", "run"); return len(runs) == 1 && phaseOf(runs[0]) == "Running" }) {
		t.Fatal("the first Run does not start")
	}
	go func() { second <- w.up1x(nil, "run", "held") }()
	if !eventually(func() bool { return len(w.runsOf("slow", "run")) == 2 }) {
		t.Fatal("the step has no Run")
	}
	time.Sleep(3 * time.Second)
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	<-first
	if r := <-second; r.code != 0 || strings.Count(r.stderr, "Command/slow run waits for run/…") != 1 {
		t.Errorf("run = %d %q %q, want it to say once which Run its step waits for", r.code, r.stdout, r.stderr)
	}
}

func TestAnAgentOverMCPIsToldOfTheStepThatAwaitsAPerson(t *testing.T) {
	t.Parallel()
	w, _ := withSteps(t)
	a := w.agent()
	from := time.Now()
	r := a.call("up1x_run", `{"up1x_target":"workflow/release"}`)
	if took := time.Since(from); r.Phase != "Running" || took > 9*time.Second {
		t.Errorf("up1x_run = %+v after %s, want it to answer once a step awaits a person", r, took)
	}
	if !strings.Contains(r.Next, "up1x approve ") || strings.Contains(r.Next, "up1x approve "+r.Run) || len(r.Why) == 0 {
		t.Errorf("up1x_run = %+v, want what approves the step, and why it asks", r)
	}
	if got := a.call("up1x_get", `{"up1x_target":"run/`+r.Run+`"}`); got.Next != r.Next || len(got.Why) != len(r.Why) {
		t.Errorf("up1x_get = %+v, want the same next as %+v", got, r)
	}
}

func TestOnlyTheKernelSaysWhichRunIsAStep(t *testing.T) {
	t.Parallel()
	w, _ := withSteps(t)
	r := w.up1x(nil, "run", "release")
	step := awaited(t, r)
	parent := runNameOf(w.object("run/" + runName(t, r.stderr)))
	list := func() (names []string) {
		var got api.List
		p := api.ListParams{APIVersion: kinds.APIVersion, Kind: kinds.Run, LabelSelector: kernelrun.LabelChildOf + "=" + parent, FieldSelector: "status.phase=AwaitingInput"}
		if err := w.caller("cli").Call(t.Context(), api.MethodList, p, &got); err != nil {
			t.Fatal(err)
		}
		for _, o := range got.Items {
			names = append(names, o.Metadata.Name)
		}
		return names
	}
	if got := list(); !slices.Equal(got, []string{step}) {
		t.Fatalf("the steps of the Workflow that wait = %q, want %s", got, step)
	}
	// An agent that asks for a Run with the key of a step makes none.
	host := api.Ref{APIVersion: "exec.up1x.dev/v1alpha1", Kind: "Host", Name: "local"}
	p := api.RunParams{Target: host, Action: "exec", Inputs: map[string]any{"args": []any{"id"}}, IdempotencyKey: parent + "/deploy"}
	var made api.RunResult
	if err := w.caller("mcp").Call(t.Context(), api.MethodRun, p, &made); err != nil {
		t.Fatal(err)
	}
	if !eventually(func() bool { return phaseOf(w.object("run/"+made.Run.Metadata.Name)) == "AwaitingInput" }) {
		t.Fatal("the Run of the agent does not wait")
	}
	// Nor does a manifest that says so.
	w.write("fake.yaml", "apiVersion: up1x.dev/v1alpha1\nkind: Run\nmetadata: { name: "+made.Run.Metadata.Name+", labels: { up1x.dev/child-of: "+parent+" } }\nspec: {}\n")
	if r := w.up1x(nil, "apply", "-f", "fake.yaml"); r.code == 0 {
		t.Errorf("apply of a Run = %q %q, want it refused", r.stdout, r.stderr)
	}
	if got := list(); !slices.Equal(got, []string{step}) {
		t.Errorf("the steps of the Workflow that wait = %q, want %s alone", got, step)
	}
}

// TestOnAServerAStepIsToldOnlyToWhoMaySeeItsTarget runs a Workflow for joko, who may not
// read the Command deploy, and for ani, who may list it only.
func TestOnAServerAStepIsToldOnlyToWhoMaySeeItsTarget(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	role := func(who, rules string) string {
		return "---\napiVersion: up1x.dev/v1alpha1\nkind: Role\nmetadata: { name: " + who + " }\nspec: { rules: [" + rules + "] }\n" +
			"---\napiVersion: up1x.dev/v1alpha1\nkind: RoleBinding\nmetadata: { name: " + who + " }\nspec: { role: " + who + ", subjects: [\"user:" + who + "\"] }\n"
	}
	const runsWorkflows = "{ kinds: [flow.up1x.dev/Workflow], verbs: [get, list, run] }, { kinds: [exec.up1x.dev/Command], verbs: [run%s] }"
	w.write("up1x.yaml", stepsRoot("none")+
		"---\napiVersion: exec.up1x.dev/v1alpha1\nkind: Host\nmetadata: { name: local }\nspec: {}\n"+
		role("joko", fmt.Sprintf(runsWorkflows, ""))+role("ani", fmt.Sprintf(runsWorkflows, ", list"))+
		"---\napiVersion: up1x.dev/v1alpha1\nkind: RoleBinding\nmetadata: { name: owners }\nspec: { role: owner, subjects: [\"user:siti\"] }\n")
	w.must("apply", "--save-only")
	cert, key := certificate(t)
	address := w.serve("--tls-cert", cert, "--tls-key", key)
	w.must("apply", "--save-only")
	config := "contexts: { team: { url: \"https://" + address + "\", caFile: " + cert + " } }\n"
	person := func(who string) *person {
		return newPerson(t, config, strings.TrimSpace(w.must("serve", "token", "create", "user:"+who).stdout))
	}
	joko, ani, siti := person("joko"), person("ani"), person("siti")

	done := make(chan result, 1)
	go func() { done <- joko.up1x("run", "release") }()
	step := w.deployStep()
	if r := joko.up1x("get", "runs"); r.code != 0 || strings.Contains(r.stdout, "deploy") {
		t.Errorf("get runs by joko = %d %q %q, want no step", r.code, r.stdout, r.stderr)
	}
	time.Sleep(time.Second) // Several looks at what is below the Run.
	if r := siti.up1x("approve", step); r.code != 0 {
		t.Fatalf("approve by siti = %d %q %q", r.code, r.stdout, r.stderr)
	}
	if r := <-done; r.code != 0 || strings.Contains(r.stderr, "Command/deploy") || strings.Contains(r.stderr, "awaits") || strings.Contains(r.stderr, step[len(step)-8:]) {
		t.Errorf("run by joko = %d %q %q, want nothing of the step, and the Workflow to go on", r.code, r.stdout, r.stderr)
	}

	// Who may list the Runs of a Command knows that one waits, not what it runs.
	r := ani.up1x("run", "release")
	if awaited(t, r); strings.Count(r.stderr, stepAwaits) != 1 || strings.Contains(r.stdout+r.stderr, "echo") {
		t.Errorf("run by ani = %d %q %q, want that the step waits, and nothing more", r.code, r.stdout, r.stderr)
	}

	// Nor does the log of a step that failed show, which only who may read the Command sees.
	for who, tc := range map[string]struct {
		up1x      func(args ...string) result
		step, log bool
	}{"joko": {joko.up1x, false, false}, "ani": {ani.up1x, true, false}, "siti": {siti.up1x, true, true}} {
		r := tc.up1x("run", "breaks")
		if r.code != 1 || strings.Contains(r.stderr, "Command/broken run Failed") != tc.step || strings.Contains(r.stderr, "hidden") != tc.log ||
			!strings.Contains(r.stderr, "up1x: StepFailed: step broken failed: sh exited with exit code 3\n") {
			t.Errorf("run by %s = %d %q %q, want the step told: %t, and its log: %t", who, r.code, r.stdout, r.stderr, tc.step, tc.log)
		}
	}
	if r := ani.up1x("logs", "breaks"); r.code != 0 || !strings.Contains(r.stderr, "Command/broken run Failed ") || strings.Contains(r.stdout+r.stderr, "hidden") {
		t.Errorf("logs by ani = %d %q %q, want the step without its log", r.code, r.stdout, r.stderr)
	}
}
