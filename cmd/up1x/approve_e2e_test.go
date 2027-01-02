package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// asksRoot is a workspace whose Workflows an agent runs, so that each of their programs is
// asked about. slow, which any person may run, ends once the file named by gate is there.
func asksRoot(gate string) string {
	return "up1x: 1\nproject: { name: shop }\n" +
		"traits: [{ kind: Command, action: run, set: { reversibility: irreversible } }]\n" +
		"commands:\n" +
		"  test: { argv: [echo, tested] }\n" +
		"  build: { argv: [echo, built] }\n" +
		"  deploy: { argv: [echo, deployed] }\n" +
		"  broken: { script: 'echo no; exit 3' }\n" +
		"  slow: { script: \"echo began; while [ ! -e '" + gate + "' ]; do sleep 0.05; done\" }\n" +
		"workflows:\n" +
		"  release:\n    steps:\n" +
		"      - { name: test, target: command/test, action: run }\n" +
		"      - { name: build, target: command/build, action: run }\n" +
		"      - { name: deploy, target: command/deploy, action: run }\n" +
		"    outputs: { deployed: \"${steps.deploy.phase}\" }\n" +
		"  outer:\n    steps:\n" +
		"      - { name: release, target: workflow/release, action: run }\n" +
		"  breaks:\n    steps:\n" +
		"      - { name: broken, target: command/broken, action: run }\n" +
		"  forgives:\n    steps:\n" +
		"      - { name: broken, target: command/broken, action: run, continueOnError: true }\n" +
		"  slows:\n    steps:\n" +
		"      - { name: test, target: command/test, action: run }\n" +
		"      - { name: slow, target: command/slow, action: run }\n" +
		"  both:\n    steps:\n      - parallel:\n" +
		"          - { name: test, target: command/test, action: run }\n" +
		"          - { name: build, target: command/build, action: run }\n"
}

// asking is a world of asksRoot, applied, and its gate.
func asking(t *testing.T) (w *world, gate string) {
	t.Helper()
	gate = filepath.Join(t.TempDir(), "gate")
	w = newWorld(t)
	w.write("up1x.yaml", asksRoot(gate))
	w.must("apply")
	return w, gate
}

// byAgent runs what name names as an agent, and returns the first Run that awaits an
// approval.
func (w *world) byAgent(name string) string {
	w.t.Helper()
	return w.awaited(w.up1x([]string{"UP1X_AGENT=1"}, "run", name))
}

// answers types each of typed once the command asks once more.
func (p *typist) answers(typed ...string) {
	p.t.Helper()
	for i, text := range typed {
		if !eventually(func() bool { return strings.Count(p.screen(), question) == i+1 }) {
			p.t.Fatalf("question %d does not come:\n%s", i+1, p.screen())
		}
		p.types(text)
	}
}

// plain is what is on the screen without colors, lines of progress and the names of Runs.
func (p *typist) plain() string {
	text := regexp.MustCompile("[^\n]*\r\x1b\\[K").ReplaceAllString(p.screen(), "")
	text = regexp.MustCompile("\x1b\\[[0-9;]*[A-Za-z]").ReplaceAllString(text, "")
	text = strings.ReplaceAll(text, "\r", "")
	return regexp.MustCompile(`(?m)( in| after)? +[0-9.ms]+s$| \([0-9a-f]{8}\)$`).ReplaceAllString(text, "")
}

// wantTimes fails the test unless each of texts is n times on the screen.
func (p *typist) wantTimes(n int, texts ...string) {
	p.t.Helper()
	for _, text := range texts {
		if got := strings.Count(p.plain(), text); got != n {
			p.t.Errorf("%q is there %d times, want %d:\n%s", text, got, n, p.plain())
		}
	}
}

func TestApproveOfAStepFollowsItsWorkflow(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		workflow string
		typed    []string
		code     int
		once     []string
		never    []string
	}{
		"a yes to each step": {
			"release",
			[]string{"y\n", "y\n", "y\n"},
			0,
			[]string{"\ntested\n", "✓ test      command/test\n", "✓ build     command/build\n", "✓ deploy    command/deploy\n", "✓ workflow/release succeeded\n", "deployed: Succeeded\n"},
			nil,
		},
		"the one at the top of nested ones": {
			"outer",
			[]string{"y\n", "y\n", "y\n"},
			0,
			[]string{"✓ test      command/test\n", "✓ release   workflow/release\n", "✓ workflow/outer succeeded\n"},
			nil,
		},
		"a no to the first step": {
			"release",
			[]string{"n\n"},
			3,
			[]string{"✗ command/test denied: ", "up1x run retry "},
			[]string{"✗ workflow/release"},
		},
		"a no to the second step": {
			"release",
			[]string{"y\n", "n\n"},
			1,
			[]string{"✗ build     command/build ", "✗ workflow/release failed at build\n", "without it workflow/release may fail; up1x run retry "},
			nil,
		},
		"a step that fails": {
			"breaks",
			[]string{"y\n"},
			1,
			[]string{"\nno\n", "✗ broken    command/broken ", "✗ workflow/breaks failed at broken\n", "the whole log:"},
			nil,
		},
		"a step that may fail": {
			"forgives",
			[]string{"y\n"},
			0,
			[]string{"✗ broken    command/broken ", "✓ workflow/forgives succeeded\n"},
			[]string{"the whole log:"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, _ := asking(t)
			p := w.onTerminal("approve", w.byAgent(tc.workflow))
			p.answers(tc.typed...)
			if code := p.ends(); code != tc.code {
				t.Errorf("approve = %d, want %d:\n%s", code, tc.code, p.plain())
			}
			p.wantTimes(len(tc.typed), question)
			p.wantTimes(1, tc.once...)
			p.wantTimes(0, tc.never...)
			if tc.workflow == "breaks" && !strings.HasSuffix(p.plain(), "the whole log:      up1x logs "+runNameOf(w.lastRunOf("breaks"))[28:]+"\n") {
				t.Errorf("approve does not end with where the whole log is:\n%s", p.plain())
			}
		})
	}
}

func TestApproveWithoutANameGoesOnWithAWorkflowThatWasLeft(t *testing.T) {
	t.Parallel()
	w, _ := asking(t)
	p := w.onTerminal("approve", w.byAgent("release"))
	p.answers("y\n", "\n")
	if code := p.ends(); code != 4 || phaseOf(w.lastRunOf("release")) != "Running" {
		t.Errorf("approve = %d and the Workflow is %s, want 4 and it still waits:\n%s", code, phaseOf(w.lastRunOf("release")), p.plain())
	}
	p.wantTimes(1, "? build: command/build awaits approval;", "● workflow/release is running\n")
	p = w.onTerminal("approve")
	p.answers("y\n", "y\n")
	if code := p.ends(); code != 0 {
		t.Errorf("approve = %d, want 0:\n%s", code, p.plain())
	}
	p.wantTimes(1, "\nbuilt\n", "✓ build     command/build\n", "✓ deploy    command/deploy\n", "✓ workflow/release succeeded\n")
	// What was over before is not told again.
	p.wantTimes(0, "Command/test run", "step test runs")

	p = w.onTerminal("approve")
	if code := p.ends(); code != 0 || p.plain() != "nothing awaits your answer\n" {
		t.Errorf("approve with nothing left = %d %q, want 0 and that it says so", code, p.plain())
	}
}

func TestApproveWithoutANameAsksAboutEachRunTheOldestFirst(t *testing.T) {
	t.Parallel()
	w, _ := asking(t)
	first, second := w.byAgent("test"), w.byAgent("build")
	p := w.onTerminal("approve")
	p.answers("\n", "y\n")
	if code := p.ends(); code != 4 {
		t.Errorf("approve = %d, want 4:\n%s", code, p.plain())
	}
	if text := p.plain(); strings.Index(text, "? command/test needs your approval") > strings.Index(text, "? command/build needs your approval") {
		t.Errorf("the second Run is asked about first:\n%s", text)
	}
	p.wantTimes(1, "? command/test awaits approval", "✓ command/build succeeded\n")
	if a, b := phaseOf(w.object("run/"+first)), phaseOf(w.object("run/"+second)); a != "AwaitingInput" || b != "Succeeded" {
		t.Errorf("the Runs are %s and %s, want the first to wait and the second Succeeded", a, b)
	}
}

func TestApproveWithoutANameFollowsAWorkflowOfManyRunsOnce(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		typed []string
		code  int
		once  []string
	}{
		"both approved": {
			[]string{"y\n", "y\n"},
			0,
			[]string{"✓ test      command/test\n", "✓ build     command/build\n", "✓ workflow/both succeeded\n"},
		},
		"one left": {
			[]string{"\n", "y\n"},
			4,
			[]string{" awaits approval;", "  ✓ ", "● workflow/both is running\n"},
		},
		"one rejected": {
			[]string{"n\n", "y\n"},
			1,
			[]string{" denied: rejected by ", "  ✓ ", "✗ workflow/both failed at "},
		},
		"both rejected": {
			[]string{"n\n", "n\n"}, 3, nil,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, _ := asking(t)
			w.byAgent("both")
			if !eventually(func() bool { return strings.Count(w.must("status").stdout, "up1x approve ") == 2 }) {
				t.Fatal("not both steps wait")
			}
			p := w.onTerminal("approve")
			p.answers(tc.typed...)
			if code := p.ends(); code != tc.code {
				t.Errorf("approve = %d, want %d:\n%s", code, tc.code, p.plain())
			}
			p.wantTimes(1, tc.once...)
		})
	}
}

func TestApproveWithoutANameApprovesNothingUnasked(t *testing.T) {
	t.Parallel()
	w, _ := asking(t)
	agent := []string{"UP1X_AGENT=1"}
	if r := w.up1x(nil, "approve"); r.code != 2 || !strings.Contains(r.stderr, "name the Run") {
		t.Errorf("approve = %d %q, want 2", r.code, r.stderr)
	}
	runs := []string{w.byAgent("test"), w.byAgent("build")}
	refused := func(what string, code int, out string) {
		t.Helper()
		if code != 2 || strings.Contains(out, question) {
			t.Errorf("approve %s = %d, want 2 and no question:\n%s", what, code, out)
		}
		for _, want := range []string{"up1x approve " + runs[0][len(runs[0])-8:], "up1x approve " + runs[1][len(runs[1])-8:], "command/test", "command/build"} {
			if !strings.Contains(out, want) {
				t.Errorf("approve %s does not list %q:\n%s", what, want, out)
			}
		}
		for _, run := range runs {
			if got := phaseOf(w.object("run/" + run)); got != "AwaitingInput" {
				t.Errorf("after approve %s the Run is %s, want AwaitingInput", what, got)
			}
		}
	}
	r := w.up1x(nil, "approve")
	refused("without a terminal", r.code, r.stderr)
	r = w.up1x(nil, "approve", "--reject")
	refused("--reject without a terminal", r.code, r.stderr)
	p := w.onTerminal("approve", "--reject")
	refused("--reject", p.ends(), p.screen())
	r = w.up1x(agent, "approve")
	refused("by an agent", r.code, r.stderr)
	w.env = append(w.env, agent...)
	p = w.onTerminal("approve")
	refused("by an agent at a terminal", p.ends(), p.screen())
	p = w.onTerminal("approve", runs[0])
	if code := p.ends(); code != 3 || !strings.Contains(p.screen(), "AgentAnswer") {
		t.Errorf("approve of a Run by an agent = %d, want 3:\n%s", code, p.screen())
	}
}

func TestAnInterruptWhileApproveFollowsStopsNoRun(t *testing.T) {
	t.Parallel()
	w, gate := asking(t)
	p := w.onTerminal("approve", w.byAgent("slows"))
	p.answers("y\n", "y\n")
	if !eventually(func() bool { rs := w.runsOf("slow", "run"); return len(rs) == 1 && phaseOf(rs[0]) == "Running" }) {
		t.Fatalf("the second step does not run:\n%s", p.plain())
	}
	p.types(ctrlC)
	if code := p.ends(); code != 1 || !strings.Contains(p.plain(), "interrupted; "+shortName(w.lastRunOf("slows"))+" goes on") {
		t.Errorf("approve = %d, want 1 and that the Workflow goes on:\n%s", code, p.plain())
	}
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if !eventually(func() bool { return phaseOf(w.lastRunOf("slows")) == "Succeeded" }) {
		t.Errorf("the Workflow is %s, want Succeeded", phaseOf(w.lastRunOf("slows")))
	}
}

// shortName is the name of the Run r as commands write it.
func shortName(r map[string]any) string {
	name := runNameOf(r)
	return name[len(name)-8:]
}

func TestApproveIntoAPipeWaitsForItsStepAlone(t *testing.T) {
	t.Parallel()
	w, _ := asking(t)
	out := filepath.Join(t.TempDir(), "out")
	p := w.typing(exec.CommandContext(t.Context(), "sh", "-c", `"$0" approve "$1" | cat >"$2"`, built.up1x, w.byAgent("release"), out))
	p.ends()
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "tested\n" {
		t.Errorf("approve wrote %q, want what the step did alone:\n%s", got, p.plain())
	}
	p.wantTimes(0, question, "Command/build", "Workflow/release run ")
}

func TestApproveWithoutANameAsksWhatAWorkflowAsks(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\ncommands:\n  test: { argv: [echo, tested] }\n"+
		"workflows:\n  asks:\n    steps:\n      - { name: where, ask: { type: choice, prompt: Where, options: [staging, prod] } }\n")
	w.must("apply")
	w.awaited(w.up1x(nil, "run", "asks"))
	w.byAgent("test")
	p := w.onTerminal("approve")
	p.sees("Where [staging/prod]: ")
	p.types("prod\n")
	p.answers("y\n")
	if code := p.ends(); code != 0 {
		t.Errorf("approve = %d, want 0:\n%s", code, p.plain())
	}
	p.wantTimes(1, "✓ workflow/asks succeeded\n", "✓ where     Where                 prod\n", "✓ command/test succeeded\n")
}
