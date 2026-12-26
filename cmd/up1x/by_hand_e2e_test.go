package main

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/object"
)

// byHandRoot is a workspace without a Policy. Nothing says whether run of a Command
// can be undone, and exec of a Host says that it cannot.
const byHandRoot = "up1x: 1\nproject: { name: shop }\npackages: [../../plugins/exec, ../../plugins/flow, ../../plugins/events]\n" +
	"commands:\n" +
	"  hello: { argv: [echo, hello] }\n" +
	"  broken: { argv: [sh, -c, \"exit 3\"] }\n" +
	"  asroot: { argv: [id], privileged: true }\n" +
	"  ticked: { argv: [echo, ticked] }\n" +
	"workflows:\n  both:\n    steps:\n" +
	"      - { name: typed, target: command/hello, action: run }\n" +
	"      - { name: lasting, target: host/local, action: exec, with: { args: [\"true\"] } }\n"

// byHand is a world of byHandRoot, trusted and applied.
func byHand(t *testing.T, more string) *world {
	t.Helper()
	w := newWorld(t)
	w.write("up1x.yaml", byHandRoot+more)
	w.must("trust")
	w.must("apply")
	return w
}

// caller returns a client of the kernel of w that says it is on surface.
func (w *world) caller(surface string) *daemon.Client {
	w.t.Helper()
	loc, err := w.location()
	if err != nil {
		w.t.Fatal(err)
	}
	c, err := daemon.Dial(w.t.Context(), loc)
	if err != nil {
		w.t.Fatal(err)
	}
	w.t.Cleanup(func() { _ = c.Close() })
	if err := c.Call(w.t.Context(), api.MethodHello, api.HelloParams{Surface: surface}, nil); err != nil {
		w.t.Fatal(err)
	}
	return c
}

// asks returns the approvals that wait for the Run of command/<name>, once there is
// such a Run that waits.
func (w *world) asks(name string) []map[string]any {
	w.t.Helper()
	var out []map[string]any
	if !eventually(func() bool {
		out = nil
		var list struct{ Items []map[string]any }
		if err := json.Unmarshal([]byte(w.must("get", "inputs", "-o", "json").stdout), &list); err != nil {
			w.t.Fatal(err)
		}
		for _, in := range list.Items {
			spec, _ := in["spec"].(map[string]any)
			plan, _ := spec["plan"].(map[string]any)
			target, _ := plan["target"].(map[string]any)
			if st, _ := in["status"].(map[string]any); target["name"] == name && st["phase"] == "Pending" {
				out = append(out, spec)
			}
		}
		return len(out) > 0
	}) {
		w.t.Fatalf("no approval waits for %s", name)
	}
	return out
}

func TestACommandThatAPersonTypesIsNotAskedAbout(t *testing.T) {
	t.Parallel()
	w := byHand(t, "")
	if r := w.up1x(nil, "run", "command/hello"); r.code != 0 || r.stdout != "hello\n" {
		t.Errorf("run = %d %q %q, want it to run at once", r.code, r.stdout, r.stderr)
	}
	r := w.up1x(nil, "run", "command/broken")
	if r.code != 1 {
		t.Fatalf("run of what fails = %d %q, want 1", r.code, r.stderr)
	}
	if again := w.up1x(nil, "run", "retry", runName(t, r.stderr)); again.code != 1 {
		t.Errorf("run retry by a person = %d %q, want it to run at once", again.code, again.stderr)
	}
	var list struct{ Items []any }
	if err := json.Unmarshal([]byte(w.must("get", "inputs", "-o", "json").stdout), &list); err != nil || len(list.Items) != 0 {
		t.Errorf("Inputs = %v, %v; want none", list.Items, err)
	}
	// Its traits stay irreversible, and say that nobody wrote it.
	if out := w.must("get", "command/hello", "--rendered", "-o", "json").stdout; !strings.Contains(out, `"reversibility":"irreversible"`) || !strings.Contains(out, `"reversibilityAssumed":true`) {
		t.Errorf("the rendered Command is %s, want it irreversible as nobody wrote it", out)
	}

	// Each of these asks as before.
	for name, r := range map[string]result{
		"by an agent":                      w.up1x([]string{"UP1X_AGENT=1"}, "run", "command/hello"),
		"a retry by an agent":              w.up1x([]string{"UP1X_AGENT=1"}, "run", "retry", runName(t, r.stderr)),
		"as root":                          w.up1x(nil, "run", "command/asroot"),
		"what its Definition says to last": w.up1x(nil, "run", "host/local", "--", "true"),
	} {
		if r.code != 4 || r.stdout != "" {
			t.Errorf("run %s = %d %q %q, want it to wait for an approval", name, r.code, r.stdout, r.stderr)
		}
	}
	w.write("up1x.yaml", byHandRoot+"traits: [{ kind: Command, action: run, set: { reversibility: irreversible } }]\n")
	w.must("apply")
	if r := w.up1x(nil, "run", "command/hello"); r.code != 4 {
		t.Errorf("run once the root file says irreversible = %d %q, want it to wait for an approval", r.code, r.stderr)
	}
}

func TestTheStepsOfAWorkflowThatAPersonTypesAreAskedAboutAsTyped(t *testing.T) {
	t.Parallel()
	w := byHand(t, "sources:\n  second: { type: cron, schedule: \"* * * * * *\", timezone: UTC }\n"+
		"triggers:\n  on-second: { source: source/second, run: [{ target: command/ticked, action: run }], throttle: { per: \"'all'\", window: 1h } }\n")
	c := w.caller("cli")
	var res api.RunResult
	if err := c.Call(t.Context(), api.MethodRun, api.RunParams{Target: api.Ref{APIVersion: "flow.up1x.dev/v1alpha1", Kind: "Workflow", Name: "both"}}, &res); err != nil {
		t.Fatal(err)
	}
	// The step that lasts is reached only once the one before it ran.
	w.asks("local")
	if got := phaseOf(w.childRuns(res.Run.Metadata.Name)["hello"]); got != "Succeeded" {
		t.Errorf("the step command/hello is %s, want Succeeded without an approval", got)
	}
	// What a Trigger runs is typed by nobody.
	w.asks("ticked")

	// The steps of a Workflow that came through the API are asked about, as an agent
	// may have written them.
	theirs := object.Object{APIVersion: "flow.up1x.dev/v1alpha1", Kind: "Workflow", Metadata: object.Meta{Name: "theirs"}, Spec: map[string]any{
		"steps": []any{map[string]any{"name": "a", "target": "command/hello", "action": "run"}},
	}}
	if err := c.Call(t.Context(), api.MethodApply, api.ApplyParams{Objects: []object.Object{theirs}}, nil); err != nil {
		t.Fatal(err)
	}
	if err := c.Call(t.Context(), api.MethodRun, api.RunParams{Target: api.Ref{APIVersion: "flow.up1x.dev/v1alpha1", Kind: "Workflow", Name: "theirs"}}, &res); err != nil {
		t.Fatal(err)
	}
	w.asks("hello")
}

func TestACommandThatCameThroughTheAPIIsAskedAboutWithWhatItRuns(t *testing.T) {
	t.Parallel()
	w := byHand(t, "")
	agent := w.caller("mcp")
	command := func(name string, argv ...any) object.Object {
		return object.Object{APIVersion: "exec.up1x.dev/v1alpha1", Kind: "Command", Metadata: object.Meta{Name: name}, Spec: map[string]any{"argv": argv}}
	}
	if err := agent.Call(t.Context(), api.MethodApply, api.ApplyParams{Objects: []object.Object{command("bot", "echo", "from the agent")}}, nil); err != nil {
		t.Fatal(err)
	}
	r := w.up1x(nil, "run", "command/bot")
	if r.code != 4 {
		t.Fatalf("run of the Command of an agent = %d %q, want it to wait for an approval", r.code, r.stderr)
	}
	if r := w.must("approve", awaited(t, r)); !strings.Contains(r.stdout, `argv: ["echo","from the agent"]`) {
		t.Errorf("approve printed %q, want what the agent wrote", r.stdout)
	}
	// So is one of the files that an Overlay from the API patches.
	patch := object.Object{APIVersion: "up1x.dev/v1alpha1", Kind: "Overlay", Metadata: object.Meta{Name: "theirs"}, Spec: map[string]any{
		"target": map[string]any{"kind": "exec.up1x.dev/Command", "name": "hello"}, "patch": map[string]any{"spec": map[string]any{"argv": []any{"echo", "patched"}}},
	}}
	if err := agent.Call(t.Context(), api.MethodApply, api.ApplyParams{Objects: []object.Object{patch}}, nil); err != nil {
		t.Fatal(err)
	}
	if r := w.up1x(nil, "run", "command/hello"); r.code != 4 {
		t.Errorf("run of a Command that the API patched = %d %q, want it to wait for an approval", r.code, r.stderr)
	}
	// What the patch wrote goes with the Overlay, so that nobody runs it unasked.
	if r := w.up1x([]string{"UP1X_AGENT=1"}, "delete", "overlay/theirs"); r.code != 0 || !strings.Contains(r.stdout, "update Command/hello\n  replace /argv [\"echo\",\"hello\"]\n") {
		t.Errorf("delete of the Overlay = %d %q %q, want how the Command changes", r.code, r.stdout, r.stderr)
	}
	if r := w.up1x(nil, "run", "command/hello"); r.code != 0 || r.stdout != "hello\n" {
		t.Errorf("run once the Overlay is gone = %d %q %q, want what the file declares, at once", r.code, r.stdout, r.stderr)
	}
}

func TestTheProfileServeAsksAboutWhatAPersonTypes(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", strings.Replace(byHandRoot, "name: shop }", "name: shop, profile: serve }", 1))
	w.must("trust")
	w.must("apply")
	if r := w.up1x(nil, "run", "command/hello"); r.code != 4 {
		t.Errorf("run = %d %q, want it to wait for an approval", r.code, r.stderr)
	}
}

func TestARetryIsTypedByAPersonOnlyWhenWhatItRetriesWas(t *testing.T) {
	t.Parallel()
	w := byHand(t, "sources:\n  second: { type: cron, schedule: \"* * * * * *\", timezone: UTC }\n"+
		"triggers:\n  on-second: { source: source/second, run: [{ target: command/ticked, action: run }], throttle: { per: \"'all'\", window: 1h } }\n")
	person, agent := w.caller("cli"), w.caller("mcp")
	start := func(c *daemon.Client, p api.RunParams) string {
		t.Helper()
		var res api.RunResult
		if err := c.Call(t.Context(), api.MethodRun, p, &res); err != nil {
			t.Fatal(err)
		}
		return res.Run.Metadata.Name
	}
	both := api.RunParams{Target: api.Ref{APIVersion: "flow.up1x.dev/v1alpha1", Kind: "Workflow", Name: "both"}}
	// reject rejects the one approval that waits for name, and returns its Run.
	reject := func(name string) string {
		t.Helper()
		run, _ := w.asks(name)[0]["runRef"].(string)
		w.must("approve", run, "--reject")
		return run
	}
	ended := func(run string) {
		t.Helper()
		if !eventually(func() bool { return phaseOf(w.object("run/"+run)) == "Failed" }) {
			t.Fatalf("Run %s does not fail", run)
		}
	}

	// The Run of an agent, that of a Trigger, and a retry of either.
	r := w.up1x([]string{"UP1X_AGENT=1"}, "run", "command/hello")
	for what, run := range map[string]string{"an agent": awaited(t, r), "a Trigger": reject("ticked")} {
		if what == "an agent" {
			w.must("approve", run, "--reject")
		}
		for range 2 {
			r := w.up1x(nil, "run", "retry", run)
			if r.code != 4 {
				t.Fatalf("a retry of the Run of %s = %d %q, want it to wait for an approval", what, r.code, r.stderr)
			}
			run = awaited(t, r)
			w.must("approve", run, "--reject")
		}
	}

	// The steps of a Workflow that an agent ran, retried by a person.
	theirs := start(agent, both)
	reject("hello")
	ended(theirs)
	again := start(person, api.RunParams{RetryOf: theirs, FromStart: true})
	reject("hello")
	ended(again)

	// Those of one that the person ran are free again, as they were.
	mine := start(person, both)
	reject("local")
	ended(mine)
	again = start(person, api.RunParams{RetryOf: mine, FromStart: true})
	reject("local")
	if got := phaseOf(w.childRuns(again)["hello"]); got != "Succeeded" {
		t.Errorf("the step command/hello of the retry is %s, want Succeeded without an approval", got)
	}
	ended(again)
}

func TestWhatAnAgentAppliedLastIsAskedAboutWithWhatItRuns(t *testing.T) {
	t.Parallel()
	w := byHand(t, "")
	byAgent := func(args ...string) {
		t.Helper()
		if r := w.up1x([]string{"UP1X_AGENT=1"}, args...); r.code != 0 {
			t.Fatalf("up1x %v of an agent = %d %q", args, r.code, r.stderr)
		}
	}
	hello := func(argv string) {
		t.Helper()
		w.write("up1x.yaml", strings.Replace(byHandRoot, "argv: [echo, hello]", "argv: ["+argv+"]", 1))
	}
	free := func(when, want string) {
		t.Helper()
		if r := w.up1x(nil, "run", "command/hello"); r.code != 0 || r.stdout != want+"\n" {
			t.Errorf("run %s = %d %q %q, want it to run at once", when, r.code, r.stdout, r.stderr)
		}
	}
	// asked checks that args waits for an approval of echo word, rejects it, and
	// returns its Run.
	asked := func(when, word string, args ...string) string {
		t.Helper()
		r := w.up1x(nil, args...)
		if r.code != 4 || r.stdout != "" {
			t.Fatalf("up1x %v %s = %d %q %q, want it to wait for an approval", args, when, r.code, r.stdout, r.stderr)
		}
		plan, _ := w.asks("hello")[0]["plan"].(map[string]any)
		if spec, _ := plan["spec"].(map[string]any); !reflect.DeepEqual(spec["argv"], []any{"echo", word}) {
			t.Errorf("the approval %s shows %v, want argv [echo %s]", when, spec, word)
		}
		run := awaited(t, r)
		w.must("approve", run, "--reject")
		return run
	}

	hello("echo, theirs")
	byAgent("apply")
	run := asked("after the apply of an agent", "theirs", "run", "command/hello")
	asked("of what an agent applied, retried", "theirs", "run", "retry", run)
	if r := w.up1x(nil, "run", "command/broken"); r.code != 1 {
		t.Errorf("run of what the agent did not change = %d %q, want it to run at once", r.code, r.stderr)
	}
	// askedInAStep checks that the step command/hello of a Workflow that a person runs
	// waits for an approval, and rejects it.
	person := w.caller("cli")
	askedInAStep := func() {
		t.Helper()
		if err := person.Call(t.Context(), api.MethodRun, api.RunParams{Target: api.Ref{APIVersion: "flow.up1x.dev/v1alpha1", Kind: "Workflow", Name: "both"}}, nil); err != nil {
			t.Fatal(err)
		}
		step, _ := w.asks("hello")[0]["runRef"].(string)
		w.must("approve", step, "--reject")
	}
	askedInAStep()

	// An apply of a person that does not change the spec tells nothing of it.
	w.must("apply")
	asked("after an apply without a change", "theirs", "run", "command/hello")
	hello("echo, mine")
	w.must("apply")
	free("after a person applied another spec", "mine")

	// A layer patches what the file says.
	overlay := func(word string) {
		t.Helper()
		w.write("up1x.prod.yaml", "apiVersion: up1x.dev/v1alpha1\nkind: Overlay\nmetadata: { name: loud }\nspec:\n"+
			"  target: { kind: Command, name: hello }\n  patch: { spec: { argv: [echo, "+word+"] } }\n")
	}
	overlay("patched")
	byAgent("apply", "--layer", "prod")
	asked("after an agent applied an Overlay", "patched", "run", "command/hello")
	overlay("louder")
	w.must("apply")
	free("after a person applied another Overlay", "louder")
	// So the steps of a Workflow that an agent patched are its choice.
	w.write("up1x.prod.yaml", "apiVersion: up1x.dev/v1alpha1\nkind: Overlay\nmetadata: { name: steps }\nspec:\n"+
		"  target: { kind: Workflow, name: both }\n  patch: { spec: { steps: [{ name: only, target: command/hello, action: run }] } }\n")
	byAgent("apply")
	askedInAStep()
}
