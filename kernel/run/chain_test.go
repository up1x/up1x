package run_test

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
)

// runs returns the spec.test of a Flow that runs targets in order, each
// "<Kind>/<name>:<action>".
func runs(targets ...string) string {
	list := make([]string, len(targets))
	for i, t := range targets {
		target, action, _ := strings.Cut(t, ":")
		kind, name, _ := strings.Cut(target, "/")
		list[i] = fmt.Sprintf(`{"id": "s%d", "target": {"apiVersion": "flows.example.com/v1", "kind": %q, "name": %q}, "action": %q}`, i, kind, name, action)
	}
	return `{"do": "orchestrate", "steps": [` + strings.Join(list, ", ") + `]}`
}

// unnamed stores the Flow name that does test, whose plugin has named no calls
// for it, as the apply that installs its Package does.
func (e *execEnv) unnamed(name, test string) store.Record {
	e.t.Helper()
	return e.objectOf("flows.example.com/Flow", name, `{"test": `+test+`}`)
}

// noWipe denies a Flow or a Crew that may do what cannot be undone.
const noWipe = "---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: no-wipe }\nspec:\n" +
	"  match: { kinds: [flows.example.com/Flow, flows.example.com/Crew], actions: [run, go] }\n" +
	"  when: \"action.traits.reversibility == 'irreversible'\"\n  decision: deny\n  message: it cannot be undone\n"

func TestTheFirstRunOfAChainOfOrchestratorsKnowsAllItCalls(t *testing.T) {
	for name, tt := range map[string]struct {
		// flows are the Flows by name, the one that runs first; crew, when set, is
		// what the Flow of the Crew c does, whose children are not stored yet.
		flows [][2]string
		crew  string
		// denied is set when a step of the last one cannot be undone.
		denied bool
	}{
		"two":                             {flows: [][2]string{{"outer", runs("Flow/inner:run", "Step/a:do")}, {"inner", runs("Step/a:do")}}},
		"three":                           {flows: [][2]string{{"outer", runs("Flow/middle:run")}, {"middle", runs("Flow/inner:run", "Step/a:do")}, {"inner", runs("Step/a:do")}}},
		"two, irreversible at the end":    {flows: [][2]string{{"outer", runs("Step/a:do", "Flow/inner:run")}, {"inner", runs("Step/a:wipe")}}, denied: true},
		"a Composition":                   {flows: [][2]string{{"outer", runs("Crew/c:go", "Step/a:do")}, {"inner", runs("Step/a:do")}}, crew: runs("Flow/inner:run")},
		"a Composition, and irreversible": {flows: [][2]string{{"outer", runs("Step/a:do", "Crew/c:go")}, {"inner", runs("Step/a:wipe")}}, crew: runs("Flow/inner:run"), denied: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			files := flowFiles(noWipe)
			files["pkgs/machines/defs/crew.yaml"] = crewDefinition("do")
			e, _ := newFlowEnvOf(t, files)
			step := e.step("a", `{"do": "succeed"}`)
			recs := make([]store.Record, len(tt.flows))
			for i, f := range slices.Backward(tt.flows) {
				recs[i] = e.unnamed(f[0], f[1])
			}
			if tt.crew != "" {
				e.objectOf("flows.example.com/Crew", "c", `{"own": {"do": "succeed"}, "flow": `+tt.crew+`}`)
			}
			e.start()
			name := e.submit(recs[0], "run", runOptions{})
			if tt.denied {
				c := e.awaitPhase(name, kinds.PhaseDenied)
				if n := len(e.runsOn(step)); n != 0 {
					t.Errorf("step a has %d Runs, want none before the denied one; error %+v", n, c.Status.Error)
				}
				return
			}
			c := e.await(name, "Succeeded", func(s run.State) bool {
				// A Run on a Composition goes on a tick after it started.
				e.clock.add(10 * time.Millisecond)
				return s.Phase == kinds.PhaseSucceeded
			})
			if got := c.Status.Traits; got.Privilege != kinds.PrivilegeUser || got.Reversibility != kinds.Reversible {
				t.Errorf("traits = %+v, want those of what the chain calls", got)
			}
			if n := len(e.runsOn(step)); n == 0 {
				t.Error("step a did not run")
			}
			for _, rec := range recs {
				if r, _, _ := render.ReadRendered(e.objectRecord(rec.Object.Key())); r.CallsFor == "" || r.Actions["run"].CallsUnknown {
					t.Errorf("the calls of %s are not known: %+v", rec.Object.Metadata.Name, r.Actions["run"])
				}
			}
		})
	}
}

func TestACompositionThatCallsAnOrchestratorTwiceKnowsWhatItRuns(t *testing.T) {
	t.Parallel()
	files := flowFiles("")
	files["pkgs/machines/defs/flow.yaml"] += "    - name: look\n      inputs: { type: object, additionalProperties: true }\n" +
		"      traits: { effect: read, reversibility: reversible, idempotent: true, privilege: user }\n"
	// The first call is of an action of the Flow that orchestrates nothing.
	files["pkgs/machines/defs/crew.yaml"] = strings.Replace(crewDefinition("do"), "child: own, action: do", "child: flow, action: look, with: { do: succeed }", 1)
	for name, stored := range map[string]bool{"a child that is not stored yet": false, "a stored child": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, _ := newFlowEnvOf(t, files)
			step := e.step("a", `{"do": "succeed"}`)
			crew := e.objectOf("flows.example.com/Crew", "c", `{"own": {"do": "succeed"}, "flow": `+runs("Step/a:do")+`}`)
			outer := e.unnamed("outer", runs("Crew/c:go", "Step/a:do"))
			e.start()
			end := func(name string) {
				t.Helper()
				e.await(name, "Succeeded, with no approval", func(s run.State) bool {
					e.clock.add(10 * time.Millisecond)
					if s.Phase == kinds.PhaseAwaitingInput {
						t.Fatalf("run = %+v, want no approval of what is reversible", e.get(name).Status)
					}
					return s.Phase == kinds.PhaseSucceeded
				})
			}
			if stored {
				// The Flow is stored, without its calls, as one whose Package changed.
				end(e.submit(crew, "go", runOptions{}))
				e.forgetCalls("flows.example.com/Flow", "c-flow")
			}
			end(e.submit(outer, "run", runOptions{}))
			if len(e.runsOn(step)) == 0 {
				t.Error("step a did not run")
			}
		})
	}
}

// forgetCalls takes the calls that its plugin named from the object name of kind.
func (e *execEnv) forgetCalls(kind, name string) {
	e.t.Helper()
	obj := kerneltest.Object(e.t, e.ws.Catalog, kind, name, `{}`)
	err := e.store.Tx(e.t.Context(), func(tx *store.Tx) error {
		rec, err := tx.Get(e.t.Context(), obj.Key())
		if err != nil {
			return err
		}
		rec.Rendered = maps.Clone(rec.Rendered)
		delete(rec.Rendered, "calls")
		delete(rec.Rendered, "callsFor")
		_, err = tx.Update(e.t.Context(), rec, nil)
		return err
	})
	if err != nil {
		e.t.Fatal(err)
	}
}

func TestOrchestratorsThatRunEachOtherAreAskedOnceForTheirCalls(t *testing.T) {
	t.Parallel()
	e, _ := newFlowEnv(t, "")
	ping := e.unnamed("ping", runs("Flow/pong:run"))
	e.unnamed("pong", runs("Flow/ping:run"))
	e.start()
	c := e.awaitPhase(e.submit(ping, "run", runOptions{}), kinds.PhaseFailed)
	if c.Status.Error.Reason == run.ReasonDigestChanged {
		t.Errorf("error = %+v, want what stops the loop", c.Status.Error)
	}
}

func TestAPluginThatRefusesWhatAnOrchestratorCallsFailsItBeforeAnything(t *testing.T) {
	t.Parallel()
	e, _ := newFlowEnv(t, "")
	step := e.step("a", `{"do": "succeed"}`)
	e.unnamed("inner", `{"do": "orchestrate", "steps": [], "calls": [{"apiVersion": "flows.example.com/v1", "kind": "Nope", "name": "x", "action": "do"}]}`)
	outer := e.unnamed("outer", runs("Step/a:do", "Flow/inner:run"))
	e.start()
	c := e.awaitPhase(e.submit(outer, "run", runOptions{}), kinds.PhaseFailed)
	if c.Status.Error.Reason != run.ReasonInvalidSpec || !strings.Contains(c.Status.Error.Message, "Flow inner") {
		t.Errorf("error = %+v, want %s that names the Flow inner", c.Status.Error, run.ReasonInvalidSpec)
	}
	if n := len(e.runsOn(step)); n != 0 {
		t.Errorf("step a has %d Runs, want none", n)
	}
}

func TestACompositionWhoseChainCannotBeUndoneStillAwaitsAnApproval(t *testing.T) {
	t.Parallel()
	files := flowFiles("")
	files["pkgs/machines/defs/crew.yaml"] = crewDefinition("do")
	e, _ := newFlowEnvOf(t, files)
	step := e.step("a", `{"do": "succeed"}`)
	inner := e.unnamed("inner", runs("Step/a:wipe"))
	crew := e.objectOf("flows.example.com/Crew", "c", `{"own": {"do": "succeed"}, "flow": `+runs("Flow/inner:run")+`}`)
	e.start()
	name := e.submit(crew, "go", runOptions{})
	e.awaitPhase(name, kinds.PhaseAwaitingInput)
	// It asks though all that is called is known, before any of it runs.
	if r, _, _ := render.ReadRendered(e.objectRecord(inner.Object.Key())); r.CallsFor == "" || r.Actions["run"].CallsUnknown {
		t.Errorf("the calls of inner are not known: %+v", r.Actions["run"])
	}
	if c := e.get(name); c.Status.Traits.Reversibility != kinds.Irreversible || len(c.Status.Obligations) == 0 || len(e.children(name)) != 0 || len(e.runsOn(step)) != 0 {
		t.Fatalf("run = %+v, want it to await an approval of what cannot be undone, with nothing run", c.Status)
	}
	for i := range e.get(name).Status.Obligations {
		e.approveInput(name, i)
	}
	// Approved, it goes on; the step itself asks for its own approval.
	e.awaitPhase(name, kinds.PhaseRunning)
	e.eventuallyMade(name)
	if len(e.children(name)) == 0 {
		t.Errorf("run = %+v, want it to go on once approved", e.get(name).Status)
	}
}
