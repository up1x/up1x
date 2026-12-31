package plugin

import (
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
)

// ProtocolVersion is the version of the plugin protocol the kernel speaks.
const ProtocolVersion = "1"

// The methods of the plugin protocol that the kernel uses.
const (
	MethodInitialize    = "initialize"
	MethodInitialized   = "initialized"
	MethodInvoke        = "action/invoke"
	MethodDryRun        = "action/dryRun"
	MethodCancel        = "action/cancel"
	MethodHealth        = "$/health"
	MethodShutdown      = "shutdown"
	MethodRunLog        = "run/log"
	MethodRunProgress   = "run/progress"
	MethodObjectStatus  = "object/status"
	MethodSecretResolve = "secret/resolve"
	MethodSecretMask    = "secret/mask"
	MethodInputRequest  = "input/request"
	MethodBlobGet       = "blob/get"
	// MethodObjectGet reads an object: within a Run, the target, an
	// object the target refers to directly, or one of a kind the plugin
	// owns; outside a Run, only one of a kind the plugin owns.
	MethodObjectGet = "object/get"
	// MethodObjectList lists the objects of a kind the plugin owns.
	MethodObjectList = "object/list"
	// MethodObjectWatch waits for the changes of the objects of a kind the
	// plugin owns.
	MethodObjectWatch = "object/watch"
	// MethodReconcile asks, outside a Run, a plugin that serves a kind as
	// a controller to compare an object of it with the tool, and to write
	// what it found in its status.
	MethodReconcile = "object/reconcile"
	// MethodPrivilegeAccepted tells the kernel that sudo accepted the
	// password of the privilege of the Run.
	MethodPrivilegeAccepted = "privilege/accepted"
	// MethodPrivilegedArgv asks, outside a Run, which program an action
	// with privilege root runs as root.
	MethodPrivilegedArgv = "action/privilegedArgv"
	// MethodObjectValidate asks, outside a Run, whether an object of a kind
	// the plugin owns is valid, before an apply stores it.
	MethodObjectValidate = "object/validate"
	// MethodRunCreate makes a Run, as a child of the Run of its runToken
	// or, without one, on behalf of an object of a kind the plugin owns.
	MethodRunCreate = "run/create"
	// MethodEventEmit adds a CloudEvent to the event log.
	MethodEventEmit = "event/emit"
	// MethodEventWatch reads the event log after a cursor.
	MethodEventWatch = "event/watch"
	// MethodSourceStart starts, or starts again, the event source of an
	// object of a kind the plugin serves as a source.
	MethodSourceStart = "source/start"
	// MethodSourceStop stops the event source of an object.
	MethodSourceStop = "source/stop"
	// MethodSourceRequest gives the event source of an object a request
	// that came in for its webhook.
	MethodSourceRequest = "source/request"
	// MethodRunCheckpoint keeps the checkpoint of a Run, which every later
	// invoke of the Run carries.
	MethodRunCheckpoint = "run/checkpoint"
)

// Capabilities names the optional features one side of a connection
// supports. Names the other side does not know are ignored.
type Capabilities map[string]any

// CapabilityWebhook is the capability of a kernel that takes requests for
// webhooks, that of a server, and of a plugin whose sources have them.
const CapabilityWebhook = "webhook"

// InitializeParams are the params of initialize.
type InitializeParams struct {
	ProtocolVersions   []string     `json:"protocolVersions"`
	Kernel             string       `json:"kernel"`
	Capabilities       Capabilities `json:"capabilities,omitzero"`
	GrantedPermissions []string     `json:"grantedPermissions"`
	Project            string       `json:"project"`
}

// InitializeResult is the plugin's answer to initialize.
type InitializeResult struct {
	ProtocolVersion string       `json:"protocolVersion"`
	Capabilities    Capabilities `json:"capabilities,omitzero"`
	Roles           kinds.Roles  `json:"roles"`
	Plugin          Info         `json:"plugin"`
}

// Info names a plugin and its version.
type Info struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// InvokeParams are the params of action/invoke and action/dryRun.
type InvokeParams struct {
	RunToken       string `json:"runToken"`
	Run            string `json:"run"`
	Action         string `json:"action"`
	Attempt        int    `json:"attempt"`
	IdempotencyKey string `json:"idempotencyKey"`
	FencingToken   int64  `json:"fencingToken,omitzero"`
	FencingScope   string `json:"fencingScope,omitzero"`
	// FromScope, for a Run of the adopt of the lifecycle, is the
	// fencingScope of the Store whose mark the plugin may take over;
	// empty means the mark of any Store.
	FromScope string         `json:"fromScope,omitzero"`
	Deadline  string         `json:"deadline"`
	Object    object.Object  `json:"object"`
	Traits    kinds.Traits   `json:"traits"`
	Inputs    map[string]any `json:"inputs"`
	// Answers are the answers to the Inputs the action asked for with
	// input/request, by Input name: the text, the option chosen, or for a
	// secret Input a reference {secret, key} to resolve.
	Answers map[string]any `json:"answers,omitzero"`
	// ApprovedPlan is the digest of the planRef of the plan the Run was
	// approved with, which the action reads with blob/get to run exactly
	// that plan. It is empty when the approved plan had no planRef.
	ApprovedPlan string `json:"approvedPlan,omitzero"`
	// Dirs holds, for each folder that the object holds in a field with
	// the format up1x-dir, by its path relative to the workspace, the path
	// of a read-only copy of its snapshot in the TMPDIR of the plugin. The
	// copies go once the invoke ends.
	Dirs map[string]string `json:"dirs,omitzero"`
	// Workspace is the path of the live workspace folder, sent only to
	// plugins with the host-env permission.
	Workspace string `json:"workspace,omitzero"`
	// CallerDir is the absolute path of the folder that the Run was asked for from, sent
	// only when the object asks for it with x-up1x-caller-dir.
	CallerDir string `json:"callerDir,omitzero"`
	// Privilege is sent to an action that runs with privilege root, and
	// only to it: whether the kernel holds a password for it.
	Privilege *PrivilegeParams `json:"privilege,omitzero"`
	// FromAgent reports that what the Run runs comes from an agent, so that the
	// programs it starts are marked as those of one.
	FromAgent bool `json:"fromAgent,omitzero"`
	// Checkpoint is the last checkpoint the Run kept with run/checkpoint.
	Checkpoint map[string]any `json:"checkpoint,omitzero"`
}

// CheckpointParams are the params of run/checkpoint: the whole checkpoint
// of the Run, which replaces the one before.
type CheckpointParams struct {
	RunToken   string         `json:"runToken"`
	Checkpoint map[string]any `json:"checkpoint"`
}

// WaitingDetails are the details of the error -32020 Waiting with which an
// orchestrating action ends an invoke: the child Runs it waits for, and
// when to invoke it again at the latest, in RFC 3339.
type WaitingDetails struct {
	Runs   []string `json:"runs,omitzero"`
	WakeAt string   `json:"wakeAt,omitzero"`
}

// PrivilegeParams say how an action that runs with privilege root raises
// its privileges.
type PrivilegeParams struct {
	// Password is true when the kernel gives a password through
	// secret/resolve with privilege, and false when the place where the
	// action raises its privileges takes none.
	Password bool `json:"password"`
}

// PrivilegeAcceptedParams are the params of privilege/accepted: sudo took
// the password the Run resolved.
type PrivilegeAcceptedParams struct {
	RunToken string `json:"runToken"`
}

// PrivilegedArgvParams are the params of action/privilegedArgv: an action
// with privilege root, and the object it would run on with its effective
// spec.
type PrivilegedArgvParams struct {
	Action string        `json:"action"`
	Object object.Object `json:"object"`
}

// PrivilegedArgvResult is the answer to action/privilegedArgv: the program
// and arguments that every Run of the action gives to sudo, the program by
// its absolute path, and the folder it runs in, or a message that says why Runs
// do not all give the same.
type PrivilegedArgvResult struct {
	Argv    []string `json:"argv,omitzero"`
	Dir     string   `json:"dir,omitzero"`
	Message string   `json:"message,omitzero"`
}

// ValidateParams are the params of object/validate: the object, with its
// effective spec, and the objects it names directly through fields with
// x-up1x-ref, with the events their kinds declare.
type ValidateParams struct {
	Object object.Object `json:"object"`
	Refs   []ValidateRef `json:"refs,omitzero"`
}

// ValidateRef is an object that the object to validate names in the field
// at Path, a JSON Pointer within its spec.
type ValidateRef struct {
	Path   string        `json:"path"`
	Object ObjectRef     `json:"object"`
	Events []kinds.Event `json:"events,omitzero"`
}

// ValidateResult is the answer to object/validate: what is wrong with the
// object, and the actions that it may call, which no kernel takes yet.
type ValidateResult struct {
	Problems []Problem    `json:"problems,omitzero"`
	Calls    []StaticCall `json:"calls,omitzero"`
}

// Problem is a thing wrong with an object, at Field, a JSON Pointer within
// the object, or empty for the whole object.
type Problem struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

// StaticCall is an action that an action that runs other actions may call.
// Target, when set, names the target <kind>/<name> as a reference does, in
// place of APIVersion, Kind and Name. TimeoutMs is the timeout that the call gives the
// child Run, or 0, and Field the JSON Pointer of the call within the object, or "".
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

// InvokeResult is the outcome of an action that succeeded.
type InvokeResult struct {
	Outputs map[string]any `json:"outputs,omitzero"`
}

// CancelParams are the params of action/cancel.
type CancelParams struct {
	RunToken string `json:"runToken"`
	// Reason is ReasonCancelled or ReasonTimeout.
	Reason string `json:"reason"`
}

// The reasons of action/cancel.
const (
	ReasonCancelled = "Cancelled"
	ReasonTimeout   = "Timeout"
)

// Empty is the params or result of a method that carries nothing.
type Empty struct{}

// LogParams are the params of run/log.
type LogParams struct {
	RunToken string `json:"runToken"`
	// Stream is "stdout" or "stderr".
	Stream string `json:"stream"`
	Data   string `json:"data"`
}

// ProgressParams are the params of run/progress.
type ProgressParams struct {
	RunToken string `json:"runToken"`
	Message  string `json:"message"`
	Percent  *int   `json:"percent,omitzero"`
}

// ObjectRef names an object by kind and name.
type ObjectRef struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Namespace  string `json:"namespace,omitzero"`
	Name       string `json:"name"`
}

// StatusParams are the params of object/status.
type StatusParams struct {
	RunToken string         `json:"runToken,omitzero"`
	Object   ObjectRef      `json:"object"`
	Status   map[string]any `json:"status"`
}

// ObjectGetParams are the params of object/get. Without RunToken the call
// is outside any Run.
type ObjectGetParams struct {
	RunToken string    `json:"runToken,omitzero"`
	Object   ObjectRef `json:"object"`
}

// ObjectListParams are the params of object/list: a page of the objects of
// a kind the plugin owns, Limit at most, after the page of Continue.
type ObjectListParams struct {
	RunToken   string `json:"runToken,omitzero"`
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Limit      int    `json:"limit,omitzero"`
	Continue   string `json:"continue,omitzero"`
}

// ObjectListResult is the answer to object/list: the objects, with their
// effective specs, the token of the next page, empty on the last, and the
// resourceVersion to watch from.
type ObjectListResult struct {
	Items           []object.Object `json:"items"`
	Continue        string          `json:"continue,omitzero"`
	ResourceVersion string          `json:"resourceVersion"`
}

// ObjectWatchParams are the params of object/watch: the changes of the
// objects of a kind the plugin owns after ResourceVersion, or from now on
// when it is empty.
type ObjectWatchParams struct {
	RunToken        string `json:"runToken,omitzero"`
	APIVersion      string `json:"apiVersion"`
	Kind            string `json:"kind"`
	ResourceVersion string `json:"resourceVersion,omitzero"`
}

// ObjectWatchResult is the answer to object/watch: the changes found, none
// when the wait ended without one, and the resourceVersion to watch from
// next.
type ObjectWatchResult struct {
	Events          []ObjectEvent `json:"events"`
	ResourceVersion string        `json:"resourceVersion"`
}

// ObjectEvent is a change of an object: ADDED or MODIFIED with the object
// as it stands now, or DELETED with its kind and metadata only.
type ObjectEvent struct {
	Type   string        `json:"type"`
	Object object.Object `json:"object"`
}

// ReconcileParams are the params of object/reconcile: the object, with its
// effective spec and its status.
type ReconcileParams struct {
	Object object.Object `json:"object"`
}

// ObjectGetResult is the answer to object/get: the object, with its
// effective spec.
type ObjectGetResult struct {
	Object object.Object `json:"object"`
}

// RunCreateParams are the params of run/create. Within a Run, RunToken
// names it and the new Run is its child. Outside a Run, OnBehalfOf is
// needed: <kind>/<name> of an object of a kind the plugin owns, and Event,
// <source>/<id>, names the event that caused the Run, if any. The kernel
// fills in the origin principal, the surface, the depth and the cause.
type RunCreateParams struct {
	RunToken       string         `json:"runToken,omitzero"`
	Target         RunTarget      `json:"target"`
	Action         string         `json:"action"`
	Inputs         map[string]any `json:"inputs,omitzero"`
	DryRun         bool           `json:"dryRun,omitzero"`
	IdempotencyKey string         `json:"idempotencyKey,omitzero"`
	OnBehalfOf     string         `json:"onBehalfOf,omitzero"`
	Event          string         `json:"event,omitzero"`
	TimeoutMs      int64          `json:"timeoutMs,omitzero"`
}

// RunTarget is the target of run/create: an object by kind and name, or
// Ref, <kind>/<name> written as a reference, which the kernel resolves.
type RunTarget struct {
	ObjectRef
	Ref string
}

// UnmarshalJSONFrom decodes a reference string or an ObjectRef.
func (t *RunTarget) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	if dec.PeekKind() == jsontext.KindString {
		*t = RunTarget{}
		return jsonv2.UnmarshalDecode(dec, &t.Ref)
	}
	*t = RunTarget{}
	return jsonv2.UnmarshalDecode(dec, &t.ObjectRef)
}

// MarshalJSONTo encodes Ref when it is set, and the ObjectRef otherwise.
func (t RunTarget) MarshalJSONTo(enc *jsontext.Encoder) error {
	if t.Ref != "" {
		return jsonv2.MarshalEncode(enc, t.Ref)
	}
	return jsonv2.MarshalEncode(enc, t.ObjectRef)
}

// RunCreateResult is the answer to run/create: the Run as it stands once
// stored, and whether it was already there.
type RunCreateResult struct {
	Run      object.Object `json:"run"`
	Existing bool          `json:"existing,omitzero"`
}

// StatusResult is the answer to object/status.
type StatusResult struct {
	ResourceVersion string `json:"resourceVersion"`
}

// SecretResolveParams are the params of secret/resolve: the reference
// {secret, key} whose value the plugin wants.
type SecretResolveParams struct {
	RunToken string `json:"runToken"`
	Secret   string `json:"secret,omitzero"`
	Key      string `json:"key,omitzero"`
	// Privilege asks for the password of the privilege of the Run instead
	// of a reference: the kernel picks where it comes from.
	Privilege bool `json:"privilege,omitzero"`
}

// SecretResolveResult is the answer to secret/resolve.
type SecretResolveResult struct {
	Value string `json:"value"`
}

// SecretMaskParams are the params of secret/mask: values derived from
// secrets that the Run must mask as well.
type SecretMaskParams struct {
	RunToken string   `json:"runToken"`
	Values   []string `json:"values"`
}

// InputRequestParams are the params of input/request: the action asks a
// person for an Input of type text, choice or secret. It then ends
// action/invoke with -32011 AwaitingInput, and is invoked again with the
// answer.
type InputRequestParams struct {
	RunToken string `json:"runToken"`
	Type     string `json:"type"`
	Prompt   string `json:"prompt"`
	// Schema is the JSON Schema of the answer of a text or choice Input;
	// a choice gives its options as enum.
	Schema map[string]any `json:"schema,omitzero"`
}

// InputRequestResult is the answer to input/request: the name of the Input.
type InputRequestResult struct {
	Input string `json:"input"`
}

// BlobGetParams are the params of blob/get: a part of the content of the
// blob with Digest, Length bytes from Offset on. Length zero means as many
// as one call returns.
type BlobGetParams struct {
	RunToken string `json:"runToken"`
	Digest   string `json:"digest"`
	Offset   int64  `json:"offset,omitzero"`
	Length   int64  `json:"length,omitzero"`
}

// BlobGetResult is the answer to blob/get: the bytes read, in base64, and
// the size of the whole blob. Fewer bytes than asked for come only at its
// end.
type BlobGetResult struct {
	Data string `json:"data"`
	Size int64  `json:"size"`
}

// EventEmitParams are the params of event/emit: a CloudEvent 1.0 in the
// JSON format, and the runToken of the Run it is emitted within, if any.
type EventEmitParams struct {
	RunToken string         `json:"runToken,omitzero"`
	Event    map[string]any `json:"event"`
}

// SourceStartParams are the params of source/start: the object of the
// source, with its effective spec and the status it was last given, which
// holds the cursor the source keeps.
type SourceStartParams struct {
	Object object.Object `json:"object"`
}

// SourceStartResult is the answer to source/start.
type SourceStartResult struct {
	// Webhook asks for the requests of a webhook for the source.
	Webhook *Webhook `json:"webhook,omitzero"`
}

// Webhook says which requests an event source takes: those for Path, below
// /hooks/, that Verify holds for, or any with Insecure.
type Webhook struct {
	Path     string         `json:"path"`
	Verify   *WebhookVerify `json:"verify,omitzero"`
	Insecure bool           `json:"insecure,omitzero"`
	// IDHeader is the header that names the delivery. Without it, or in a
	// request that lacks it, the digest of the body does.
	IDHeader string `json:"idHeader,omitzero"`
}

// WebhookVerify says how a request is signed: Header holds Prefix and then the
// HMAC-SHA256 of the body with the value of Secret, in Encoding.
type WebhookVerify struct {
	Secret   WebhookSecret `json:"secret"`
	Header   string        `json:"header"`
	Prefix   string        `json:"prefix,omitzero"`
	Encoding string        `json:"encoding"`
}

// WebhookSecret refers to a key of a Secret, as a field of the spec of the
// object of the source does.
type WebhookSecret struct {
	Secret string `json:"secret"`
	Key    string `json:"key"`
}

// SourceRequestParams are the params of source/request: a request for the
// webhook of Object that the kernel verified as its Webhook says.
type SourceRequestParams struct {
	Object ObjectRef `json:"object"`
	// ID is the same for the same delivery.
	ID   string `json:"id"`
	Body []byte `json:"body"`
}

// SourceStopParams are the params of source/stop: the object whose source
// stops.
type SourceStopParams struct {
	Object ObjectRef `json:"object"`
}

// EventWatchParams are the params of event/watch: the events after
// Cursor, or from now on when it is empty, only those of Source unless it
// is empty, at most Limit of them. With NoWait it is answered at once.
type EventWatchParams struct {
	Source string `json:"source,omitzero"`
	Cursor string `json:"cursor,omitzero"`
	Limit  int    `json:"limit,omitzero"`
	NoWait bool   `json:"noWait,omitzero"`
}

// EventWatchResult is the answer to event/watch: the events, oldest
// first, the cursor to read on from, and whether events after the cursor
// asked for were dropped from the log before they were read.
type EventWatchResult struct {
	Events []map[string]any `json:"events"`
	Cursor string           `json:"cursor"`
	Lost   bool             `json:"lost,omitzero"`
}
