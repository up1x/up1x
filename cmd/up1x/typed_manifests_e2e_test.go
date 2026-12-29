package main

import (
	"fmt"
	"testing"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/object"
)

// commandObject is commandManifest(name) with more of its spec, as up1x_apply takes it.
func commandObject(name, more string) string {
	return fmt.Sprintf(`{"apiVersion":"exec.up1x.dev/v1alpha1","kind":"Command","metadata":{"name":%q},"spec":{"argv":["echo","ran-%s"]%s}}`, name, name, more)
}

// workflowManifest is a manifest of the Workflow name, whose steps run targets.
func workflowManifest(name string, targets ...string) string {
	out := "apiVersion: flow.up1x.dev/v1alpha1\nkind: Workflow\nmetadata: { name: " + name + " }\nspec:\n  steps:\n"
	for i, target := range targets {
		out += fmt.Sprintf("    - { name: s%d, target: %s, action: run }\n", i, target)
	}
	return out
}

// overlayManifest is a manifest of an Overlay that gives the Command name the variable PATCHED.
func overlayManifest(name string) string {
	return "apiVersion: up1x.dev/v1alpha1\nkind: Overlay\nmetadata: { name: patch-" + name + " }\nspec:\n" +
		"  target: { kind: exec.up1x.dev/Command, name: " + name + " }\n  patch: { spec: { env: { PATCHED: \"1\" } } }\n"
}

// applies has whoever env makes the caller apply manifests with up1x apply -f.
func (w *world) applies(env []string, manifests string, flags ...string) {
	w.t.Helper()
	w.write("manifests.yaml", manifests)
	if r := w.up1x(env, append([]string{"apply", "-f", "manifests.yaml"}, flags...)...); r.code != 0 {
		w.t.Fatalf("apply -f of %s = %d %q %q", manifests, r.code, r.stdout, r.stderr)
	}
}

func TestACommandThatAPersonAppliedWithFIsNotAskedAbout(t *testing.T) {
	t.Parallel()
	w := byHand(t, "")
	agent := []string{"UP1X_AGENT=1"}
	w.applies(nil, commandManifest("job"))
	w.wantPrints("applied by a person", nil, "ran-job\n", "run", "job")
	w.wantPrints("a second time", nil, "ran-job\n", "run", "job")

	// An agent that runs it is asked about, also one that the person trusts, for whom
	// only what the files declare is free.
	w.wantAsked("run by an agent", agent, "run", "job")
	w.must("trust", "--agents")
	w.wantPrints("a Command of the files, run by a trusted agent", agent, "hello\n", "run", "hello")
	w.wantAsked("run by a trusted agent", agent, "run", "job")
	w.wantPrints("run by the person who trusts agents", nil, "ran-job\n", "run", "job")

	// One field of an agent is enough to ask, whoever wrote the others.
	w.agent().apply(commandObject("job", `,"env":{"THEIRS":"1"}`))
	w.wantAsked("once an agent added a field through MCP", nil, "run", "job")
}

func TestACommandThatAnAgentAppliedWithFIsAskedAbout(t *testing.T) {
	t.Parallel()
	w := byHand(t, "")
	agent := []string{"UP1X_AGENT=1"}
	w.applies(agent, commandManifest("bot"))
	w.wantAsked("applied by an agent", nil, "run", "bot")
	w.must("trust", "--agents")
	w.applies(agent, commandManifest("bot")+"---\n"+commandManifest("trusted"))
	w.wantAsked("applied before the trust", nil, "run", "bot")
	w.wantAsked("applied by a trusted agent", nil, "run", "trusted")

	// A person who applies the same takes nothing over, and one who changes it does.
	w.applies(nil, commandManifest("bot"))
	w.wantAsked("applied again without a change", nil, "run", "bot")
	w.applies(nil, commandManifest("bot")+"  # mine\n---\n"+commandManifest("other"))
	w.wantAsked("applied again with another comment", nil, "run", "bot")
	w.applies(nil, "apiVersion: exec.up1x.dev/v1alpha1\nkind: Command\nmetadata: { name: bot }\nspec: { argv: [echo, mine] }\n")
	w.wantPrints("changed by a person", nil, "mine\n", "run", "bot")
	// So it is for the next one to change it.
	w.applies(agent, commandManifest("bot"))
	w.wantAsked("changed by an agent", nil, "run", "bot")
}

func TestARevertCountsAsWrittenByWhoeverRanIt(t *testing.T) {
	t.Parallel()
	w := byHand(t, "")
	agent := []string{"UP1X_AGENT=1"}
	says := func(word string) string {
		return "apiVersion: exec.up1x.dev/v1alpha1\nkind: Command\nmetadata: { name: job }\nspec: { argv: [echo, " + word + "] }\n"
	}
	w.applies(agent, says("agent"))
	w.wantAsked("applied by an agent", nil, "run", "job")
	w.applies(nil, says("person"))
	w.must("revert", "command/job", "--to", "1")
	w.wantPrints("reverted by a person to what an agent wrote", nil, "agent\n", "run", "job")

	if r := w.up1x(agent, "revert", "command/job", "--to", "2"); r.code != 0 {
		t.Fatalf("revert by an agent = %d %q %q", r.code, r.stdout, r.stderr)
	}
	w.wantAsked("reverted by an agent to what a person wrote", nil, "run", "job")
}

func TestACommandThatMoreThanItsOwnFieldsShapedIsAskedAbout(t *testing.T) {
	t.Parallel()
	host := func(name string) string {
		return "---\napiVersion: exec.up1x.dev/v1alpha1\nkind: Host\nmetadata: { name: " + name + " }\nspec: { ssh: { address: " + name + ".invalid } }\n"
	}
	on := func(name string) string {
		return "---\napiVersion: exec.up1x.dev/v1alpha1\nkind: Command\nmetadata: { name: on-" + name + " }\nspec: { argv: [echo, on-" + name + "], host: host/" + name + " }\n"
	}
	w := byHand(t, "")
	w.applies([]string{"UP1X_AGENT=1"}, host("theirs"), "--save-only")
	w.applies(nil, commandManifest("mine")+host("own")+on("local")+on("own")+on("theirs"), "--save-only")
	w.wantPrints("refers to what the kernel brings", nil, "on-local\n", "run", "on-local")
	w.wantAsked("refers to what an agent applied", nil, "run", "on-theirs")
	w.wantAsked("refers to what came through the API", nil, "run", "on-own")
	w.wantPrints("before the Overlay", nil, "ran-mine\n", "run", "mine")
	w.applies(nil, overlayManifest("mine")+"---\n"+overlayManifest("hello"))
	w.wantAsked("patched by an Overlay from the API", nil, "run", "mine")
	w.wantAsked("of the files, patched by an Overlay from the API", nil, "run", "hello")
}

func TestTheStepsOfAWorkflowThatAPersonAppliedWithFAreNotAskedAbout(t *testing.T) {
	t.Parallel()
	w := byHand(t, "")
	w.applies(nil, commandManifest("job")+"---\n"+workflowManifest("mine", "command/hello", "command/job"))
	if r := w.up1x(nil, "run", "workflow/mine"); r.code != 0 {
		t.Errorf("run of the Workflow of a person = %d %q %q, want no step to ask", r.code, r.stdout, r.stderr)
	}
	w.applies([]string{"UP1X_AGENT=1"}, workflowManifest("theirs", "command/hello", "command/job"))
	if err := w.caller("cli").Call(t.Context(), api.MethodRun, api.RunParams{Target: api.Ref{APIVersion: "flow.up1x.dev/v1alpha1", Kind: "Workflow", Name: "theirs"}}, nil); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"hello", "job"} {
		run, _ := w.asks(name)[0]["runRef"].(string)
		w.must("approve", run)
	}
}

func TestWhatAPersonAppliedWithFAsksWhereACommandOfTheFilesDoes(t *testing.T) {
	t.Parallel()
	w := byHand(t, "sources:\n  second: { type: cron, schedule: \"* * * * * *\", timezone: UTC }\n"+
		"---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: free }\nspec: { match: { names: [command/bot, command/job], actions: [run] }, decision: allow }\n")
	w.applies(nil, commandManifest("job")+"---\n"+
		"apiVersion: exec.up1x.dev/v1alpha1\nkind: Command\nmetadata: { name: super }\nspec: { argv: [id], privileged: true }\n---\n"+
		"apiVersion: events.up1x.dev/v1alpha1\nkind: Trigger\nmetadata: { name: on-second }\nspec: { source: source/second, run: [{ target: command/job, action: run }], throttle: { per: \"'all'\", window: 1h } }\n")
	w.wantAsked("as root", nil, "run", "super")
	// The Trigger is of the same person, and yet nobody typed what it runs.
	w.asks("job")

	// An allow frees nothing that an agent wrote through the API.
	w.agent().apply(commandObject("bot", ""))
	w.wantAsked("allowed, and written by an agent", nil, "run", "bot")
}

func TestACommandThatAnotherClientAppliedAsTheCommandLineIsAskedAbout(t *testing.T) {
	t.Parallel()
	w := byHand(t, "")
	for _, surface := range []string{"web", "tui", "mcp"} {
		for _, manager := range []string{"", "cli"} {
			name := surface + "-as-" + manager + "x"
			obj := object.Object{APIVersion: "exec.up1x.dev/v1alpha1", Kind: "Command", Metadata: object.Meta{Name: name}, Spec: map[string]any{"argv": []any{"echo", name}}}
			if err := w.caller(surface).Call(t.Context(), api.MethodApply, api.ApplyParams{Objects: []object.Object{obj}, FieldManager: manager}, nil); err != nil {
				t.Fatal(err)
			}
			w.wantAsked("applied from "+surface+" as the field manager "+manager, nil, "run", name)
		}
	}
}

func TestACommandThatAPersonAppliedWithFIsAskedAboutUnderTheProfileServe(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop, profile: serve }\n")
	w.must("apply")
	w.applies(nil, commandManifest("job"))
	w.wantAsked("with the profile serve", nil, "run", "job")

	w = newWorld(t)
	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\n---\napiVersion: exec.up1x.dev/v1alpha1\nkind: Host\nmetadata: { name: local }\nspec: {}\n")
	w.must("apply", "--save-only")
	w.serve()
	w.must("apply")
	w.applies(nil, commandManifest("job"))
	if r := w.up1x(nil, "run", "job"); r.code != 4 {
		t.Errorf("run on a server = %d %q %q, want it to wait for an approval", r.code, r.stdout, r.stderr)
	}
}

func TestAnOverlayOfTheFilesThatWasChangedThroughTheAPIIsNoLongerTheirs(t *testing.T) {
	t.Parallel()
	says := func(word string) string {
		return "apiVersion: up1x.dev/v1alpha1\nkind: Overlay\nmetadata: { name: loud }\nspec:\n" +
			"  target: { kind: exec.up1x.dev/Command, name: hello }\n  patch: { spec: { argv: [echo, " + word + "] } }\n"
	}
	for name, more := range map[string]string{
		"with an allow": "---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: free }\n" +
			"spec: { match: { names: [command/hello], actions: [run] }, decision: allow }\n",
		"without a Policy": "",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := byHand(t, "---\n"+says("ours")+more)
			w.wantPrints("patched by an Overlay of the files", nil, "ours\n", "run", "hello")

			// No field of it is left for an agent, which cannot take one over either.
			agent := w.caller("mcp")
			patch := map[string]any{"spec": map[string]any{"argv": []any{"echo", "theirs"}}}
			for _, p := range []api.ApplyParams{
				{Objects: []object.Object{{Spec: map[string]any{"patch": patch}}}},
				{Objects: []object.Object{{Spec: map[string]any{"patch": patch}}}, Force: true},
				{Objects: []object.Object{{Spec: map[string]any{"theirs": patch}}}},
			} {
				o := &p.Objects[0]
				o.APIVersion, o.Kind, o.Metadata.Name = "up1x.dev/v1alpha1", "Overlay", "loud"
				o.Spec["target"] = map[string]any{"kind": "exec.up1x.dev/Command", "name": "hello"}
				if err := agent.Call(t.Context(), api.MethodApply, p, nil); err == nil {
					t.Errorf("an agent wrote %v into the Overlay of the files, with force %v", o.Spec, p.Force)
				}
			}
			w.wantPrints("after an agent tried to change it", nil, "ours\n", "run", "hello")

			w.applies(nil, says("mine"), "--force")
			w.wantAsked("patched by an Overlay that a person took over with -f", nil, "run", "hello")
			// From then on an agent changes it without force.
			w.applies([]string{"UP1X_AGENT=1"}, says("theirs"))
			w.wantAsked("patched by an Overlay that an agent changed with -f", nil, "run", "hello")

			w.must("apply", "--force")
			w.wantPrints("once the files have it back", nil, "ours\n", "run", "hello")
		})
	}
}

func TestAFieldThatAnOverlayOfTheFilesAddsAsksForNoApproval(t *testing.T) {
	t.Parallel()
	adds := func(name, word string) string {
		return "apiVersion: up1x.dev/v1alpha1\nkind: Overlay\nmetadata: { name: " + name + " }\nspec:\n" +
			"  target: { kind: exec.up1x.dev/Command, name: say }\n  patch: { spec: { env: { WORD: " + word + " } } }\n"
	}
	const say = "---\napiVersion: exec.up1x.dev/v1alpha1\nkind: Command\nmetadata: { name: say }\nspec: { argv: [sh, -c, 'echo \"$WORD\"'] }\n"
	for name, more := range map[string]string{
		"as a person types it": "",
		// Only the allow frees one that the files say cannot be undone.
		"with an allow": "---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: free }\n" +
			"spec: { match: { names: [command/say], actions: [run] }, decision: allow }\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			traits := ""
			if more != "" {
				traits = "traits: [{ kind: Command, action: run, set: { reversibility: irreversible } }]\n"
			}
			w := byHand(t, traits+say+"---\n"+adds("word", "ours")+more)
			w.wantPrints("with the env of an Overlay of the files", nil, "ours\n", "run", "say")

			w.applies([]string{"UP1X_AGENT=1"}, adds("agents", "theirs"))
			w.wantAsked("with an Overlay of an agent besides", nil, "run", "say")
			if r := w.up1x(nil, "delete", "overlay/agents"); r.code != 0 {
				t.Fatalf("delete of the Overlay = %d %q", r.code, r.stderr)
			}
			w.wantPrints("once that Overlay is gone", nil, "ours\n", "run", "say")

			w.applies(nil, adds("word", "mine"), "--force")
			w.wantAsked("with the Overlay changed through the API", nil, "run", "say")
			w.must("apply", "--force")
			w.wantPrints("once the files have it back", nil, "ours\n", "run", "say")
		})
	}
}
