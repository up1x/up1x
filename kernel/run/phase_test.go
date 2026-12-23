package run_test

import (
	"errors"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/run"
)

var allEvents = []run.Event{
	run.PolicyDenied, run.PolicyObligations, run.PolicyAllowed, run.InputsSatisfied, run.InputRejected,
	run.InputExpired, run.DigestChanged, run.Redeclared, run.Cancel, run.CancelKilled, run.RefsReady,
	run.RefsFailed, run.Superseded, run.LeaseAcquired, run.LockTimeout, run.Succeeded, run.Failed,
	run.InputRequested, run.InputAnswered, run.Lost, run.RetryAutomatically, run.RetriesExhausted,
	run.AskUnknown, run.AnswerRetry, run.AnswerSucceeded, run.AnswerFailed, run.Restored, run.NotSupported, run.PlanFailed, run.SpecInvalid,
}

func TestFinalPhasesNeverChange(t *testing.T) {
	t.Parallel()
	for _, p := range []kinds.Phase{kinds.PhaseSucceeded, kinds.PhaseFailed, kinds.PhaseCancelled, kinds.PhaseDenied, kinds.PhaseExpired, kinds.PhaseStale, kinds.PhaseCompensated} {
		if !p.Final() {
			t.Errorf("%s is not final", p)
		}
		for _, e := range allEvents {
			for _, lc := range []string{"", run.LifecycleConverge, run.LifecycleDelete} {
				if _, err := run.Transition(run.State{Phase: p}, e, lc); !errors.As(err, new(*run.TransitionError)) {
					t.Errorf("%s on %s = %v, want a TransitionError", e, p, err)
				}
			}
		}
	}
}

func TestCompensatingIsNeverEntered(t *testing.T) {
	t.Parallel()
	states := []run.State{
		{Phase: kinds.PhasePending},
		{Phase: kinds.PhasePending, Condition: run.WaitingForLock},
		{Phase: kinds.PhasePending, Condition: run.WaitingForRefs},
		{Phase: kinds.PhaseRunning},
		{Phase: kinds.PhaseUnknown},
		{Phase: kinds.PhaseAwaitingInput, Awaiting: run.AwaitingObligations},
		{Phase: kinds.PhaseAwaitingInput, Awaiting: run.AwaitingRequest},
		{Phase: kinds.PhaseAwaitingInput, Awaiting: run.AwaitingUnknown},
	}
	for _, s := range states {
		for _, e := range allEvents {
			for _, lc := range []string{"", run.LifecycleConverge, run.LifecycleDelete} {
				o, err := run.Transition(s, e, lc)
				if err == nil && (o.Phase == kinds.PhaseCompensating || o.Phase == kinds.PhaseCompensated) {
					t.Errorf("%+v on %s entered %s", s, e, o.Phase)
				}
			}
		}
	}
}

func TestTransitions(t *testing.T) {
	t.Parallel()
	pending := run.State{Phase: kinds.PhasePending}
	locked := run.State{Phase: kinds.PhasePending, Condition: run.WaitingForLock}
	refs := run.State{Phase: kinds.PhasePending, Condition: run.WaitingForRefs}
	obligations := run.State{Phase: kinds.PhaseAwaitingInput, Awaiting: run.AwaitingObligations}
	request := run.State{Phase: kinds.PhaseAwaitingInput, Awaiting: run.AwaitingRequest}
	unknownInput := run.State{Phase: kinds.PhaseAwaitingInput, Awaiting: run.AwaitingUnknown}
	running := run.State{Phase: kinds.PhaseRunning}
	unknown := run.State{Phase: kinds.PhaseUnknown}
	tests := []struct {
		name      string
		from      run.State
		event     run.Event
		lifecycle string
		phase     kinds.Phase
		cond      string
		reason    string
		next      bool
	}{
		{"deny", pending, run.PolicyDenied, "", kinds.PhaseDenied, "", "", false},
		{"obligations", pending, run.PolicyObligations, "", kinds.PhaseAwaitingInput, "", "", false},
		{"digest before judging", pending, run.DigestChanged, "", kinds.PhaseStale, "", run.ReasonDigestChanged, false},
		{"not supported", pending, run.NotSupported, "", kinds.PhaseFailed, "", run.ReasonNotSupported, false},
		{"no diff", pending, run.PlanFailed, "", kinds.PhaseFailed, "", "", false},
		{"target refused", pending, run.SpecInvalid, "", kinds.PhaseFailed, "", run.ReasonInvalidSpec, false},
		{"allowed", pending, run.PolicyAllowed, "", kinds.PhasePending, run.WaitingForLock, "", false},
		{"satisfied", obligations, run.InputsSatisfied, "", kinds.PhasePending, run.WaitingForLock, "", false},
		{"rejected", obligations, run.InputRejected, "", kinds.PhaseDenied, "", run.ReasonRejected, false},
		{"input expired", obligations, run.InputExpired, "", kinds.PhaseExpired, "", "", false},
		{"digest while waiting", obligations, run.DigestChanged, "", kinds.PhaseStale, "", "", false},
		{"redeclared", locked, run.Redeclared, run.LifecycleDelete, kinds.PhaseStale, "", run.ReasonRedeclared, false},
		{"cancel pending", locked, run.Cancel, "", kinds.PhaseCancelled, "", "", false},
		{"cancel running", running, run.Cancel, "", kinds.PhaseCancelled, "", "", false},
		{"cancel killed", running, run.CancelKilled, "", kinds.PhaseUnknown, "", "", false},
		{"refs ready", refs, run.RefsReady, "", kinds.PhasePending, "", "", false},
		{"refs failed", refs, run.RefsFailed, "", kinds.PhaseFailed, "", run.ReasonRefsFailed, false},
		{"superseded", obligations, run.Superseded, run.LifecycleConverge, kinds.PhaseStale, "", run.ReasonSuperseded, false},
		{"lease", locked, run.LeaseAcquired, "", kinds.PhaseRunning, "", "", false},
		{"lease, digest changed", locked, run.DigestChanged, "", kinds.PhaseStale, "", "", false},
		{"lock timeout", locked, run.LockTimeout, "", kinds.PhaseFailed, "", run.ReasonLocked, false},
		{"succeeded", running, run.Succeeded, "", kinds.PhaseSucceeded, "", "", false},
		{"input request", running, run.InputRequested, "", kinds.PhaseAwaitingInput, "", "", false},
		{"request answered", request, run.InputAnswered, "", kinds.PhaseRunning, "", "", true},
		{"request rejected", request, run.InputRejected, "", kinds.PhaseDenied, "", run.ReasonRejected, false},
		{"request expired", request, run.InputExpired, "", kinds.PhaseExpired, "", run.ReasonExpired, false},
		{"request, digest changed", request, run.DigestChanged, "", kinds.PhaseStale, "", run.ReasonDigestChanged, false},
		{"running, digest changed", running, run.DigestChanged, "", kinds.PhaseStale, "", run.ReasonDigestChanged, false},
		{"lost", running, run.Lost, "", kinds.PhaseUnknown, "", "", false},
		{"retry", unknown, run.RetryAutomatically, "", kinds.PhaseRunning, "", "", true},
		{"exhausted", unknown, run.RetriesExhausted, "", kinds.PhaseFailed, "", run.ReasonUnknownRetriesExhausted, false},
		{"ask", unknown, run.AskUnknown, "", kinds.PhaseAwaitingInput, "", "", false},
		{"answer retry", unknownInput, run.AnswerRetry, "", kinds.PhaseRunning, "", "", true},
		{"assume succeeded", unknownInput, run.AnswerSucceeded, "", kinds.PhaseSucceeded, "", "", false},
		{"assume failed", unknownInput, run.AnswerFailed, "", kinds.PhaseFailed, "", "", false},
		{"unknown input expired", unknownInput, run.InputExpired, "", kinds.PhaseFailed, "", run.ReasonUnknownUnresolved, false},
		{"restored pending", locked, run.Restored, "", kinds.PhaseStale, "", run.ReasonRestored, false},
		{"restored running", running, run.Restored, "", kinds.PhaseUnknown, "", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			o, err := run.Transition(tt.from, tt.event, tt.lifecycle)
			if err != nil {
				t.Fatal(err)
			}
			if o.Phase != tt.phase || o.Condition != tt.cond || o.NextAttempt != tt.next || (tt.reason != "" && o.Reason != tt.reason) {
				t.Errorf("got %+v", o)
			}
		})
	}
}

func TestLifecycleTransitionsNeedTheirStep(t *testing.T) {
	t.Parallel()
	locked := run.State{Phase: kinds.PhasePending, Condition: run.WaitingForLock}
	if _, err := run.Transition(locked, run.Redeclared, run.LifecycleConverge); err == nil {
		t.Error("Redeclared applies to a converge Run")
	}
	if _, err := run.Transition(locked, run.Superseded, run.LifecycleDelete); err == nil {
		t.Error("Superseded applies to a delete Run")
	}
	if _, err := run.Transition(run.State{Phase: kinds.PhaseRunning}, run.Superseded, run.LifecycleConverge); err == nil {
		t.Error("Superseded applies to an invoked Run")
	}
	if _, err := run.Transition(run.State{Phase: kinds.PhaseAwaitingInput, Awaiting: run.AwaitingUnknown}, run.Restored, ""); err == nil {
		t.Error("Restored applies to a Run awaiting an Unknown answer")
	}
}

func TestAStaleRunTellsWhetherAnAttemptOfItMayHaveTakenEffect(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		events []run.Event
		want   bool
	}{
		"changed before its start":                      {events: []run.Event{run.DigestChanged}},
		"changed before its first invoke":               {events: []run.Event{run.LeaseAcquired, run.DigestChanged}},
		"changed while it waited for a password":        {events: []run.Event{run.LeaseAcquired, run.PasswordNeeded, run.DigestChanged}},
		"restored before its start":                     {events: []run.Event{run.Restored}},
		"restored while it waited for a password":       {events: []run.Event{run.LeaseAcquired, run.PasswordNeeded, run.Restored}},
		"changed before an automatic attempt":           {events: []run.Event{run.LeaseAcquired, run.Lost, run.RetryAutomatically, run.DigestChanged}, want: true},
		"changed before the attempt a person asked for": {events: []run.Event{run.LeaseAcquired, run.Lost, run.AskUnknown, run.AnswerRetry, run.DigestChanged}, want: true},
		"changed while its plugin waited for an Input":  {events: []run.Event{run.LeaseAcquired, run.InputRequested, run.DigestChanged}, want: true},
		"changed after that Input was answered":         {events: []run.Event{run.LeaseAcquired, run.InputRequested, run.InputAnswered, run.DigestChanged}, want: true},
		"restored while its plugin waited for an Input": {events: []run.Event{run.LeaseAcquired, run.InputRequested, run.Restored}, want: true},
		"changed while it waited for its children":      {events: []run.Event{run.LeaseAcquired, run.Waits, run.DigestChanged}, want: true},
		"changed after its children ended":              {events: []run.Event{run.LeaseAcquired, run.Waits, run.Wake, run.DigestChanged}, want: true},
		"changed after a restore while it ran":          {events: []run.Event{run.LeaseAcquired, run.Restored, run.RetryAutomatically, run.DigestChanged}, want: true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := run.Created{Status: kinds.RunStatus{Phase: kinds.PhasePending, Attempt: 1}}
			for _, e := range append([]run.Event{run.PolicyAllowed}, tt.events...) {
				if err := c.Advance(e, "", "", time.Unix(0, 0)); err != nil {
					t.Fatal(err)
				}
			}
			if c.Status.Phase != kinds.PhaseStale || c.Status.Invoked != tt.want {
				t.Errorf("Run = %s, invoked %t; want Stale, invoked %t", c.Status.Phase, c.Status.Invoked, tt.want)
			}
		})
	}
}
