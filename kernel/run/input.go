package run

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/policy"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/schema"
	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/value"
	"github.com/up1x/up1x/spec"
)

// Reasons of an answer or a plan that is refused.
const (
	// ReasonAgentAnswer refuses an answer from an agent: an agent never
	// answers an approval.
	ReasonAgentAnswer = "AgentAnswer"
	// ReasonNotAnswerable refuses an answer to an Input that no longer
	// waits for one.
	ReasonNotAnswerable = "NotAnswerable"
	// ReasonInvalidAnswer refuses an answer that is neither approve nor
	// reject.
	ReasonInvalidAnswer = "InvalidAnswer"
	// ReasonNotFound reports an Input that does not exist.
	ReasonNotFound = "NotFound"
	// ReasonNotOwner refuses an answer from anyone but the owner.
	ReasonNotOwner = "NotOwner"
	// ReasonInvalidPlan refuses a plan that does not fit its schema.
	ReasonInvalidPlan = "InvalidPlan"
)

// NoPreview is the note of a summary of intent: the plugin cannot show what
// the action would do before it runs.
const NoPreview = "the plugin gives no preview of this action"

// LabelRun is the label of an Input that holds the name of its Run.
const LabelRun = "up1x.dev/run"

var planSchema = sync.OnceValues(func() (*schema.Schema, error) {
	doc, err := value.Decode(spec.PlanSchema())
	if err != nil {
		return nil, fmt.Errorf("schema of plans: %w", err)
	}
	return schema.Compile(doc)
})

// CheckPlan checks the plan of a dry run that a plugin returned against its
// schema.
func CheckPlan(plan map[string]any) error {
	s, err := planSchema()
	if err != nil {
		return err
	}
	if err := s.Validate(plan); err != nil {
		return errorf(CodeInvalidInput, ReasonInvalidPlan, "the plan of the dry run does not fit its schema: %v", err)
	}
	return nil
}

// Summary returns the summary of intent of the Run c, which an approval of
// an action without a dry run is about: its target, its action and inputs,
// the effective traits of its action, the objects its target refers to, and
// the note that the plugin gives no preview.
func Summary(c Created, traits kinds.Traits, refs []SubjectRef) (map[string]any, error) {
	type summary struct {
		Target kinds.ObjectRef `json:"target"`
		Action string          `json:"action"`
		Inputs map[string]any  `json:"inputs,omitzero"`
		Traits kinds.Traits    `json:"traits"`
		Refs   []SubjectRef    `json:"refs,omitzero"`
		Note   string          `json:"note"`
	}
	return toMap(summary{
		Target: c.Spec.Target, Action: c.Spec.Action, Inputs: c.Spec.Inputs,
		Traits: traits.Complete(), Refs: refs, Note: NoPreview,
	})
}

// InputDigest returns the digest that binds an Input to the digest of its
// Run and to the plan or the summary of intent it is about.
func InputDigest(runDigest string, plan map[string]any) (string, error) {
	return jcs.Digest(map[string]any{"run": runDigest, "plan": plan})
}

// Judge applies the decision d of Policy to the Pending Run c within tx. A
// deny makes it Denied. Each obligation becomes an approval Input, named
// <run>-<index>, about plan, and the Run waits for them. Without
// obligations the Run waits for its lease. The decision and the Policies
// that matched go to the audit log. It returns the Inputs it wrote.
func Judge(ctx context.Context, tx *store.Tx, c *Created, d policy.Decision, plan map[string]any, now time.Time) ([]store.Record, error) {
	// The decision is audited, also when no Policy matched.
	c.judged = make([]store.PolicyDecision, 0, len(d.Matched))
	for _, m := range d.Matched {
		c.judged = append(c.judged, store.PolicyDecision{Policy: m.Policy, Decision: m.Decision})
	}
	switch {
	case d.Denied:
		msg := d.Message
		if d.DeniedBy != "" {
			msg = "denied by Policy " + d.DeniedBy + ": " + msg
		}
		if err := c.Advance(PolicyDenied, "", msg, now); err != nil {
			return nil, err
		}
		return nil, c.Save(ctx, tx)
	case len(d.Obligations) == 0 && !asksPassword(*c, d):
		if err := c.Advance(PolicyAllowed, "", "", now); err != nil {
			return nil, err
		}
		return nil, c.Save(ctx, tx)
	}
	if err := c.Advance(PolicyObligations, "", "", now); err != nil {
		return nil, err
	}
	digest, err := InputDigest(c.Status.Digest, plan)
	if err != nil {
		return nil, err
	}
	name := c.Record.Object.Metadata.Name
	var out []store.Record
	c.Status.Obligations = nil
	for i, o := range d.Obligations {
		in := kinds.InputSpec{
			RunRef: name, Type: kinds.InputApproval, Policies: o.Policies, Prompt: o.Prompt,
			From: o.From, Quorum: max(o.Quorum, 1), SelfApprove: o.SelfApprove, Plan: plan,
			Digest: digest, ExpiresAt: now.Add(o.ExpiresIn).UTC().Format(time.RFC3339Nano),
		}
		if in.Policies == nil {
			in.Policies = []string{}
		}
		rec, err := encodeInput(name+"-"+strconv.Itoa(i), in, kinds.InputStatus{Phase: kinds.InputPending})
		if err != nil {
			return nil, err
		}
		rec, err = tx.Create(ctx, rec, nil)
		if err != nil {
			return nil, fmt.Errorf("write input: %w", err)
		}
		out = append(out, rec)
		c.Status.Obligations = append(c.Status.Obligations, kinds.Obligation{Input: rec.Object.Metadata.Name})
	}
	if asksPassword(*c, d) {
		// Asked with the approvals, so that a person answers them at once:
		// the approvals first, then the password.
		in := privilegeInput(name, c.password.place, digest, now)
		rec, err := encodeInput(name+"-"+strconv.Itoa(len(d.Obligations)), in, kinds.InputStatus{Phase: kinds.InputPending})
		if err != nil {
			return nil, err
		}
		if rec, err = tx.Create(ctx, rec, nil); err != nil {
			return nil, fmt.Errorf("write input: %w", err)
		}
		out = append(out, rec)
		c.Status.Obligations = append(c.Status.Obligations, kinds.Obligation{Input: rec.Object.Metadata.Name})
	}
	return out, c.Save(ctx, tx)
}

// asksPassword reports whether the Run c, judged with the decision d,
// asks a person for the password of its privilege: it needs one, and
// either the cache holds none or the Run may not use it, as it is the Run
// of an agent that no approval of the owner confirms.
func asksPassword(c Created, d policy.Decision) bool {
	if c.password == nil || d.Denied {
		return false
	}
	if !c.password.cached {
		return true
	}
	p, err := principal.Parse(c.Spec.Principal)
	return err != nil || (p.IsAgent() && len(d.Obligations) == 0)
}

// Input is an Input as read from the store.
type Input struct {
	Record store.Record
	Spec   kinds.InputSpec
	Status kinds.InputStatus
}

// GetInput reads the Input named name within tx.
func GetInput(ctx context.Context, tx *store.Tx, name string) (Input, error) {
	rec, err := tx.Get(ctx, inputKey(name))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return Input{}, errorf(CodeNotFound, ReasonNotFound, "no Input is named %s", name)
		}
		return Input{}, fmt.Errorf("read input %s: %w", name, err)
	}
	return decodeInput(rec)
}

// AnswerRequest is an answer to an approval Input.
type AnswerRequest struct {
	// Input is the name of the Input.
	Input string
	// ResourceVersion, when not empty, is the version of the Input the
	// caller saw. An answer to another version is a conflict.
	ResourceVersion string
	By              principal.Principal
	Surface         principal.Surface
	// Value is kinds.AnswerApprove or kinds.AnswerReject for an approval,
	// and kinds.AnswerRetry, kinds.AnswerAssumeSucceeded or
	// kinds.AnswerAssumeFailed for the Input of an unknown outcome.
	//
	// For an Input that a plugin asked for it is the text, the option
	// chosen, or the secret, which is kept in a temporary Secret of the
	// Run and never in the Input.
	Value string
	// Reject rejects an Input that a plugin asked for, which denies the
	// Run.
	Reject bool
	// Sealer writes the answer to a secret Input. Without one such an
	// answer is not recorded: Answer returns ErrNeedsSealer.
	Sealer *secret.Sealer
	// Owner is the name of the owner. In local mode the owner meets every
	// from, counts for the whole quorum, and may approve their own Run.
	Owner string
	// Passwords holds the answer to an Input that asks for the password of
	// a privilege, in memory only. Without it such an answer is refused.
	Passwords *Passwords
	Now       time.Time
	// Shared is true on a server, which many users share: an answer counts as
	// an approval of oneself only from the principal of the Run. The one user
	// of a local kernel always approves for themselves.
	Shared bool
}

// selfApproved reports whether an answer to an Input of c is by who asked for c.
func (req AnswerRequest) selfApproved(c Created) bool {
	return !req.Shared || req.By.String() == c.Spec.Principal
}

// Answer records an answer to an Input within tx. An agent never answers
// an approval or the Input of an unknown outcome; an Input that a plugin
// asked for is answered as answerRequested says. One reject denies the Run. Once every Input of the Run is
// satisfied the Run waits for its lease. An answer to an Input that no
// longer waits for one, or that lost a race with another answer, is a
// conflict.
func Answer(ctx context.Context, tx *store.Tx, req AnswerRequest) (Input, error) {
	in, err := GetInput(ctx, tx, req.Input)
	if err != nil {
		return Input{}, err
	}
	if req.ResourceVersion != "" && req.ResourceVersion != in.Record.Object.Metadata.ResourceVersion {
		return Input{}, errorf(CodeConflict, ReasonNotAnswerable, "input %s changed since it was read", req.Input)
	}
	if requested(in) {
		return answerRequested(ctx, tx, in, req)
	}
	return answerKernel(ctx, tx, in, req)
}

// answerKernel records the answer to an Input the kernel asked for: an
// approval, or the Input of an unknown outcome.
func answerKernel(ctx context.Context, tx *store.Tx, in Input, req AnswerRequest) (Input, error) {
	if req.By.IsAgent() {
		return Input{}, errorf(CodeDenied, ReasonAgentAnswer, "an agent never answers an approval; the owner answers with up1x approve from their own terminal")
	}
	if in.Status.Phase != kinds.InputPending || (in.Spec.Type != kinds.InputApproval && in.Spec.Type != kinds.InputChoice && !isPrivilege(in)) {
		return Input{}, errorf(CodeConflict, ReasonNotAnswerable, "input %s is %s and takes no answer", req.Input, in.Status.Phase)
	}
	event, err := answerEvent(in, req)
	if err != nil {
		return Input{}, err
	}
	if req.By.Name != req.Owner {
		// Only the owner calls the kernel in local mode; the Listener
		// refuses everyone else before this. The owner meets every from
		// and the whole quorum, and so approves for everyone.
		return Input{}, errorf(CodeDenied, ReasonNotOwner, "only the owner answers in local mode")
	}
	c, err := Get(ctx, tx, in.Spec.RunRef)
	if err != nil {
		return Input{}, err
	}
	// A password is never recorded: its answer holds no value, or reject.
	recorded, rejected := req.Value, req.Value == kinds.AnswerReject
	if isPrivilege(in) {
		recorded, rejected = "", req.Reject
		if rejected {
			recorded = kinds.AnswerReject
		}
	}
	in.Status.Answers = append(in.Status.Answers, kinds.Answer{
		By: req.By.String(), Value: recorded, At: req.Now.UTC().Format(time.RFC3339Nano),
		Surface: string(req.Surface), SelfApproved: req.selfApproved(c),
	})
	c.answer = &store.AuditAnswer{Input: req.Input, By: req.By.String(), Surface: string(req.Surface), SelfApproved: req.selfApproved(c)}
	switch {
	case in.Spec.Type == kinds.InputChoice:
		in.Status.Phase = kinds.InputSatisfied
		c.Status.Obligations = nil
		msg := ""
		if event == AnswerFailed {
			msg = "answered " + req.Value + " by " + req.By.String()
		}
		if err := c.Advance(event, "", msg, req.Now); err != nil {
			return Input{}, err
		}
	case rejected:
		in.Status.Phase = kinds.InputRejected
		if err := c.Advance(InputRejected, "", "rejected by "+req.By.String(), req.Now); err != nil {
			return Input{}, err
		}
	default:
		if isPrivilege(in) {
			// req.Value is a string, as the API takes it, which Go cannot
			// clear; the copy held can be.
			req.Passwords.hold(req.Input, in.Spec.RunRef, secret.NewValue([]byte(req.Value)))
		}
		in.Status.Phase = kinds.InputSatisfied
		if err := c.satisfy(req.Input, req.Now); err != nil {
			return Input{}, err
		}
	}
	if err := in.save(ctx, tx); err != nil {
		return Input{}, err
	}
	if rejected {
		// The password of the Run goes with it, answered or not.
		if err := stalePasswords(ctx, tx, in.Spec.RunRef); err != nil {
			return Input{}, err
		}
	}
	if err := c.Save(ctx, tx); err != nil {
		return Input{}, err
	}
	return in, nil
}

// satisfy marks the obligation of c to the Input named input satisfied,
// and moves c on once all of them are.
func (c *Created) satisfy(input string, now time.Time) error {
	satisfied := true
	for i := range c.Status.Obligations {
		o := &c.Status.Obligations[i]
		if o.Input == input {
			o.Satisfied = true
		}
		satisfied = satisfied && o.Satisfied
	}
	if !satisfied {
		return nil
	}
	return c.Advance(InputsSatisfied, "", "", now)
}

// checkPassword checks the answer req to the Input in that asks for the
// password of a privilege: a person types it at the hidden prompt of the
// CLI, and the kernel keeps it in memory.
func checkPassword(in Input, req AnswerRequest) error {
	switch {
	case req.Reject:
		return nil
	case req.Surface != principal.CLI:
		return errorf(CodeDenied, ReasonSecretAnswerSurface, "a password is answered only at the hidden prompt of up1x, never through %s", req.Surface)
	case req.Value == "":
		return errorf(CodeInvalidInput, ReasonInvalidAnswer, "the answer to input %s is empty", in.Record.Object.Metadata.Name)
	case req.Passwords == nil:
		return errors.New("answer a password: this kernel holds no passwords")
	}
	return nil
}

// ExpireInputs makes every Pending Input past its expiresAt at now
// Expired, and its Run, still waiting for it, Expired too. It returns how
// many Inputs expired.
func ExpireInputs(ctx context.Context, tx *store.Tx, now time.Time) (int, error) {
	pending, err := pendingInputs(ctx, tx, "")
	if err != nil {
		return 0, err
	}
	n := 0
	var expired []string
	for _, in := range pending {
		at, err := time.Parse(time.RFC3339Nano, in.Spec.ExpiresAt)
		if err != nil || !now.After(at) {
			continue
		}
		in.Status.Phase = kinds.InputExpired
		if err := in.save(ctx, tx); err != nil {
			return n, err
		}
		n++
		c, err := Get(ctx, tx, in.Spec.RunRef)
		if err != nil {
			return n, err
		}
		if c.Status.Phase != kinds.PhaseAwaitingInput {
			continue
		}
		if err := c.Advance(InputExpired, "", "input "+in.Record.Object.Metadata.Name+" expired", now); err != nil {
			return n, err
		}
		if err := c.Save(ctx, tx); err != nil {
			return n, err
		}
		expired = append(expired, c.Record.Object.Metadata.Name)
	}
	// The passwords of the Runs that expired go with them.
	for _, run := range expired {
		if err := stalePasswords(ctx, tx, run); err != nil {
			return n, err
		}
	}
	return n, nil
}

// CheckDigest compares digest, the digest of the Run c computed again, with
// the one it was judged by. When they differ, the Run becomes Stale and so
// do its Pending Inputs, within tx. It reports whether the Run is stale.
func CheckDigest(ctx context.Context, tx *store.Tx, c *Created, digest string, now time.Time) (bool, error) {
	if digest == c.Status.Digest {
		return false, nil
	}
	if err := c.Advance(DigestChanged, "", "what the Run was judged by changed", now); err != nil {
		return false, err
	}
	if err := staleInputs(ctx, tx, c.Record.Object.Metadata.Name); err != nil {
		return false, err
	}
	return true, c.Save(ctx, tx)
}

// staleInputs makes the Pending Inputs of the Run named run Stale, so that
// they can no longer be answered.
func staleInputs(ctx context.Context, tx *store.Tx, run string) error {
	pending, err := pendingInputs(ctx, tx, run)
	if err != nil {
		return err
	}
	for _, in := range pending {
		in.Status.Phase = kinds.InputStale
		if err := in.save(ctx, tx); err != nil {
			return err
		}
	}
	return nil
}

// pendingInputs returns the Pending Inputs, of the Run named run when it
// is not empty.
func pendingInputs(ctx context.Context, tx *store.Tx, run string) ([]Input, error) {
	opts := store.ListOptions{APIVersion: kinds.APIVersion, Kind: kinds.Input}
	if run != "" {
		opts.Labels = map[string]string{LabelRun: run}
	}
	var out []Input
	for {
		page, err := tx.List(ctx, opts)
		if err != nil {
			return nil, fmt.Errorf("list inputs: %w", err)
		}
		for _, rec := range page.Items {
			in, err := decodeInput(rec)
			if err != nil {
				return nil, err
			}
			if in.Status.Phase == kinds.InputPending {
				out = append(out, in)
			}
		}
		if page.Continue == "" {
			return out, nil
		}
		opts.Continue = page.Continue
	}
}

func (in *Input) save(ctx context.Context, tx *store.Tx) error {
	st, err := toMap(in.Status)
	if err != nil {
		return err
	}
	rec := in.Record
	rec.Object.Status = st
	out, err := tx.Update(ctx, rec, nil)
	if err != nil {
		if errors.Is(err, store.ErrConflict) {
			return errorf(CodeConflict, ReasonNotAnswerable, "input %s changed since it was read", rec.Object.Metadata.Name)
		}
		return fmt.Errorf("write input %s: %w", rec.Object.Metadata.Name, err)
	}
	in.Record = out
	return nil
}

func inputKey(name string) object.Key {
	return object.Key{APIVersion: kinds.APIVersion, Kind: kinds.Input, Namespace: object.DefaultNamespace, Name: name}
}

func encodeInput(name string, sp kinds.InputSpec, st kinds.InputStatus) (store.Record, error) {
	s, err := toMap(sp)
	if err != nil {
		return store.Record{}, err
	}
	stm, err := toMap(st)
	if err != nil {
		return store.Record{}, err
	}
	return store.Record{Object: object.Object{
		APIVersion: kinds.APIVersion, Kind: kinds.Input,
		Metadata: object.Meta{Name: name, Labels: map[string]string{LabelRun: sp.RunRef}},
		Spec:     s, Status: stm,
	}}, nil
}

func decodeInput(rec store.Record) (Input, error) {
	in := Input{Record: rec}
	if err := decodeInto(rec.Object.Spec, &in.Spec); err != nil {
		return Input{}, fmt.Errorf("read input %s: %w", rec.Object.Metadata.Name, err)
	}
	if err := decodeInto(rec.Object.Status, &in.Status); err != nil {
		return Input{}, fmt.Errorf("read input %s: %w", rec.Object.Metadata.Name, err)
	}
	return in, nil
}

// answerEvent returns the event that the answer value to in leads to, for
// an Input of type choice about an unknown outcome. For an approval it
// checks the value and returns no event, as for the password of a
// privilege.
func answerEvent(in Input, req AnswerRequest) (Event, error) {
	if isPrivilege(in) {
		return "", checkPassword(in, req)
	}
	v := req.Value
	if in.Spec.Type == kinds.InputApproval {
		if v != kinds.AnswerApprove && v != kinds.AnswerReject {
			return "", errorf(CodeInvalidInput, ReasonInvalidAnswer, "an approval is answered %s or %s, not %q", kinds.AnswerApprove, kinds.AnswerReject, v)
		}
		return "", nil
	}
	switch v {
	case kinds.AnswerRetry:
		return AnswerRetry, nil
	case kinds.AnswerAssumeSucceeded:
		return AnswerSucceeded, nil
	case kinds.AnswerAssumeFailed:
		return AnswerFailed, nil
	}
	return "", errorf(CodeInvalidInput, ReasonInvalidAnswer, "input %s is answered %s, %s or %s, not %q",
		in.Record.Object.Metadata.Name, kinds.AnswerRetry, kinds.AnswerAssumeSucceeded, kinds.AnswerAssumeFailed, v)
}
