package apply

import (
	"fmt"

	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/render"
)

// Reasons of an apply that is refused.
const (
	// ReasonKindNotApplicable refuses an object of a kind that only the
	// kernel writes, or of a kind that only the root files declare, sent by
	// another field manager.
	ReasonKindNotApplicable = "KindNotApplicable"
	// ReasonReservedLabel refuses a label or an annotation whose key starts
	// with up1x.dev/, which only the kernel writes.
	ReasonReservedLabel = "ReservedLabel"
	// ReasonForceByAgent refuses force from an agent.
	ReasonForceByAgent = "ForceByAgent"
	// ReasonFieldConflict refuses a write of another value to a part that
	// another field manager owns.
	ReasonFieldConflict = "FieldConflict"
	// ReasonDeletionInProgress refuses an object whose name the object it
	// replaces still holds: the Run that deletes it has started, or its
	// outcome is not known.
	ReasonDeletionInProgress = "DeletionInProgress"
	// ReasonInvalidSpec refuses an object that is not valid.
	ReasonInvalidSpec = "InvalidSpec"
)

// Error is an apply that is refused, with a code of the protocol, a reason
// and, for some reasons, details: ConflictDetails for FieldConflict and
// DeletionDetails for DeletionInProgress.
type Error struct {
	Code    jsonrpc.Code
	Reason  string
	Message string
	Details any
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

// Conflict is a part of an object that another field manager owns.
type Conflict struct {
	Target render.ObjectRef `json:"target"`
	// Field is the JSON Pointer of the part within the object, such as
	// /spec/env or /metadata/labels/tier.
	Field string `json:"field"`
	Owner string `json:"owner"`
}

// ConflictDetails are the details of a FieldConflict.
type ConflictDetails struct {
	Conflicts []Conflict `json:"conflicts"`
}

// DeletionDetails are the details of a DeletionInProgress: the object and
// the Run that deletes it.
type DeletionDetails struct {
	Target render.ObjectRef `json:"target"`
	Run    string           `json:"run"`
}

func errorf(code jsonrpc.Code, reason, format string, args ...any) *Error {
	return &Error{Code: code, Reason: reason, Message: fmt.Sprintf(format, args...)}
}
