package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// releaseRoot is a workspace with the commands that the release of the shop
// runs, which only deploy needs approving for, when a Workflow runs it.
const releaseRoot = "up1x: 1\nproject: { name: shop }\n" +
	"policies:\n" +
	"  - { name: steps-run-freely, kind: Command, action: run, when: \"object.metadata.name != 'deploy'\", allow: true }\n" +
	"  - { name: release-needs-approval, kind: Command, action: run, via: orchestrator, when: \"object.metadata.name == 'deploy'\", approve: owner }\n" +
	"commands:\n" +
	"  build: { argv: [sh, -c, 'echo \"build $UP1X_INPUT_TAG\"'], inputs: { type: object, properties: { tag: { type: string } } } }\n" +
	"  deploy: { argv: [sh, -c, 'echo \"deploy $UP1X_INPUT_IMAGE\"'], inputs: { type: object, properties: { image: { type: string } } } }\n" +
	"  tell: { argv: [sh, -c, 'echo \"$UP1X_INPUT_TEXT\"; exit 1'], inputs: { type: object, properties: { text: { type: string } } } }\n" +
	"  check: { argv: [\"true\"] }\n"

// release is the release of the shop: build, a question, deploy, a step
// that never runs, and side by side a message that may fail and a check.
const release = "workflows:\n  release:\n" +
	"    inputs: { properties: { version: { type: string } } }\n" +
	"    steps:\n" +
	"      - { name: build, target: command/build, action: run, with: { tag: \"${inputs.version}\" } }\n" +
	"      - { name: notes, ask: { type: text, prompt: \"Notes for ${inputs.version}?\" } }\n" +
	"      - { name: deploy, target: command/deploy, action: run, with: { image: \"shop:${inputs.version}-${steps.build.outputs.exitCode}\" } }\n" +
	"      - { name: never, target: command/check, action: run, when: false }\n" +
	"      - parallel:\n" +
	"          - { name: tell, target: command/tell, action: run, with: { text: \"Release ${inputs.version}: ${steps.notes.outputs.value}\" }, continueOnError: true }\n" +
	"          - { name: check, target: command/check, action: run }\n" +
	"    outputs: { tell: \"${steps.tell.phase}\", never: \"${steps.never.phase}\", notes: \"${steps.notes.outputs.value}\" }\n" +
	"    onFailure: stop\n" +
	"    timeout: 1h\n"

// childRuns returns the child Runs of the Run named parent, by the name of
// their target.
func (w *world) childRuns(parent string) map[string]map[string]any {
	w.t.Helper()
	var list struct{ Items []map[string]any }
	if err := json.Unmarshal([]byte(w.must("get", "runs", "-o", "json").stdout), &list); err != nil {
		w.t.Fatal(err)
	}
	out := map[string]map[string]any{}
	for _, r := range list.Items {
		spec, _ := r["spec"].(map[string]any)
		if spec["parentRun"] == parent {
			tgt, _ := spec["target"].(map[string]any)
			name, _ := tgt["name"].(string)
			out[name] = r
		}
	}
	return out
}

func runNameOf(r map[string]any) string {
	name, _ := r["metadata"].(map[string]any)["name"].(string)
	return name
}

func phaseOf(r map[string]any) string {
	st, _ := r["status"].(map[string]any)
	p, _ := st["phase"].(string)
	return p
}

func TestTheReleaseOfTheShopAsksWaitsForApprovalAndGoesOnPastAMessageThatFailed(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", releaseRoot+release)
	w.must("apply")

	r := w.up1x(nil, "run", "workflow/release", "--with", "version=v1.2")
	if r.code != 4 {
		t.Fatalf("run = %d %q %q, want 4: awaiting the notes", r.code, r.stdout, r.stderr)
	}
	parent := w.runName(r.stderr)
	parent = runNameOf(w.object("run/" + parent))
	var ins []input
	if !eventually(func() bool { ins = w.inputs(parent); return len(ins) == 1 }) {
		t.Fatalf("Inputs of the Run = %v, want the notes", ins)
	}
	w.answer(ins[0].name, "faster")

	// deploy waits for approval, and the Workflow waits for it with no
	// invoke open.
	var deploy map[string]any
	if !eventually(func() bool {
		deploy = w.childRuns(parent)["deploy"]
		return deploy != nil && phaseOf(deploy) == "AwaitingInput" && len(w.inputs(runNameOf(deploy))) > 0
	}) {
		t.Fatalf("deploy = %v, want it awaiting approval", deploy)
	}
	st := w.runStatus(parent)
	if st["phase"] != "Running" || st["waiting"] == nil {
		t.Errorf("status of the Workflow = %v, want Running and waiting for deploy", st)
	}
	if a := w.up1x(nil, "approve", runNameOf(deploy)); a.code != 0 {
		t.Fatalf("approve = %d %q %q", a.code, a.stdout, a.stderr)
	}
	if !eventually(func() bool { st = w.runStatus(parent); return st["phase"] == "Succeeded" || st["phase"] == "Failed" }) {
		t.Fatalf("status of the Workflow = %v, want it ended", st)
	}
	out, _ := st["outputs"].(map[string]any)
	if st["phase"] != "Succeeded" || out["tell"] != "Failed" || out["never"] != "Skipped" || out["notes"] != "faster" {
		t.Fatalf("status of the Workflow = %v, want Succeeded with tell Failed, never Skipped and the notes", st)
	}

	// Each step is a child Run of its own, judged and recorded as any Run;
	// the step whose when is false has none.
	children := w.childRuns(parent)
	names := make([]string, 0, len(children))
	for n := range children {
		names = append(names, n)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"build", "check", "deploy", "tell"}) {
		t.Errorf("child Runs = %v, want build, check, deploy and tell", names)
	}
	user := os.Getenv("USER")
	for n, c := range children {
		spec := c["spec"].(map[string]any)
		cst := c["status"].(map[string]any)
		if spec["surface"] != "orchestrator" || spec["principal"] != "user:"+user || cst["digest"] == nil || spec["idempotencyKey"] != parent+"/"+n {
			t.Errorf("child Run of %s = %v %v, want its own digest, on the surface orchestrator, for user:%s, with the key of its step", n, spec, cst, user)
		}
	}
	if logs := w.must("logs", runNameOf(children["tell"])).stdout; !strings.Contains(logs, "Release v1.2: faster") {
		t.Errorf("logs of tell = %q, want the version and the notes", logs)
	}
	if logs := w.must("logs", runNameOf(children["deploy"])).stdout; !strings.Contains(logs, "deploy shop:v1.2-0") {
		t.Errorf("logs of deploy = %q, want the image from the outputs of build", logs)
	}
}

func TestAWorkflowIsNoProgramAndTheApplyRefusesWhatWouldMakeItOne(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	step := "      - { name: a, target: command/check, action: run }\n"
	wf := func(lines string) string { return releaseRoot + "workflows:\n  bad:\n" + lines }
	w.write("up1x.yaml", wf("    steps:\n"+step))
	w.must("apply")
	for lines, want := range map[string]string{
		// No loop, no variable, no jump.
		"    while: true\n    steps:\n" + step:                                                           "while",
		"    vars: { count: 1 }\n    steps:\n" + step:                                                    "vars",
		"    steps:\n      - { name: a, target: command/check, action: run, set: { count: 2 } }\n":       "/spec/steps/0",
		"    steps:\n" + step + "      - { goto: a }\n":                                                  "/spec/steps/1",
		"    steps:\n" + step + "      - { name: b, target: command/check, action: run, break: true }\n": "/spec/steps/1",
		// The kind of a target is literal.
		"    steps:\n      - { name: a, target: \"${inputs.kind}/check\", action: run }\n": "written literally",
		// An approval is a Policy.
		"    steps:\n      - { name: a, ask: { type: approval, prompt: Deploy? } }\n": "write a Policy",
		// A step waits for one written before it alone.
		"    steps:\n      - { name: a, target: command/check, action: run, needs: [b] }\n      - { name: b, target: command/check, action: run, needs: [a] }\n": "not written before",
		// Only an idempotent action is retried.
		"    steps:\n      - { name: a, target: command/check, action: run, retry: { max: 2 } }\n": "not idempotent",
		"    onFailure: compensate\n    steps:\n" + step:                                           "/spec/onFailure: value must be 'stop'",
		"    steps:\n      - { name: a, target: command/check, action: run, forEach: [1, 2] }\n":   "/spec/steps/0/forEach: unknown field",
	} {
		w.write("up1x.yaml", wf(lines))
		if r := w.up1x(nil, "apply"); r.code == 0 || !strings.Contains(r.stdout+r.stderr, want) {
			t.Errorf("apply of\n%s= %d %q %q, want it refused saying %q", lines, r.code, r.stdout, r.stderr, want)
		}
	}
}

func TestTheFirstRunOfAWorkflowThatRunsOthersSucceedsRightAfterItsPackageIsInstalled(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", releaseRoot+"workflows:\n"+
		"  outer: { steps: [{ name: middle, target: workflow/middle, action: run }, { name: check, target: command/check, action: run }] }\n"+
		"  middle: { steps: [{ name: inner, target: workflow/inner, action: run }] }\n"+
		"  inner: { steps: [{ name: check, target: command/check, action: run }] }\n")
	w.must("apply")
	if r := w.up1x(nil, "run", "workflow/outer"); r.code != 0 {
		t.Errorf("run = %d %q %q, want it to succeed", r.code, r.stdout, r.stderr)
	}
}

func TestWorkflowsThatRunEachOtherAreRefusedAndAChainEndsWithinTheDepthOfRuns(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	calls := func(name, target string) string {
		return "  " + name + ": { steps: [{ name: " + target + ", target: workflow/" + target + ", action: run }] }\n"
	}
	w.write("up1x.yaml", releaseRoot+"workflows:\n"+calls("ping", "pong")+calls("pong", "ping"))
	if r := w.up1x(nil, "apply"); r.code == 0 || !strings.Contains(r.stderr, "depend on each other in a cycle") {
		t.Errorf("apply = %d %q, want it refused, as they would never end", r.code, r.stderr)
	}
	chain := "workflows:\n  w7: { steps: [{ name: end, target: command/check, action: run }] }\n"
	for i := range 7 {
		chain += calls(fmt.Sprintf("w%d", i), fmt.Sprintf("w%d", i+1))
	}
	w.write("up1x.yaml", releaseRoot+chain)
	w.must("apply")
	r := w.up1x(nil, "run", "workflow/w0")
	if r.code != 1 || !strings.Contains(r.stderr, "at most 5 deep") || len(w.runsOf("check", "run")) != 0 {
		t.Errorf("run = %d %q, want the depth of Runs to stop it before its end", r.code, r.stderr)
	}
}

func TestAWorkflowThatRetriesAnotherTakesAChangeOfItWhileItsStepsAreIdempotent(t *testing.T) {
	t.Parallel()
	const probe = "{ name: read, target: host/local, action: probe }"
	calls := func(name, target string) string {
		return "  " + name + ": { steps: [{ name: call, target: workflow/" + target + ", action: run, retry: { max: 1 } }] }\n"
	}
	for name, callers := range map[string]string{
		"called directly":        calls("b", "c"),
		"called through another": calls("a", "b") + calls("b", "c"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			with := func(description, steps string) {
				w.write("up1x.yaml", releaseRoot+"workflows:\n"+callers+"  c: { outputs: { is: "+description+" }, steps: ["+steps+"] }\n")
			}
			with("first", probe)
			w.must("apply")
			with("second", probe)
			w.must("apply")

			stored := func() any { return w.object("workflow/c")["spec"] }
			before := stored()
			with("third", probe+", { name: tell, target: command/tell, action: run }")
			r := w.up1x(nil, "apply")
			if out := r.stdout + r.stderr; r.code == 0 || !strings.Contains(out, `retries action run of Workflow "c", which is not idempotent`) {
				t.Errorf("apply of a step that is not idempotent = %d %q, want it refused, naming the call of c", r.code, out)
			}
			if after := stored(); !reflect.DeepEqual(after, before) {
				t.Errorf("spec of c = %v, want it as before the apply that was refused: %v", after, before)
			}
		})
	}
}

func TestARedriveKeepsTheAnswerAndTheStepsOfAWorkflowWithinIt(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	customer := "inputs: { type: object, properties: { customer: { type: string } } }"
	w.write("up1x.yaml", releaseRoot+
		"  invoice: { argv: [sh, -c, 'echo \"$UP1X_INPUT_CUSTOMER\" >> invoices'], "+customer+" }\n"+
		"  notify: { argv: [sh, -c, 'test -e mended'] }\n"+
		"workflows:\n"+
		"  bill:\n    inputs: { properties: { customer: { type: string } } }\n    steps:\n"+
		"      - { name: invoice, target: command/invoice, action: run, with: { customer: \"${inputs.customer}\" } }\n"+
		"      - { name: notify, target: command/notify, action: run }\n"+
		"  sell:\n    steps:\n      - { name: who, ask: { type: text, prompt: \"Who buys?\" } }\n"+
		"      - { name: bill, target: workflow/bill, action: run, with: { customer: \"${steps.who.outputs.value}\" } }\n"+
		"    outputs: { who: \"${steps.who.outputs.value}\" }\n")
	w.must("apply")
	r := w.up1x(nil, "run", "workflow/sell")
	if r.code != 4 {
		t.Fatalf("run = %d %q %q, want 4: awaiting the customer", r.code, r.stdout, r.stderr)
	}
	old := runNameOf(w.object("run/" + w.runName(r.stderr)))
	w.answer(w.inputs(old)[0].name, "anna")
	if !eventually(func() bool { return w.runStatus(old)["phase"] == "Failed" }) {
		t.Fatalf("status = %v, want it Failed as nobody was notified", w.runStatus(old))
	}
	w.write("mended", "")
	r = w.must("run", "retry", old)
	again := runNameOf(w.object("run/" + w.runName(r.stderr)))
	if out, _ := w.runStatus(again)["outputs"].(map[string]any); out["who"] != "anna" || len(w.inputs(again)) != 0 {
		t.Errorf("outputs = %v after %d questions, want the answer of before without another", out, len(w.inputs(again)))
	}
	out, err := os.ReadFile(filepath.Join(w.ws, "invoices"))
	if err != nil || string(out) != "anna\n" {
		t.Errorf("invoices = %q %v, want that of anna once", out, err)
	}
}

func TestAStepOfAWorkflowThatNamesWhatDoesNotExistIsWarnedOf(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	entry := func(target string) string {
		return releaseRoot + "workflows:\n  tidy:\n    steps:\n      - { name: look, target: host/local, action: probe }\n      - { name: check, action: run, target: " + target + ", with: { tag: " + target + " } }\n"
	}
	w.write("up1x.yaml", entry("command/build"))
	w.must("apply")
	if r := w.must("check"); strings.Contains(r.stdout, "MissingReference") {
		t.Errorf("check = %q, want nothing missing", r.stdout)
	}
	w.write("up1x.yaml", entry("command/buid"))
	for _, args := range [][]string{{"apply", "--dry-run"}, {"apply"}} {
		if r := w.must(args...); !strings.Contains(r.stdout, "warning: refers to Command/buid, which does not exist; did you mean Command/build?") {
			t.Errorf("%v = %q, want a warning of the target", args, r.stdout)
		}
	}
	lines := strings.Count(strings.Split(w.entry(), "command/buid")[0], "\n") + 1
	if r := w.must("check"); !strings.Contains(r.stdout, fmt.Sprintf("! up1x.yaml:%d:", lines)) || !strings.Contains(unwrapped(r.stdout), "  workflow/tidy refers to Command/buid") || !strings.Contains(r.stdout, "(MissingReference)") {
		t.Errorf("check = %q, want the step at line %d", r.stdout, lines)
	}
}
