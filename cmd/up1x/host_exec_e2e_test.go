package main

import (
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/object"
)

// hostSteps is a workspace whose Workflow both runs a program on this machine.
const hostSteps = "up1x: 1\nproject: { name: shop }\n" +
	"workflows:\n  both:\n    steps:\n" +
	"      - { name: say, target: host/local, action: exec, with: { args: [echo, mine] } }\n"

func TestExecOfAHostThatAPersonTypesIsNotAskedAbout(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	const ticks = "sources:\n  second: { type: cron, schedule: \"* * * * * *\", timezone: UTC }\n" +
		"triggers:\n  on-second: { source: source/second, run: [{ target: host/local, action: exec, with: { args: [echo, ticked] } }], throttle: { per: \"'all'\", window: 1h } }\n"
	w.write("up1x.yaml", hostSteps)
	w.must("apply")
	if r := w.up1x(nil, "run", "host/local", "--", "echo", "hello"); r.code != 0 || r.stdout != "hello\n" {
		t.Errorf("run = %d %q %q, want it to run at once", r.code, r.stdout, r.stderr)
	}
	if r := w.up1x(nil, "run", "workflow/both"); r.code != 0 {
		t.Errorf("run of a Workflow of a person = %d %q, want its step to run at once", r.code, r.stderr)
	}
	failed := w.up1x(nil, "run", "host/local", "--", "sh", "-c", "exit 3")
	if r := w.up1x(nil, "run", "retry", runName(t, failed.stderr)); failed.code != 1 || r.code != 1 {
		t.Errorf("what fails and its retry = %d and %d %q, want both to run at once", failed.code, r.code, r.stderr)
	}

	// Each of these waits for an approval.
	agent := []string{"UP1X_AGENT=1"}
	theirs := w.up1x(agent, "run", "host/local", "--", "echo", "theirs")
	asked := func(what string, r result) string {
		t.Helper()
		if r.code != 4 || r.stdout != "" {
			t.Fatalf("%s = %d %q %q, want it to wait for an approval", what, r.code, r.stdout, r.stderr)
		}
		run := awaited(t, r)
		w.must("approve", run, "--reject")
		return run
	}
	run := asked("the Run of an agent", theirs)
	asked("the Run of an agent that a person retries", w.up1x(nil, "run", "retry", run))
	asked("the Run of a person that an agent retries", w.up1x(agent, "run", "retry", runName(t, failed.stderr)))
	asked("the Workflow of a person that an agent runs", w.up1x(agent, "run", "workflow/both"))
	asked("exec-root", w.up1x(nil, "run", "host/local", "exec-root", "--", "id"))
	asked("write by an agent", w.up1x(agent, "run", "host/local", "write", "--with", "path=a", "--with", "content=b"))

	w.write("up1x.yaml", hostSteps+ticks)
	w.must("apply")
	w.asks("local")

	// The program of a step comes from who wrote the step last.
	w.write("up1x.yaml", strings.Replace(hostSteps, "mine", "theirs", 1))
	if r := w.up1x(agent, "apply"); r.code != 0 {
		t.Fatalf("apply of an agent = %d %q", r.code, r.stderr)
	}
	asked("a Workflow whose step an agent wrote", w.up1x(nil, "run", "workflow/both"))
	web := object.Object{APIVersion: "flow.up1x.dev/v1alpha1", Kind: "Workflow", Metadata: object.Meta{Name: "web"}, Spec: map[string]any{
		"steps": []any{map[string]any{"name": "say", "target": "host/local", "action": "exec", "with": map[string]any{"args": []any{"id"}}}},
	}}
	if err := w.caller("web").Call(t.Context(), api.MethodApply, api.ApplyParams{Objects: []object.Object{web}}, nil); err != nil {
		t.Fatal(err)
	}
	asked("a Workflow that came through the API", w.up1x(nil, "run", "workflow/web"))

	w.write("up1x.yaml", hostSteps+"traits: [{ kind: Host, action: exec, set: { reversibility: irreversible } }]\n")
	w.must("apply")
	asked("exec that the root file says cannot be undone", w.up1x(nil, "run", "host/local", "--", "true"))
}

func TestTheProfileServeAsksAboutExecOfAHost(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", strings.Replace(hostSteps, "name: shop }", "name: shop, profile: serve }", 1)+
		"---\napiVersion: exec.up1x.dev/v1alpha1\nkind: Host\nmetadata: { name: local }\nspec: {}\n")
	w.must("apply")
	awaited(t, w.up1x(nil, "run", "host/local", "--", "true"))
}

func TestAWorkflowCountsWithWhatAProgramWrites(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("in/three", "a\nb\nc\n")
	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\nworkflows:\n  count:\n    steps:\n"+
		"      - { name: lines, target: host/local, action: exec, timeout: 10m, with: { dir: in, args: [sh, -c, 'wc -l < three'], output: integer } }\n"+
		"      - { name: few, target: host/local, action: exec, when: \"steps.lines.outputs.value > 3\", with: { args: [\"false\"] } }\n"+
		"      - { name: next, target: host/local, action: exec, with: { args: [cat], stdin: { next: \"${steps.lines.outputs.value + 1}\" }, output: { type: object, required: [next], properties: { next: { type: integer } } } } }\n"+
		"      - { name: say, target: host/local, action: exec, with: { args: [sh, -c, 'echo \"$NEXT\"'], env: { NEXT: \"${string(steps.next.outputs.value.next * 2)}\" }, output: string } }\n"+
		"    outputs: { said: \"${steps.say.outputs.value}\", few: \"${steps.few.phase}\" }\n"+
		"  wrong: { steps: [{ name: free, target: host/local, action: exec, with: { args: [echo, not a number], output: integer } }] }\n")
	w.must("apply")
	run := w.object("run/" + runName(t, w.must("run", "workflow/count").stderr))
	outputs, _ := run["status"].(map[string]any)["outputs"].(map[string]any)
	if outputs["said"] != "8" || outputs["few"] != "Skipped" {
		t.Errorf("outputs = %v, want twice one more than the 3 lines", outputs)
	}
	r := w.up1x(nil, "run", "workflow/wrong")
	if want := `step free failed: plugin returned invalid outputs: output value is not what input output asks for (got string, want integer): "not a number"`; r.code != 1 || !strings.Contains(r.stderr, want) {
		t.Errorf("run = %d %q, want %q", r.code, r.stderr, want)
	}
	// Typed by hand, the value is what the command answers.
	if r := w.must("run", "host/local", "--with", "output=integer", "--", "echo", "5"); !strings.Contains(r.stdout, "5") {
		t.Errorf("run with output = %q %q, want the value", r.stdout, r.stderr)
	}
}

func TestTheTimeoutOfAStepIsAtMostWhatItsActionTakes(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	root := func(timeout string) string {
		return "up1x: 1\nproject: { name: shop }\ncommands:\n  tidy: { argv: [\"true\"] }\nworkflows:\n  long:\n    steps:\n" +
			"      - { name: a, target: command/tidy, action: run, timeout: 24h }\n" +
			"      - name: b\n        target: host/local\n        action: exec\n        timeout: " + timeout + "\n        with: { args: [\"true\"] }\n"
	}
	w.write("up1x.yaml", root("24h"))
	w.must("apply")
	if r := w.must("run", "workflow/long"); !strings.Contains(r.stderr, "Succeeded") {
		t.Errorf("run = %q", r.stderr)
	}
	w.write("up1x.yaml", root("25h"))
	const want = "timeout 25h is longer than 24h, the longest that action exec of exec.up1x.dev/Host takes"
	if r := w.up1x(nil, "apply"); r.code == 0 || !strings.Contains(r.stderr, "up1x.yaml:9:") || !strings.Contains(r.stderr, want) {
		t.Errorf("apply = %d %q %q, want %q at the line of the step", r.code, r.stdout, r.stderr, want)
	}
}

func TestTwoProgramsRunOnAHostAtOnce(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	step := func(name, mine, other string) string {
		return "          - { name: " + name + ", target: host/local, action: exec, with: { args: [sh, -c, 'touch " + mine + "; while [ ! -e " + other + " ]; do sleep 0.1; done'] } }\n"
	}
	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\nworkflows:\n  meet:\n    steps:\n      - parallel:\n"+step("a", "a", "b")+step("b", "b", "a")+"    timeout: 1m\n")
	w.must("apply")
	if r := w.up1x(nil, "run", "workflow/meet"); r.code != 0 {
		t.Errorf("run = %d %q %q, want each to see the other", r.code, r.stdout, r.stderr)
	}
}
