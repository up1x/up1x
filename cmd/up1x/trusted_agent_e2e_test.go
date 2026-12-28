package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// agentsRoot is a workspace with the Service web, whose program adds word to the file ran,
// and the Command hello, which prints it and whether it is told that it is of an agent.
func agentsRoot(word string) string {
	return webService(writes(word, "")) + "commands: { hello: { argv: [sh, -c, 'echo " + word + " $UP1X_AGENT'] } }\n"
}

// trustFile returns trust.yaml.
func (w *world) trustFile() string {
	w.t.Helper()
	data, err := os.ReadFile(filepath.Join(filepath.Dir(w.cfg), "trust.yaml"))
	if err != nil {
		w.t.Fatal(err)
	}
	return string(data)
}

// wantAsked checks that args wait for an approval, by whoever env makes the caller, and
// rejects it.
func (w *world) wantAsked(when string, env []string, args ...string) {
	w.t.Helper()
	r := w.up1x(env, args...)
	_, run, ok := strings.Cut(r.stdout+r.stderr, "up1x approve ")
	if !ok || r.code != 4 {
		w.t.Fatalf("%s: up1x %v = %d %q %q, want it to wait for an approval", when, args, r.code, r.stdout, r.stderr)
	}
	w.must("approve", strings.Fields(run)[0], "--reject")
}

// wantPrints checks that args print out at once.
func (w *world) wantPrints(when string, env []string, out string, args ...string) {
	w.t.Helper()
	if r := w.up1x(env, args...); r.code != 0 || r.stdout != out {
		w.t.Fatalf("%s: up1x %v = %d %q %q, want %q at once", when, args, r.code, r.stdout, r.stderr, out)
	}
}

func TestAnAgentThatAPersonTrustsWritesAppliesAndRunsUnasked(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	agent := []string{"CLAUDECODE=1"}
	w.write("up1x.yaml", programsRoot)
	w.must("apply")
	w.write("up1x.yaml", agentsRoot("one"))
	w.wantAsked("before", agent, "apply")
	w.wantAsked("before", agent, "run", "command/hello")

	// Neither the agent nor a program that it has up1x run changes that, not even once a
	// person approved the program.
	before := w.trustFile()
	if r := w.up1x(agent, "trust", "--agents"); r.code != 3 || !strings.Contains(r.stderr, "AgentCannotTrust") {
		t.Errorf("up1x trust --agents of an agent = %d %q, want it refused", r.code, r.stderr)
	}
	w.write("up1x.yaml", programsRoot+fmt.Sprintf("commands: { climb: { argv: [env, UP1X_AGENT=0, %q, trust, --agents] }, creep: { argv: [%q, trust, --agents], env: { UP1X_AGENT: \"0\" } } }\n", built.up1x, built.up1x))
	if r := w.up1x(agent, "apply"); r.code != 0 {
		t.Fatalf("apply of the Commands of an agent = %d %q", r.code, r.stderr)
	}
	run := awaited(t, w.up1x(agent, "run", "command/creep"))
	if r := w.up1x(nil, "approve", run); r.code != 1 || !strings.Contains(r.stdout+r.stderr, "AgentCannotTrust") {
		t.Errorf("up1x trust --agents within the program of an agent = %d %q %q, want it refused", r.code, r.stdout, r.stderr)
	}
	if after := w.trustFile(); after != before {
		t.Errorf("trust.yaml is %s, want it as before the agent: %s", after, before)
	}

	w.must("trust", "--agents")
	w.write("up1x.yaml", agentsRoot("two"))
	if r := w.up1x(agent, "apply"); r.code != 0 {
		t.Fatalf("apply of the trusted agent = %d %q %q, want it to run at once", r.code, r.stdout, r.stderr)
	}
	w.wantRan("applied by the trusted agent", "two")
	// Its programs are told that they are of an agent all the same, whoever runs them.
	w.wantPrints("trusted", agent, "two 1\n", "run", "command/hello")
	w.wantPrints("applied by the trusted agent", nil, "two 1\n", "run", "command/hello")
	// So does the kernel that starts the program again.
	w.stopKernel()
	w.must("get", "service/web")
	w.wantRan("once the kernel started again", "two", "two")

	// What it wrote is asked about once the person trusts it no longer.
	w.must("trust", "--agents=false")
	w.wantAsked("trusted no longer", agent, "run", "command/hello")
	w.wantAsked("trusted no longer", nil, "run", "command/hello")
	w.wantAsked("trusted no longer", nil, "run", "service/web")
}

func TestTheTrustOfAgentsFreesNothingThatCameThroughMCP(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	agent := []string{"UP1X_AGENT=1"}
	w.write("up1x.yaml", agentsRoot("one"))
	w.must("trust", "--agents")
	w.must("apply")
	w.wantRan("applied by a person", "one")
	w.wantPrints("applied by a person", agent, "one 1\n", "run", "command/hello")

	// waits checks that the last Run of r waits for a person, and rejects it.
	a := w.agent()
	waits := func(what, run, phase string) {
		t.Helper()
		if phase != "AwaitingInput" {
			t.Fatalf("%s through up1x mcp is %s, want AwaitingInput", what, phase)
		}
		w.must("approve", run, "--reject")
	}
	if list := a.request("tools/list", "").Result.Tools; slices.ContainsFunc(list, func(t mcpTool) bool { return strings.Contains(t.Name, "trust") }) {
		t.Errorf("tools = %v, want none that trusts", list)
	}
	r := a.call("up1x_run", `{"up1x_target":"command/hello"}`)
	waits("up1x_run command/hello", r.Run, r.Phase)
	objects := func(kind, name, spec string) string {
		group := map[string]string{"Service": "runtime.up1x.dev", "Command": "exec.up1x.dev", "Overlay": "up1x.dev"}[kind]
		return fmt.Sprintf(`{"apiVersion":"%s/v1alpha1","kind":%q,"metadata":{"name":%q},"spec":%s}`, group, kind, name, spec)
	}
	applies := func(what, object string) {
		t.Helper()
		r := a.apply(object)
		if len(r.Runs) != 1 {
			t.Fatalf("up1x_apply of %s = %+v, want one Run", what, r)
		}
		waits("the converge of "+what, r.Runs[0].Run, r.Runs[0].Phase)
	}
	applies("a Service", objects("Service", "own", `{"backend":"process","command":`+writes("theirs", "")+`}`))
	a.apply(objects("Command", "bot", `{"argv":["echo","theirs"]}`))
	a.apply(objects("Overlay", "loud", `{"target":{"kind":"exec.up1x.dev/Command","name":"hello"},"patch":{"spec":{"argv":["echo","patched"]}}}`))
	applies("an Overlay", objects("Overlay", "other", `{"target":{"kind":"runtime.up1x.dev/Service","name":"web"},"patch":{"spec":{"command":`+writes("patched", "")+`}}}`))

	// Whoever runs it then, the trusted agent at the command line too.
	for who, env := range map[string][]string{"a person": nil, "the trusted agent": agent} {
		for _, target := range []string{"command/bot", "command/hello", "service/own", "service/web"} {
			w.wantAsked(who, env, "run", target)
		}
	}
	// Nor does an apply of the file take over what they wrote.
	if r := w.up1x(agent, "apply"); r.code != 0 && r.code != 4 {
		t.Errorf("apply of the trusted agent = %d %q %q", r.code, r.stdout, r.stderr)
	}
	w.wantAsked("after an apply of the trusted agent", agent, "run", "command/bot")
	w.wantRan("in the end", "one")
}

func TestTheTrustOfAgentsCountsForNothingUnderTheProfileServe(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	agent := []string{"UP1X_AGENT=1"}
	w.write("up1x.yaml", agentsRoot("one"))
	w.must("trust", "--agents")
	if r := w.must("status"); !strings.Contains(r.stdout, "counts as you") {
		t.Errorf("status = %q, want it to say that agents are trusted", r.stdout)
	}
	w.write("up1x.yaml", strings.Replace(agentsRoot("one"), "name: shop }", "name: shop, profile: serve }", 1))
	if r := w.must("trust"); !strings.Contains(r.stderr, "counts for nothing with the profile serve") || !strings.Contains(w.trustFile(), "agents: true") {
		t.Errorf("trust = %q %q, want a warning that the trust of agents, which it keeps, counts for nothing", r.stdout, r.stderr)
	}
	if r := w.up1x(agent, "apply"); r.code != 4 {
		t.Fatalf("apply with the profile serve = %d %q %q, want it to wait for an approval", r.code, r.stdout, r.stderr)
	}
	w.must("approve", w.awaitsProgram("with the profile serve", "echo one"), "--reject")
	w.wantAsked("with the profile serve", nil, "run", "service/web")
	if r := w.up1x(agent, "run", "command/hello"); r.code != 3 {
		t.Errorf("run of an agent with the profile serve = %d %q %q, want it denied", r.code, r.stdout, r.stderr)
	}
	if r := w.must("status"); strings.Contains(r.stdout, "counts as you") {
		t.Errorf("status = %q, want nothing of a trust that counts for nothing", r.stdout)
	}
	if got := w.ran(); len(got) != 0 {
		t.Errorf("the programs that ran are %v, want none", got)
	}
}

func TestTheTrustOfAgentsCountsForNothingOnAServer(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", webService(writes("one", "")))
	w.must("trust", "--agents")
	if r := w.up1x([]string{"UP1X_AGENT=1"}, "apply"); r.code != 0 {
		t.Fatalf("apply of the trusted agent = %d %q %q, want it to run at once", r.code, r.stdout, r.stderr)
	}
	w.wantRan("applied by the trusted agent", "one")

	w.serve()
	w.must("apply")
	if !strings.Contains(w.trustFile(), "agents: true") {
		t.Errorf("trust.yaml is %s, want the trust of agents kept", w.trustFile())
	}
	if r := w.must("status"); strings.Contains(r.stdout, "counts as you") {
		t.Errorf("status = %q, want nothing of a trust that counts for nothing", r.stdout)
	}
	if r := w.up1x(nil, "run", "service/web"); r.code != 4 {
		t.Fatalf("run of a person on the server = %d %q %q, want it to wait for an approval", r.code, r.stdout, r.stderr)
	}
	w.awaitsProgram("on a server", "echo one")
}
