package sdk

import (
	"context"
	"errors"

	"github.com/up1x/up1x/sdk/internal/rpc"
)

// Error codes of the plugin protocol a handler may return.
const (
	CodeInternalError = rpc.CodeInternalError
	CodeDenied        = -32010
	CodeAwaitingInput = -32011
	CodeLocked        = -32012
	CodeExpired       = -32013
	CodeStale         = -32014
	CodeInvalidInput  = -32016
	CodeTimeout       = rpc.CodeTimeout
	CodeConflict      = -32018
	CodeNotFound      = -32019
)

// ReasonCancelled is the reason of the error a cancelled action answers
// with.
const ReasonCancelled = "Cancelled"

// ReasonTimeout is the reason of the error that Ended returns for an action
// that ran past its deadline.
const ReasonTimeout = "Timeout"

// stopError is why the kernel stopped an action, as the cause of its context.
type stopError string

func (r stopError) Error() string { return string(r) }

// Ended returns the error of an action that stopped because ctx, the context
// its handler was called with, is done, and of which surely nothing runs any
// more, such as a program whose end the handler has seen and whose output no
// process that it started still holds. When the deadline of
// the action has passed, the Run then fails with ReasonTimeout and lets go of
// its object. A handler that only knows that it gave up, as on a request that it
// sent to another machine, returns ctx.Err() instead: the outcome of the Run is
// unknown then, and a person is asked what became of it.
func Ended(ctx context.Context) error {
	cause := context.Cause(ctx)
	if !errors.Is(cause, context.DeadlineExceeded) && !errors.Is(cause, stopError(ReasonTimeout)) {
		return &Error{Reason: ReasonCancelled, Message: "action cancelled"}
	}
	return &Error{
		Code: CodeTimeout, Reason: ReasonTimeout, Message: "the action ran past its deadline and was stopped",
		Details: map[string]any{"ended": true},
	}
}

// Error is a structured error a handler returns. The kernel fails the Run
// with its code, reason and message; Retryable says whether the same call
// may succeed later.
type Error struct {
	Code      int
	Reason    string
	Message   string
	Retryable bool
	Details   any
}

func (e *Error) Error() string { return e.Message }

// Errorf returns an *Error with CodeInternalError.
func Errorf(reason, message string) *Error {
	return &Error{Code: CodeInternalError, Reason: reason, Message: message}
}

// wireError turns what a handler returned into the error sent to the
// kernel. An error from a call to the kernel is passed on. A context error, or an error after the context was cancelled,
// answers with ReasonCancelled; any other error that is not an *Error
// answers with CodeInternalError and the reason PluginError.
func wireError(ctx context.Context, err error) *rpc.Error {
	// An error the kernel answered a call of the handler with goes back
	// as it came.
	if e, ok := errors.AsType[*rpc.Error](err); ok {
		return e
	}
	if e, ok := errors.AsType[*Error](err); ok {
		code := e.Code
		if code == 0 {
			code = CodeInternalError
		}
		reason := e.Reason
		if reason == "" {
			reason = "PluginError"
		}
		return &rpc.Error{
			Code: code, Message: e.Message,
			Data: &rpc.ErrorData{Reason: reason, Retryable: e.Retryable, Details: e.Details},
		}
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
		return &rpc.Error{
			Code: CodeInternalError, Message: "action cancelled",
			Data: &rpc.ErrorData{Reason: ReasonCancelled},
		}
	}
	return &rpc.Error{
		Code: CodeInternalError, Message: err.Error(),
		Data: &rpc.ErrorData{Reason: "PluginError"},
	}
}
