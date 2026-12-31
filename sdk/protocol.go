package sdk

import "time"

// ProtocolVersion is the version of the plugin protocol this SDK speaks.
const ProtocolVersion = "1"

const (
	methodInitialize    = "initialize"
	methodInitialized   = "initialized"
	methodInvoke        = "action/invoke"
	methodDryRun        = "action/dryRun"
	methodCancel        = "action/cancel"
	methodHealth        = "$/health"
	methodShutdown      = "shutdown"
	methodRunLog        = "run/log"
	methodRunProgress   = "run/progress"
	methodObjectStatus  = "object/status"
	methodSecretResolve = "secret/resolve"
	methodSecretMask    = "secret/mask"
	methodBlobGet       = "blob/get"
	methodObjectGet     = "object/get"
	methodInputRequest  = "input/request"
	methodRunCreate     = "run/create"
	methodEventEmit     = "event/emit"
	methodEventWatch    = "event/watch"

	methodPrivilegeAccepted = "privilege/accepted"
	methodPrivilegedArgv    = "action/privilegedArgv"
	methodObjectValidate    = "object/validate"
	methodSourceStart       = "source/start"
	methodSourceStop        = "source/stop"
	methodSourceRequest     = "source/request"
	methodRunCheckpoint     = "run/checkpoint"
	methodObjectList        = "object/list"
	methodObjectWatch       = "object/watch"
	methodReconcile         = "object/reconcile"
)

type initializeParams struct {
	ProtocolVersions   []string       `json:"protocolVersions"`
	Kernel             string         `json:"kernel"`
	Capabilities       map[string]any `json:"capabilities,omitzero"`
	GrantedPermissions []string       `json:"grantedPermissions"`
	Project            string         `json:"project"`
}

type initializeResult struct {
	ProtocolVersion string         `json:"protocolVersion"`
	Capabilities    map[string]any `json:"capabilities,omitzero"`
	Roles           roles          `json:"roles"`
	Plugin          pluginInfo     `json:"plugin"`
}

type roles struct {
	Kinds       []string `json:"kinds,omitzero"`
	Actions     bool     `json:"actions,omitzero"`
	Controllers []string `json:"controllers,omitzero"`
	Sources     []string `json:"sources,omitzero"`
}

type pluginInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type invokeParams struct {
	RunToken       string            `json:"runToken"`
	Run            string            `json:"run"`
	Action         string            `json:"action"`
	Attempt        int               `json:"attempt"`
	IdempotencyKey string            `json:"idempotencyKey"`
	FencingToken   int64             `json:"fencingToken,omitzero"`
	FencingScope   string            `json:"fencingScope,omitzero"`
	FromScope      string            `json:"fromScope,omitzero"`
	Deadline       string            `json:"deadline"`
	Object         Object            `json:"object"`
	Traits         Traits            `json:"traits"`
	Inputs         map[string]any    `json:"inputs"`
	Answers        map[string]any    `json:"answers,omitzero"`
	ApprovedPlan   string            `json:"approvedPlan,omitzero"`
	Workspace      string            `json:"workspace,omitzero"`
	CallerDir      string            `json:"callerDir,omitzero"`
	Dirs           map[string]string `json:"dirs,omitzero"`
	Privilege      *Privilege        `json:"privilege,omitzero"`
	FromAgent      bool              `json:"fromAgent,omitzero"`
	Checkpoint     map[string]any    `json:"checkpoint,omitzero"`
}

type checkpointParams struct {
	RunToken   string         `json:"runToken"`
	Checkpoint map[string]any `json:"checkpoint"`
}

type invokeResult struct {
	Outputs map[string]any `json:"outputs,omitzero"`
}

type cancelParams struct {
	RunToken string `json:"runToken"`
	Reason   string `json:"reason"`
}

type empty struct{}

type logParams struct {
	RunToken string `json:"runToken"`
	Stream   string `json:"stream"`
	Data     string `json:"data"`
}

type progressParams struct {
	RunToken string `json:"runToken"`
	Message  string `json:"message"`
	Percent  *int   `json:"percent,omitzero"`
}

type statusParams struct {
	RunToken string         `json:"runToken,omitzero"`
	Object   ObjectRef      `json:"object"`
	Status   map[string]any `json:"status"`
}

type objectGetParams struct {
	RunToken string    `json:"runToken,omitzero"`
	Object   ObjectRef `json:"object"`
}

type objectGetResult struct {
	Object Object `json:"object"`
}

type objectListParams struct {
	RunToken   string `json:"runToken,omitzero"`
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Limit      int    `json:"limit,omitzero"`
	Continue   string `json:"continue,omitzero"`
}

type objectListResult struct {
	Items           []Object `json:"items"`
	Continue        string   `json:"continue,omitzero"`
	ResourceVersion string   `json:"resourceVersion"`
}

type objectWatchParams struct {
	RunToken        string `json:"runToken,omitzero"`
	APIVersion      string `json:"apiVersion"`
	Kind            string `json:"kind"`
	ResourceVersion string `json:"resourceVersion,omitzero"`
}

type reconcileParams struct {
	Object Object `json:"object"`
}

type runCreateParams struct {
	RunToken       string         `json:"runToken,omitzero"`
	Target         any            `json:"target"` // an ObjectRef, or a string <kind>/<name>
	Action         string         `json:"action"`
	Inputs         map[string]any `json:"inputs,omitzero"`
	DryRun         bool           `json:"dryRun,omitzero"`
	IdempotencyKey string         `json:"idempotencyKey,omitzero"`
	OnBehalfOf     string         `json:"onBehalfOf,omitzero"`
	Event          string         `json:"event,omitzero"`
	TimeoutMs      int64          `json:"timeoutMs,omitzero"`
}

type runCreateResult struct {
	Run      Object `json:"run"`
	Existing bool   `json:"existing,omitzero"`
}

// NewRun asks the kernel for a Run of Action on Target. The kernel fills
// in who the Run is for, its surface, depth and cause.
type NewRun struct {
	Target ObjectRef
	// TargetRef, when set, names the target instead of Target as a
	// reference does, <kind>/<name> such as command/hello, which the
	// kernel resolves.
	TargetRef string
	Action    string
	Inputs    map[string]any
	DryRun    bool
	// IdempotencyKey makes a retry of the same call return the same Run.
	IdempotencyKey string
	// OnBehalfOf is <kind>/<name> of an object of a kind the plugin owns
	// on whose behalf the Run is made. It is needed outside a Run.
	OnBehalfOf string
	// Event is <source>/<id> of the event that caused a Run made outside
	// a Run. The event must be in the event log, and IdempotencyKey, when
	// given, starts with <name>/<source>/<id>/, the name of the object of
	// OnBehalfOf and the event.
	Event string
	// Timeout, when set, bounds each invoke of the Run in place of the
	// timeout of its action, such as the timeout of a step of an
	// orchestrator. It may be longer, up to the maxTimeout of the action. It
	// counts in whole milliseconds.
	Timeout time.Duration
}

// CreatedRun is the Run that the kernel made, or the one it already had
// for the same call.
type CreatedRun struct {
	Run      Object
	Existing bool
}

type statusResult struct {
	ResourceVersion string `json:"resourceVersion"`
}

type secretResolveParams struct {
	RunToken  string `json:"runToken"`
	Secret    string `json:"secret,omitzero"`
	Key       string `json:"key,omitzero"`
	Privilege bool   `json:"privilege,omitzero"`
}

type privilegedArgvParams struct {
	Action string `json:"action"`
	Object Object `json:"object"`
}

type privilegedArgvResult struct {
	Argv    []string `json:"argv,omitzero"`
	Dir     string   `json:"dir,omitzero"`
	Message string   `json:"message,omitzero"`
}

type sourceStartParams struct {
	Object Object `json:"object"`
}

type sourceStopParams struct {
	Object ObjectRef `json:"object"`
}

type validateParams struct {
	Object Object        `json:"object"`
	Refs   []ValidateRef `json:"refs,omitzero"`
}

type validateResult struct {
	Problems []Problem    `json:"problems,omitzero"`
	Calls    []StaticCall `json:"calls,omitzero"`
}

// StaticCall is an action that an orchestrating action of an object may run
// as a child Run, read from its spec. Name is empty when the target is not
// written literally; Retry marks a call the orchestrator may run again
// after it fails, which the kernel allows only for an idempotent action.
// Target, when set, names the target <kind>/<name>, such as command/hello,
// in place of APIVersion, Kind and Name, and the kernel resolves it as a
// reference. TimeoutMs is the timeout that the orchestrator gives the child
// Run, or 0 when it gives none; the kernel refuses one that is longer than the
// action takes. Field, when set, is the JSON Pointer of the call within the
// object, where the kernel puts what is wrong with it.
type StaticCall struct {
	APIVersion string `json:"apiVersion,omitzero"`
	Kind       string `json:"kind,omitzero"`
	Name       string `json:"name,omitzero"`
	Target     string `json:"target,omitzero"`
	Action     string `json:"action"`
	Retry      bool   `json:"retry,omitzero"`
	TimeoutMs  int64  `json:"timeoutMs,omitzero"`
	Field      string `json:"field,omitzero"`
}

// ValidateRef is an object that the object to validate names in the field
// at Path, a JSON Pointer within its spec, with the events that the
// Definition of its kind declares.
type ValidateRef struct {
	Path   string      `json:"path"`
	Object ObjectRef   `json:"object"`
	Events []EventType `json:"events,omitzero"`
}

// EventType is an event that a Definition declares: its type and the
// JSON Schema of its data.
type EventType struct {
	Type   string         `json:"type"`
	Schema map[string]any `json:"schema,omitzero"`
}

// Problem is a thing wrong with an object, at Field, a JSON Pointer within
// the object such as /spec/when, or empty for the whole object.
type Problem struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

type privilegeAcceptedParams struct {
	RunToken string `json:"runToken"`
}

type secretResolveResult struct {
	Value string `json:"value"`
}

type secretMaskParams struct {
	RunToken string   `json:"runToken"`
	Values   []string `json:"values"`
}

type blobGetParams struct {
	RunToken string `json:"runToken"`
	Digest   string `json:"digest"`
	Offset   int64  `json:"offset,omitzero"`
	Length   int64  `json:"length,omitzero"`
}

type blobGetResult struct {
	Data []byte `json:"data"`
	Size int64  `json:"size"`
}

// Object is an object the kernel sends: the target of an action, with its
// effective spec.
type Object struct {
	APIVersion string         `json:"apiVersion"`
	Kind       string         `json:"kind"`
	Metadata   map[string]any `json:"metadata"`
	Spec       map[string]any `json:"spec,omitzero"`
	Status     map[string]any `json:"status,omitzero"`
}

// Name returns metadata.name.
func (o *Object) Name() string { s, _ := o.Metadata["name"].(string); return s }

// Namespace returns metadata.namespace.
func (o *Object) Namespace() string { s, _ := o.Metadata["namespace"].(string); return s }

// Ref returns the reference to o used by SetStatus.
func (o *Object) Ref() ObjectRef {
	return ObjectRef{APIVersion: o.APIVersion, Kind: o.Kind, Namespace: o.Namespace(), Name: o.Name()}
}

// ObjectRef names an object by kind and name.
type ObjectRef struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Namespace  string `json:"namespace,omitzero"`
	Name       string `json:"name"`
}

// Traits are the effective traits of an action.
type Traits struct {
	Effect        string `json:"effect"`
	Reversibility string `json:"reversibility"`
	Idempotent    bool   `json:"idempotent"`
	DryRun        bool   `json:"dryRun"`
	Privilege     string `json:"privilege"`
	RunsPrograms  bool   `json:"runsPrograms"`
}

// Plan is what a dry run would do, in the form of spec/plan.schema.json.
type Plan map[string]any

type inputRequestParams struct {
	RunToken string         `json:"runToken"`
	Type     string         `json:"type"`
	Prompt   string         `json:"prompt"`
	Schema   map[string]any `json:"schema,omitzero"`
}

type inputRequestResult struct {
	Input string `json:"input"`
}

type eventEmitParams struct {
	RunToken string         `json:"runToken,omitzero"`
	Event    map[string]any `json:"event"`
}

// EventWatch asks for the events of the event log after Cursor, or from
// now on when it is empty, only those of Source unless it is empty, at
// most Limit of them (100 when zero). With NoWait the kernel does not wait for
// one when there is none: without a Cursor, that tells where the log ends.
type EventWatch struct {
	Source string `json:"source,omitzero"`
	Cursor string `json:"cursor,omitzero"`
	Limit  int    `json:"limit,omitzero"`
	NoWait bool   `json:"noWait,omitzero"`
}

// Events are the events that event/watch returned, oldest first, and the
// Cursor to read on from. Lost reports that events after the cursor asked
// for left the log before they were read.
type Events struct {
	Events []map[string]any `json:"events"`
	Cursor string           `json:"cursor"`
	Lost   bool             `json:"lost,omitzero"`
}
