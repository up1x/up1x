package run

import "fmt"

// The error codes of the protocol that the run package returns.
const (
	CodeDenied       = -32010
	CodeLocked       = -32012
	CodeExpired      = -32013
	CodeStale        = -32014
	CodeInvalidInput = -32016
	CodeConflict     = -32018
	CodeNotFound     = -32019
)

// Reasons of a Run that is refused when it is created.
const (
	// ReasonDepthExceeded refuses a Run deeper than MaxDepth.
	ReasonDepthExceeded = "DepthExceeded"
	// ReasonLifecycleAction refuses a Run of the delete or the adopt of the
	// lifecycle that a caller asks for directly.
	ReasonLifecycleAction = "LifecycleAction"
	// ReasonInvalidSpec fails a Run whose plugin refuses the object, or the
	// calls that it named for it.
	ReasonInvalidSpec = "InvalidSpec"
	// ReasonUnknownAction refuses an action that the kind does not have.
	ReasonUnknownAction = "UnknownAction"
	// ReasonInvalidInputs refuses inputs that do not match their schema.
	ReasonInvalidInputs = "InvalidInputs"
	// ReasonInvalidKey refuses an idempotency key that is too long.
	ReasonInvalidKey = "InvalidKey"
	// ReasonInputsChanged refuses an idempotency key that a Run with other
	// inputs already took.
	ReasonInputsChanged = "InputsChanged"
	// ReasonAgentApproval refuses an answer from an agent.
	ReasonAgentApproval = "AgentCannotApprove"
	// ReasonAnswered refuses an answer to an Input that is no longer
	// pending, or that lost a race with another answer.
	ReasonAnswered = "Answered"
)

// Error is an error with a code of the protocol and a reason.
type Error struct {
	Code      int
	Reason    string
	Message   string
	Retryable bool
}

func (e *Error) Error() string {
	return fmt.Sprintf("%s: %s", e.Reason, e.Message)
}

// Is reports whether target is an *Error with the same code and reason, or
// with the same code and no reason.
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	return ok && t.Code == e.Code && (t.Reason == "" || t.Reason == e.Reason)
}

func errorf(code int, reason, format string, args ...any) *Error {
	return &Error{Code: code, Reason: reason, Message: fmt.Sprintf(format, args...)}
}
