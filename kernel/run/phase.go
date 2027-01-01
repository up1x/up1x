package run

import (
	"fmt"

	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/policy"
)

// Conditions of a Pending Run, and what an AwaitingInput Run waits for.
const (
	// WaitingForLock: the Run may start once it holds its lease.
	WaitingForLock = "WaitingForLock"
	// WaitingForRefs: a converge Run waits for the converge of the objects
	// it reads outputs from.
	WaitingForRefs = "WaitingForRefs"
	// WaitingForChildren: a Running Run of an orchestrator waits, with no
	// invoke open, for its child Runs or its time to wake.
	WaitingForChildren = "WaitingForChildren"

	// AwaitingObligations: the Run waits for the Inputs that Policy asked.
	AwaitingObligations = "Obligations"
	// AwaitingRequest: the plugin asked for an Input while it ran.
	AwaitingRequest = "Request"
	// AwaitingUnknown: the Run waits for an answer about an invoke whose
	// outcome is not known.
	AwaitingUnknown = "Unknown"
	// AwaitingPassword: a Running Run that needs root waits, before its
	// invoke, for the password the kernel no longer holds for it, such as
	// after the kernel restarted or the cache expired.
	AwaitingPassword = "Password"
)

// Reasons of a phase.
const (
	ReasonRejected                = "Rejected"
	ReasonRedeclared              = "Redeclared"
	ReasonRefsFailed              = "RefsFailed"
	ReasonSuperseded              = "Superseded"
	ReasonRestored                = "Restored"
	ReasonUnknownRetriesExhausted = "UnknownRetriesExhausted"
	ReasonUnknownUnresolved       = "UnknownUnresolved"
	ReasonDigestChanged           = "DigestChanged"
	// ReasonPolicyNeedsRuntimeValue fails a Run on a Composition whose
	// decision depends on a value not known before it starts.
	ReasonPolicyNeedsRuntimeValue = policy.ReasonPolicyNeedsRuntimeValue
	// ReasonCallFailed fails a Run on a Composition one of whose child Runs
	// did not succeed.
	ReasonCallFailed = "CallFailed"
	ReasonLocked     = "Locked"
	// ReasonHeldByAncestor fails a child Run whose target a Run it descends
	// from holds the lease on: leases are not reentrant.
	ReasonHeldByAncestor = "HeldByAncestor"
	ReasonExpired        = "Expired"
	ReasonCancelled      = "Cancelled"
	// ReasonTimeout fails a Run whose action was stopped at its timeout and surely
	// ended, and one of an orchestrator that ran past the bound of the whole Run.
	ReasonTimeout = "Timeout"
	// ReasonNotSupported fails a Run that the kernel cannot run yet, such
	// as one whose action needs root. The kernel may give a more precise
	// reason.
	ReasonNotSupported = "NotSupported"
)

// State is where a Run stands: its phase, the condition of a Pending Run,
// and what an AwaitingInput Run waits for.
type State struct {
	Phase kinds.Phase
	// Condition is WaitingForLock or WaitingForRefs for a Pending Run that
	// Policy has judged or that waits for its upstream objects. It is empty
	// for a Pending Run that Policy has not judged yet. It is
	// WaitingForChildren for a Running Run of an orchestrator that waits.
	Condition string
	// Timer reports a Run that waits for its children until a time to wake
	// at the latest.
	Timer bool
	// Awaiting is AwaitingObligations, AwaitingRequest or AwaitingUnknown
	// for an AwaitingInput Run.
	Awaiting string
}

// running reports whether a Run in state s is Running other than waiting for its
// children, with no invoke open.
func (s State) running() bool {
	return s.Phase == kinds.PhaseRunning && s.Condition != WaitingForChildren
}

// Event is something that happens to a Run.
type Event string

// Events.
const (
	PolicyDenied      Event = "PolicyDenied"
	PolicyObligations Event = "PolicyObligations"
	PolicyAllowed     Event = "PolicyAllowed"
	InputsSatisfied   Event = "InputsSatisfied"
	InputRejected     Event = "InputRejected"
	InputExpired      Event = "InputExpired"
	DigestChanged     Event = "DigestChanged"
	// Redeclared: the object that a delete Run deletes is declared again.
	Redeclared Event = "Redeclared"
	Cancel     Event = "Cancel"
	// CancelKilled: the plugin did not stop when asked, and its process was
	// killed.
	CancelKilled Event = "CancelKilled"
	RefsReady    Event = "RefsReady"
	RefsFailed   Event = "RefsFailed"
	// Superseded: the generation of the object of a converge Run that has
	// not been invoked rose again.
	Superseded Event = "Superseded"
	// LeaseAcquired: the Run got its lease, or needs none, and its digest
	// is unchanged.
	LeaseAcquired Event = "LeaseAcquired"
	// NotSupported: the kernel cannot run the Run yet.
	NotSupported Event = "NotSupported"
	// PlanFailed: the plugin gave no diff for the approval of the Run.
	PlanFailed Event = "PlanFailed"
	// SpecInvalid: the plugin refuses the target of a Run of an
	// orchestrator, or it does not render with the calls the plugin named.
	SpecInvalid Event = "SpecInvalid"
	// NeedsRuntimeValue: a decision about the tree of a Composition depends
	// on a value not known before the Run starts.
	NeedsRuntimeValue Event = "NeedsRuntimeValue"
	LockTimeout       Event = "LockTimeout"
	// HeldByAncestor: the lease the Run waits for is held by a Run it
	// descends from, which waits for it in turn.
	HeldByAncestor Event = "HeldByAncestor"
	Succeeded      Event = "Succeeded"
	Failed         Event = "Failed"
	// InputRequested: the plugin asked for an Input.
	InputRequested Event = "InputRequested"
	// PasswordNeeded: a Running Run that needs root asks for the password
	// again before its invoke.
	PasswordNeeded Event = "PasswordNeeded"
	InputAnswered  Event = "InputAnswered"
	// Lost: the kernel or the plugin died during the invoke, or the call
	// timed out and what it ran may still run.
	Lost Event = "Lost"
	// RetryAutomatically: an Unknown Run of an action that may run again
	// is retried.
	RetryAutomatically Event = "RetryAutomatically"
	// RetriesExhausted: the automatic retries of an Unknown Run of an
	// action with the effect none or read ran out.
	RetriesExhausted Event = "RetriesExhausted"
	// AskUnknown: an Unknown Run waits for a person to say what happened.
	AskUnknown      Event = "AskUnknown"
	AnswerRetry     Event = "AnswerRetry"
	AnswerSucceeded Event = "AnswerSucceeded"
	AnswerFailed    Event = "AnswerFailed"
	// Restored: the store was restored from a backup.
	Restored Event = "Restored"
	// Waits: the invoke of an orchestrator ended with Waiting.
	Waits Event = "Waits"
	// Wake: what an orchestrator waits for came.
	Wake Event = "Wake"
	// TimedOut: the action was stopped at its timeout and nothing of it runs any
	// more, or an orchestrator ran past the bound of the whole Run.
	TimedOut Event = "TimedOut"
)

// Outcome is where an event takes a Run.
type Outcome struct {
	State
	// Reason explains a final phase other than Succeeded.
	Reason string
	// Code is the error code of a Run that failed with one.
	Code      int
	Retryable bool
	// NextAttempt reports that the attempt of the Run rises by one.
	NextAttempt bool
}

// TransitionError reports an event that cannot happen to a Run in its
// state.
type TransitionError struct {
	From  State
	Event Event
}

func (e *TransitionError) Error() string {
	if e.From.Phase.Final() {
		return fmt.Sprintf("run in final phase %s cannot change on %s", e.From.Phase, e.Event)
	}
	return fmt.Sprintf("run in phase %s (%s%s) cannot change on %s", e.From.Phase, e.From.Condition, e.From.Awaiting, e.Event)
}

// Transition returns where e takes a Run in state s. A final phase never
// changes. lifecycle is the step of the lifecycle that the action of the Run
// is, LifecycleConverge or LifecycleDelete, or empty for another action.
func Transition(s State, e Event, lifecycle string) (Outcome, error) {
	o, ok := transition(s, e, lifecycle)
	if !ok || s.Phase.Final() {
		return Outcome{}, &TransitionError{From: s, Event: e}
	}
	return o, nil
}

// Lifecycle steps that some transitions depend on.
const (
	LifecycleConverge = "converge"
	LifecycleDelete   = "delete"
	LifecycleAdopt    = "adopt"
)

func to(p kinds.Phase, reason string) Outcome {
	return Outcome{Phase: p, Reason: reason}
}

func pending(cond string) Outcome {
	return Outcome{Phase: kinds.PhasePending, Condition: cond}
}

func awaiting(what string) Outcome {
	return Outcome{Phase: kinds.PhaseAwaitingInput, Awaiting: what}
}

func transition(s State, e Event, lifecycle string) (Outcome, bool) {
	waitingObligations := s.Phase == kinds.PhaseAwaitingInput && s.Awaiting == AwaitingObligations
	notInvoked := s.Phase == kinds.PhasePending || waitingObligations
	switch {
	case e == Cancel && (s.Phase == kinds.PhasePending || s.Phase == kinds.PhaseAwaitingInput || s.Phase == kinds.PhaseRunning):
		return to(kinds.PhaseCancelled, ReasonCancelled), true
	case e == Redeclared && lifecycle == LifecycleDelete && notInvoked:
		return to(kinds.PhaseStale, ReasonRedeclared), true
	case e == Superseded && lifecycle == LifecycleConverge && notInvoked:
		return to(kinds.PhaseStale, ReasonSuperseded), true
	case e == Restored && (s.Phase == kinds.PhasePending || (s.Phase == kinds.PhaseAwaitingInput && s.Awaiting != AwaitingUnknown)):
		return to(kinds.PhaseStale, ReasonRestored), true
	case e == Restored && s.Phase == kinds.PhaseRunning:
		return to(kinds.PhaseUnknown, ""), true
	}
	switch s.Phase {
	case kinds.PhasePending:
		return fromPending(s, e)
	case kinds.PhaseAwaitingInput:
		return fromAwaiting(s, e)
	case kinds.PhaseRunning:
		if s.Condition == WaitingForChildren {
			return fromWaiting(e)
		}
		return fromRunning(e)
	case kinds.PhaseUnknown:
		return fromUnknown(e)
	default:
	}
	return Outcome{}, false
}

func fromPending(s State, e Event) (Outcome, bool) {
	switch s.Condition {
	case "":
		switch e {
		case PolicyDenied:
			return to(kinds.PhaseDenied, ""), true
		case PolicyObligations:
			return awaiting(AwaitingObligations), true
		case PolicyAllowed:
			return pending(WaitingForLock), true
		case DigestChanged:
			return to(kinds.PhaseStale, ReasonDigestChanged), true
		case NotSupported:
			o := to(kinds.PhaseFailed, ReasonNotSupported)
			o.Code = CodeDenied
			return o, true
		case PlanFailed:
			return to(kinds.PhaseFailed, ""), true
		case SpecInvalid:
			o := to(kinds.PhaseFailed, ReasonInvalidSpec)
			o.Code = CodeInvalidInput
			return o, true
		case NeedsRuntimeValue:
			o := to(kinds.PhaseFailed, ReasonPolicyNeedsRuntimeValue)
			o.Code = CodeDenied
			return o, true
		default:
		}
	case WaitingForRefs:
		switch e {
		case RefsReady:
			return pending(""), true
		case RefsFailed:
			return to(kinds.PhaseFailed, ReasonRefsFailed), true
		default:
		}
	case WaitingForLock:
		switch e {
		case LeaseAcquired:
			return Outcome{Phase: kinds.PhaseRunning}, true
		case DigestChanged:
			return to(kinds.PhaseStale, ReasonDigestChanged), true
		case LockTimeout:
			o := to(kinds.PhaseFailed, ReasonLocked)
			o.Code, o.Retryable = CodeLocked, true
			return o, true
		case HeldByAncestor:
			o := to(kinds.PhaseFailed, ReasonHeldByAncestor)
			o.Code = CodeLocked
			return o, true
		default:
		}
	}
	return Outcome{}, false
}

func fromAwaiting(s State, e Event) (Outcome, bool) {
	switch s.Awaiting {
	case AwaitingObligations:
		switch e {
		case InputsSatisfied:
			return pending(WaitingForLock), true
		case InputRejected:
			return to(kinds.PhaseDenied, ReasonRejected), true
		case InputExpired:
			return to(kinds.PhaseExpired, ReasonExpired), true
		case DigestChanged:
			return to(kinds.PhaseStale, ReasonDigestChanged), true
		default:
		}
	case AwaitingRequest:
		switch e {
		case InputAnswered:
			return Outcome{Phase: kinds.PhaseRunning, NextAttempt: true}, true
		case InputRejected:
			return to(kinds.PhaseDenied, ReasonRejected), true
		case InputExpired:
			return to(kinds.PhaseExpired, ReasonExpired), true
		case DigestChanged:
			return to(kinds.PhaseStale, ReasonDigestChanged), true
		case TimedOut:
			return timedOut(), true
		default:
		}
	case AwaitingPassword:
		switch e {
		case InputsSatisfied:
			return Outcome{Phase: kinds.PhaseRunning}, true
		case InputRejected:
			return to(kinds.PhaseDenied, ReasonRejected), true
		case InputExpired:
			return to(kinds.PhaseExpired, ReasonExpired), true
		case DigestChanged:
			return to(kinds.PhaseStale, ReasonDigestChanged), true
		default:
		}
	case AwaitingUnknown:
		switch e {
		case AnswerRetry:
			return Outcome{Phase: kinds.PhaseRunning, NextAttempt: true}, true
		case AnswerSucceeded:
			return to(kinds.PhaseSucceeded, ""), true
		case AnswerFailed:
			return to(kinds.PhaseFailed, ""), true
		case InputExpired:
			return to(kinds.PhaseFailed, ReasonUnknownUnresolved), true
		default:
		}
	}
	return Outcome{}, false
}

func fromRunning(e Event) (Outcome, bool) {
	switch e {
	case Succeeded:
		return to(kinds.PhaseSucceeded, ""), true
	case Failed:
		return to(kinds.PhaseFailed, ""), true
	case InputRequested:
		return awaiting(AwaitingRequest), true
	case PasswordNeeded:
		return awaiting(AwaitingPassword), true
	case Lost, CancelKilled:
		return to(kinds.PhaseUnknown, ""), true
	case Waits:
		return Outcome{Phase: kinds.PhaseRunning, Condition: WaitingForChildren}, true
	case DigestChanged:
		return to(kinds.PhaseStale, ReasonDigestChanged), true
	case TimedOut:
		return timedOut(), true
	case InputRejected:
		// The steps of finally ran since.
		return to(kinds.PhaseDenied, ReasonRejected), true
	case InputExpired:
		return to(kinds.PhaseExpired, ReasonExpired), true
	default:
	}
	return Outcome{}, false
}

// fromWaiting is where e takes a Running Run of an orchestrator that waits
// with no invoke open.
func fromWaiting(e Event) (Outcome, bool) {
	switch e {
	case Wake:
		return Outcome{Phase: kinds.PhaseRunning}, true
	case DigestChanged:
		return to(kinds.PhaseStale, ReasonDigestChanged), true
	case TimedOut:
		return timedOut(), true
	default:
	}
	return Outcome{}, false
}

func timedOut() Outcome {
	o := to(kinds.PhaseFailed, ReasonTimeout)
	o.Code = int(jsonrpc.CodeTimeout)
	return o
}

func fromUnknown(e Event) (Outcome, bool) {
	switch e {
	case RetryAutomatically:
		return Outcome{Phase: kinds.PhaseRunning, NextAttempt: true}, true
	case RetriesExhausted:
		return to(kinds.PhaseFailed, ReasonUnknownRetriesExhausted), true
	case AskUnknown:
		return awaiting(AwaitingUnknown), true
	default:
	}
	return Outcome{}, false
}
