package run_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
)

// askedFiles are flowFiles whose Steps run a program of their spec or of the input script.
// do can be undone, wipe cannot, and nobody wrote whether once can.
func askedFiles(profile, policies string) map[string]string {
	files := flowFiles(policies)
	files["up1x.yaml"] = strings.Replace(files["up1x.yaml"], "name: shop }", "name: shop, profile: "+profile+" }", 1)
	step := strings.ReplaceAll(files["pkgs/machines/defs/step.yaml"], "runsPrograms: false", "runsPrograms: true")
	step = strings.Replace(step, "reversibility: reversible, idempotent: false", "idempotent: false", 1)
	files["pkgs/machines/defs/step.yaml"] = strings.ReplaceAll(step, "      traits:", "      inputs: { type: object, properties: { script: { type: string } } }\n      traits:")
	return files
}

// objectBy stores an object as objectOf does, whose spec by wrote last in the files.
func (e *execEnv) objectBy(by, kind, name, spec string) store.Record {
	e.t.Helper()
	rec := e.objectOf(kind, name, `{"test": {}}`)
	ctx := e.t.Context()
	if err := e.store.Tx(ctx, func(tx *store.Tx) error {
		var err error
		if rec, err = tx.Get(ctx, rec.Object.Key()); err != nil {
			return err
		}
		rec.Object.Spec = map[string]any{"test": kerneltest.Map(e.t, spec)}
		return e.write(ctx, tx, &rec, &store.Author{Principal: by, FieldManager: render.FieldManagerRootFiles})
	}); err != nil {
		e.t.Fatal(err)
	}
	return rec
}

// asked says who has to approve the Run named name, or how it ends without that.
func (e *execEnv) asked(name string) string {
	e.t.Helper()
	c := e.await(name, "judged", func(s run.State) bool { return s.Phase == kinds.PhaseAwaitingInput || s.Phase.Final() })
	switch {
	case c.Status.Phase == kinds.PhaseDenied:
		return "denied"
	case c.Status.Phase == kinds.PhaseSucceeded && len(c.Status.Obligations) == 0:
		return "runs"
	case c.Status.Phase != kinds.PhaseAwaitingInput || len(c.Status.Obligations) != 1:
		e.t.Fatalf("run %s is %s with %d approvals", name, c.Status.Phase, len(c.Status.Obligations))
	}
	in := e.input(name + "-0").Spec
	switch {
	case len(in.From) == 0 && in.SelfApprove:
		return "anyone"
	case slices.Equal(in.From, []string{"group:owner"}) && in.SelfApprove:
		return "owner"
	case slices.Equal(in.From, []string{"group:owner"}):
		return "another owner"
	}
	return fmt.Sprintf("%v, self %t", in.From, in.SelfApprove)
}

func TestWhoIsAskedAboutTheProgramsAndTheInputsOfAnAgent(t *testing.T) {
	t.Parallel()
	const person, agent = "user:budi", "agent:budi"
	allow := flowPolicy("a", "Step", "actions: [do, once, wipe]", "allow")
	got := map[string]string{}
	for _, env := range []struct{ profile, policies string }{{"local", ""}, {"local", allow}, {"serve", ""}, {"serve", allow}} {
		e, _ := newFlowEnvOf(t, askedFiles(env.profile, env.policies))
		e.start()
		steps := map[string]store.Record{}
		for name, by := range map[string]string{"mine": person, "theirs": agent} {
			steps[name] = e.objectBy(by, "flows.example.com/Step", name, `{"do": "succeed"}`)
		}
		for _, action := range []string{"do", "once", "wipe"} {
			for _, inputs := range []map[string]any{nil, {"script": "x"}} {
				given := ""
				if inputs != nil {
					given = " with an input"
				}
				digests := map[string]string{}
				add := func(what, name string) {
					key := action + given + " of " + what
					got[key] = strings.TrimPrefix(got[key]+"|"+e.asked(name), "|")
					// Who asks, and why that needs an approval, is no part of what is approved.
					c := e.get(name)
					if d, ok := digests[c.Spec.Target.Name]; ok && d != c.Status.Digest {
						t.Errorf("%s%s of %s: digest %s, want %s", action, given, what, c.Status.Digest, d)
					}
					digests[c.Spec.Target.Name] = c.Status.Digest
				}
				for of, step := range steps {
					for who, o := range map[string]runOptions{"a person": {}, "an agent": {agent: true}} {
						o.inputs = inputs
						add(of+" by "+who, e.submit(step, action, o))
					}
				}
				for of, by := range map[string]string{"my": person, "their": agent} {
					list := `{"id": "one", "target": {"apiVersion": "flows.example.com/v1", "kind": "Step", "name": "mine"}, "action": "` + action + `"`
					if inputs != nil {
						list += `, "inputs": {"script": "x"}`
					}
					for who, o := range map[string]runOptions{"a person": {}, "an agent": {agent: true}} {
						// A Flow that waits for its step holds the next Run of it.
						name := strings.ReplaceAll(of+"-"+action+given+"-"+who, " ", "-")
						flow := e.objectBy(by, "flows.example.com/Flow", name, `{"do": "orchestrate", "steps": [`+list+`}]}`)
						parent := e.submit(flow, "run", o)
						eventually(t, "a step of "+parent, func() bool { return len(e.children(parent)) == 1 })
						add("mine in "+of+" Flow by "+who, e.children(parent)[0].Record.Object.Metadata.Name)
					}
				}
			}
		}
	}
	// In order: a workspace of one user, the same with an allow for the agent, the profile
	// serve, and that with the allow.
	want := map[string]string{
		"do of mine by a person":                               "runs|runs|runs|runs",
		"do of mine by an agent":                               "runs|runs|anyone|runs",
		"do of mine in my Flow by a person":                    "runs|runs|runs|runs",
		"do of mine in my Flow by an agent":                    "runs|runs|anyone|runs",
		"do of mine in their Flow by a person":                 "owner|runs|anyone|runs",
		"do of mine in their Flow by an agent":                 "owner|runs|anyone|runs",
		"do of theirs by a person":                             "owner|owner|anyone|anyone",
		"do of theirs by an agent":                             "owner|runs|anyone|runs",
		"do with an input of mine by a person":                 "runs|runs|runs|runs",
		"do with an input of mine by an agent":                 "owner|runs|anyone|runs",
		"do with an input of mine in my Flow by a person":      "runs|runs|runs|runs",
		"do with an input of mine in my Flow by an agent":      "owner|runs|anyone|runs",
		"do with an input of mine in their Flow by a person":   "owner|runs|anyone|runs",
		"do with an input of mine in their Flow by an agent":   "owner|runs|anyone|runs",
		"do with an input of theirs by a person":               "owner|owner|anyone|anyone",
		"do with an input of theirs by an agent":               "owner|runs|anyone|runs",
		"once of mine by a person":                             "runs|runs|another owner|another owner",
		"once of mine by an agent":                             "owner|runs|denied|runs",
		"once of mine in my Flow by a person":                  "runs|runs|another owner|another owner",
		"once of mine in my Flow by an agent":                  "owner|runs|denied|runs",
		"once of mine in their Flow by a person":               "owner|runs|denied|runs",
		"once of mine in their Flow by an agent":               "owner|runs|denied|runs",
		"once of theirs by a person":                           "owner|owner|another owner|another owner",
		"once of theirs by an agent":                           "owner|runs|denied|runs",
		"once with an input of mine by a person":               "runs|runs|another owner|another owner",
		"once with an input of mine by an agent":               "owner|runs|denied|runs",
		"once with an input of mine in my Flow by a person":    "runs|runs|another owner|another owner",
		"once with an input of mine in my Flow by an agent":    "owner|runs|denied|runs",
		"once with an input of mine in their Flow by a person": "owner|runs|denied|runs",
		"once with an input of mine in their Flow by an agent": "owner|runs|denied|runs",
		"once with an input of theirs by a person":             "owner|owner|another owner|another owner",
		"once with an input of theirs by an agent":             "owner|runs|denied|runs",
		"wipe of mine by a person":                             "owner|owner|another owner|another owner",
		"wipe of mine by an agent":                             "owner|runs|denied|runs",
		"wipe of mine in my Flow by a person":                  "owner|owner|another owner|another owner",
		"wipe of mine in my Flow by an agent":                  "owner|runs|denied|runs",
		"wipe of mine in their Flow by a person":               "owner|runs|denied|runs",
		"wipe of mine in their Flow by an agent":               "owner|runs|denied|runs",
		"wipe of theirs by a person":                           "owner|owner|another owner|another owner",
		"wipe of theirs by an agent":                           "owner|runs|denied|runs",
		"wipe with an input of mine by a person":               "owner|owner|another owner|another owner",
		"wipe with an input of mine by an agent":               "owner|runs|denied|runs",
		"wipe with an input of mine in my Flow by a person":    "owner|owner|another owner|another owner",
		"wipe with an input of mine in my Flow by an agent":    "owner|runs|denied|runs",
		"wipe with an input of mine in their Flow by a person": "owner|runs|denied|runs",
		"wipe with an input of mine in their Flow by an agent": "owner|runs|denied|runs",
		"wipe with an input of theirs by a person":             "owner|owner|another owner|another owner",
		"wipe with an input of theirs by an agent":             "owner|runs|denied|runs",
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("who is asked (-want +got):\n%s", diff)
	}
}
