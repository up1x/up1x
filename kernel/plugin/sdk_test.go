package plugin_test

import (
	"encoding/json/jsontext"
	"os/exec"
	"testing"

	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/value"
)

// startRaw starts the program at path with a JSON-RPC connection to it and
// no Launcher.
func startRaw(t *testing.T, path string) *jsonrpc.Conn {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), path)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	conn := jsonrpc.New(stdout, stdin, jsonrpc.Options{Closer: stdin})
	go func() { _ = conn.Serve(t.Context()) }()
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = cmd.Wait()
	})
	return conn
}

func TestSDKHandshakeMatchesTheProtocolSchema(t *testing.T) {
	t.Parallel()
	path := kerneltest.TestPlugin(t, testPlugin, map[string]any{
		"kinds": []string{"Widget"}, "capabilities": map[string]any{"someday": map[string]any{}},
	})
	conn := startRaw(t, path)
	var raw jsontext.Value
	err := conn.Call(t.Context(), plugin.MethodInitialize, plugin.InitializeParams{
		ProtocolVersions: []string{"1"}, Kernel: "0.1.0", GrantedPermissions: []string{}, Project: "p",
	}, &raw)
	if err != nil {
		t.Fatal(err)
	}
	v, err := value.Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := compile(t, "initialize.result").Validate(v); err != nil {
		t.Errorf("initialize result %s: %v", raw, err)
	}
	var res plugin.InitializeResult
	if err := value.Unmarshal(raw, &res); err != nil {
		t.Fatal(err)
	}
	if res.Plugin.Name != "testplugin" || !res.Roles.Actions || res.Capabilities["someday"] == nil {
		t.Errorf("initialize = %+v", res)
	}
	if err := conn.Call(t.Context(), plugin.MethodShutdown, nil, nil); err != nil {
		t.Errorf("shutdown: %v", err)
	}
}
