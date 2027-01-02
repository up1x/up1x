package main

import (
	"fmt"
	"os"
	"os/user"
	"strings"
	"testing"
	"time"
)

// byAgents returns the field by of a Policy for the agents of this user.
func byAgents(t *testing.T) string {
	t.Helper()
	u, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	return "by: \"agent:" + u.Username + "\", "
}

// freeForAgents returns root with what lets the agents of this user run any Command: an
// allow frees an agent only when it names the agent.
func freeForAgents(t *testing.T, root string) string {
	t.Helper()
	const free = "{ name: free, kind: Command, action: run, "
	if !strings.Contains(root, free) {
		t.Fatal("the workspace has no Policy free")
	}
	by := byAgents(t)
	return strings.Replace(root, free, "{ name: app, kind: App, action: go, "+by+"allow: true }, "+free+by, 1)
}

func TestAnAgentOverMCPLearnsWhatARunPrintedAndWhyAStepFailed(t *testing.T) {
	t.Parallel()
	w := withFailing(t)
	w.write("up1x.yaml", strings.NewReplacer("commands:\n", "apps: { shop: {} }\ncommands:\n"+
		"  lines: { script: 'echo one; echo two' }\n"+
		"  json: { argv: [echo, '{\"phase\":\"Failed\"}'] }\n"+
		"  long: { script: 'i=10000; while [ $i -lt 14000 ]; do echo $i; i=$((i+1)); done' }\n").Replace(freeForAgents(t, failingRoot)))
	w.up1x(nil, "apply") // The Service of the App does not start.
	a := w.agent()

	for target, want := range map[string]string{"lines": "one\ntwo\n", "json": "{\"phase\":\"Failed\"}\n"} {
		if r := a.call("up1x_run", `{"up1x_target":"command/`+target+`"}`); r.Phase != "Succeeded" || r.Log != want || r.Next != "" {
			t.Errorf("up1x_run of command/%s = %+v, want the log %q and no next", target, r, want)
		}
	}
	r := a.call("up1x_run", `{"up1x_target":"command/broken"}`)
	if r.Phase != "Failed" || r.Log != "kaput ***\n" || r.Error.Message != "sh exited with exit code 3" {
		t.Errorf("up1x_run of a Command that fails = %+v, want what it wrote", r)
	}
	r = a.call("up1x_run", `{"up1x_target":"command/long"}`)
	if len(r.Log) > 16<<10 || len(r.Log) < 16<<10-6 || len(r.Log)%6 != 0 || !strings.HasSuffix(r.Log, "\n13999\n") ||
		!strings.Contains(r.Next, "up1x_get run/"+r.Run+" and the subresource logs") {
		t.Errorf("up1x_run of a Command that prints 24000 bytes = %d bytes from %.12q, next %q; want whole lines and how to read the others", len(r.Log), r.Log, r.Next)
	}

	// told says how the steps of a Run ended, and what those that failed wrote.
	var told func(steps []mcpResult) string
	told = func(steps []mcpResult) (out string) {
		for _, s := range steps {
			if s.Run == "" {
				t.Errorf("the step %+v names no Run", s)
			}
			out += fmt.Sprintf("%s %s %q %q (%s);", s.Target, s.Phase, s.Log, s.Error.Message, told(s.Steps))
		}
		return out
	}
	const ci = `command/test Succeeded "" "" ();command/broken Failed "kaput ***\n" "sh exited with exit code 3" ();`
	runs := map[string]mcpResult{}
	for target, want := range map[string]string{
		`workflow/ci`:            ci,
		`workflow/outer`:         `workflow/ci Failed "" "step broken failed: sh exited with exit code 3; the steps that succeeded: [test]" (` + ci + `);`,
		`app/shop","action":"go`: `command/shop-cmd Failed "kaput\n" "sh exited with exit code 7" ();`,
		`workflow/both`:          ``,
		`workflow/tells`:         ``,
	} {
		r := a.call("up1x_run", `{"up1x_target":"`+target+`"}`)
		got := told(r.Steps)
		if r.Phase != "Failed" || strings.Contains(fmt.Sprintf("%+v", r), "hunter2") || want != "" && got != want {
			t.Errorf("up1x_run of %s = %+v with the steps\n%s, want\n%s", target, r, got, want)
		}
		runs[target] = r
	}
	for _, want := range []string{`command/broken Failed "kaput ***\n"`, `command/worse Failed "worse\n"`} {
		if got := told(runs["workflow/both"].Steps); len(runs["workflow/both"].Steps) != 2 || !strings.Contains(got, want) {
			t.Errorf("the steps side by side = %s, want %s", got, want)
		}
	}
	outer := runs["workflow/outer"]
	if got := a.call("up1x_get", `{"up1x_target":"run/`+outer.Run+`"}`); told(got.Steps) != told(outer.Steps) || got.Status.Phase != "Failed" {
		t.Errorf("up1x_get = %+v, want the steps of %+v", got, outer)
	}
	list := a.call("up1x_get", `{"up1x_target":"run/`+runs["workflow/ci"].Run+`","subresource":"runs"}`).Items
	if steps := runs["workflow/ci"].Steps; len(steps) != 2 || len(list) != 2 || list[0].Run != steps[0].Run || list[1].Run != steps[1].Run || list[0].Step != "test" {
		t.Errorf("the runs of a Run = %v, want its steps %v", list, steps)
	}

	_, message := a.refused("up1x_run", `{"target":"command/lines"}`)
	if want := "up1x_run has no argument target; it takes up1x_target, action, inputs, up1x_dry_run"; message != want {
		t.Errorf("up1x_run with a wrong argument = %q, want %q", message, want)
	}
}

func TestAnAgentOverMCPWaitsForARunOfAnother(t *testing.T) {
	t.Parallel()
	w, gate := withSteps(t)
	a := w.agent()
	started := func(command, step string) string {
		go w.up1x(nil, "run", command)
		if !eventually(func() bool {
			runs := w.runsOf(step, "run")
			return len(runs) > 0 && phaseOf(runs[len(runs)-1]) == "Running"
		}) {
			t.Fatalf("%s does not run", step)
		}
		return runNameOf(w.lastRunOf(command))
	}
	get := func(run, more string) (mcpResult, time.Duration) {
		from := time.Now()
		return a.call("up1x_get", `{"up1x_target":"run/`+run+`"`+more+`}`), time.Since(from)
	}
	run := started("held", "slow")
	if r, took := get(run, `,"wait":1`); took < time.Second || r.Status.Phase != "Running" || !strings.Contains(r.Next, "wait 50") {
		t.Errorf("up1x_get that waits a second = %+v after %s, want the Run still Running and next to say wait", r, took)
	}
	opened := make(chan error, 1)
	time.AfterFunc(time.Second, func() { opened <- os.WriteFile(gate, nil, 0o600) })
	if r, took := get(run, `,"wait":50`); took > 30*time.Second || r.Status.Phase != "Succeeded" || len(r.Steps) != 1 || r.Steps[0].Phase != "Succeeded" {
		t.Errorf("up1x_get that waits = %+v after %s, want the end of the Run once it comes", r, took)
	}
	if err := <-opened; err != nil {
		t.Fatal(err)
	}
	// One that awaits a person, here through its step, is not waited for.
	w.awaited(w.up1x(nil, "run", "release"))
	if r, took := get(runNameOf(w.lastRunOf("release")), `,"wait":50`); took > 30*time.Second || !strings.Contains(r.Next, "up1x approve ") {
		t.Errorf("up1x_get of a Run that awaits a person = %+v after %s, want it at once", r, took)
	}
}

func TestAnAgentOverMCPCancelsARun(t *testing.T) {
	t.Parallel()
	w, _ := withSteps(t)
	a := w.agent()
	// The first step asks, as no Policy frees the agent.
	r := a.call("up1x_run", `{"up1x_target":"workflow/release"}`)
	if !strings.Contains(r.Next, "up1x approve ") {
		t.Fatalf("up1x_run = %+v, want a step that awaits a person", r)
	}
	cancel := func(run string) mcpResult { return a.call("up1x_cancel", `{"up1x_target":"run/`+run+`"}`) }
	if got := cancel(r.Run); got.Status.Phase != "Cancelled" || got.Next != "" || len(got.Steps) != 1 || got.Steps[0].Phase != "Cancelled" {
		t.Errorf("up1x_cancel = %+v, want the Run and its step Cancelled", got)
	}
	if out := w.must("status").stdout; strings.Contains(out, "up1x approve") {
		t.Errorf("status after the cancel = %s, want nothing that awaits a person", out)
	}

	// A step that runs stops too, also of a Run that a person asked for.
	go w.up1x(nil, "run", "held")
	if !eventually(func() bool {
		runs := w.runsOf("slow", "run")
		return len(runs) == 1 && phaseOf(runs[0]) == "Running"
	}) {
		t.Fatal("the step does not run")
	}
	held := runNameOf(w.lastRunOf("held"))
	if got := cancel(held[len(held)-8:]); got.Status.Phase != "Cancelled" || len(got.Steps) != 1 || got.Steps[0].Phase != "Cancelled" {
		t.Errorf("up1x_cancel of a Run whose step runs = %+v, want both Cancelled", got)
	}

	before := w.must("get", "run/"+held, "-o", "yaml").stdout
	if reason, _ := a.refused("up1x_cancel", `{"up1x_target":"run/`+held+`"}`); reason != "Finished" {
		t.Errorf("up1x_cancel of a Run that ended = %s, want Finished", reason)
	}
	if after := w.must("get", "run/"+held, "-o", "yaml").stdout; after != before {
		t.Errorf("the Run that had ended is now %s, want %s", after, before)
	}
	if _, message := a.refused("up1x_cancel", `{"up1x_target":"command/slow"}`); !strings.Contains(message, "only a Run") {
		t.Errorf("up1x_cancel of a Command = %q, want that only a Run is cancelled", message)
	}
}
