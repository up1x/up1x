package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// ownWorkflows is a workspace whose files hold workflows, and Commands that they run.
func ownWorkflows(workflows string) string {
	return "up1x: 1\nproject: { name: shop }\n" +
		"policies:\n" +
		"  - { name: free, kind: Command, action: run, when: \"object.metadata.name != 'deploy'\", allow: true }\n" +
		"  - { name: ask, kind: Command, action: run, via: orchestrator, when: \"object.metadata.name == 'deploy'\", approve: owner }\n" +
		"commands:\n" +
		"  note: { argv: [sh, -c, 'echo \"$UP1X_INPUT_TEXT\" >> notes'], inputs: { required: [text], properties: { text: { type: string } } } }\n" +
		"  deploy: { argv: [sh, -c, 'echo deployed >> notes'] }\n" +
		"  slow: { script: 'echo slow >> notes; exec sleep 600' }\n" +
		"workflows:\n" + workflows
}

// notes returns what the Commands of ownWorkflows noted, a word each.
func (w *world) notes() string {
	w.t.Helper()
	data, err := os.ReadFile(filepath.Join(w.ws, "notes"))
	if err != nil && !os.IsNotExist(err) {
		w.t.Fatal(err)
	}
	return strings.Join(strings.Fields(string(data)), " ")
}

func TestAWorkflowThatOnlyAsksStartsNoPlugin(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", ownWorkflows("  asks:\n    steps:\n      - { name: who, ask: { type: text, prompt: Who } }\n"+
		"      - { name: where, ask: { type: choice, prompt: \"Where, ${steps.who.outputs.value}?\", options: [here, there] } }\n"+
		"    outputs: { it: \"${steps.who.outputs.value} ${steps.where.outputs.value}\" }\n"))
	w.must("apply")
	// The kernel of before looked at this machine with a plugin.
	w.stopKernel()
	r := w.up1x(nil, "run", "workflow/asks")
	if r.code != 4 {
		t.Fatalf("run = %d %q %q, want it to ask", r.code, r.stdout, r.stderr)
	}
	run := runNameOf(w.lastRunOf("asks"))
	w.answer(w.inputs(run)[0].name, "ani")
	if !eventually(func() bool { return len(w.inputs(run)) == 2 }) {
		t.Fatalf("Inputs = %v, want the second question", w.inputs(run))
	}
	w.answer(w.inputs(run)[1].name, "there")
	if !eventually(func() bool { return w.runStatus(run)["phase"] == "Succeeded" }) {
		t.Fatalf("status = %v, want it Succeeded", w.runStatus(run))
	}
	if out, _ := w.runStatus(run)["outputs"].(map[string]any); out["it"] != "ani there" {
		t.Errorf("outputs = %v, want both answers", out)
	}
	// It exits with 1 when it finds none.
	out, err := exec.CommandContext(t.Context(), "pgrep", "-P", strconv.Itoa(w.kernelPID())).Output()
	if e, ok := errors.AsType[*exec.ExitError](err); !ok || e.ExitCode() != 1 || len(out) > 0 {
		t.Errorf("the child processes of the kernel are %q, %v; want none", out, err)
	}
}

func TestAMistakeInAWorkflowIsFoundByACheckAtItsLine(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	const workflows = "  say:\n    inputs: { required: [who], properties: { who: { type: string } } }\n    steps:\n" +
		"      - name: hi\n        target: host/local\n        action: exec\n        with:\n          args: [echo, \"${inputs.who}\"]\n          output: string\n" +
		"      - name: kept\n        target: command/note\n        action: run\n        with:\n          text: ${steps.hi.outputs.value}\n" +
		"  all:\n    steps:\n      - target: workflow/say\n        action: run\n        with:\n          who: ani\n"
	entry := ownWorkflows(workflows)
	w.write("up1x.yaml", entry)
	if r := w.up1x(nil, "check"); strings.Contains(r.stdout, "error") {
		t.Fatalf("check = %q, want no error", r.stdout)
	}
	for _, tt := range []struct{ was, is, want string }{
		{"outputs.value", "outputs.valu", `did you mean "value"?`},
		{"steps.hi.", "steps.hey.", "undefined field 'hey'"},
		{"inputs.who", "inputs.whom", `did you mean "who"?`},
		{"          output: string", "          outputs: string", `did you mean "output"?`},
		{"          text: ", "          txt: ", `did you mean "text"?`},
		{"          who: ani", "          whom: ani", "whom"},
		{"        action: exec", "        action: exek", `did you mean "exec"?`},
	} {
		if strings.Count(entry, tt.was) != 1 {
			t.Fatalf("%q is in the files %d times", tt.was, strings.Count(entry, tt.was))
		}
		w.write("up1x.yaml", strings.Replace(entry, tt.was, tt.is, 1))
		before, _, _ := strings.Cut(entry, tt.was)
		at := fmt.Sprintf("up1x.yaml:%d:", strings.Count(before, "\n")+1)
		r := w.up1x(nil, "check")
		if r.code == 0 || !slices.ContainsFunc(strings.Split(r.stdout, "\n"), func(line string) bool {
			return strings.Contains(line, at) && strings.Contains(line, tt.want)
		}) {
			t.Errorf("check with %s = %d %q, want %q at %s", tt.is, r.code, r.stdout, tt.want, at)
		}
	}
}

func TestAnotherProgramOnTheSameHostRunsAfterOneThatMayFail(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	exec := func(name, more, script string) string {
		return "      - { name: " + name + ", target: host/local, action: exec" + more + ", with: { args: [sh, -c, '" + script + "'] } }\n"
	}
	w.write("up1x.yaml", ownWorkflows("  goes-on:\n    steps:\n"+exec("a", ", continueOnError: true", "echo a >> notes; exit 3")+exec("b", "", "echo b >> notes")+
		"  again:\n    steps:\n"+exec("a", ", retry: { max: 1 }", "exit 3")))
	r := w.up1x(nil, "apply")
	if r.code == 0 || !strings.Contains(r.stderr, "not idempotent") {
		t.Errorf("apply = %d %q, want the retry of a program refused", r.code, r.stderr)
	}
	w.write("up1x.yaml", strings.Replace(w.entry(), ", retry: { max: 1 }", "", 1))
	w.must("apply")
	if r := w.must("run", "goes-on"); w.notes() != "a b" {
		t.Errorf("run = %q, noted %q, want both programs", r.stderr, w.notes())
	}
}

func TestFinallyOfAWorkflowRunsPastItsBoundAndAfterAFailure(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	const finally = "    finally:\n      - { name: clean, target: command/note, action: run, when: \"steps.it.phase != 'Succeeded'\", with: { text: \"clean-${steps.it.phase}\" } }\n"
	w.write("up1x.yaml", ownWorkflows("  long:\n    timeout: 2s\n    steps:\n      - { name: it, target: command/slow, action: run }\n      - { name: next, target: command/note, action: run, with: { text: next } }\n"+finally+
		"  fails:\n    steps:\n      - { name: first, target: command/note, action: run, with: { text: first } }\n      - { name: it, target: host/local, action: exec, with: { args: [\"false\"] } }\n"+finally))
	w.must("apply")
	r := w.up1x(nil, "run", "long")
	if r.code != 1 || w.notes() != "slow clean-Cancelled" || !strings.Contains(r.stderr, "Workflow/long run Failed") || !strings.Contains(r.stderr, "up1x: Timeout: ") {
		t.Errorf("run past its bound = %d %q, noted %q; want the step stopped, what cleans up, and Timeout", r.code, r.stderr, w.notes())
	}
	if err := os.Remove(filepath.Join(w.ws, "notes")); err != nil {
		t.Fatal(err)
	}
	r = w.up1x(nil, "run", "fails")
	if r.code != 1 || w.notes() != "first clean-Failed" || !strings.Contains(r.stderr, "up1x: CallFailed: step it failed: false exited with exit code 1; the steps that succeeded: [first]\n") {
		t.Errorf("run that fails = %d %q, noted %q; want what cleans up, and why it failed", r.code, r.stderr, w.notes())
	}
}

func TestAWorkflowGoesOnAfterItsKernelIsKilled(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", ownWorkflows("  release:\n    steps:\n"+
		"      - { name: first, target: command/note, action: run, with: { text: first } }\n"+
		"      - { name: who, ask: { type: text, prompt: Who } }\n"+
		"      - parallel:\n          - { name: a, target: command/deploy, action: run }\n          - { name: b, target: command/note, action: run, with: { text: \"${steps.who.outputs.value}\" } }\n"+
		"      - { name: last, target: command/note, action: run, with: { text: last } }\n"))
	w.must("apply")
	if r := w.up1x(nil, "run", "release"); r.code != 4 {
		t.Fatalf("run = %d %q, want it to ask", r.code, r.stderr)
	}
	run := runNameOf(w.lastRunOf("release"))
	kill := func() {
		t.Helper()
		if err := syscall.Kill(w.kernelPID(), syscall.SIGKILL); err != nil {
			t.Fatal(err)
		}
	}
	kill()
	if ins := w.inputs(run); len(ins) != 1 || w.runStatus(run)["phase"] != "AwaitingInput" {
		t.Fatalf("after the kernel was killed: %v with %d questions, want it to wait for the one", w.runStatus(run), len(ins))
	}
	w.answer(w.inputs(run)[0].name, "ani")
	waits := func() bool {
		c := w.childRuns(run)
		return phaseOf(c["deploy"]) == "AwaitingInput" && phaseOf(c["note"]) == "Succeeded" && strings.HasSuffix(w.notes(), "ani")
	}
	if !eventually(waits) {
		t.Fatalf("steps = %v, want a to wait for its approval", w.childRuns(run))
	}
	kill()
	if r := w.must("approve", runNameOf(w.childRuns(run)["deploy"])); r.code != 0 {
		t.Fatal(r.stderr)
	}
	if !eventually(func() bool { return w.runStatus(run)["phase"] == "Succeeded" }) {
		t.Fatalf("status = %v, want it Succeeded", w.runStatus(run))
	}
	if w.notes() != "first ani deployed last" || len(w.inputs(run)) != 1 {
		t.Errorf("noted %q after %d questions, want each step once and one question", w.notes(), len(w.inputs(run)))
	}
}

func TestTheGuideToWorkflowsRunsAsItIsWritten(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	yaml := blocks(t, "docs/workflows.md", "yaml")
	const in = ", inputs: { properties: { version: { type: string }, text: { type: string } } } }\n"
	w.write("up1x.yaml", "up1x: 1\nproject: { name: releases }\ncommands:\n  build: { argv: [mkdir, build]"+in+"  test: { argv: [\"true\"] }\n  lint: { argv: [\"true\"] }\n  deploy: { argv: [\"true\"]"+in+
		"  tell: { argv: [\"false\"]"+in+yaml[0]+yaml[1])
	w.must("apply")
	p := w.onTerminal("run", "release", "--with", "version=1.2.0")
	p.sees("Notes for 1.2.0?")
	p.types("faster\n")
	p.sees(question)
	p.types("y\n")
	if code := p.ends(); code != 0 || !strings.Contains(p.screen(), "told: Failed") {
		t.Errorf("run = %d, want it to go on past the message that failed:\n%s", code, p.screen())
	}
	if _, err := os.Stat(filepath.Join(w.ws, "build")); !os.IsNotExist(err) {
		t.Errorf("the folder that finally removes: %v, want it gone", err)
	}
}
