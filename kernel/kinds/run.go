package kinds

// Phase is the phase of a Run.
type Phase string

// Phases of a Run. Compensating and Compensated are reserved: no Run enters
// them yet.
const (
	PhasePending       Phase = "Pending"
	PhaseDenied        Phase = "Denied"
	PhaseAwaitingInput Phase = "AwaitingInput"
	PhaseStale         Phase = "Stale"
	PhaseExpired       Phase = "Expired"
	PhaseRunning       Phase = "Running"
	PhaseSucceeded     Phase = "Succeeded"
	PhaseFailed        Phase = "Failed"
	PhaseCompensating  Phase = "Compensating"
	PhaseCompensated   Phase = "Compensated"
	PhaseCancelled     Phase = "Cancelled"
	PhaseUnknown       Phase = "Unknown"
)

// Final reports whether a Run in phase p never changes phase again.
func (p Phase) Final() bool {
	switch p {
	case PhaseSucceeded, PhaseFailed, PhaseCancelled, PhaseDenied, PhaseExpired, PhaseStale, PhaseCompensated:
		return true
	default:
	}
	return false
}

// Retry reports whether a request with the idempotency key of a Run in
// phase p makes a new Run rather than returning it.
func (p Phase) Retry() bool {
	switch p {
	case PhaseFailed, PhaseDenied, PhaseCancelled, PhaseExpired, PhaseStale:
		return true
	default:
	}
	return false
}

// ObjectRef names the target of a Run.
type ObjectRef struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	// UID is the UID of the target when the Run was created. Another object
	// made later with the same name is another target.
	UID string `json:"uid"`
}

// RunImplements names the action of an Interface that the action of a Run
// implements.
type RunImplements struct {
	Interface string `json:"interface"`
	Action    string `json:"action"`
}

// RunSpec is the spec of a Run. The kernel writes it once and never changes
// it.
type RunSpec struct {
	Target     ObjectRef      `json:"target"`
	Action     string         `json:"action"`
	Implements *RunImplements `json:"implements,omitzero"`
	Inputs     map[string]any `json:"inputs,omitzero"`
	// CallerDir is the folder that the Run was asked for from, when its target asks for
	// it: an absolute path without symbolic links.
	CallerDir string `json:"callerDir,omitzero"`
	DryRun    bool   `json:"dryRun,omitzero"`
	// IdempotencyKey is the key that the caller gave, or that the kernel
	// chose for a Run it created.
	IdempotencyKey string `json:"idempotencyKey,omitzero"`
	// Principal is the origin principal.
	Principal  string `json:"principal"`
	CreatedBy  string `json:"createdBy"`
	Surface    string `json:"surface"`
	OnBehalfOf string `json:"onBehalfOf,omitzero"`
	ParentRun  string `json:"parentRun,omitzero"`
	// RetryOf is the Run that this one retries. FromStart, for a retry of
	// a Run of an orchestrator or on a Composition, runs every step again
	// rather than reuse those that succeeded.
	RetryOf   string `json:"retryOf,omitzero"`
	FromStart bool   `json:"fromStart,omitzero"`
	// FromScope, on a Run of the adopt of the lifecycle, is the
	// fencingScope of the Store whose marks it takes over; empty takes
	// over the mark of any Store.
	FromScope string    `json:"fromScope,omitzero"`
	CausedBy  *CausedBy `json:"causedBy,omitzero"`
	Depth     int       `json:"depth"`
	// Traceparent is the W3C traceparent of the request that made the Run,
	// which its audit entries and the messages of its invoke carry.
	Traceparent string `json:"traceparent,omitzero"`
	// Client is the MCP client that asked for the Run, as it names itself.
	// It is a claim, kept for audit only.
	Client string `json:"client,omitzero"`
	// NoSudoCache keeps the password of a privilege that the Run needs out
	// of the cache of the kernel: the Run neither takes one from it nor
	// puts one in it.
	NoSudoCache bool `json:"noSudoCache,omitzero"`
	// TimeoutMs, when set, bounds each invoke of the Run more tightly than
	// the timeout of its action: an orchestrator sets it for the timeout
	// of a step.
	TimeoutMs int64 `json:"timeoutMs,omitzero"`
}

// CausedBy records why the kernel created a Run. It is for audit only.
type CausedBy struct {
	Run string `json:"run,omitzero"`
	// Event is <source>/<id> of the event that caused the Run.
	Event  string         `json:"event,omitzero"`
	Apply  *ApplyCause    `json:"apply,omitzero"`
	Object *ObjectVersion `json:"object,omitzero"`
}

// ApplyCause is the apply that caused a Run.
type ApplyCause struct {
	ID        string `json:"id,omitzero"`
	Principal string `json:"principal"`
	Revision  int64  `json:"revision"`
}

// ObjectVersion is an object at one generation.
type ObjectVersion struct {
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	Generation int64  `json:"generation"`
}

// RunStatus is the status of a Run.
type RunStatus struct {
	Phase       Phase        `json:"phase"`
	Attempt     int          `json:"attempt,omitzero"`
	Obligations []Obligation `json:"obligations,omitzero"`
	// Invoked reports that an invoke of the Run ended without an outcome, or
	// may have begun when its outcome was lost, so that its action may have
	// taken effect though it did not end.
	Invoked bool `json:"invoked,omitzero"`
	// Digest binds the approvals of the Run to what it runs.
	Digest string `json:"digest,omitzero"`
	// Traits are the effective traits of the action, frozen when the Run
	// was created.
	Traits Traits `json:"traits,omitzero"`
	// Logs is LogsEphemeral when the log of the Run and its text outputs are
	// only held for a while, in memory, for who follows it; empty means that
	// they are stored.
	Logs Logs `json:"logs,omitzero"`
	// Generation is the generation of the target that the digest covers. That
	// of a converge of a Composition rises with that of its target as long as
	// only the outputs of its own children raise it.
	Generation int64 `json:"generation,omitzero"`
	// EffectiveDigest is, for a Run of an orchestrator or on a Composition,
	// the digest of the effective spec of its target that the Run runs, for a
	// Composition with those of its children without the values that one reads
	// from another: a retry that reuses its steps needs the same.
	EffectiveDigest string         `json:"effectiveDigest,omitzero"`
	Lease           *RunLease      `json:"lease,omitzero"`
	StartedAt       string         `json:"startedAt,omitzero"`
	FinishedAt      string         `json:"finishedAt,omitzero"`
	Outputs         map[string]any `json:"outputs,omitzero"`
	// Plan is what the plugin answered to a dry run.
	Plan       map[string]any `json:"plan,omitzero"`
	Error      *RunError      `json:"error,omitzero"`
	Usage      map[string]any `json:"usage,omitzero"`
	Checkpoint map[string]any `json:"checkpoint,omitzero"`
	Conditions []any          `json:"conditions,omitzero"`
	// ForwardedEnv are the names, not the values, of the variables of the
	// user's environment that the plugin of a host-env Run received.
	ForwardedEnv []string `json:"forwardedEnv,omitzero"`
	// Composition reports a Run on a Composition, which runs no plugin: it
	// makes a child Run for each step, or for each child it converges or
	// deletes.
	Composition bool `json:"composition,omitzero"`
	// Contexts holds, for a Run on a Composition that is not the child of
	// another, the context of the decision of each node of its tree, by the
	// path of the node: the names of its steps or ids of its children from the top,
	// joined by /. A child Run checks it again before it is invoked.
	Contexts map[string]RunContext `json:"contexts,omitzero"`
	// Calls are the child Runs of a Run on a Composition, in the order they
	// were made.
	Calls []RunCall `json:"calls,omitzero"`
	// Cancelling reports a Running Run of an action with steps that was cancelled: the
	// step that runs is stopped, those after it are skipped, and those of finally run
	// before it ends.
	Cancelling bool `json:"cancelling,omitzero"`
	// EndsAs is how such a Run ends once those ran, when it was stopped otherwise than by a
	// cancel.
	EndsAs *RunEnding `json:"endsAs,omitzero"`
	// Judged is what the target of a Run was as it was judged, until the Run ends, of an
	// action with finally, with a step on a child whose action has it, or that takes its
	// steps from the spec.
	Judged *RunJudged `json:"judged,omitzero"`
	// Orchestrator reports a Run of an action that runs other actions as
	// child Runs.
	Orchestrator bool `json:"orchestrator,omitzero"`
	// Waiting is what a Run of an orchestrator that waits, Running with the
	// condition WaitingForChildren and no invoke open, waits for.
	Waiting *RunWaiting `json:"waiting,omitzero"`
}

// RunWaiting is what a Run of an orchestrator waits for: one of the child
// Runs to end, or the time WakeAt, in RFC 3339, to come.
type RunWaiting struct {
	Runs   []string `json:"runs,omitzero"`
	WakeAt string   `json:"wakeAt,omitzero"`
}

// RunContext is what the decision about one node of the tree of a
// Composition depends on.
type RunContext struct {
	// Digest is the digest of the context, with each value at Unknown, not
	// known yet when the Run was judged, as a marker.
	Digest  string   `json:"digest"`
	Unknown []string `json:"unknown,omitzero"`
}

// RunJudged is what the target of a Run was as it was judged.
type RunJudged struct {
	// Spec is the effective spec, for an action with finally, or with a step on a child whose
	// action has it: those of finally go by it, whatever became of the target since.
	Spec map[string]any `json:"spec,omitzero"`
	// Rendered holds with it, as the record of the object does, the labels and the
	// annotations, each with its origin, and how writes through the API shaped it.
	Rendered map[string]any `json:"rendered,omitzero"`
	// The rest is there for an action that takes its steps from the spec, and holds whoever
	// wrote that since. Principal is whom the steps run for: that of the Run, or an agent when
	// one wrote the spec. Agents are the agents that wrote it, and ByHand reports that there
	// are none, and that no write through the API shaped it but what a person applied at the
	// command line.
	Principal string   `json:"principal,omitzero"`
	Agents    []string `json:"agents,omitzero"`
	ByHand    bool     `json:"byHand,omitzero"`
}

// RunEnding is what stopped a Run, by the name of the event, and the message about it.
type RunEnding struct {
	Event   string `json:"event"`
	Message string `json:"message"`
}

// RunCall is a child Run of a Run on a Composition.
type RunCall struct {
	// ID is the name of the step, or step-<n> without one, or the id of the child for a converge or a delete.
	ID    string `json:"id"`
	Run   string `json:"run"`
	Phase Phase  `json:"phase"`
}

// Obligation is an Input that a Run waits for.
type Obligation struct {
	Input     string `json:"input"`
	Satisfied bool   `json:"satisfied"`
}

// RunLease is the lease a Run holds.
type RunLease struct {
	Holder       string `json:"holder"`
	Fencing      int64  `json:"fencing"`
	FencingScope string `json:"fencingScope"`
	Expires      string `json:"expires"`
}

// RunError is why a Run did not succeed.
type RunError struct {
	Code      int    `json:"code,omitzero"`
	Reason    string `json:"reason"`
	Message   string `json:"message,omitzero"`
	Retryable bool   `json:"retryable,omitzero"`
	// Details are the details of the error a plugin answered with, such
	// as the exit code of a program.
	Details any `json:"details,omitzero"`
}

// InputPhase is the phase of an Input.
type InputPhase string

// Phases of an Input.
const (
	InputPending   InputPhase = "Pending"
	InputSatisfied InputPhase = "Satisfied"
	InputRejected  InputPhase = "Rejected"
	InputExpired   InputPhase = "Expired"
	InputStale     InputPhase = "Stale"
)

// InputSpec is the spec of an Input.
type InputSpec struct {
	RunRef string `json:"runRef"`
	Type   string `json:"type"`
	// Purpose is PurposePrivilege for the password of a privilege that the
	// kernel asks for before an action that needs root, and empty
	// otherwise.
	Purpose string `json:"purpose,omitzero"`
	// Policies are the Policies whose require made the Input, empty for a
	// default obligation.
	Policies    []string       `json:"policies"`
	Prompt      string         `json:"prompt,omitzero"`
	Schema      map[string]any `json:"schema,omitzero"`
	From        []string       `json:"from,omitzero"`
	Quorum      int            `json:"quorum,omitzero"`
	SelfApprove bool           `json:"selfApprove"`
	// Plan is what the approval is about: the plan of a dry-run, or the
	// summary of intent that the kernel writes for an action without one.
	Plan map[string]any `json:"plan,omitzero"`
	// Digest binds the Input to the digest of its Run and to Plan.
	Digest    string `json:"digest"`
	ExpiresAt string `json:"expiresAt"`
}

// InputStatus is the status of an Input.
type InputStatus struct {
	Phase   InputPhase `json:"phase"`
	Answers []Answer   `json:"answers,omitzero"`
}

// Answer is one answer to an Input.
type Answer struct {
	By           string `json:"by"`
	Value        string `json:"value"`
	At           string `json:"at"`
	Surface      string `json:"surface"`
	SelfApproved bool   `json:"selfApproved,omitzero"`
}

// Answers to an Input of type choice that asks what happened to a Run
// whose outcome is unknown.
const (
	AnswerRetry           = "retry"
	AnswerAssumeSucceeded = "assume-succeeded"
	AnswerAssumeFailed    = "assume-failed"
)

// Answers to an Input of type approval.
const (
	AnswerApprove = "approve"
	AnswerReject  = "reject"
)
