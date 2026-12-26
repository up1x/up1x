package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/kinds"
)

func TestTheTableShowsWhatAPackageWas(t *testing.T) {
	light := kinds.Traits{Effect: kinds.EffectRead, Reversibility: kinds.Reversible, Idempotent: new(true), DryRun: new(true), Privilege: kinds.PrivilegeUser, RunsPrograms: new(false)}
	heavy := (*kinds.Traits)(nil).Complete()
	action := func(name string, tr kinds.Traits) apply.InstallAction {
		return apply.InstallAction{Name: name, Traits: tr}
	}
	var out bytes.Buffer
	printTable(&session{env: &Env{Stdout: &out}}, &apply.InstallTable{Packages: []apply.InstallPackage{{
		Name: "dev", Source: "./dev", Version: "1.1.0", Change: apply.InstallChanged, Permissions: []string{"privileged"},
		Kinds: []apply.InstallKind{
			{Kind: "d/Host", Actions: []apply.InstallAction{action("same", light), action("heavier", heavy), action("more", light)}},
			{Kind: "d/New", Actions: []apply.InstallAction{action("run", light)}},
		},
		Was: &apply.InstallWas{Version: "1.0.0", Kinds: []apply.InstallKind{
			{Kind: "d/Gone", Actions: []apply.InstallAction{action("run", light)}},
			{Kind: "d/Host", Actions: []apply.InstallAction{action("same", light), action("heavier", light), action("less", light)}},
		}},
	}}})
	want := `changed dev 1.1.0 (./dev)
  was: 1.0.0
  permissions: privileged (was none)
  kind d/Host
    action same: read, reversible, idempotent, dry run, user
    action heavier: write, irreversible, not idempotent, no dry run, root, runs programs (was read, reversible, idempotent, dry run, user)
    action more: read, reversible, idempotent, dry run, user (new)
    action less: removed
  kind d/New
    action run: read, reversible, idempotent, dry run, user
  kind d/Gone: removed
`
	if out.String() != want {
		t.Errorf("table =\n%s\nwant\n%s", out.String(), want)
	}
}

func TestNothingInTheTableControlsTheTerminal(t *testing.T) {
	const evil = "privileged\r\x1b[2K\n\u202e  permissions: exec"
	kindsOf := func(name string) []apply.InstallKind {
		return []apply.InstallKind{{Kind: name, Actions: []apply.InstallAction{{Name: evil, Traits: kinds.Traits{Effect: evil}}}}}
	}
	var out bytes.Buffer
	printTable(&session{env: &Env{Stdout: &out}}, &apply.InstallTable{Packages: []apply.InstallPackage{{
		Name: evil, Source: evil, Version: evil, Commit: evil, Change: apply.InstallChanged, Permissions: []string{evil},
		ToolProblems: []string{evil}, Kinds: kindsOf(evil),
		Objects:   []apply.InstallObject{{Kind: evil, Name: evil}},
		Proposals: []apply.InstallProposal{{Name: evil, Spec: map[string]any{evil: evil}}},
		Was:       &apply.InstallWas{Version: "1" + evil, Permissions: []string{"was " + evil}, Kinds: kindsOf("gone " + evil)},
	}}})
	if strings.ContainsAny(out.String(), "\r\x1b\u202e") {
		t.Errorf("table = %q, want no control characters", out.String())
	}
	for line := range strings.Lines(out.String()) {
		if strings.HasPrefix(line, "  permissions: exec") {
			t.Errorf("table = %q, want no line of a value", out.String())
		}
	}
	if !strings.Contains(out.String(), "\n  permissions: privileged") {
		t.Errorf("table = %q, want the permission", out.String())
	}
}
