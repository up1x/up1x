package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"os/user"
	"slices"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/apply"
)

func TestAnAgentRunsAndAppliesOverStdio(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	u, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	// An allow frees an agent only when it names the agent.
	w.write("up1x.yaml", strings.Replace(w.entry(), "commands:\n",
		"policies:\n  - { name: agents-run-hello, kind: Command, action: run, by: \"agent:"+u.Username+"\", when: \"object.metadata.name == 'hello'\", allow: true }\ncommands:\n", 1))
	w.must("apply")
	a := w.agent()

	if list := a.request("tools/list", "").Result.Tools; !slices.ContainsFunc(list, func(t mcpTool) bool { return t.Name == "up1x_run" }) {
		t.Errorf("tools = %v, want up1x_run", list)
	}
	if r := a.call("up1x_run", `{"up1x_target":"command/hello"}`); r.Phase != "Succeeded" {
		t.Errorf("up1x_run command/hello = %+v, want Succeeded", r)
	}
	a.apply(`{"apiVersion":"exec.up1x.dev/v1alpha1","kind":"Command","metadata":{"name":"bye"},"spec":{"argv":["echo","bye"]}}`)
	w.must("get", "command/bye")
	// What an agent wrote through the API is freed by no Policy.
	r := a.call("up1x_run", `{"up1x_target":"command/bye"}`)
	if r.Phase != "AwaitingInput" {
		t.Errorf("up1x_run command/bye = %+v, want AwaitingInput", r)
	}
	// Nor does it take away what a person is to answer.
	for target, reason := range map[string]string{"input/" + r.Run + "-0": apply.ReasonKindNotApplicable, "run/" + r.Run: apply.ReasonRunNotEnded} {
		a := a.request("tools/call", fmt.Sprintf(`,"name":"up1x_delete","arguments":{"up1x_target":%q}`, target))
		if got := a.Result.StructuredContent.Error.Reason; got != reason {
			t.Errorf("up1x_delete %s = %q, want %s", target, got, reason)
		}
	}
	if r := w.must("approve", r.Run); !strings.Contains(r.stderr, "✓ command/bye succeeded") {
		t.Errorf("approve printed %q, want the Run to go on", r.stderr)
	}

	if err := a.in.Close(); err != nil {
		t.Fatal(err)
	}
	if err := a.cmd.Wait(); err != nil {
		t.Errorf("up1x mcp, once its input ended: %v", err)
	}
}

// mcpAgent is an agent whose only way to up1x is up1x mcp.
type mcpAgent struct {
	t     *testing.T
	cmd   *exec.Cmd
	in    io.WriteCloser
	lines *bufio.Reader
}

// mcpTool is what the tests read of a tool.
type mcpTool struct {
	Name        string
	Annotations struct{ ReadOnlyHint, DestructiveHint bool }
}

// mcpAnswer is what the tests read of an answer of up1x mcp.
type mcpAnswer struct {
	Result struct {
		Tools             []mcpTool
		IsError           bool
		StructuredContent mcpResult
	}
	Error any
}

// mcpResult is what the tests read of the result of a tool.
type mcpResult struct {
	Step               string
	Run, Phase, DiffID string
	Runs               []struct{ Run, Phase string }
	Error              struct{ Reason, Message string }
	Next               string
	Why                []string
	Target, Log        string
	Steps              []mcpResult
	// Of an object.
	Status struct{ Phase string }
	Items  []struct {
		// Of a Run.
		Run, Step, Target, Phase, Principal, OnBehalfOf, ParentRun string

		Metadata struct{ Name string }
		// Spec is that of an Input.
		Spec struct {
			Plan struct {
				Nodes []struct {
					Step, When string
					Finally    bool
				}
			}
		}
	}
}

// agent starts up1x mcp in the workspace, until the test ends.
func (w *world) agent(flags ...string) *mcpAgent {
	w.t.Helper()
	cmd := exec.CommandContext(w.t.Context(), built.up1x, append([]string{"mcp"}, flags...)...)
	cmd.Dir, cmd.Env = w.ws, w.env
	return startAgent(w.t, cmd)
}

// startAgent starts cmd, an up1x mcp, until the test ends.
func startAgent(t *testing.T, cmd *exec.Cmd) *mcpAgent {
	t.Helper()
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = in.Close(); _ = cmd.Wait() })
	return &mcpAgent{t: t, cmd: cmd, in: in, lines: bufio.NewReader(out)}
}

func (a *mcpAgent) request(method, params string) (out mcpAnswer) {
	a.t.Helper()
	line := a.line(method, params)
	if err := json.Unmarshal(line, &out); err != nil || out.Error != nil {
		a.t.Fatalf("%s: %v: %s", method, err, line)
	}
	return out
}

// line is request, and returns the answer as it is.
func (a *mcpAgent) line(method, params string) []byte {
	a.t.Helper()
	const meta = `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}`
	if _, err := fmt.Fprintf(a.in, `{"jsonrpc":"2.0","id":1,"method":%q,"params":{%s%s}}`+"\n", method, meta, params); err != nil {
		a.t.Fatal(err)
	}
	line, err := a.lines.ReadBytes('\n')
	if err != nil {
		a.t.Fatal(err)
	}
	return line
}

// call calls a tool that has to succeed.
func (a *mcpAgent) call(tool, args string) mcpResult {
	a.t.Helper()
	out := a.request("tools/call", fmt.Sprintf(`,"name":%q,"arguments":%s`, tool, args))
	if out.Result.IsError {
		a.t.Fatalf("%s %s: %+v", tool, args, out.Result.StructuredContent.Error)
	}
	return out.Result.StructuredContent
}

// refused calls a tool that has to fail, and returns the reason and the message.
func (a *mcpAgent) refused(tool, args string) (reason, message string) {
	a.t.Helper()
	out := a.request("tools/call", fmt.Sprintf(`,"name":%q,"arguments":%s`, tool, args))
	if !out.Result.IsError {
		a.t.Fatalf("%s %s = %+v, want it refused", tool, args, out.Result.StructuredContent)
	}
	return out.Result.StructuredContent.Error.Reason, out.Result.StructuredContent.Error.Message
}

// apply applies objects, JSON objects joined by commas, in the two steps of up1x_apply.
func (a *mcpAgent) apply(objects string) mcpResult {
	a.t.Helper()
	id := a.call("up1x_apply", `{"objects":[`+objects+`]}`).DiffID
	return a.call("up1x_apply", fmt.Sprintf(`{"objects":[%s],"diffId":%q}`, objects, id))
}
