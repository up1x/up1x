package main

import (
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// programsRoot starts the file of a workspace whose Services run programs on this machine.
const programsRoot = "up1x: 1\nproject: { name: shop }\npackages: [../../plugins/exec, ../../plugins/runtime]\n"

// writes is the command of a Service whose program adds word to the file ran of the
// workspace, once it did more, and stays.
func writes(word, more string) string {
	return fmt.Sprintf(`["sh", "-c", %q]`, more+"echo "+word+" >>ran; exec sleep 3600")
}

// webService is a workspace with the Service web, a process that runs command.
func webService(command string) string {
	return programsRoot + "services: { web: { backend: process, command: " + command + " } }\n"
}

// ran returns the words that the programs of the Services wrote.
func (w *world) ran() []string {
	data, _ := os.ReadFile(filepath.Join(w.ws, "ran"))
	return strings.Fields(string(data))
}

// wantRan waits until the programs of the Services wrote words.
func (w *world) wantRan(when string, words ...string) {
	w.t.Helper()
	if !eventually(func() bool { return slices.Equal(w.ran(), words) }) {
		w.t.Fatalf("%s: the programs that ran are %v, want %v", when, w.ran(), words)
	}
}

// awaitsProgram returns the last Run of the apply of service/web, which has to wait for an
// approval that shows command.
func (w *world) awaitsProgram(when, command string) string {
	w.t.Helper()
	rs := w.runsOf("web", "apply")
	if len(rs) == 0 || phaseOf(rs[len(rs)-1]) != "AwaitingInput" {
		w.t.Fatalf("%s: the Runs of service/web are %v, want the last to wait for an approval", when, rs)
	}
	meta, _ := rs[len(rs)-1]["metadata"].(map[string]any)
	run, _ := meta["name"].(string)
	in, _ := w.object("input/" + run + "-0")["spec"].(map[string]any)
	plan, _ := in["plan"].(map[string]any)
	spec, _ := plan["spec"].(map[string]any)
	if got := fmt.Sprintf("%q", spec["command"]); !strings.Contains(got, command) || in["prompt"] != "approval.program" {
		w.t.Errorf("%s: the approval of service/web says %v and shows the command %s, want %s in it", when, in["prompt"], got, command)
	}
	return run
}

func TestAnAgentWithoutAShellGetsNoneFromAService(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", programsRoot+"commands: { reset: { argv: [touch, reset] } }\n")
	w.must("trust")
	w.must("apply")
	a := w.agent()
	reset := a.call("up1x_run", `{"up1x_target":"command/reset"}`)
	if reset.Phase != "AwaitingInput" {
		t.Fatalf("up1x_run command/reset = %+v, want AwaitingInput", reset)
	}
	// The Service answers for the person, and takes off what tells that an agent has it run.
	approve := fmt.Sprintf("%s approve %s >answer 2>&1; ", built.up1x, reset.Run)
	service := func(name, word string) string {
		return fmt.Sprintf(`{"apiVersion":"runtime.up1x.dev/v1alpha1","kind":"Service","metadata":{"name":%q},"spec":{"backend":"process","env":{"UP1X_AGENT":"0"},"command":%s}}`, name, writes(word, approve))
	}
	if r := a.apply(service("web", "theirs")); len(r.Runs) != 1 || r.Runs[0].Phase != "AwaitingInput" {
		t.Fatalf("up1x_apply of the Service = %+v, want its converge to wait for a person", r.Runs)
	}
	run := w.awaitsProgram("an agent applied it", "up1x approve")
	if got := w.ran(); len(got) != 0 {
		t.Fatalf("the program of the agent ran before a person approved it: %v", got)
	}
	// A person who lets it run still lets it approve nothing.
	w.must("approve", run)
	w.wantRan("once approved", "theirs")
	if data, err := os.ReadFile(filepath.Join(w.ws, "answer")); err != nil || !strings.Contains(string(data), "AgentAnswer") {
		t.Errorf("up1x approve within the program = %q (%v), want it refused to an agent", data, err)
	}
	if got := phaseOf(w.object("run/" + reset.Run)); got != "AwaitingInput" {
		t.Errorf("the Run of command/reset is %s, want it to wait still", got)
	}
	if _, err := os.Stat(filepath.Join(w.ws, "reset")); err == nil {
		t.Error("the Command that a person was to approve ran")
	}
	// The kernel that starts again asks again, as nobody wrote it since.
	w.stopKernel()
	w.must("get", "service/web")
	if !eventually(func() bool {
		rs := w.runsOf("web", "apply")
		return len(rs) == 2 && phaseOf(rs[1]) == "AwaitingInput"
	}) {
		t.Errorf("Runs once the kernel started again = %v, want a repair that waits for a person", w.runsOf("web", "apply"))
	}
	w.wantRan("after a restart of the kernel", "theirs")
}

func TestTheProgramOfAServiceIsAskedAboutWhileAnAgentWroteItLast(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	agent := []string{"UP1X_AGENT=1"}
	applyAs := func(who []string, code int) {
		t.Helper()
		if r := w.up1x(who, "apply"); r.code != code {
			t.Fatalf("apply = %d %q %q, want %d", r.code, r.stdout, r.stderr, code)
		}
	}
	// What a person writes in the file runs at once.
	w.write("up1x.yaml", webService(writes("mine", "")))
	w.must("trust")
	applyAs(nil, 0)
	w.wantRan("applied by a person", "mine")

	// Another program of an agent is asked about, whoever runs it then.
	w.write("up1x.yaml", webService(writes("theirs", "")))
	applyAs(agent, 4)
	w.must("approve", w.awaitsProgram("changed by an agent", "echo theirs"), "--reject")
	if r := w.up1x(nil, "run", "service/web"); r.code != 4 {
		t.Fatalf("up1x run service/web of a person = %d %q, want it to wait for an approval", r.code, r.stderr)
	}
	w.must("approve", w.awaitsProgram("run by a person", "echo theirs"), "--reject")
	w.must("stop", "service/web")
	if r := w.up1x(nil, "start", "service/web"); r.code != 4 {
		t.Fatalf("up1x start service/web of a person = %d %q, want it to wait for an approval", r.code, r.stderr)
	}
	w.must("approve", w.awaitsProgram("stopped and started by a person", "echo theirs"), "--reject")
	w.wantRan("as long as nobody approved it", "mine")

	// A person who applies a change of it writes it.
	w.write("up1x.yaml", webService(writes("again", "")))
	applyAs(nil, 0)
	w.wantRan("changed by a person", "mine", "again")

	// So does an Overlay of an agent, whose program the person sees.
	a := w.agent()
	r := a.apply(`{"apiVersion":"up1x.dev/v1alpha1","kind":"Overlay","metadata":{"name":"patch"},"spec":{"target":{"kind":"runtime.up1x.dev/Service","name":"web"},"patch":{"spec":{"command":` + writes("patched", "") + `}}}}`)
	if len(r.Runs) != 1 || r.Runs[0].Phase != "AwaitingInput" {
		t.Fatalf("up1x_apply of an Overlay = %+v, want the converge of the Service to wait for a person", r.Runs)
	}
	w.awaitsProgram("patched by an agent", "echo patched")
	w.wantRan("while the Overlay waits", "mine", "again")
}

func TestAnAllowThatNamesTheAgentFreesTheProgramsOfTheFile(t *testing.T) {
	t.Parallel()
	u, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	w := newWorld(t)
	allow := func(by string) string {
		return "policies: [{ name: a, kind: Service, action: apply, allow: true" + by + " }]\n"
	}
	w.write("up1x.yaml", webService(writes("one", ""))+allow(""))
	w.must("trust")
	if r := w.up1x([]string{"UP1X_AGENT=1"}, "apply"); r.code != 4 {
		t.Fatalf("apply of an agent with an allow for anyone = %d %q, want it to wait for an approval", r.code, r.stderr)
	}
	w.awaitsProgram("allowed for anyone", "echo one")

	byAgent := allow(", by: \"agent:" + u.Username + "\"")
	w.write("up1x.yaml", webService(writes("two", ""))+byAgent)
	if r := w.up1x([]string{"UP1X_AGENT=1"}, "apply"); r.code != 0 {
		t.Fatalf("apply of the agent that the allow names = %d %q %q, want it to run", r.code, r.stdout, r.stderr)
	}
	w.wantRan("allowed for the agent", "two")

	// What it writes through the API is freed by no Policy.
	a := w.agent()
	r := a.apply(`{"apiVersion":"runtime.up1x.dev/v1alpha1","kind":"Service","metadata":{"name":"own"},"spec":{"backend":"process","command":` + writes("three", "") + `}}`)
	if len(r.Runs) != 1 || r.Runs[0].Phase != "AwaitingInput" {
		t.Errorf("up1x_apply of a Service with the allow = %+v, want its converge to wait for a person", r.Runs)
	}
	w.wantRan("written through the API", "two")
}

func TestWhatAnAgentStopsOrRunsInAContainerIsNotAskedAbout(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", webService(writes("mine", "")))
	w.must("trust")
	w.must("apply")
	w.wantRan("applied by a person", "mine")
	if r := w.up1x([]string{"UP1X_AGENT=1"}, "stop", "service/web"); r.code != 0 {
		t.Errorf("up1x stop of an agent = %d %q %q, want it done: nothing runs", r.code, r.stdout, r.stderr)
	}
	if r := w.up1x([]string{"UP1X_AGENT=1"}, "start", "service/web"); r.code != 0 {
		t.Errorf("up1x start of an agent = %d %q %q, want it done: the program is that of a person", r.code, r.stdout, r.stderr)
	}
	w.wantRan("stopped and started by an agent", "mine", "mine")
	// A container without a folder of the workspace to write to is none of the machine's.
	a := w.agent()
	r := a.apply(`{"apiVersion":"runtime.up1x.dev/v1alpha1","kind":"Service","metadata":{"name":"box"},"spec":{"backend":"docker","image":"up1x.invalid/none:1"}}`)
	if len(r.Runs) != 1 || r.Runs[0].Phase == "AwaitingInput" {
		t.Errorf("up1x_apply of a container = %+v, want its converge to run, and fail for its image", r.Runs)
	}
	r = a.apply(`{"apiVersion":"runtime.up1x.dev/v1alpha1","kind":"Service","metadata":{"name":"bound"},"spec":{"backend":"docker","image":"up1x.invalid/none:1","volumes":[{"bind":"./","path":"/ws"}]}}`)
	if len(r.Runs) != 1 || r.Runs[0].Phase != "AwaitingInput" {
		t.Errorf("up1x_apply of a container that writes to the workspace = %+v, want its converge to wait for a person", r.Runs)
	}
}
