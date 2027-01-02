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
		"  - { name: free, kind: Command, action: run, when: \"object.metadata.name != 'deploy'\", allow: true }\n" +
		"  - { name: ask, kind: Command, action: run, via: orchestrator, when: \"object.metadata.name == 'deploy'\", approve: owner }\n" +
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
		"      - { name: slow, target: command/slow, action: run }\n" +
		"  later:\n    steps:\n" +
		"      - { name: slow, target: command/slow, action: run }\n" +
		"      - { name: deploy, target: command/deploy, action: run }\n"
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

// stepAwaits is what a command says of the step deploy, up to the command that answers.
const stepAwaits = "? deploy: command/deploy awaits approval;"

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
				if r.code != 4 || r.stdout != "" || !strings.Contains(r.stderr, " awaits approval;") {
					t.Errorf("run = %d %q %q, want 4 and what approves the step", r.code, r.stdout, r.stderr)
				}
				return
			}
			step := w.awaited(r)
			if r.stdout != "" || strings.Count(r.stderr, stepAwaits) != 1 || !strings.Contains(r.stderr, "● workflow/"+tc.workflow+" is running (") {
				t.Errorf("run = %q %q, want the step that awaits an approval once, and the Workflow", r.stdout, r.stderr)
			}
			if a := w.must("approve", step); a.stdout != "deployed\n" {
				t.Errorf("approve = %q %q, want the step to run", a.stdout, a.stderr)
			}
		})
	}
}

// question is what a command asks at the end about an approval.
const question = "? [y = yes, n = reject, Enter = later] "

func TestAPersonAtTheTerminalIsAskedAboutAStepInPlace(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		workflow, answer string
		code             int
		want             string
	}{
		"yes":                       {"release", "y\n", 0, "✓\x1b[0m workflow/release succeeded"},
		"no":                        {"release", "n\n", 1, "✗\x1b[0m workflow/release failed"},
		"later":                     {"release", "\n", 4, "● workflow/release is running"},
		"yes, two Workflows down":   {"outer", "y\n", 0, "✓\x1b[0m workflow/outer succeeded"},
		"no, two Workflows down":    {"outer", "n\n", 1, "✗\x1b[0m workflow/outer failed"},
		"later, two Workflows down": {"outer", ctrlD, 4, "● workflow/outer is running"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, _ := withSteps(t)
			p := w.onTerminal("run", tc.workflow)
			p.sees(question)
			for _, want := range []string{" deploy: command/deploy needs your approval ", "  because    the Policy ask asks first", "argv: echo deployed"} {
				if !strings.Contains(p.screen(), want) {
					t.Errorf("the question has no %q:\n%s", want, p.screen())
				}
			}
			p.types(tc.answer)
			if code := p.ends(); code != tc.code || !strings.Contains(p.screen(), tc.want) || strings.Count(p.screen(), question) != 1 {
				t.Errorf("run = %d, want %d after one question, and %q:\n%s", code, tc.code, tc.want, p.screen())
			}
			if later := strings.Contains(p.screen(), strings.Replace(stepAwaits, "?", "\r\n\x1b[33m?\x1b[0m", 1)); later != (tc.code == 4) {
				t.Errorf("the command says that the step waits: %t\n%s", later, p.screen())
			}
			switch tc.code {
			case 4:
				// The whole goes on once the step is answered.
				w.must("approve", w.deployStep())
			case 1:
				_, retry, ok := strings.Cut(p.screen(), "up1x run retry ")
				if !ok {
					t.Fatalf("the command does not say how to go on:\n%s", p.screen())
				}
				again := w.onTerminal("run", "retry", retry[:8])
				again.sees(question)
				again.types("y\n")
				if code := again.ends(); code != 0 || strings.Contains(again.screen(), "tested") {
					t.Errorf("run retry = %d, want the step that was rejected alone:\n%s", code, again.screen())
				}
				return
			}
			if !eventually(func() bool { return phaseOf(w.lastRunOf(tc.workflow)) == "Succeeded" }) {
				t.Errorf("the Workflow is %s, want Succeeded", phaseOf(w.lastRunOf(tc.workflow)))
			}
		})
	}
}

func TestAStepRejectedWithApproveSaysHowItsWorkflowIsRunAgain(t *testing.T) {
	t.Parallel()
	w, _ := withSteps(t)
	for _, reject := range []bool{false, true} {
		r := w.up1x(nil, "run", "outer")
		step := w.awaited(r)
		want := "without it workflow/outer may fail; up1x run retry " + w.runName(r.stderr) + " then asks again"
		said, code, denied := "", 0, 3
		if reject {
			denied = 0
			a := w.up1x(nil, "approve", step, "--reject")
			said, code = a.stderr, a.code
		} else {
			p := w.onTerminal("approve", step)
			p.sees(question)
			p.types("n\n")
			code, said = p.ends(), p.screen()
		}
		if code != denied || strings.Count(said, want) != 1 {
			t.Errorf("approve that rejects = %d, want %d and %q:\n%s", code, denied, want, said)
		}
	}
}

func TestARunWhoseOutputGoesToAFileHasNoQuestionInIt(t *testing.T) {
	t.Parallel()
	w, _ := withSteps(t)
	out := filepath.Join(t.TempDir(), "stdout")
	p := w.typing(exec.CommandContext(t.Context(), "sh", "-c", `exec "$0" run release >"$1"`, built.up1x, out))
	code := p.ends()
	stdout, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if code != 4 || len(stdout) > 0 || strings.Contains(p.screen(), question) || !strings.Contains(p.screen(), stepAwaits[2:]) {
		t.Errorf("run = %d with the output %q, want 4, none, and what approves the step on the terminal:\n%s", code, stdout, p.screen())
	}
}

func TestAQuestionOfAWorkflowIsLeftForLater(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\nworkflows:\n  release:\n    steps:\n"+
		"      - { name: where, ask: { type: choice, prompt: Where, options: [staging, prod] } }\n"+
		"      - { name: note, ask: { type: text, prompt: Note } }\n")
	w.must("apply")
	const waits = "workflow/release awaits an answer;"
	r := w.up1x(nil, "run", "release")
	run := w.awaited(r)
	if !strings.Contains(r.stderr, waits) {
		t.Errorf("run without a terminal printed %q, want that it awaits an answer", r.stderr)
	}
	const where = "Where [staging/prod]: "
	for _, tc := range []struct {
		typed []string
		asked string // the last question
		code  int
	}{
		{[]string{"\n"}, where, 4},
		{[]string{ctrlD}, where, 4},
		{[]string{"stagin\n", "\n"}, where, 4},
		{[]string{"stagin\n", "staging\n", "\n"}, "Note: ", 4},
		{[]string{"fine\n"}, "Note: ", 0},
	} {
		p := w.onTerminal("approve", run)
		for i, text := range tc.typed {
			if !eventually(func() bool {
				return strings.Count(p.screen(), where)+strings.Count(p.screen(), "Note: ") == i+1
			}) {
				t.Fatalf("question %d does not come:\n%s", i+1, p.screen())
			}
			p.types(text)
		}
		code := p.ends()
		later := strings.Contains(p.screen(), "m "+waits) && strings.Contains(p.screen(), "run in a terminal: up1x approve "+run[len(run)-8:])
		if code != tc.code || later != (tc.code == 4) || !strings.Contains(p.screen(), tc.asked) {
			t.Errorf("approve answered %q = %d, want %d after %q:\n%s", tc.typed, code, tc.code, tc.asked, p.screen())
		}
	}
	// up1x run asks and leaves it in the same way.
	p := w.onTerminal("run", "release")
	p.sees(where)
	p.types("\n")
	if code := p.ends(); code != 4 || !strings.Contains(p.screen(), waits) {
		t.Errorf("run = %d, want 4 and how to answer later:\n%s", code, p.screen())
	}
	// A question that is rejected ends the Workflow, which asks it again in a retry.
	_, run, _ = strings.CutLast(p.screen(), "up1x approve ")
	run = w.fullRun(strings.Fields(run)[0])
	a := w.up1x(nil, "approve", run, "--reject")
	if want := "up1x run retry " + run[len(run)-8:] + " asks again\n"; a.code != 0 || !strings.Contains(a.stderr, want) || !strings.Contains(a.stderr, "✗ workflow/release denied after ") {
		t.Errorf("approve --reject = %d %q, want 0, how it ended and %q", a.code, a.stderr, want)
	}
	if r := w.up1x(nil, "run", "retry", run); r.code != 4 || !strings.Contains(r.stderr, waits) {
		t.Errorf("run retry = %d %q, want the question again", r.code, r.stderr)
	}
}

func TestAnAgentAtATerminalIsNeverAskedAboutAStep(t *testing.T) {
	t.Parallel()
	w, _ := withSteps(t)
	w.env = append(w.env, "UP1X_AGENT=1")
	p := w.onTerminal("run", "release")
	if code := p.ends(); code != 4 || strings.Contains(p.screen(), question) || !strings.Contains(p.screen(), " awaits approval;") {
		t.Errorf("run = %d, want 4, what approves the step, and no question:\n%s", code, p.screen())
	}
}

func TestACommandThatWaitsGoesOnOnceAStepIsApprovedElsewhere(t *testing.T) {
	t.Parallel()
	w, _ := withSteps(t)
	out := filepath.Join(t.TempDir(), "stdout")
	p := w.typing(exec.CommandContext(t.Context(), "sh", "-c", `exec "$0" run release --wait 1m </dev/null >"$1"`, built.up1x, out))
	// An answer that comes before the command has seen the question leaves it nothing to tell.
	p.sees(stepAwaits[2:])
	w.must("approve", w.deployStep())
	code := p.ends()
	stdout, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if code != 0 || string(stdout) != "  deployed: Succeeded\n" || strings.Count(p.screen(), stepAwaits[2:]) != 1 || !strings.Contains(p.screen(), "workflow/release succeeded ") {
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
	p.sees(stepAwaits[2:])
	time.Sleep(time.Second)
	const ends = "● workflow/both is running ("
	if strings.Contains(p.screen(), ends) {
		t.Errorf("the command ends while a step runs:\n%s", p.screen())
	}
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if code := p.ends(); code != 4 || strings.Count(p.screen(), stepAwaits[2:]) != 1 || !strings.Contains(p.screen(), ends) {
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
	if r := <-second; r.code != 0 || strings.Count(r.stderr, "command/slow waits for ") != 1 {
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
	step := w.awaited(r)
	parent := runNameOf(w.object("run/" + w.runName(r.stderr)))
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
			"---\napiVersion: up1x.dev/v1alpha1\nkind: RoleBinding\nmetadata: { name: " + who + " }\nspec: { role: " + who + ", subjects: [\"user:" + who + "\", \"agent:" + who + "\"] }\n"
	}
	const runsWorkflows = "{ kinds: [flow.up1x.dev/Workflow], verbs: [get, list, run] }, { kinds: [exec.up1x.dev/Command], verbs: [run%s] }"
	w.write("up1x.yaml", stepsRoot("none")+
		"---\napiVersion: exec.up1x.dev/v1alpha1\nkind: Host\nmetadata: { name: local }\nspec: {}\n"+
		role("joko", fmt.Sprintf(runsWorkflows, ""))+role("ani", fmt.Sprintf(runsWorkflows, ", list"))+
		"---\napiVersion: up1x.dev/v1alpha1\nkind: RoleBinding\nmetadata: { name: owners }\nspec: { role: owner, subjects: [\"user:siti\", \"agent:siti\"] }\n")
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
	// joko may list no Command, so that not even their number is told.
	for _, args := range [][]string{{"get", "runs"}, {"get", "runs", "--all"}, {"get", "runs", "-o", "json"}} {
		if r := joko.up1x(args...); r.code != 0 || !strings.Contains(r.stdout, "release") || strings.Contains(r.stdout, "command/deploy ") || strings.Contains(r.stdout, "up1x.dev/child-of") || r.stderr != "" {
			t.Errorf("%q by joko = %d %q %q, want no step", args, r.code, r.stdout, r.stderr)
		}
	}
	if r := ani.up1x("get", "runs"); r.code != 0 || strings.Contains(r.stdout, "deploy") || r.stderr != "2 steps are not shown; --all shows them\n" {
		t.Errorf("get runs by ani = %d %q %q, want the two steps counted", r.code, r.stdout, r.stderr)
	}
	for who, steps := range map[string]int{"joko": 0, "siti": 2} {
		p := siti
		if who == "joko" {
			p = joko
		}
		cmd := exec.CommandContext(t.Context(), built.up1x, "mcp")
		cmd.Dir, cmd.Env = p.dir, p.env
		a := startAgent(t, cmd)
		list := a.call("up1x_list", `{"kind":"run","limit":1}`)
		if len(list.Items) != 1 || list.Items[0].Target != "workflow/release" {
			t.Fatalf("the last Run that the agent of %s lists = %+v, want the Workflow", who, list)
		}
		if got := a.call("up1x_get", `{"up1x_target":"run/`+list.Items[0].Run+`","subresource":"runs"}`).Items; len(got) != steps {
			t.Errorf("the steps that the agent of %s lists = %+v", who, got)
		}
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
	if w.awaited(r); strings.Count(r.stderr, stepAwaits) != 1 || strings.Contains(r.stdout+r.stderr, "echo") {
		t.Errorf("run by ani = %d %q %q, want that the step waits, and nothing more", r.code, r.stdout, r.stderr)
	}

	// That Workflow waits still. Who runs it again learns that it does so for an answer only
	// when they may know of the step that asks.
	step = w.awaited(r)
	again := ani.up1x("run", "release")
	if got := w.awaited(again); got != step || !strings.Contains(again.stderr, "workflow/release waits for ") {
		t.Errorf("run by ani behind that = %d %q %q, want that it waits for the answer to %s", again.code, again.stdout, again.stderr, step)
	}
	said := filepath.Join(t.TempDir(), "stderr")
	stderr, err := os.Create(said)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stderr.Close() }()
	last := joko.command("run", "release")
	last.Stderr = stderr
	if err := last.Start(); err != nil {
		t.Fatal(err)
	}
	told := func() string { data, _ := os.ReadFile(said); return string(data) }
	if !eventually(func() bool { return strings.Contains(told(), " waits for ") }) {
		t.Fatalf("the command of joko does not say which Run it waits for: %q", told())
	}
	for range 3 {
		step = w.deployStep()
		if r := siti.up1x("approve", step); r.code != 0 {
			t.Fatalf("approve by siti = %d %q %q", r.code, r.stdout, r.stderr)
		}
	}
	if err := last.Wait(); err != nil || strings.Contains(told(), "awaits") || strings.Contains(told(), "up1x approve") || !strings.Contains(told(), ", which runs on the same object\n") {
		t.Errorf("run by joko behind that = %v %q, want the Run it waits for and nothing of its step", err, told())
	}

	// Nor does the log of a step that failed show, which only who may read the Command sees.
	for who, tc := range map[string]struct {
		up1x      func(args ...string) result
		step, log bool
	}{"joko": {joko.up1x, false, false}, "ani": {ani.up1x, true, false}, "siti": {siti.up1x, true, true}} {
		r := tc.up1x("run", "breaks")
		if r.code != 1 || strings.Contains(r.stderr, "✗ broken    command/broken") != tc.step || strings.Contains(r.stderr, "hidden") != tc.log ||
			!strings.Contains(r.stderr, "✗ workflow/breaks failed at broken after ") {
			t.Errorf("run by %s = %d %q %q, want the step told: %t, and its log: %t", who, r.code, r.stdout, r.stderr, tc.step, tc.log)
		}
	}
	if r := ani.up1x("logs", "breaks"); r.code != 0 || !strings.Contains(r.stderr, "✗ broken    command/broken") || strings.Contains(r.stdout+r.stderr, "hidden") {
		t.Errorf("logs by ani = %d %q %q, want the step without its log", r.code, r.stdout, r.stderr)
	}

	// Over MCP an agent of each is told as much, and stops only what they may cancel.
	if r := siti.up1x("run", "release"); r.code != 4 {
		t.Fatalf("run by siti = %d %q %q, want 4", r.code, r.stdout, r.stderr)
	}
	waits := runNameOf(w.lastRunOf("release"))
	for who, tc := range map[string]struct {
		command   func(args ...string) *exec.Cmd
		step, log bool
	}{"joko": {joko.command, false, false}, "ani": {ani.command, true, false}, "siti": {siti.command, true, true}} {
		a := startAgent(t, tc.command("mcp"))
		r := a.call("up1x_get", `{"up1x_target":"run/`+runNameOf(w.lastRunOf("breaks"))+`"}`)
		if (len(r.Steps) == 1) != tc.step || tc.step && (r.Steps[0].Log == "hidden\n") != tc.log || strings.Contains(fmt.Sprint(r), "hidden") != tc.log {
			t.Errorf("up1x_get by an agent of %s = %+v, want the step told: %t, and its log: %t", who, r, tc.step, tc.log)
		}
		if who != "siti" {
			if reason, _ := a.refused("up1x_cancel", `{"up1x_target":"run/`+waits+`"}`); reason != "Forbidden" {
				t.Errorf("up1x_cancel by an agent of %s = %s, want Forbidden", who, reason)
			}
		}
	}
	if got := phaseOf(w.object("run/" + waits)); got != "Running" {
		t.Errorf("the Run that nobody could cancel is %s", got)
	}
}
