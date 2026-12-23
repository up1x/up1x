package run_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/run"
)

func TestARunIsNotInvokedOnAVersionOfItsPluginThatItWasNotJudgedWith(t *testing.T) {
	e := newExecEnv(t)
	f := machineFiles()
	f["pkgs/machines/bin/plugin"] = "#!/bin/sh\n# the next version\n"
	next := kerneltest.Install(t, f).Catalog
	// The upgrade comes while the Run, Running already, waits for its plugin.
	e.routes.before = func() { e.upgraded.Store(next) }
	e.start()
	m := e.machine("m1", "")
	name := e.submit(m, "run", runOptions{})
	c := e.awaitPhase(name, kinds.PhaseStale)
	wantPhase(t, c, kinds.PhaseStale, run.ReasonDigestChanged)
}

// outdated starts on a Machine a Run whose plugin emits an event, outside
// the Run or with its runToken, once the returned func is called.
func outdated(t *testing.T, e *execEnv, outside bool) (name string, goOn func()) {
	t.Helper()
	host := e.machine("host", "")
	wait := filepath.Join(t.TempDir(), "go")
	name = e.submit(host, "read", runOptions{inputs: map[string]any{"do": "emit", "event": tick("1", nil), "outside": outside, "wait": wait}})
	for start := time.Now(); ; time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(wait + ".started"); err == nil {
			break
		}
		if time.Since(start) > 10*time.Second {
			t.Fatal("the action did not start")
		}
	}
	return name, func() {
		if err := os.WriteFile(wait, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAnInstanceOfTheVersionBeforeAnUpgradeServesItsRunsAndNothingElse(t *testing.T) {
	t.Parallel()
	for what, outside := range map[string]bool{"with the runToken": false, "outside a Run": true} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			e := newEventEnv(t, mayUseEvents, nil)
			name, goOn := outdated(t, e, outside)
			e.version.Store("the next version")
			e.plugins.Retire("machines")
			goOn()
			out := e.awaitPhase(name, kinds.PhaseSucceeded).Status.Outputs
			if !outside {
				if out["emitted"] != true {
					t.Errorf("outputs = %v, want the event emitted", out)
				}
				return
			}
			wantCreateRefused(t, out, "-32010", run.ReasonInstanceReplaced)
		})
	}
}

func TestAnInstanceOfTheVersionBeforeAnUpgradeCreatesNoRunOutsideARun(t *testing.T) {
	t.Parallel()
	e := newCreateEnv(t, mayCreate, nil)
	e.machine("web", "")
	host := e.machine("host", "")
	inst, err := e.plugins.Get(t.Context(), "machines")
	if err != nil {
		t.Fatal(err)
	}
	e.version.Store("the next version")
	var res plugin.InvokeResult
	err = inst.Call(t.Context(), plugin.MethodInvoke, plugin.InvokeParams{
		RunToken: "token-of-the-run-under-test", Run: "r1", Action: "read", Attempt: 1, IdempotencyKey: "run/r1",
		Deadline: time.Now().Add(time.Minute).UTC().Format(time.RFC3339), Object: host.Object,
		Inputs: map[string]any{"do": "create", "create": map[string]any{
			"target": webRef(), "action": "read", "onBehalfOf": "machine/host", "outside": true,
		}},
	}, &res)
	if err != nil {
		t.Fatal(err)
	}
	if code, _ := res.Outputs["code"].(json.Number); code != "-32010" || res.Outputs["reason"] != run.ReasonInstanceReplaced {
		t.Errorf("run/create = %v, want it refused with %s", res.Outputs, run.ReasonInstanceReplaced)
	}
}

func TestARunWhoseTargetChangesBetweenTwoAttemptsIsNotInvokedAgain(t *testing.T) {
	t.Parallel()
	e := newExecEnv(t)
	e.start()
	m := e.machine("m1", `{"size": 1}`)
	name := e.submit(m, "read", runOptions{inputs: map[string]any{"do": "crash", "untilAttempt": 2}})
	e.await(name, "the second attempt", func(s run.State) bool { return s.Phase == kinds.PhaseRunning && e.get(name).Status.Attempt == 2 })
	e.resize("m1", 2)
	c := e.await(name, "the end", func(s run.State) bool {
		// The Executor may not have seen yet that the attempt needs a backoff.
		e.clock.add(time.Second)
		return s.Phase.Final()
	})
	wantPhase(t, c, kinds.PhaseStale, run.ReasonDigestChanged)
}
