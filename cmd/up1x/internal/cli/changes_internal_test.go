package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/render"
)

func TestAnObjectThatDidNotChangeIsPrintedOnlyWithItsWarning(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	printChanges(&session{env: &Env{Stdout: &out}}, []apply.Change{
		{Target: render.ObjectRef{Kind: "Db", Name: "db"}, Op: apply.OpNone},
		{Target: render.ObjectRef{Kind: "App", Name: "web"}, Op: apply.OpNone, Warnings: []string{"it does not render"}},
	}, false)
	if want := "  ! app/web\n      warning: it does not render\n"; out.String() != want {
		t.Errorf("changes = %q, want %q", out.String(), want)
	}
}

func TestNothingInAWarningControlsTheTerminal(t *testing.T) {
	t.Parallel()
	const evil = "/spec/\x1b[2J\r: no such key"
	var out bytes.Buffer
	s := &session{env: &Env{Stdout: &out, Stderr: &out}}
	printChanges(s, []apply.Change{{Target: render.ObjectRef{Kind: "App", Name: "web"}, Op: apply.OpNone, Warnings: []string{evil}}}, false)
	printWarnings(s, []string{evil})
	if got := out.String(); strings.ContainsAny(got, "\x1b\r") || strings.Count(got, "no such key") != 2 {
		t.Errorf("printed %q, want both warnings without control characters", got)
	}
}
