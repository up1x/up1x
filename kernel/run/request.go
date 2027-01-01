package run

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/schema"
	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/store"
)

// LabelRequested marks an Input that a plugin asked for with input/request.
const LabelRequested = "up1x.dev/requested"

// RequestExpiry is how long an Input that a plugin asked for waits for an
// answer.
const RequestExpiry = 24 * time.Hour

// Reasons about Inputs that plugins ask for.
const (
	// ReasonRequestNotAllowed refuses input/request from a Run that may not
	// ask: its action is not idempotent, so invoking it again with the
	// answer could repeat what it did, or it is a dry run, or it resolves
	// a value for another Run.
	ReasonRequestNotAllowed = "InputRequestNotAllowed"
	// ReasonRequestType refuses input/request for an approval: approval is
	// asked for by the kernel before the action, never by a plugin.
	ReasonRequestType = "InputTypeNotRequestable"
	// ReasonNoInputRequested fails a Run whose plugin ended the invoke
	// with AwaitingInput without asking for an Input.
	ReasonNoInputRequested = "NoInputRequested"
	// ReasonSecretAnswerSurface refuses the answer to a secret Input that
	// does not come from the hidden prompt of the CLI.
	ReasonSecretAnswerSurface = "SecretAnswerSurface"
)

// requested reports whether a plugin asked for the Input in.
func requested(in Input) bool {
	return in.Record.Object.Metadata.Labels[LabelRequested] == "true"
}

// requestInput answers input/request: it makes a Pending Input of the Run
// of the token, which the plugin waits for by ending the invoke with
// AwaitingInput.
func (iv *Invoker) requestInput(ctx context.Context, inst *plugin.Instance, p plugin.InputRequestParams) (any, error) {
	b, err := iv.binding(inst, p.RunToken)
	if err != nil {
		return nil, err
	}
	switch p.Type {
	case kinds.InputText, kinds.InputChoice, kinds.InputSecret:
	case kinds.InputApproval:
		return nil, jsonrpc.NewError(jsonrpc.CodeDenied, ReasonRequestType,
			"a plugin never asks for an approval; approval is asked for by the kernel, before the action, through a Policy")
	default:
		return nil, jsonrpc.NewError(jsonrpc.CodeInvalidParams, "InvalidParams",
			fmt.Sprintf("input/request asks for an Input of type %s, %s or %s, not %q", kinds.InputText, kinds.InputChoice, kinds.InputSecret, p.Type))
	}
	if strings.TrimSpace(p.Prompt) == "" {
		return nil, jsonrpc.NewError(jsonrpc.CodeInvalidParams, "InvalidParams", "input/request needs a prompt")
	}
	if p.Type == kinds.InputSecret && p.Schema != nil {
		return nil, jsonrpc.NewError(jsonrpc.CodeInvalidParams, "InvalidParams", "a secret Input has no schema")
	}
	if p.Type == kinds.InputChoice {
		if enum, _ := p.Schema["enum"].([]any); len(enum) == 0 {
			return nil, jsonrpc.NewError(jsonrpc.CodeInvalidParams, "InvalidParams", "a choice Input lists its options as schema.enum")
		}
	}
	if p.Schema != nil {
		if _, err := schema.Compile(p.Schema); err != nil {
			return nil, jsonrpc.NewError(jsonrpc.CodeInvalidParams, "InvalidParams", "the schema of the Input: "+err.Error())
		}
	}
	if b.resolves {
		return nil, jsonrpc.NewError(jsonrpc.CodeDenied, ReasonRequestNotAllowed, "a Run that resolves a value for another Run asks for no Input")
	}
	var name string
	err = iv.opts.Store.Tx(ctx, func(tx *store.Tx) error {
		tx.MadeBy(b.run)
		c, err := Get(ctx, tx, b.run)
		if err != nil {
			return err
		}
		switch {
		case c.Status.Phase != kinds.PhaseRunning:
			return jsonrpc.NewError(jsonrpc.CodeConflict, ReasonNotAnswerable, fmt.Sprintf("run %s is %s, not Running", b.run, c.Status.Phase))
		case c.Spec.DryRun:
			return jsonrpc.NewError(jsonrpc.CodeDenied, ReasonRequestNotAllowed, "a dry run asks for no Input")
		case !mayRetry(c.Status.Traits) && !c.Status.Orchestrator:
			return jsonrpc.NewError(jsonrpc.CodeDenied, ReasonRequestNotAllowed, fmt.Sprintf(
				"action %s is not idempotent, so it is never invoked again with an answer; only an idempotent action asks for an Input", c.Spec.Action))
		}
		if name, err = nextInputName(ctx, tx, b.run); err != nil {
			return err
		}
		return writeRequest(ctx, tx, c, name, "", kinds.InputSpec{Type: p.Type, Prompt: b.masker.String(p.Prompt), Schema: b.masker.Map(p.Schema)}, iv.opts.Now())
	})
	if e, ok := errors.AsType[*jsonrpc.Error](err); ok {
		return nil, e
	}
	if err != nil {
		return nil, err
	}
	return plugin.InputRequestResult{Input: name}, nil
}

// writeRequest writes the Input named name of the Run c with the type, the prompt and the
// schema of in, which its plugin asks for or, unless step is empty, that step of it.
func writeRequest(ctx context.Context, tx *store.Tx, c Created, name, step string, in kinds.InputSpec, now time.Time) error {
	in.RunRef, in.Policies, in.Quorum, in.SelfApprove, in.Digest = c.Record.Object.Metadata.Name, []string{}, 1, true, c.Status.Digest
	in.ExpiresAt = now.Add(RequestExpiry).UTC().Format(time.RFC3339Nano)
	rec, err := encodeInput(name, in, kinds.InputStatus{Phase: kinds.InputPending})
	if err != nil {
		return err
	}
	rec.Object.Metadata.Labels[LabelRequested] = "true"
	if step != "" {
		rec.Object.Metadata.Labels[LabelStep] = step
	}
	if _, err := tx.Create(ctx, rec, nil); err != nil {
		return fmt.Errorf("write input %s: %w", name, err)
	}
	return nil
}

// nextInputName returns the name of the next Input of the Run named run:
// <run>-<index>, one past the highest index its Inputs have.
func nextInputName(ctx context.Context, tx *store.Tx, run string) (string, error) {
	opts := store.ListOptions{APIVersion: kinds.APIVersion, Kind: kinds.Input, Labels: map[string]string{LabelRun: run}}
	next := 0
	for {
		page, err := tx.List(ctx, opts)
		if err != nil {
			return "", fmt.Errorf("list inputs of run %s: %w", run, err)
		}
		for _, rec := range page.Items {
			if i, err := strconv.Atoi(strings.TrimPrefix(rec.Object.Metadata.Name, run+"-")); err == nil && i >= next {
				next = i + 1
			}
		}
		if page.Continue == "" {
			return run + "-" + strconv.Itoa(next), nil
		}
		opts.Continue = page.Continue
	}
}

// requestedInputs returns the Inputs a plugin asked for in the Run named
// run.
func requestedInputs(ctx context.Context, tx *store.Tx, run string) ([]Input, error) {
	opts := store.ListOptions{APIVersion: kinds.APIVersion, Kind: kinds.Input, Labels: map[string]string{LabelRun: run, LabelRequested: "true"}}
	var out []Input
	for {
		page, err := tx.List(ctx, opts)
		if err != nil {
			return nil, fmt.Errorf("list inputs of run %s: %w", run, err)
		}
		for _, rec := range page.Items {
			in, err := decodeInput(rec)
			if err != nil {
				return nil, err
			}
			out = append(out, in)
		}
		if page.Continue == "" {
			return out, nil
		}
		opts.Continue = page.Continue
	}
}

// awaitRequest makes the Running Run c wait for the Inputs its plugin
// asked for, as it ended the invoke with AwaitingInput. A plugin that asked
// for none fails the Run.
func awaitRequest(ctx context.Context, tx *store.Tx, c *Created, e *jsonrpc.Error, now time.Time) error {
	ins, err := requestedInputs(ctx, tx, c.Record.Object.Metadata.Name)
	if err != nil {
		return err
	}
	var obligations []kinds.Obligation
	for _, in := range ins {
		if in.Status.Phase == kinds.InputPending {
			obligations = append(obligations, kinds.Obligation{Input: in.Record.Object.Metadata.Name})
		}
	}
	if len(obligations) == 0 {
		if err := c.Advance(Failed, "", "the plugin ended with AwaitingInput but asked for no Input with input/request", now); err != nil {
			return err
		}
		c.Status.Error.Code = int(e.Code)
		c.Status.Error.Reason = ReasonNoInputRequested
		return c.Save(ctx, tx)
	}
	if err := c.Advance(InputRequested, "", "", now); err != nil {
		return err
	}
	c.Status.Obligations = obligations
	return c.Save(ctx, tx)
}

// answers returns the answers to the Inputs the plugin of the Run named
// run asked for, by Input name: the value of a text or choice Input, and a
// reference to the temporary Secret that keeps the answer to a secret one.
func answers(ctx context.Context, tx *store.Tx, run string) (map[string]any, error) {
	ins, err := requestedInputs(ctx, tx, run)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	for _, in := range ins {
		if in.Status.Phase != kinds.InputSatisfied || len(in.Status.Answers) == 0 {
			continue
		}
		if out == nil {
			out = map[string]any{}
		}
		name := in.Record.Object.Metadata.Name
		if in.Spec.Type == kinds.InputSecret {
			out[name] = secretRef(name)
			continue
		}
		out[name] = in.Status.Answers[len(in.Status.Answers)-1].Value
	}
	return out, nil
}

// answerRequested records the answer to the Input in that a plugin asked
// for, within tx. Agents answer too, as the person they act for. The
// answer to a secret Input comes only from the hidden prompt of the CLI,
// and is kept in a temporary Secret of the Run, never in the Input. Once
// every Input the plugin asked for is answered the Run runs again; one
// rejected denies it.
func answerRequested(ctx context.Context, tx *store.Tx, in Input, req AnswerRequest) (Input, error) {
	name := in.Record.Object.Metadata.Name
	if in.Status.Phase != kinds.InputPending {
		return Input{}, errorf(CodeConflict, ReasonNotAnswerable, "input %s is %s and takes no answer", name, in.Status.Phase)
	}
	if err := req.checkOwner(); err != nil {
		return Input{}, err
	}
	c, err := Get(ctx, tx, in.Spec.RunRef)
	if err != nil {
		return Input{}, err
	}
	if s := StateOf(c.Status); s.Phase != kinds.PhaseAwaitingInput || s.Awaiting != AwaitingRequest {
		return Input{}, errorf(CodeConflict, ReasonNotAnswerable, "run %s is %s and does not wait for input %s", in.Spec.RunRef, c.Status.Phase, name)
	}
	answer := kinds.Answer{By: req.By.String(), At: req.Now.UTC().Format(time.RFC3339Nano), Surface: string(req.Surface), SelfApproved: req.selfApproved(c)}
	c.answer = &store.AuditAnswer{Input: name, By: req.By.String(), Surface: string(req.Surface), SelfApproved: req.selfApproved(c)}
	if req.Reject {
		answer.Value = kinds.AnswerReject
		in.Status.Answers = append(in.Status.Answers, answer)
		in.Status.Phase = kinds.InputRejected
		if err := stopOr(ctx, tx, &c, InputRejected, "rejected by "+req.By.String(), req.Now); err != nil {
			return Input{}, err
		}
		out, err := saveAnswer(ctx, tx, &in, c)
		if err != nil {
			return Input{}, err
		}
		return out, endInputs(ctx, tx, in.Spec.RunRef)
	}
	switch in.Spec.Type {
	case kinds.InputSecret:
		if req.Surface != principal.CLI {
			return Input{}, errorf(CodeDenied, ReasonSecretAnswerSurface, "a secret is answered only at the hidden prompt of up1x approve, never through %s", req.Surface)
		}
		if req.Value == "" {
			return Input{}, errorf(CodeInvalidInput, ReasonInvalidAnswer, "the answer to input %s is empty", name)
		}
		if req.Sealer == nil {
			return Input{}, ErrNeedsSealer
		}
		held := []heldValue{{ptr: "/" + name, name: name, value: secret.NewValue([]byte(req.Value))}}
		if err := keepSecrets(ctx, tx, req.Sealer, c.Record.Object, "/answers", c.Record.Object.Metadata.Name, held); err != nil {
			return Input{}, err
		}
	default:
		if err := checkAnswer(in, req.Value); err != nil {
			return Input{}, err
		}
		answer.Value = req.Value
	}
	in.Status.Answers = append(in.Status.Answers, answer)
	in.Status.Phase = kinds.InputSatisfied
	satisfied := true
	for i := range c.Status.Obligations {
		o := &c.Status.Obligations[i]
		if o.Input == name {
			o.Satisfied = true
		}
		satisfied = satisfied && o.Satisfied
	}
	if satisfied {
		if err := c.Advance(InputAnswered, "", "", req.Now); err != nil {
			return Input{}, err
		}
		c.Status.Obligations = nil
	}
	return saveAnswer(ctx, tx, &in, c)
}

func saveAnswer(ctx context.Context, tx *store.Tx, in *Input, c Created) (Input, error) {
	if err := in.save(ctx, tx); err != nil {
		return Input{}, err
	}
	if err := c.Save(ctx, tx); err != nil {
		return Input{}, err
	}
	return *in, nil
}

// checkAnswer checks the answer v to the text or choice Input in against
// its schema.
func checkAnswer(in Input, v string) error {
	if in.Spec.Schema == nil {
		return nil
	}
	s, err := schema.Compile(in.Spec.Schema)
	if err != nil {
		return errorf(CodeInvalidInput, ReasonInvalidAnswer, "the schema of input %s: %v", in.Record.Object.Metadata.Name, err)
	}
	if err := s.Validate(v); err != nil {
		return errorf(CodeInvalidInput, ReasonInvalidAnswer, "the answer to input %s: %v", in.Record.Object.Metadata.Name, err)
	}
	return nil
}
