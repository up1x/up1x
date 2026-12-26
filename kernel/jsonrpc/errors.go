package jsonrpc

import (
	"errors"
	"fmt"
	"strconv"
)

// Code is the code of a JSON-RPC error. The codes from -32000 to -32099
// belong to up1x.
type Code int

// Codes defined by JSON-RPC 2.0.
const (
	CodeParseError     Code = -32700
	CodeInvalidRequest Code = -32600
	CodeMethodNotFound Code = -32601
	CodeInvalidParams  Code = -32602
	CodeInternalError  Code = -32603
)

// Codes defined by up1x. -32021 to -32029 are reserved.
const (
	CodeDenied        Code = -32010
	CodeAwaitingInput Code = -32011
	CodeLocked        Code = -32012
	CodeExpired       Code = -32013
	CodeStale         Code = -32014
	CodeUnknown       Code = -32015
	CodeInvalidInput  Code = -32016
	CodeTimeout       Code = -32017
	CodeConflict      Code = -32018
	CodeNotFound      Code = -32019
	CodeWaiting       Code = -32020
)

var codeNames = map[Code]string{
	CodeParseError:     "ParseError",
	CodeInvalidRequest: "InvalidRequest",
	CodeMethodNotFound: "MethodNotFound",
	CodeInvalidParams:  "InvalidParams",
	CodeInternalError:  "InternalError",
	CodeDenied:         "Denied",
	CodeAwaitingInput:  "AwaitingInput",
	CodeLocked:         "Locked",
	CodeExpired:        "Expired",
	CodeStale:          "Stale",
	CodeUnknown:        "Unknown",
	CodeInvalidInput:   "InvalidInput",
	CodeTimeout:        "Timeout",
	CodeConflict:       "Conflict",
	CodeNotFound:       "NotFound",
	CodeWaiting:        "Waiting",
}

// String returns the name of the code, such as "Denied", or the number for
// a code without a name.
func (c Code) String() string {
	if n, ok := codeNames[c]; ok {
		return n
	}
	return strconv.Itoa(int(c))
}

// Error is a JSON-RPC error object. It is what Conn.Call returns when the
// other end answers with an error, and what a Handler returns to answer
// with one.
type Error struct {
	Code    Code       `json:"code"`
	Message string     `json:"message"`
	Data    *ErrorData `json:"data,omitempty"`
	// Raw, when a Handler sets it, is sent as the data member in place of
	// Data, for a protocol whose errors are not those of up1x, such as MCP.
	Raw any `json:"-"`
}

// ErrorData is the data member of an up1x error.
type ErrorData struct {
	// Reason is a CamelCase word a program can act on, such as
	// "InvalidOutput".
	Reason string `json:"reason,omitempty"`
	// Retryable reports whether the same call may succeed later.
	Retryable bool `json:"retryable"`
	// Details holds more about the error, in a form given by the method.
	Details any `json:"details,omitempty"`
}

// NewError returns an error with the given code and message, and data
// holding reason when reason is not empty.
func NewError(code Code, reason, message string) *Error {
	e := &Error{Code: code, Message: message}
	if reason != "" {
		e.Data = &ErrorData{Reason: reason}
	}
	return e
}

func (e *Error) Error() string {
	if e.Data != nil && e.Data.Reason != "" {
		return fmt.Sprintf("%s (%d, %s): %s", e.Code, int(e.Code), e.Data.Reason, e.Message)
	}
	return fmt.Sprintf("%s (%d): %s", e.Code, int(e.Code), e.Message)
}

// Reason returns the reason of the error, or "" when it has none.
func (e *Error) Reason() string {
	if e.Data == nil {
		return ""
	}
	return e.Data.Reason
}

// CodeOf returns the code of the *Error in err's chain, or 0 when there is
// none.
func CodeOf(err error) Code {
	if e, ok := errors.AsType[*Error](err); ok {
		return e.Code
	}
	return 0
}

// ErrClosed is wrapped by the errors of calls on a connection that has closed, also as
// they write.
var ErrClosed = errors.New("jsonrpc: connection closed")

// ErrMessageTooLarge is returned by Serve when the other end sends a line
// longer than MaxMessageSize, and by Call and Notify for a message that is.
var ErrMessageTooLarge = errors.New("jsonrpc: message too large")
