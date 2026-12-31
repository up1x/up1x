package run_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/store"
)

func TestAnOutputHasTheTypeThatTheCallerWrites(t *testing.T) {
	t.Parallel()
	const v = "tok-0123456789"
	e, w := maskEnv(t, v)
	typed := func(output any, outputs map[string]any) run.Created {
		in := map[string]any{"do": "secret", "refs": []any{ref("cred", "value")}, "outputs": outputs}
		if output != nil {
			in["output"] = output
		}
		return e.invoke(e.start(w, "typed", in))
	}
	list := map[string]any{"type": "array", "items": map[string]any{"type": "integer"}}
	for name, tt := range map[string]struct{ output, value, want any }{
		"a text":               {"string", "12", "12"},
		"a text with a secret": {"string", "key={v}!", "key=" + secret.Marker + "!"},
		"a whole number":       {"integer", json.Number("12"), json.Number("12")},
		"a number":             {"number", json.Number("1.5"), json.Number("1.5")},
		"a bool":               {"boolean", true, true},
		"an object":            {"object", map[string]any{"a": "b"}, map[string]any{"a": "b"}},
		"a schema":             {list, []any{json.Number("1")}, []any{json.Number("1")}},
		"no type":              {nil, "12", "12"},
	} {
		c := typed(tt.output, map[string]any{"value": tt.value})
		wantPhase(t, c, kinds.PhaseSucceeded, "")
		if diff := cmp.Diff(map[string]any{"value": tt.want}, c.Status.Outputs); diff != "" {
			t.Errorf("%s: outputs (-want +got):\n%s", name, diff)
		}
	}

	// The secret begins within the characters that the error shows, and ends after them.
	cut := strings.Repeat("é", 190) + "{v}" + strings.Repeat("z", 5000)
	for name, tt := range map[string]struct {
		output  any
		outputs map[string]any
		want    string
	}{
		"a text of digits":            {"integer", map[string]any{"value": "12"}, `(got string, want integer): "12"`},
		"a schema that does not fit":  {list, map[string]any{"value": []any{"a"}}, `(/0: got string, want integer): "[\"a\"]"`},
		"a secret at the cut":         {"integer", map[string]any{"value": cut}, `): "` + strings.Repeat("é", 190) + secret.Marker + `zzzzzzz..."`},
		"a pattern that quotes it":    {map[string]any{"type": "string", "pattern": "^x"}, map[string]any{"value": cut}, `zzzzzzz..."`},
		"an output that is not there": {"integer", map[string]any{}, "there is no output value"},
	} {
		c := typed(tt.output, tt.outputs)
		wantPhase(t, c, kinds.PhaseFailed, run.ReasonInvalidOutput)
		msg := c.Status.Error.Message
		if !strings.Contains(msg, tt.want) || strings.Contains(msg, "tok-") || utf8.RuneCountInString(msg) > 800 {
			t.Errorf("%s: error = %q, want %q in it, and no more than the start of the value", name, msg, tt.want)
		}
		if c.Status.Outputs != nil {
			t.Errorf("%s: outputs = %v, want none", name, c.Status.Outputs)
		}
	}
}

func TestARunThatAsksForNoTypeIsRefusedBeforeItRuns(t *testing.T) {
	t.Parallel()
	e, w := maskEnv(t, "tok-0123456789")
	res, err := kerneltest.Render(t, e.renderer, render.Input{Object: w.Object, Owners: kerneltest.RootOwned(w.Object)})
	if err != nil {
		t.Fatal(err)
	}
	for _, output := range []any{"text", json.Number("3"), map[string]any{"type": "text"}, map[string]any{"typ": "string"}} {
		err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
			_, err := run.Create(t.Context(), tx, run.Request{
				Target: w, Render: res, Action: "typed", Inputs: map[string]any{"output": output},
				Principal: principal.User("budi"), CreatedBy: "user:budi", Surface: principal.CLI, Direct: true, PolicyDigest: e.set.Digest(),
			})
			return err
		})
		if re, ok := errors.AsType[*run.Error](err); !ok || re.Reason != run.ReasonInvalidInputs || !strings.Contains(re.Message, "input output is not the type of output value") {
			t.Errorf("output %v: create = %v, want InvalidInputs", output, err)
		}
	}
}

// longFiles are flowFiles whose Step has the action brief, which takes a second unless a
// step gives it more, up to a minute.
func longFiles() map[string]string {
	files := flowFiles("")
	files["pkgs/machines/defs/step.yaml"] += "    - name: brief\n      timeout: 1s\n      maxTimeout: 1m\n" +
		"      traits: { effect: write, reversibility: reversible, idempotent: false, privilege: user, runsPrograms: false }\n"
	return files
}

const briefStep = `{"test": {"do": "orchestrate", "steps": [{"id": "one", "target": {"apiVersion": "flows.example.com/v1", "kind": "Step", "name": "b"}, "action": "brief", "timeoutMs": TIMEOUT}]}}`

func TestAStepMayTakeLongerThanItsActionDoesByItself(t *testing.T) {
	t.Parallel()
	e, a := newFlowEnvOf(t, longFiles())
	e.start()
	file := filepath.Join(t.TempDir(), "go")
	e.step("b", `{"do": "wait", "file": "`+file+`"}`)
	parent := e.submit(e.mustFlow(a, strings.Replace(briefStep, "TIMEOUT", "50000", 1)), "run", runOptions{})
	e.waiting(parent)
	child := e.children(parent)[0].Record.Object.Metadata.Name
	e.awaitPhase(child, kinds.PhaseRunning)
	// Without a step, the action has a second, and nobody knows then what became of it.
	e.awaitPhase(e.submit(e.step("c", `{"do": "hang"}`), "brief", runOptions{}), kinds.PhaseAwaitingInput)
	if c := e.get(child); c.Status.Phase != kinds.PhaseRunning {
		t.Fatalf("the step is %s after the timeout of its action, want it Running still", c.Status.Phase)
	}
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	e.awaitPhase(parent, kinds.PhaseSucceeded)
}

func TestAStepThatGivesMoreThanItsActionTakesIsRefused(t *testing.T) {
	t.Parallel()
	e, a := newFlowEnvOf(t, longFiles())
	e.start()
	e.step("b", `{"do": "succeed"}`)
	parent := e.submit(e.mustFlow(a, strings.Replace(briefStep, "TIMEOUT", "61000", 1)), "run", runOptions{})
	c := e.awaitPhase(parent, kinds.PhaseFailed)
	const want = "timeout 1m1s is longer than 1m, the longest that action brief of flows.example.com/Step takes"
	if c.Status.Error.Reason != run.ReasonTimeoutTooLong || !strings.Contains(c.Status.Error.Message, want) || len(e.children(parent)) != 0 {
		t.Errorf("error = %+v, children %d; want %q and no child", c.Status.Error, len(e.children(parent)), want)
	}
	// One that its plugin names is refused before anything is stored, at its place.
	const call = `{"apiVersion": "flows.example.com/v1", "kind": "Step", "name": "b", "action": "brief", "timeoutMs": 61000, "field": "/spec/test/steps/0"}`
	_, err := e.flow(a, principal.User("budi"), `{"test": {"do": "orchestrate", "steps": [], "calls": [`+call+`]}}`)
	if err == nil || !strings.Contains(err.Error(), "/spec/test/steps/0: call 0: "+want) {
		t.Errorf("apply = %v, want %q at the step", err, want)
	}
}
