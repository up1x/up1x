package mcp

import (
	"encoding/json/jsontext"
	"testing"

	"github.com/up1x/up1x/kernel/jsonrpc"
)

func TestInitializeNeedsWhatItsRevisionRequires(t *testing.T) {
	t.Parallel()
	s := fake(nil)
	s.ActionTools = false
	refused := func(method, params string) {
		t.Helper()
		if _, err := s.handle(t.Context(), method, jsontext.Value(params)); jsonrpc.CodeOf(err) != jsonrpc.CodeInvalidParams {
			t.Errorf("%s %s = %v, want InvalidParams", method, params, err)
		}
	}
	for _, params := range []string{
		``, `{}`,
		`{"capabilities": {}, "clientInfo": {"name": "a", "version": "1"}}`,
		`{"protocolVersion": 1, "capabilities": {}, "clientInfo": {"name": "a", "version": "1"}}`,
		`{"protocolVersion": "2025-11-25", "clientInfo": {"name": "a", "version": "1"}}`,
		`{"protocolVersion": "2025-11-25", "capabilities": {}}`,
		`{"protocolVersion": "2025-11-25", "capabilities": {}, "clientInfo": "a"}`,
		`{"protocolVersion": "2025-11-25", "capabilities": {}, "clientInfo": {"name": "a"}}`,
		`{"protocolVersion": "2025-11-25", "capabilities": {}, "clientInfo": {"version": "1"}}`,
	} {
		refused("initialize", params)
		refused("tools/list", `{}`)
	}
	res, err := s.handle(t.Context(), "initialize", jsontext.Value(`{"protocolVersion": "2024-11-05", "capabilities": {}, "clientInfo": {"name": "a", "version": "1"}}`))
	if err != nil || at(res, "protocolVersion") != LegacyVersion {
		t.Fatalf("initialize of an older revision = %v, %v, want %s offered", res, err, LegacyVersion)
	}
	if _, err := s.handle(t.Context(), "tools/list", jsontext.Value(`{}`)); err != nil {
		t.Errorf("tools/list after initialize = %v", err)
	}
}
