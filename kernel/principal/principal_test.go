package principal

import (
	"errors"
	"os"
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestFromCallerWithAgentMarkerIsAgentOnCLI(t *testing.T) {
	m := Markers([]string{"HOME=/home/budi", "CLAUDECODE=1"})
	if diff := cmp.Diff([]string{"CLAUDECODE"}, m); diff != "" {
		t.Fatalf("markers (-want +got):\n%s", diff)
	}
	p, err := FromCaller("budi", m, CLI)
	if err != nil || p.String() != "agent:budi" {
		t.Fatalf("got %v, %v", p, err)
	}
}

func TestFromCallerThroughMCPIsAgent(t *testing.T) {
	p, err := FromCaller("budi", nil, MCP)
	if err != nil || p != Agent("budi") {
		t.Fatalf("got %v, %v", p, err)
	}
	p, _ = FromCaller("budi", nil, CLI)
	if p != User("budi") {
		t.Fatalf("got %v", p)
	}
}

func TestMarkersIgnoreConfigurationVariables(t *testing.T) {
	m := Markers([]string{"CODEX_HOME=/x", "AI_AGENT=", "CLAUDECODE=0", "CLAUDE_CONFIG_DIR=/y", "UP1X_AGENT=1", "AI_AGENT=x"})
	if diff := cmp.Diff([]string{"AI_AGENT", "UP1X_AGENT"}, m); diff != "" {
		t.Fatalf("(-want +got):\n%s", diff)
	}
}

func TestUnknownSurfaceIsRejected(t *testing.T) {
	if _, err := ParseSurface("email"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("got %v", err)
	}
	if _, err := FromCaller("budi", nil, "email"); err == nil {
		t.Fatal("accepted surface email")
	}
}

func TestRunFromRefsAfterAgentApplyIsAgent(t *testing.T) {
	// The Run that changed the output was the owner's, but the spec it
	// propagated into was applied by an agent.
	p, err := Derive(false, User("budi"), Agent("budi"))
	if err != nil || p != Agent("budi") {
		t.Fatalf("got %v, %v", p, err)
	}
}

func TestChildOfAgenticActionIsAgent(t *testing.T) {
	p, _ := Derive(true, User("budi"))
	if p != Agent("budi") {
		t.Fatalf("got %v", p)
	}
	p, _ = Derive(false, User("budi"))
	if p != User("budi") {
		t.Fatalf("got %v", p)
	}
}

func TestForCELOwnerHasOwnerAndLocalGroups(t *testing.T) {
	groups := map[string][]string{"finance": {"user:budi"}, "dev": {"user:ani"}}
	got := ForCEL(Agent("budi"), CLI, "budi", groups)
	want := CEL{Name: "budi", Type: "agent", Groups: []string{"finance", "owner"}, Surface: "cli"}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Fatalf("(-want +got):\n%s", diff)
	}
}

func TestParseAndCreatedBy(t *testing.T) {
	for _, s := range []string{"group:owner", "budi", "user:", "kernel"} {
		if _, err := Parse(s); err == nil {
			t.Errorf("Parse(%q) accepted", s)
		}
	}
	for _, s := range []string{"kernel", "plugin:exec", "user:budi", "agent:budi"} {
		if err := CheckCreatedBy(s); err != nil {
			t.Errorf("CheckCreatedBy(%q): %v", s, err)
		}
	}
	if err := CheckCreatedBy("plugin:"); err == nil {
		t.Error("accepted plugin:")
	}
}

func TestOwnerRefusesRoot(t *testing.T) {
	if _, err := ownerOf(0, false); !errors.Is(err, ErrRoot) {
		t.Fatalf("got %v", err)
	}
	if os.Getuid() != 0 {
		if name, err := Owner(false); err != nil || name == "" {
			t.Fatalf("Owner: %q, %v", name, err)
		}
	}
}

func TestOwnerIsRootOnlyWithLeave(t *testing.T) {
	if name, err := ownerOf(0, true); err != nil || name != "root" {
		t.Fatalf("ownerOf(0, true) = %q, %v, want root", name, err)
	}
	for _, v := range []string{"", "0", "true", "yes", " 1"} {
		if AllowRoot(v) {
			t.Errorf("AllowRoot(%q) = true", v)
		}
	}
	if !AllowRoot("1") {
		t.Error("AllowRoot(1) = false")
	}
}
