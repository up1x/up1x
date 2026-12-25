package cli

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/userconfig"
)

func TestTheFinalPhasesAreThoseOfARunThatEnded(t *testing.T) {
	t.Parallel()
	for _, p := range []kinds.Phase{
		kinds.PhasePending, kinds.PhaseDenied, kinds.PhaseAwaitingInput, kinds.PhaseStale, kinds.PhaseExpired, kinds.PhaseRunning,
		kinds.PhaseSucceeded, kinds.PhaseFailed, kinds.PhaseCompensating, kinds.PhaseCompensated, kinds.PhaseCancelled, kinds.PhaseUnknown,
	} {
		if slices.Contains(finalPhases, p) != p.Final() {
			t.Errorf("status takes %s for final: %v, want %v", p, !p.Final(), p.Final())
		}
	}
}

func TestStatusHasWhatIsNotReadyFirstAndNothingControlsTheTerminal(t *testing.T) {
	t.Parallel()
	const evil = "port \x1b[2J\r\nis taken"
	ready := func(status, reason, message string) map[string]any {
		return map[string]any{"type": "Ready", "status": status, "reason": reason, "message": message}
	}
	var out bytes.Buffer
	printRows(&out, objectRows([]object.Object{
		service("fine", nil, ready("True", "Running", "")), service("none", nil),
		service("bad", nil, ready("False", "Exited", evil)), service("late", nil, ready("Unknown", "Checking", "")),
	}))
	want := []string{"KIND", "Service bad False", "Service late Unknown", "Service fine True", "Service none -"}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != len(want) || strings.ContainsAny(out.String(), "\x1b\r") {
		t.Fatalf("status printed %q, want %d lines without control characters", out.String(), len(want))
	}
	for i, l := range lines {
		if !strings.HasPrefix(strings.Join(strings.Fields(l), " "), want[i]) {
			t.Errorf("line %d = %q, want %q", i, l, want[i])
		}
	}
	if !strings.Contains(lines[1], "is taken") || !strings.HasSuffix(lines[2], "Checking") {
		t.Errorf("status printed %q, want why two are not Ready", lines[1:3])
	}
}

func TestWhyAWorkspaceIsNotLoadedNeverControlsTheTerminal(t *testing.T) {
	t.Parallel()
	const why = "the workspace is not loaded: \x1b[2J\x1b[31mPolicy\r x\nrun up1x apply\u202e"
	for _, styled := range []bool{false, true} {
		var out bytes.Buffer
		// With a server, no record of trust is looked up.
		s := &session{env: &Env{Stdout: &out, Stderr: &out}, remote: &userconfig.Context{}, styled: styled}
		err := &jsonrpc.Error{Code: jsonrpc.CodeWaiting, Message: why, Data: &jsonrpc.ErrorData{Reason: api.ReasonNotLoaded}}
		if err := s.printNotLoaded(err); err != nil {
			t.Fatal(err)
		}
		if got := out.String(); strings.ContainsAny(got, "\x1b\r\u202e") || strings.Count(got, "\n") != 2 || !strings.Contains(got, "\nrun up1x apply") {
			t.Errorf("status printed %q, want the two lines without control characters", got)
		}
	}
}

func TestStatusNamesTheCommandOnlyOfWhatItAnswers(t *testing.T) {
	t.Parallel()
	input := func(run, typ string) inputObject {
		return inputObject{Spec: kinds.InputSpec{RunRef: run, Type: typ}}
	}
	run := runObject{Metadata: object.Meta{Name: "r1"}, Spec: kinds.RunSpec{Target: kinds.ObjectRef{Kind: "Service", Name: "web"}, Action: "apply"}}
	got := inputRows([]inputObject{input("r1", kinds.InputApproval), input("r1", kinds.InputChoice), input("r2", kinds.InputApproval)}, []runObject{run})
	want := [][]string{
		{"Service/web", "apply", "approval", "up1x approve r1"},
		{"Service/web", "apply", "choice", "-"}, // What became of a Run is not told by up1x approve.
		{"-", "-", "approval", "up1x approve r2"},
	}
	if !slices.EqualFunc(got[1:], want, slices.Equal[[]string]) {
		t.Errorf("inputs = %q, want %q", got[1:], want)
	}
}
