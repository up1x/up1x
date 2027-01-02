package why_test

import (
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/cmd/up1x/internal/why"
)

func TestEachCauseIsALineAndAnUnknownOneIsShownAsItIs(t *testing.T) {
	t.Parallel()
	list := []any{
		map[string]any{"id": "approval.irreversible"},
		map[string]any{"id": "approval.irreversible", "assumed": true},
		map[string]any{"id": "approval.root", "target": "App/a-web"},
		map[string]any{"id": "approval.program", "agents": []any{"agent:", "agent:budi"}},
		map[string]any{"id": "approval.inputs", "agents": []any{"agent:budi"}},
		map[string]any{"id": "approval.agent", "agents": []any{"agent:budi"}},
		map[string]any{"id": "approval.writer", "agents": []any{"agent:budi"}},
		map[string]any{"id": "approval.policy", "policy": "pay", "message": "ask finance"},
		map[string]any{"id": "approval.allow", "policy": "free", "contributions": []any{
			map[string]any{"field": "env", "fieldManager": "mcp"},
			map[string]any{"overlay": "patch"},
			map[string]any{"ref": map[string]any{"kind": "Host", "name": "h"}, "via": map[string]any{"declaredBy": "mcp"}},
		}},
		map[string]any{"id": "approval.allow", "policy": "free"},
		map[string]any{"id": "approval.later", "by": "budi"},
	}
	want := []string{
		"it cannot be undone",
		"nothing says that it can be undone",
		"App/a-web: it runs as root",
		"it runs a program that comes from an agent and agent:budi",
		"agent:budi chose its inputs",
		"agent:budi asks for it",
		"agent:budi wrote its spec last",
		"the Policy pay asks first: ask finance",
		"the Policy free, which would allow it, does not count: its field env was written through mcp, and the Overlay patch, written through the API, patches it, and it refers to Host/h, and there the object was written through mcp",
		"the Policy free, which would allow it, does not count: something of it was written through the API",
		`{"by":"budi","id":"approval.later"}`,
	}
	if diff := cmp.Diff(want, why.Lines(map[string]any{"why": list})); diff != "" {
		t.Errorf("Lines (-want +got):\n%s", diff)
	}
	if got := why.Lines(map[string]any{"spec": nil}); got != nil {
		t.Errorf("Lines of a plan without causes = %q, want none", got)
	}
}
