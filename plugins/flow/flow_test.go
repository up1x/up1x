package flow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/up1x/up1x/sdk"
)

// spec decodes the spec of a Workflow from JSON, with numbers as the SDK
// decodes them.
func spec(t *testing.T, s string) sdk.Object {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		t.Fatal(err)
	}
	return sdk.Object{APIVersion: "flow.up1x.dev/v1alpha1", Kind: kindWorkflow, Metadata: map[string]any{"name": "release"}, Spec: m}
}

func wantProblem(t *testing.T, o sdk.Object, field, msg string) {
	t.Helper()
	_, ps := compile(o)
	if !slices.ContainsFunc(ps, func(p sdk.Problem) bool { return p.Field == field && strings.Contains(p.Message, msg) }) {
		t.Errorf("problems = %v, want one at %s saying %q", ps, field, msg)
	}
}

// release is the release of the shop, as a Workflow.
const release = `{
  "inputs": {"properties": {"version": {"type": "string"}}},
  "steps": [
    {"name": "build", "target": "command/build", "action": "run", "with": {"tag": "${inputs.version}"}, "retry": {"max": 2}},
    {"name": "notes", "ask": {"type": "text", "prompt": "Notes for ${inputs.version}?"}},
    {"name": "deploy", "target": "command/deploy", "action": "run", "with": {"image": "${steps.build.outputs.image}"}},
    {"parallel": [
      {"name": "tell", "target": "command/tell", "action": "run", "with": {"text": "${inputs.version}: ${steps.notes.outputs.value}"}, "continueOnError": true},
      {"name": "check", "target": "command/check", "action": "run"}
    ]}
  ],
  "outputs": {"url": "${steps.deploy.outputs.url}"}
}`

func TestAWorkflowNamesACallForEachStepThatRunsAnAction(t *testing.T) {
	t.Parallel()
	got := calls(spec(t, release))
	want := []sdk.StaticCall{
		{Target: "command/build", Action: "run", Retry: true, Field: "/spec/steps/0"},
		{Target: "command/deploy", Action: "run", Field: "/spec/steps/2"},
		{Target: "command/tell", Action: "run", Field: "/spec/steps/3/parallel/0"},
		{Target: "command/check", Action: "run", Field: "/spec/steps/3/parallel/1"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("calls = %v, want %v", got, want)
	}
	got = calls(spec(t, `{"steps": [{"name": "a", "target": "command/a", "action": "run", "timeout": "2h"}]}`))
	if len(got) != 1 || got[0].TimeoutMs != 7200000 {
		t.Errorf("calls = %v, want the timeout of the step, which the kernel holds against its action", got)
	}
}

func TestATargetWrittenAsATemplateIsRefused(t *testing.T) {
	t.Parallel()
	wantProblem(t, spec(t, `{"steps": [{"name": "a", "target": "${inputs.kind}/web", "action": "run"}]}`), "/spec/steps/0/target", "written literally")
	wantProblem(t, spec(t, `{"steps": [{"name": "a", "target": "command/${inputs.name}", "action": "run"}]}`), "/spec/steps/0/target", "written literally")
	wantProblem(t, spec(t, `{"steps": [{"name": "a", "target": "command/x", "action": "${inputs.action}"}]}`), "/spec/steps/0/action", "written literally")
	wantProblem(t, spec(t, `{"steps": [{"name": "a", "target": "build", "action": "run"}]}`), "/spec/steps/0/target", "<kind>/<name>")
}

func TestAnAskForAnApprovalIsRefused(t *testing.T) {
	t.Parallel()
	wantProblem(t, spec(t, `{"steps": [{"name": "ok", "ask": {"type": "approval", "prompt": "Deploy?"}}]}`), "/spec/steps/0/ask/type", "write a Policy")
	wantProblem(t, spec(t, `{"steps": [{"name": "ok", "ask": {"type": "choice", "prompt": "Which?"}}]}`), "/spec/steps/0/ask/options", "lists its options")
	wantProblem(t, spec(t, `{"steps": [{"name": "ok", "ask": {"type": "text", "prompt": "Why?"}, "target": "command/x", "action": "run"}]}`), "/spec/steps/0", "not both")
}

func TestStepsThatNeedEachOtherInACycleAreRefused(t *testing.T) {
	t.Parallel()
	wantProblem(t, spec(t, `{"steps": [
		{"name": "a", "target": "command/a", "action": "run", "needs": ["b"]},
		{"name": "b", "target": "command/b", "action": "run", "needs": ["a"]}]}`), "/spec/steps", "a, b depend on each other in a cycle")
	// A step that reads one written after it depends on it, and that one on
	// the step before it.
	wantProblem(t, spec(t, `{"steps": [
		{"name": "a", "target": "command/a", "action": "run", "with": {"x": "${steps.b.outputs.y}"}},
		{"name": "b", "target": "command/b", "action": "run"}]}`), "/spec/steps", "cycle")
	wantProblem(t, spec(t, `{"steps": [{"name": "a", "target": "command/a", "action": "run", "needs": ["a"]}]}`), "/spec/steps/0", "depends on itself")
	wantProblem(t, spec(t, `{"steps": [{"name": "a", "target": "command/a", "action": "run", "needs": ["nope"]}]}`), "/spec/steps/0", "step nope, which there is not")
}

func TestExpressionsReadOnlyInputsAndTheOutputsAndPhaseOfSteps(t *testing.T) {
	t.Parallel()
	for expr, want := range map[string]string{
		"${steps.a.outputs.x}":     "",
		"${steps.a.phase}":         "",
		"${steps['a'].outputs}":    "",
		"${inputs.version}":        "",
		"${steps.a.status}":        "has no field status",
		"${steps.a}":               "not steps.a itself",
		"${steps}":                 "with the name of a step written literally",
		"${steps[inputs.s].phase}": "with the name of a step written literally",
		"${vars.x}":                "undeclared reference to 'vars'",
		"${steps.nope.phase}":      "step nope, which there is not",
	} {
		o := spec(t, `{"steps": [{"name": "a", "target": "command/a", "action": "run"}, {"name": "b", "target": "command/b", "action": "run", "with": {"x": "`+expr+`"}}]}`)
		_, ps := compile(o)
		switch {
		case want == "" && len(ps) > 0:
			t.Errorf("%s: problems = %v, want none", expr, ps)
		case want != "" && !slices.ContainsFunc(ps, func(p sdk.Problem) bool { return strings.Contains(p.Message, want) }):
			t.Errorf("%s: problems = %v, want one saying %q", expr, ps, want)
		}
	}
}

func TestWhatIsNotSupportedYetIsRefused(t *testing.T) {
	t.Parallel()
	wantProblem(t, spec(t, `{"onFailure": "compensate", "steps": [{"name": "a", "target": "command/a", "action": "run"}]}`), "/spec/onFailure", "not supported yet")
	wantProblem(t, spec(t, `{"steps": [{"name": "a", "target": "command/a", "action": "run", "forEach": "${inputs.hosts}"}]}`), "/spec/steps/0/forEach", "not supported yet")
	wantProblem(t, spec(t, `{"steps": [{"name": "a", "target": "workflow/release", "action": "run"}]}`), "/spec/steps/0/target", "never runs itself")
}

// fakeKernel runs the child Runs of a Workflow as phases says, by key, and
// keeps the checkpoint.
type fakeKernel struct {
	phases     map[string]string // by key; Succeeded when missing
	errs       map[string]error  // by key: run/create refuses
	outputs    map[string]map[string]any
	created    []string // the keys asked for, in order
	checkpoint map[string]any
	inputs     []sdk.InputRequest
}

func (k *fakeKernel) CreateRun(_ context.Context, n sdk.NewRun) (sdk.CreatedRun, error) {
	k.created = append(k.created, n.IdempotencyKey)
	if err := k.errs[n.IdempotencyKey]; err != nil {
		return sdk.CreatedRun{}, err
	}
	phase := k.phases[n.IdempotencyKey]
	if phase == "" {
		phase = "Succeeded"
	}
	out := k.outputs[n.IdempotencyKey]
	if out == nil {
		out = map[string]any{"in": n.Inputs}
	}
	return sdk.CreatedRun{Run: sdk.Object{Metadata: map[string]any{"name": "child-" + n.IdempotencyKey}, Status: map[string]any{"phase": phase, "outputs": out}}}, nil
}

func (k *fakeKernel) SaveCheckpoint(_ context.Context, cp map[string]any) error {
	b, _ := json.Marshal(cp)
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.UseNumber()
	return dec.Decode(&k.checkpoint)
}

func (k *fakeKernel) RequestInput(_ context.Context, in sdk.InputRequest) (string, error) {
	k.inputs = append(k.inputs, in)
	return "in-" + in.Prompt, nil
}

// invoke runs one invoke of the Workflow o on k with answers.
func (k *fakeKernel) invoke(t *testing.T, o sdk.Object, inputs, answers map[string]any) (*sdk.Result, error) {
	t.Helper()
	wf, ps := compile(o)
	if len(ps) > 0 {
		t.Fatal(ps)
	}
	x := &runner{k: k, run: "r", inputs: inputs, answers: answers, now: time.Now()}
	return x.do(t.Context(), wf, k.checkpoint)
}

func wantCode(t *testing.T, err error, code int) *sdk.Error {
	t.Helper()
	e, ok := errors.AsType[*sdk.Error](err)
	if !ok || e.Code != code {
		t.Fatalf("err = %v, want code %d", err, code)
	}
	return e
}

func TestTheReleaseAsksWaitsAndGoesOnPastAStepThatMayFail(t *testing.T) {
	t.Parallel()
	k := &fakeKernel{
		phases:  map[string]string{"r/deploy": "Running", "r/tell": "Failed"},
		outputs: map[string]map[string]any{"r/build": {"image": "shop:1.2"}, "r/deploy": {"url": "https://shop"}},
	}
	o := spec(t, release)
	in := map[string]any{"version": "1.2"}
	_, err := k.invoke(t, o, in, nil)
	_ = wantCode(t, err, sdk.CodeAwaitingInput)
	if len(k.inputs) != 1 || k.inputs[0].Prompt != "Notes for 1.2?" || k.inputs[0].Type != askText {
		t.Fatalf("inputs = %v, want the question of notes", k.inputs)
	}
	_, err = k.invoke(t, o, in, map[string]any{"in-Notes for 1.2?": "faster"})
	e := wantCode(t, err, sdk.CodeWaiting)
	if runs := e.Details.(map[string]any)["runs"]; !slices.Equal(runs.([]string), []string{"child-r/deploy"}) {
		t.Errorf("waiting for %v, want child-r/deploy", runs)
	}
	k.phases["r/deploy"] = "Succeeded"
	res, err := k.invoke(t, o, in, map[string]any{"in-Notes for 1.2?": "faster"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Outputs["url"] != "https://shop" {
		t.Errorf("outputs = %v, want the url of deploy", res.Outputs)
	}
	if len(k.inputs) != 1 {
		t.Errorf("asked %d times, want once", len(k.inputs))
	}
	tell := slices.Index(k.created, "r/tell")
	if tell < 0 || !slices.Contains(k.created[tell:], "r/check") {
		t.Errorf("runs asked for = %v, want tell and check after deploy", k.created)
	}
}

func TestAStepWhoseWhenIsFalseIsSkippedWithoutARun(t *testing.T) {
	t.Parallel()
	k := &fakeKernel{}
	o := spec(t, `{"steps": [
		{"name": "a", "target": "command/a", "action": "run", "when": false},
		{"name": "b", "target": "command/b", "action": "run", "when": "steps.a.phase == 'Skipped'"},
		{"name": "c", "target": "command/c", "action": "run", "when": "steps.b.phase != 'Succeeded'"}],
		"outputs": {"a": "${steps.a.phase}"}}`)
	res, err := k.invoke(t, o, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(k.created, []string{"r/b"}) || res.Outputs["a"] != "Skipped" {
		t.Errorf("runs = %v, outputs %v, want only b and a Skipped", k.created, res.Outputs)
	}
}

func TestAFailedStepStopsTheWorkflowOnceTheStepsRunningEnd(t *testing.T) {
	t.Parallel()
	k := &fakeKernel{phases: map[string]string{"r/b": "Running", "r/c": "Running"}}
	o := spec(t, `{"steps": [
		{"name": "a", "target": "command/a", "action": "run"},
		{"parallel": [{"name": "b", "target": "command/b", "action": "run"}, {"name": "c", "target": "command/c", "action": "run"}]},
		{"name": "d", "target": "command/d", "action": "run"}]}`)
	_, err := k.invoke(t, o, nil, nil)
	_ = wantCode(t, err, sdk.CodeWaiting)
	k.phases["r/b"] = "Failed"
	_, err = k.invoke(t, o, nil, nil)
	_ = wantCode(t, err, sdk.CodeWaiting)
	k.phases["r/c"] = "Succeeded"
	_, err = k.invoke(t, o, nil, nil)
	e := wantCode(t, err, sdk.CodeInternalError)
	if e.Reason != "StepFailed" || !strings.Contains(e.Message, "step b failed") || !slices.Equal(e.Details.(map[string]any)["succeeded"].([]any), []any{"a", "c"}) {
		t.Errorf("error = %v %v, want b failed after a and c succeeded", e, e.Details)
	}
	if slices.Contains(k.created, "r/d") {
		t.Errorf("runs = %v, want no d after b failed", k.created)
	}
}

func TestAStepThatFailsIsRetriedWithANewKeyAfterItsBackoff(t *testing.T) {
	t.Parallel()
	k := &fakeKernel{phases: map[string]string{"r/a": "Failed", "r/a/1": "Failed"}}
	o := spec(t, `{"steps": [{"name": "a", "target": "command/a", "action": "run", "retry": {"max": 2, "backoff": "1ms"}}]}`)
	for range 2 {
		_, err := k.invoke(t, o, nil, nil)
		e := wantCode(t, err, sdk.CodeWaiting)
		if e.Details.(map[string]any)["wakeAt"] == nil {
			t.Fatalf("details = %v, want a wakeAt", e.Details)
		}
		time.Sleep(2 * time.Millisecond)
	}
	if _, err := k.invoke(t, o, nil, nil); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(slices.Compact(k.created), []string{"r/a", "r/a/1", "r/a/2"}) {
		t.Errorf("runs = %v, want a, a/1 and a/2", k.created)
	}
}

func TestAChoiceAsksWithItsOptions(t *testing.T) {
	t.Parallel()
	k := &fakeKernel{}
	o := spec(t, `{"steps": [{"name": "env", "ask": {"type": "choice", "prompt": "Where?", "options": ["staging", "prod"]}}], "outputs": {"env": "${steps.env.outputs.value}"}}`)
	_, err := k.invoke(t, o, nil, nil)
	_ = wantCode(t, err, sdk.CodeAwaitingInput)
	if enum := k.inputs[0].Schema["enum"]; !slices.Equal(enum.([]any), []any{"staging", "prod"}) {
		t.Errorf("schema = %v, want the options as enum", k.inputs[0].Schema)
	}
	res, err := k.invoke(t, o, nil, map[string]any{"in-Where?": "prod"})
	if err != nil || res.Outputs["env"] != "prod" {
		t.Errorf("outputs = %v %v, want prod", res, err)
	}
}

func TestAStepThatFailedIsLearnedBeforeANewStepStarts(t *testing.T) {
	t.Parallel()
	k := &fakeKernel{phases: map[string]string{"r/a": "Running", "r/q": "Running"}}
	o := spec(t, `{"steps": [
		{"name": "a", "target": "command/a", "action": "run"},
		{"name": "p", "target": "command/p", "action": "run", "needs": ["a"]},
		{"name": "q", "target": "command/q", "action": "run", "needs": []}]}`)
	_, err := k.invoke(t, o, nil, nil)
	_ = wantCode(t, err, sdk.CodeWaiting)
	k.phases["r/a"], k.phases["r/q"] = "Succeeded", "Failed"
	_, err = k.invoke(t, o, nil, nil)
	if e := wantCode(t, err, sdk.CodeInternalError); e.Reason != "StepFailed" || slices.Contains(k.created, "r/p") {
		t.Errorf("error = %v, runs %v, want q failed and no p", e, k.created)
	}
}

func TestAStepWhoseExpressionOrRunFailsFailsOnceTheOthersEnd(t *testing.T) {
	t.Parallel()
	for name, failing := range map[string]string{
		"expression": `{"name": "a", "target": "command/a", "action": "run", "with": {"x": "${inputs.nope}"}}`,
		"refusal":    `{"name": "a", "target": "command/a", "action": "run"}`,
	} {
		k := &fakeKernel{phases: map[string]string{"r/b": "Running"}, errs: map[string]error{"r/a": &sdk.Error{Code: -32018, Reason: "StepChanged", Message: "changed"}}}
		o := spec(t, `{"steps": [{"parallel": [{"name": "b", "target": "command/b", "action": "run"}, `+failing+`]}]}`)
		_, err := k.invoke(t, o, nil, nil)
		_ = wantCode(t, err, sdk.CodeWaiting)
		k.phases["r/b"] = "Succeeded"
		_, err = k.invoke(t, o, nil, nil)
		e := wantCode(t, err, sdk.CodeInternalError)
		d, _ := e.Details.(map[string]any)
		if e.Reason != "StepFailed" || !slices.Equal(d["failed"].([]any), []any{"a"}) || !slices.Equal(d["succeeded"].([]any), []any{"b"}) {
			t.Errorf("%s: error = %v %v, want a failed and b succeeded", name, e, e.Details)
		}
	}
}

func TestExpressionsOfStepsHaveTheFunctionsOnText(t *testing.T) {
	t.Parallel()
	k := &fakeKernel{outputs: map[string]map[string]any{"r/a": {"value": " 12 kB\n"}}}
	o := spec(t, `{"steps": [
		{"name": "a", "target": "command/a", "action": "run"},
		{"name": "b", "target": "command/b", "action": "run", "when": "steps.a.outputs.value.trim().split(' ')[1].lowerAscii() == 'kb'",
			"with": {"size": "${steps.a.outputs.value.trim().split(' ')[0]}", "name": "${inputs.name.replace('.', '-')}"}}],
		"outputs": {"b": "${steps.b.outputs}"}}`)
	res, err := k.invoke(t, o, map[string]any{"name": "v1.2"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(res.Outputs["b"]); got != "map[in:map[name:v1-2 size:12]]" {
		t.Errorf("step b ran with %s", got)
	}

	k = &fakeKernel{}
	_, err = k.invoke(t, spec(t, `{"steps": [{"name": "a", "target": "command/a", "action": "run", "with": {"x": "${inputs.text.replace('a', inputs.text)}"}}]}`),
		map[string]any{"text": strings.Repeat("a", 200_000)}, nil)
	if e := wantCode(t, err, sdk.CodeInternalError); !strings.Contains(e.Message, "cost limit exceeded") || len(k.created) > 0 {
		t.Errorf("error = %v and runs = %v, want the cost limit and no Run", e, k.created)
	}
}

func TestAQuestionIsAskedOnlyWhenNothingElseRuns(t *testing.T) {
	t.Parallel()
	k := &fakeKernel{phases: map[string]string{"r/b": "Running"}}
	o := spec(t, `{"steps": [{"parallel": [{"name": "q", "ask": {"type": "text", "prompt": "Why?"}}, {"name": "b", "target": "command/b", "action": "run"}]}]}`)
	_, err := k.invoke(t, o, nil, nil)
	_ = wantCode(t, err, sdk.CodeWaiting)
	if len(k.inputs) != 0 {
		t.Fatalf("inputs = %v, want none while b runs", k.inputs)
	}
	k.phases["r/b"] = "Succeeded"
	_, err = k.invoke(t, o, nil, nil)
	_ = wantCode(t, err, sdk.CodeAwaitingInput)
	if res, err := k.invoke(t, o, nil, map[string]any{"in-Why?": "because"}); err != nil || len(k.inputs) != 1 {
		t.Errorf("result = %v %v, inputs %v, want it done after one question", res, err, k.inputs)
	}

	// After a step failed, nothing is asked.
	k = &fakeKernel{phases: map[string]string{"r/b": "Failed"}}
	_, err = k.invoke(t, o, nil, nil)
	if e := wantCode(t, err, sdk.CodeInternalError); e.Reason != "StepFailed" || len(k.inputs) != 0 {
		t.Errorf("error = %v, inputs %v, want b failed and no question", e, k.inputs)
	}
}

func TestAWorkflowEndsAsItsStepsWentInTheOrderTheyStarted(t *testing.T) {
	t.Parallel()
	type want struct {
		failed, succeeded []any
		runs              []string
	}
	for _, c := range []struct {
		name, steps string
		phases      map[string]string
		want        want
	}{
		{
			"failed first", `[{"parallel": [{"name": "a", "target": "command/a", "action": "run"}, {"name": "b", "target": "command/b", "action": "run"}]}, {"name": "c", "target": "command/c", "action": "run"}]`,
			map[string]string{"r/a": "Failed"},
			want{[]any{"a"}, []any{}, []string{"r/a"}},
		},
		{
			"failed last", `[{"parallel": [{"name": "b", "target": "command/b", "action": "run"}, {"name": "a", "target": "command/a", "action": "run"}]}, {"name": "c", "target": "command/c", "action": "run"}]`,
			map[string]string{"r/a": "Failed"},
			want{[]any{"a"}, []any{"b"}, []string{"r/b", "r/a"}},
		},
		{
			"retries used up", `[{"name": "a", "target": "command/a", "action": "run", "retry": {"max": 1}}]`,
			map[string]string{"r/a": "Failed", "r/a/1": "Failed"},
			want{[]any{"a"}, []any{}, []string{"r/a", "r/a/1"}},
		},
		{
			"retries used up, may fail", `[{"name": "a", "target": "command/a", "action": "run", "retry": {"max": 1}, "continueOnError": true}, {"name": "b", "target": "command/b", "action": "run"}]`,
			map[string]string{"r/a": "Failed", "r/a/1": "Failed"},
			want{nil, nil, []string{"r/a", "r/a/1", "r/b"}},
		},
		{
			"needs a skipped step", `[{"name": "a", "target": "command/a", "action": "run", "when": false}, {"name": "b", "target": "command/b", "action": "run", "needs": ["a"]}]`,
			nil,
			want{nil, nil, []string{"r/b"}},
		},
	} {
		k := &fakeKernel{phases: c.phases}
		_, err := k.invoke(t, spec(t, `{"steps": `+c.steps+`}`), nil, nil)
		if c.want.failed == nil {
			if err != nil {
				t.Errorf("%s: err = %v, want the Workflow done", c.name, err)
			}
		} else {
			e := wantCode(t, err, sdk.CodeInternalError)
			d, _ := e.Details.(map[string]any)
			if !slices.Equal(d["failed"].([]any), c.want.failed) || !slices.Equal(d["succeeded"].([]any), c.want.succeeded) {
				t.Errorf("%s: details = %v, want failed %v and succeeded %v", c.name, d, c.want.failed, c.want.succeeded)
			}
		}
		if got := slices.Compact(k.created); !slices.Equal(got, c.want.runs) {
			t.Errorf("%s: runs = %v, want %v", c.name, got, c.want.runs)
		}
	}
}

func TestAStepTimeoutIsWholeMillisecondsWithinAWeek(t *testing.T) {
	t.Parallel()
	for timeout, want := range map[string]string{"10m": "", "500us": "whole milliseconds", "169h": "at most", "0s": "not a duration"} {
		_, ps := compile(spec(t, `{"steps": [{"name": "a", "target": "command/a", "action": "run", "timeout": "`+timeout+`"}]}`))
		if (want == "") != (len(ps) == 0) || want != "" && !strings.Contains(ps[0].Message, want) {
			t.Errorf("timeout %s: problems = %v, want %q", timeout, ps, want)
		}
	}
}
