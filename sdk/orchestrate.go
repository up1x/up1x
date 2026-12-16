package sdk

import (
	"context"
	"fmt"
	"time"
)

// CodeWaiting ends the invoke of an orchestrating action that waits.
const CodeWaiting = -32020

// Wait is what an orchestrating action waits for: one of the child Runs
// named in Runs to end, or the time WakeAt, when it is not zero, to come.
type Wait struct {
	Runs   []string
	WakeAt time.Time
}

// Waiting returns the error an orchestrating action returns to wait for w
// with no invoke open: the kernel invokes it again, with the same attempt
// and its last checkpoint, once one of the Runs ended or the time came.
func Waiting(w Wait) *Error {
	d := map[string]any{}
	if len(w.Runs) > 0 {
		d["runs"] = w.Runs
	}
	if !w.WakeAt.IsZero() {
		d["wakeAt"] = w.WakeAt.UTC().Format(time.RFC3339Nano)
	}
	return &Error{Code: CodeWaiting, Reason: "Waiting", Message: fmt.Sprintf("waiting for %v", w.Runs), Details: d}
}

// SaveCheckpoint keeps cp as the checkpoint of the Run, in place of the
// one before; every later invoke of the Run carries it in Checkpoint.
func (r *Request) SaveCheckpoint(ctx context.Context, cp map[string]any) error {
	if cp == nil {
		cp = map[string]any{}
	}
	if err := r.conn.Call(ctx, methodRunCheckpoint, checkpointParams{RunToken: r.token, Checkpoint: cp}, nil); err != nil {
		return kernelError(err)
	}
	r.Checkpoint = cp
	return nil
}

// StepKey returns the idempotency key of the child Run of the step id of an
// orchestrator: the same key returns the same child Run, whatever its
// phase, every time the orchestrator is invoked again.
func (r *Request) StepKey(id string) string {
	return r.Run + "/" + id
}
