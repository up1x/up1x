package main

import (
	"strings"
	"testing"
)

func TestRunTakesTheNameAloneOfWhatIsThereToBeRun(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\npackages: [../../plugins/exec, ../../plugins/flow, ../../plugins/runtime]\n"+
		"policies: [{ name: free, kind: Host, action: exec, allow: true }]\n"+
		"commands:\n  hello:\n    argv: [sh, -c, 'echo \"hello $UP1X_INPUT_WHO\"']\n    inputs: { type: object, properties: { who: { type: string, default: you } } }\n"+
		"  web: { argv: [echo, the command] }\n  twice: { argv: [echo, one] }\n  retry: { argv: [echo, again] }\n"+
		"workflows:\n  twice: { steps: [{ name: one, target: command/twice, action: run }] }\n"+
		"services:\n  web: { backend: process, command: [sleep, \"3600\"] }\n  db: { backend: process, command: [sleep, \"3600\"] }\n")
	w.must("trust")
	w.must("apply")
	for args, want := range map[string]string{
		"hello":                 "hello you\n",
		"hello --with who=budi": "hello budi\n",
		"cmd/hello":             "hello you\n",
		"local -- echo hi":      "hi\n",
		"command/retry":         "again\n",
		// The Service of that name is made real by its converge, not run.
		"web": "the command\n",
	} {
		if r := w.must(append([]string{"run"}, strings.Fields(args)...)...); r.stdout != want {
			t.Errorf("up1x run %s = %q, want %q", args, r.stdout, want)
		}
	}
	runs := w.runs()
	for args, want := range map[string]string{
		"twice": `"twice" names more than one object: command/twice, workflow/twice`,
		"db":    `"db" is not run by its name alone; write its kind too: service/db`,
		"helo":  `nothing to run is named "helo"; did you mean "hello"?`,
		"xyzzy": `nothing to run is named "xyzzy"` + "\n",
		// Without a Run to retry it is the command retry.
		"retry": "up1x run retry",
	} {
		if r := w.up1x(nil, "run", args); r.code != 2 || !strings.Contains(r.stderr, want) {
			t.Errorf("up1x run %s = %d %q, want 2 with %q", args, r.code, r.stderr, want)
		}
	}
	if r := w.up1x(nil, "get", "hello"); r.code != 2 {
		t.Errorf("get hello = %d %q, want a kind asked for", r.code, r.stdout)
	}
	if got := w.runs(); got != runs {
		t.Errorf("%d Runs after what was refused, want still %d", got, runs)
	}
	if r := w.must("get", "svc/db"); !strings.Contains(r.stdout, "db") {
		t.Errorf("get svc/db = %q", r.stdout)
	}
}
