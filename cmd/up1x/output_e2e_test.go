package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"go.yaml.in/yaml/v4"
)

// document returns the one document that r, a command with -o format, printed on standard
// output, and fails the test when it printed anything else.
func document(t *testing.T, format string, r result) (doc map[string]any) {
	t.Helper()
	if r.stderr != "" {
		t.Errorf("the command printed %q on standard error, want nothing", r.stderr)
	}
	var next any
	var err error
	if format == "json" {
		err = json.Unmarshal([]byte(r.stdout), &doc)
	} else {
		dec := yaml.NewDecoder(strings.NewReader(r.stdout))
		if err = dec.Decode(&doc); err == nil && !errors.Is(dec.Decode(&next), io.EOF) {
			err = errors.New("there is another document")
		}
	}
	if err != nil || doc == nil {
		t.Errorf("the command printed %q: %v; want one %s document", r.stdout, err, format)
	}
	return doc
}

func TestWhatAProgramPrintsDoesNotBreakTheDocument(t *testing.T) {
	t.Parallel()
	w := scripted(t, map[string]string{
		"odd":  `printf '{"phase":"odd"}\n---\n'; printf '\377\376 \033[2J\n'; printf -- '---\n}{\377\n' >&2`,
		"odds": `printf '{"phase":"odd"}\n---\n'; printf '\377\376 \033[2J\n'; printf -- '---\n}{\377\n' >&2; exit 3`,
	})
	for _, format := range []string{"json", "yaml"} {
		for name, code := range map[string]int{"odd": 0, "odds": 1} {
			r := w.up1x(nil, "run", "command/"+name, "-o", format)
			if r.code != code {
				t.Errorf("run %s -o %s = %d %q, want %d", name, format, r.code, r.stdout+r.stderr, code)
			}
			log, _ := document(t, format, r)["log"].(string)
			for _, want := range []string{"{\"phase\":\"odd\"}\n---\n", "\ufffd \x1b[2J\n", "---\n}{\ufffd\n"} {
				if !strings.Contains(log, want) {
					t.Errorf("run %s -o %s has the log %q, want %q in it", name, format, log, want)
				}
			}
		}
	}
}

// runAs runs target with -o json and returns what it printed, and fails the test unless it
// ends with code.
func (w *world) runAs(code int, args ...string) (r mcpResult, doc map[string]any) {
	w.t.Helper()
	out := w.up1x(nil, append([]string{"run", "-o", "json"}, args...)...)
	doc = document(w.t, "json", out)
	if err := json.Unmarshal([]byte(out.stdout), &r); err != nil || out.code != code {
		w.t.Errorf("run %v = %d %s, %v; want %d", args, out.code, out.stdout, err, code)
	}
	return r, doc
}

// alike returns v without what differs between two Runs of the same.
func alike(v any) any {
	switch v := v.(type) {
	case []any:
		for i := range v {
			v[i] = alike(v[i])
		}
	case map[string]any:
		delete(v, "run")
		for k := range v {
			v[k] = alike(v[k])
		}
	}
	return v
}

func TestARunIsTheSameOnTheCommandLineAndOverMCP(t *testing.T) {
	t.Parallel()
	w := withFailing(t)
	w.write("up1x.yaml", freeForAgents(t, failingRoot))
	w.must("apply")
	a := w.agent()
	for target, code := range map[string]int{"command/test": 0, "command/broken": 1, "workflow/outer": 1} {
		_, got := w.runAs(code, target)
		var answer struct {
			Result struct{ StructuredContent map[string]any }
		}
		if err := json.Unmarshal(a.line("tools/call", fmt.Sprintf(`,"name":"up1x_run","arguments":{"up1x_target":%q}`, target)), &answer); err != nil {
			t.Fatal(err)
		}
		want := answer.Result.StructuredContent
		if got["run"] == nil || got["target"] != target || len(want) == 0 {
			t.Errorf("run %s = %v, and up1x_run = %v; want the Run of %s in both", target, got, want, target)
		}
		if diff := cmp.Diff(alike(want), alike(got)); diff != "" {
			t.Errorf("run %s -o json differs from up1x_run (-mcp +cli):\n%s", target, diff)
		}
	}
}

func TestARunTellsWhyItsStepsFailedWithoutSecrets(t *testing.T) {
	t.Parallel()
	w := withFailing(t)
	r, doc := w.runAs(1, "workflow/outer")
	if r.Phase != "Failed" || len(r.Steps) != 1 || len(r.Steps[0].Steps) != 2 {
		t.Fatalf("run = %v, want the steps of the step", doc)
	}
	below := r.Steps[0].Steps
	if below[0].Log != "" || below[1].Log != "kaput ***\n" || below[1].Error.Reason != "ExitCode" || below[1].Target != "command/broken" {
		t.Errorf("the steps = %+v, want why the one that failed did", below)
	}
	if strings.Contains(fmt.Sprint(doc), "hunter2") {
		t.Errorf("run printed the value of the Secret: %v", doc)
	}
}

func TestALogOfARunIsCutToItsEnd(t *testing.T) {
	t.Parallel()
	w := scripted(t, map[string]string{"long": "i=10000; while [ $i -lt 14000 ]; do echo $i; i=$((i+1)); done"})
	r, _ := w.runAs(0, "long")
	if len(r.Log) > 16<<10 || len(r.Log) < 16<<10-6 || !strings.HasSuffix(r.Log, "\n13999\n") || !strings.Contains(r.Next, "up1x logs "+r.Run) {
		t.Errorf("run = %d bytes of log and next %q, want the last 16 KiB and how to read the rest", len(r.Log), r.Next)
	}
}

func TestTheLogThatIsNotStoredIsInTheDocument(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\npolicies: [{ name: free, kind: Command, action: run, allow: true }]\n"+
		"commands:\n  gone: { script: 'echo soon gone; exit 3', logs: ephemeral }\n  slow: { script: 'sleep 1' }\n"+
		"workflows:\n  both:\n    steps:\n      - parallel:\n          - { name: gone, target: command/gone, action: run }\n          - { name: slow, target: command/slow, action: run }\n")
	w.must("apply")
	if r, doc := w.runAs(1, "gone"); r.Log != "soon gone\n" {
		t.Errorf("run = %v, want its log", doc)
	}
	if r, doc := w.runAs(1, "both"); len(r.Steps) != 2 || r.Steps[0].Log != "soon gone\n" {
		t.Errorf("run = %v, want the log of its first step", doc)
	}
}

func TestAWorkflowThatAwaitsAnAnswerSaysHowToGiveIt(t *testing.T) {
	t.Parallel()
	w, _ := withSteps(t)
	r, doc := w.runAs(4, "workflow/release")
	if r.Phase != "Running" || len(r.Steps) != 2 || r.Steps[1].Phase != "AwaitingInput" || len(r.Why) == 0 {
		t.Fatalf("run = %v, want the step that awaits an approval, and why", doc)
	}
	if !strings.Contains(r.Next, "up1x approve "+r.Steps[1].Run+".") || strings.Contains(r.Next, "You cannot") || strings.Contains(r.Next, "up1x_get") {
		t.Errorf("next = %q, want the command that answers it, in the words of the command line", r.Next)
	}
}

func TestTheLogsOfARunAndItsStepsAreWholeInTheDocument(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\npolicies: [{ name: free, kind: Command, action: run, allow: true }]\n"+
		"commands:\n  long: { script: 'i=10000; while [ $i -lt 14000 ]; do echo $i; i=$((i+1)); done' }\n  broken: { script: 'echo kaput >&2; exit 3' }\n"+
		"workflows:\n  both:\n    steps:\n      - { name: long, target: command/long, action: run }\n      - { name: broken, target: command/broken, action: run }\n")
	w.must("apply")
	w.up1x(nil, "run", "both")
	for _, format := range []string{"json", "yaml"} {
		doc := document(t, format, w.must("logs", "both", "-o", format))
		list, _ := doc["steps"].([]any)
		if doc["phase"] != "Failed" || doc["target"] != "workflow/both" || len(list) != 2 {
			t.Fatalf("logs -o %s = %v, want the two steps of the Run that failed", format, doc)
		}
		long, _ := list[0].(map[string]any)
		broken, _ := list[1].(map[string]any)
		if log, _ := long["log"].(string); len(log) != 24000 || !strings.HasPrefix(log, "10000\n") || long["next"] != nil {
			t.Errorf("logs -o %s has %d bytes of the step that succeeded and next %v, want all 24000", format, len(log), long["next"])
		}
		if broken["log"] != "kaput\n" || broken["error"] == nil {
			t.Errorf("logs -o %s has the step %v, want its log and why it failed", format, broken)
		}
	}
}
