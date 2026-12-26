package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os/exec"
	"os/user"
	"slices"
	"strings"
	"testing"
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
		"policies:\n  - { name: agents-run-hello, kind: Command, action: run, by: \"agent:"+u.Username+"\", if: \"object.metadata.name == 'hello'\", allow: true }\ncommands:\n", 1))
	w.must("trust")
	w.must("apply")
	cmd := exec.CommandContext(t.Context(), built.up1x, "mcp")
	cmd.Dir, cmd.Env = w.ws, w.env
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
	lines := bufio.NewReader(out)
	type answer struct {
		Result struct {
			Tools             []struct{ Name string }
			IsError           bool
			StructuredContent struct{ Phase, DiffID string }
		}
		Error any
	}
	request := func(method, params string) answer {
		t.Helper()
		const meta = `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}`
		if _, err := fmt.Fprintf(in, `{"jsonrpc":"2.0","id":1,"method":%q,"params":{%s%s}}`+"\n", method, meta, params); err != nil {
			t.Fatal(err)
		}
		line, err := lines.ReadBytes('\n')
		if err != nil {
			t.Fatal(err)
		}
		var a answer
		if err := json.Unmarshal(line, &a); err != nil || a.Error != nil || a.Result.IsError {
			t.Fatalf("%s: %v: %s", method, err, line)
		}
		return a
	}
	call := func(tool, args string) answer {
		t.Helper()
		return request("tools/call", fmt.Sprintf(`,"name":%q,"arguments":%s`, tool, args))
	}

	if list := request("tools/list", "").Result.Tools; !slices.ContainsFunc(list, func(t struct{ Name string }) bool { return t.Name == "up1x_run" }) {
		t.Errorf("tools = %v, want up1x_run", list)
	}
	if r := call("up1x_run", `{"up1x_target":"command/hello"}`).Result.StructuredContent; r.Phase != "Succeeded" {
		t.Errorf("up1x_run command/hello = %+v, want Succeeded", r)
	}
	const objects = `"objects":[{"apiVersion":"exec.up1x.dev/v1alpha1","kind":"Command","metadata":{"name":"bye"},"spec":{"argv":["echo","bye"]}}]`
	id := call("up1x_apply", `{`+objects+`}`).Result.StructuredContent.DiffID
	call("up1x_apply", fmt.Sprintf(`{%s,"diffId":%q}`, objects, id))
	w.must("get", "command/bye")
	// What an agent wrote through the API is freed by no Policy.
	if r := call("up1x_run", `{"up1x_target":"command/bye"}`).Result.StructuredContent; r.Phase != "AwaitingInput" {
		t.Errorf("up1x_run command/bye = %+v, want AwaitingInput", r)
	}

	if err := in.Close(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Errorf("up1x mcp, once its input ended: %v", err)
	}
}
