package sdk

import (
	"context"
	"fmt"
)

// Types of the Inputs an action may ask for.
const (
	InputText   = "text"
	InputChoice = "choice"
	InputSecret = "secret"
)

// InputRequest asks a person for an Input.
type InputRequest struct {
	// Type is InputText, InputChoice or InputSecret.
	Type   string
	Prompt string
	// Schema is the JSON Schema of the answer of a text or choice Input;
	// a choice gives its options as enum.
	Schema map[string]any
}

// RequestInput asks a person for an Input and returns its name. Only an
// idempotent action may ask. The handler then returns AwaitingInput: the
// kernel invokes the action again, with the same idempotency key and the
// next attempt, once the Input is answered, and the answer is in
// Request.Answers under the name. A secret answer is a reference to
// resolve with ResolveSecret.
func (r *Request) RequestInput(ctx context.Context, in InputRequest) (string, error) {
	var res inputRequestResult
	err := r.conn.Call(ctx, methodInputRequest, inputRequestParams{RunToken: r.token, Type: in.Type, Prompt: in.Prompt, Schema: in.Schema}, &res)
	if err != nil {
		return "", kernelError(err)
	}
	return res.Input, nil
}

// Answer returns the answer to the Input named input, and whether it was
// answered.
func (r *Request) Answer(input string) (any, bool) {
	v, ok := r.Answers[input]
	return v, ok
}

// AwaitingInput returns the error a handler returns after RequestInput: the
// Run waits for the Inputs it asked for.
func AwaitingInput(inputs ...string) *Error {
	return &Error{Code: CodeAwaitingInput, Reason: "AwaitingInput", Message: fmt.Sprintf("awaiting input %v", inputs)}
}
