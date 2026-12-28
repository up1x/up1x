package sdk

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/up1x/up1x/sdk/internal/rpc"
)

// Info describes a plugin to the kernel.
type Info struct {
	Name    string
	Version string
	// Kinds are the kinds the plugin owns. Each must be in the plugin's
	// Package manifest, or the kernel stops the plugin.
	Kinds []string
	// Capabilities are the optional protocol features the plugin supports.
	Capabilities map[string]any
}

// Request is one action/invoke or action/dryRun.
type Request struct {
	Run            string
	Action         string
	Attempt        int
	IdempotencyKey string
	// FencingToken and FencingScope are zero for a Run that holds no
	// lease on its target.
	FencingToken int64
	FencingScope string
	// FromScope, for a Run of the adopt of the lifecycle that up1x adopt
	// --from-scope made, is the fencingScope whose marks it takes over;
	// CheckAdopt reads it. Empty takes over the mark of any Store.
	FromScope string
	Deadline  time.Time
	Object    Object
	Traits    Traits
	Inputs    map[string]any
	// Answers are the answers to the Inputs the action asked for with
	// RequestInput, by Input name: the text, the option chosen, or for a
	// secret Input a reference {secret, key} to resolve with
	// ResolveSecret. It is empty until an Input was answered.
	Answers map[string]any
	// ApprovedPlan is the digest of the planRef of the plan the Run was
	// approved with; ReadBlob reads it. An action that can run a saved
	// plan runs exactly that one, or fails with CodeStale. It is empty
	// when the approved plan had no planRef.
	ApprovedPlan string
	// Dirs holds, for each folder that the object holds in a field with
	// the format up1x-dir, by its path relative to the workspace, the path
	// of a read-only copy of its snapshot, which lasts as long as the
	// invoke. The field itself holds {path, digest, files, size}.
	Dirs map[string]string
	// Workspace is the live workspace folder, sent only to plugins with the
	// host-env permission.
	Workspace string
	// CallerDir is the absolute path of the folder that the Run was asked for from. It is
	// set only for an object that asks for it with x-up1x-caller-dir.
	CallerDir string
	// Privilege is set for an action that runs with privilege root, and
	// only for it.
	Privilege *Privilege
	// FromAgent reports that an agent asked for the Run, chose its inputs, or was the last
	// to write what its target runs. A program that the action then runs on the machine gets
	// AgentEnv=1, set after all that the spec and the inputs set, so that up1x knows it for
	// an agent too.
	FromAgent bool
	// Checkpoint is the last checkpoint the Run kept with SaveCheckpoint,
	// or nil.
	Checkpoint map[string]any

	token string
	conn  *rpc.Conn

	// logMu keeps what Log sends in order. cut holds, by stream, the bytes of a
	// character whose end is still to come.
	logMu sync.Mutex
	cut   map[string]string
}

// AgentEnv is the environment variable that, set to 1, tells up1x that an agent runs it:
// see Request.FromAgent.
const AgentEnv = "UP1X_AGENT"

// ActionFunc runs an action.
type ActionFunc func(ctx context.Context, r *Request) (*Result, error)

// DryRunFunc says what an action would do without doing it.
type DryRunFunc func(ctx context.Context, r *Request) (Plan, error)

// PrivilegedArgvFunc says which program an action with privilege root gives
// to Sudo when it runs on o: c with the Argv, the program by its absolute path,
// and the Dir, relative to the workspace unless it is absolute, when they are the
// same for every Run, or else why they are not. The rest of c counts for nothing. It
// is called outside a Run, so it only reads o, and nothing is resolved or changed
// for it.
type PrivilegedArgvFunc func(ctx context.Context, o Object) (c SudoCommand, why string)

// ValidateFunc says what is wrong with o, an object an apply is about to
// store, with its effective spec, given the objects it names directly
// through fields with x-up1x-ref. It is called outside a Run, so it only
// reads what it gets. No problems accept o; problems or an error refuse
// the apply.
type ValidateFunc func(ctx context.Context, o Object, refs []ValidateRef) ([]Problem, error)

// CallsFunc names, from the spec of o, the actions that an orchestrating
// action of o may run as child Runs. The kernel refuses any other child
// Run, and derives the traits of the orchestrating action from these.
type CallsFunc func(ctx context.Context, o Object) ([]StaticCall, error)

// Result is the outcome of an action that succeeded.
type Result struct {
	Outputs map[string]any
}

// Kernel is what the kernel told a plugin in initialize.
type Kernel struct {
	Version            string
	Project            string
	GrantedPermissions []string
	Capabilities       map[string]any
}

type handlerKey struct{ kind, action string }

// maxEarlyCancels bounds the cancels kept for actions not seen yet.
const maxEarlyCancels = 1024

// Server serves the plugin protocol for one plugin.
type Server struct {
	info    Info
	actions map[handlerKey]ActionFunc
	dryRuns map[handlerKey]DryRunFunc
	argvs   map[handlerKey]PrivilegedArgvFunc
	valids  map[string]ValidateFunc
	calls   map[string]CallsFunc
	sources map[string]SourceFunc
	hooks   map[string]webhookHandler
	recs    map[string]ReconcileFunc

	mu sync.Mutex
	// reconciling holds the objects whose reconcile runs.
	reconciling map[ObjectRef]bool
	kernel      Kernel
	running     map[string]context.CancelCauseFunc
	// early holds action/cancel that came before the action/invoke it
	// cancels: requests are handled concurrently.
	early map[string]string
	conn  *rpc.Conn
	// live holds the sources that run, by object.
	live map[ObjectRef]*liveSource
	// runs counts the goroutines of the sources, which Serve waits for.
	runs sync.WaitGroup
	// sourcesClosed is set once Serve ended: no source starts any more.
	sourcesClosed bool
}

// NewServer returns a server for the plugin described by info.
func NewServer(info Info) *Server {
	return &Server{
		info:        info,
		actions:     map[handlerKey]ActionFunc{},
		dryRuns:     map[handlerKey]DryRunFunc{},
		argvs:       map[handlerKey]PrivilegedArgvFunc{},
		valids:      map[string]ValidateFunc{},
		calls:       map[string]CallsFunc{},
		sources:     map[string]SourceFunc{},
		hooks:       map[string]webhookHandler{},
		recs:        map[string]ReconcileFunc{},
		reconciling: map[ObjectRef]bool{},
		live:        map[ObjectRef]*liveSource{},
		running:     map[string]context.CancelCauseFunc{},
		early:       map[string]string{},
	}
}

// Action registers the handler of an action of kind. The kind must be one
// of Info.Kinds, and the action must have a Definition in the Package.
func (s *Server) Action(kind, action string, h ActionFunc) {
	s.checkKind(kind)
	s.actions[handlerKey{kind, action}] = h
}

// DryRun registers the dry-run handler of an action of kind.
func (s *Server) DryRun(kind, action string, h DryRunFunc) {
	s.checkKind(kind)
	s.dryRuns[handlerKey{kind, action}] = h
}

// PrivilegedArgv registers what says which program an action of kind runs as
// root, from which the user may write a rule of sudoers.
func (s *Server) PrivilegedArgv(kind, action string, h PrivilegedArgvFunc) {
	s.checkKind(kind)
	s.argvs[handlerKey{kind, action}] = h
}

// Validate registers what checks the objects of kind before an apply
// stores them, beyond the schema of the kind. Objects of a kind without
// one are accepted.
func (s *Server) Validate(kind string, h ValidateFunc) {
	s.checkKind(kind)
	s.valids[kind] = h
}

// Calls registers what names the calls of the orchestrating actions of the
// objects of kind, which the kernel asks for whenever it validates one.
func (s *Server) Calls(kind string, h CallsFunc) {
	s.checkKind(kind)
	s.calls[kind] = h
}

func (s *Server) checkKind(kind string) {
	if !slices.Contains(s.info.Kinds, kind) {
		panic(fmt.Sprintf("sdk: kind %q is not in Info.Kinds", kind))
	}
}

// Kernel returns what the kernel said in initialize.
func (s *Server) Kernel() Kernel {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.kernel
}

// Main serves on stdin and stdout until shutdown or until stdin ends, and
// returns the exit code for os.Exit. SIGTERM and SIGINT stop it too.
func (s *Server) Main() int {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	if err := s.Serve(ctx, os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// Serve serves the protocol on r and w until shutdown, until r ends, or
// until ctx is done.
func (s *Server) Serve(ctx context.Context, r io.Reader, w io.Writer) error {
	conn := rpc.New(r, w, s.handle)
	s.mu.Lock()
	s.conn = conn
	s.mu.Unlock()
	err := conn.Serve(ctx)
	s.stopSources()
	return err
}

func (s *Server) handle(ctx context.Context, method string, params jsontext.Value) (any, error) {
	switch method {
	case methodInitialize:
		return s.initialize(params)
	case methodInitialized:
		return nil, nil
	case methodHealth:
		return empty{}, nil
	case methodShutdown:
		return rpc.Last{Result: empty{}}, nil
	case methodInvoke:
		return s.invoke(ctx, params, false)
	case methodDryRun:
		return s.invoke(ctx, params, true)
	case methodPrivilegedArgv:
		return s.privilegedArgv(ctx, params)
	case methodObjectValidate:
		return s.validate(ctx, params)
	case methodSourceStart:
		return s.startSource(params)
	case methodSourceStop:
		return s.stopSource(params)
	case methodSourceRequest:
		return s.sourceRequest(ctx, params)
	case methodReconcile:
		return s.reconcile(ctx, params)
	case methodCancel:
		var p cancelParams
		if err := rpc.Unmarshal(params, &p); err != nil {
			return nil, invalidParams(err)
		}
		s.mu.Lock()
		cancel := s.running[p.RunToken]
		if cancel == nil && len(s.early) < maxEarlyCancels {
			s.early[p.RunToken] = p.Reason
		}
		s.mu.Unlock()
		if cancel != nil {
			cancel(errors.New(p.Reason))
		}
		return empty{}, nil
	}
	return nil, methodNotFound(method)
}

func methodNotFound(method string) error {
	return &rpc.Error{Code: rpc.CodeMethodNotFound, Message: "method not found: " + method}
}

func invalidParams(err error) error {
	return &rpc.Error{
		Code: rpc.CodeInvalidParams, Message: err.Error(),
		Data: &rpc.ErrorData{Reason: "InvalidParams"},
	}
}

func (s *Server) initialize(params jsontext.Value) (any, error) {
	var p initializeParams
	if err := rpc.Unmarshal(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	if !slices.Contains(p.ProtocolVersions, ProtocolVersion) {
		return nil, &rpc.Error{
			Code:    rpc.CodeInvalidParams,
			Message: "no common protocol version, plugin speaks " + ProtocolVersion,
			Data:    &rpc.ErrorData{Reason: "UnsupportedProtocol"},
		}
	}
	s.mu.Lock()
	s.kernel = Kernel{
		Version: p.Kernel, Project: p.Project,
		GrantedPermissions: p.GrantedPermissions, Capabilities: p.Capabilities,
	}
	s.mu.Unlock()
	caps := s.info.Capabilities
	if len(s.hooks) > 0 {
		caps = maps.Clone(caps)
		if caps == nil {
			caps = map[string]any{}
		}
		caps[capabilityWebhook] = empty{}
	}
	return initializeResult{
		ProtocolVersion: ProtocolVersion,
		Capabilities:    caps,
		Roles:           roles{Kinds: s.info.Kinds, Actions: len(s.actions) > 0, Sources: s.sourceKinds(), Controllers: s.controllerKinds()},
		Plugin:          pluginInfo{Name: s.info.Name, Version: s.info.Version},
	}, nil
}

func (s *Server) invoke(ctx context.Context, params jsontext.Value, dryRun bool) (any, error) {
	var p invokeParams
	if err := rpc.Unmarshal(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	deadline, err := time.Parse(time.RFC3339Nano, p.Deadline)
	if err != nil {
		return nil, invalidParams(fmt.Errorf("deadline: %w", err))
	}
	key := handlerKey{p.Object.Kind, p.Action}
	action, dry := s.actions[key], s.dryRuns[key]
	if (!dryRun && action == nil) || (dryRun && dry == nil) {
		msg := fmt.Sprintf("no handler for action %s of kind %s", p.Action, p.Object.Kind)
		if action != nil {
			msg = fmt.Sprintf("the action %s of %s has no dry run", p.Action, p.Object.Kind)
		}
		return nil, &rpc.Error{Code: CodeNotFound, Message: msg, Data: &rpc.ErrorData{Reason: "NoHandler"}}
	}
	ctx, cancelDeadline := context.WithDeadline(ctx, deadline)
	defer cancelDeadline()
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	s.mu.Lock()
	s.running[p.RunToken] = cancel
	conn := s.conn
	reason, early := s.early[p.RunToken]
	delete(s.early, p.RunToken)
	s.mu.Unlock()
	if early {
		cancel(errors.New(reason))
	}
	defer func() {
		s.mu.Lock()
		delete(s.running, p.RunToken)
		s.mu.Unlock()
	}()
	r := &Request{
		Run: p.Run, Action: p.Action, Attempt: p.Attempt, IdempotencyKey: p.IdempotencyKey,
		FencingToken: p.FencingToken, FencingScope: p.FencingScope, FromScope: p.FromScope, Deadline: deadline,
		Object: p.Object, Traits: p.Traits, Inputs: p.Inputs, Answers: p.Answers, Checkpoint: p.Checkpoint, ApprovedPlan: p.ApprovedPlan, Workspace: p.Workspace, CallerDir: p.CallerDir, Dirs: p.Dirs, Privilege: p.Privilege, FromAgent: p.FromAgent,
		token: p.RunToken, conn: conn, cut: map[string]string{},
	}
	defer r.endLog()
	if dryRun {
		plan, err := dry(ctx, r)
		if err != nil {
			return nil, wireError(ctx, err)
		}
		return plan, nil
	}
	res, err := action(ctx, r)
	if err != nil {
		return nil, wireError(ctx, err)
	}
	if res == nil {
		res = &Result{}
	}
	return invokeResult{Outputs: res.Outputs}, nil
}

// privilegedArgv answers action/privilegedArgv. For an action without a
// handler it answers as a plugin without the method does.
func (s *Server) privilegedArgv(ctx context.Context, params jsontext.Value) (any, error) {
	var p privilegedArgvParams
	if err := rpc.Unmarshal(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	h := s.argvs[handlerKey{p.Object.Kind, p.Action}]
	if h == nil {
		return nil, methodNotFound(methodPrivilegedArgv)
	}
	c, why := h(ctx, p.Object)
	if why != "" || len(c.Argv) == 0 {
		if why == "" {
			why = "the action names no program"
		}
		return privilegedArgvResult{Message: why}, nil
	}
	return privilegedArgvResult{Argv: c.Argv, Dir: c.Dir}, nil
}

// validate answers object/validate.
func (s *Server) validate(ctx context.Context, params jsontext.Value) (any, error) {
	var p validateParams
	if err := rpc.Unmarshal(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	var res validateResult
	if h := s.valids[p.Object.Kind]; h != nil {
		problems, err := h(ctx, p.Object, p.Refs)
		if err != nil {
			return nil, wireError(ctx, err)
		}
		res.Problems = problems
	}
	if h := s.calls[p.Object.Kind]; h != nil && len(res.Problems) == 0 {
		calls, err := h(ctx, p.Object)
		if err != nil {
			return nil, wireError(ctx, err)
		}
		res.Calls = calls
	}
	return res, nil
}

// Log adds text to the log of the Run. stream is "stdout" or "stderr". It takes
// what a program writes as it comes: a character that is cut in two between two
// calls is put together again, and what is not UTF-8 becomes U+FFFD. Text that
// cannot be sent is also told on the standard error of the plugin.
func (r *Request) Log(stream, text string) error {
	r.logMu.Lock()
	defer r.logMu.Unlock()
	text = r.cut[stream] + text
	end := wholeCharacters(text)
	r.cut[stream] = text[end:]
	return r.sendLog(stream, text[:end])
}

// endLog sends what Log still holds, once the handler has returned.
func (r *Request) endLog() {
	r.logMu.Lock()
	defer r.logMu.Unlock()
	for stream, text := range r.cut {
		_ = r.sendLog(stream, text)
	}
	clear(r.cut)
}

func (r *Request) sendLog(stream, text string) error {
	if text == "" {
		return nil
	}
	err := r.conn.Notify(methodRunLog, logParams{RunToken: r.token, Stream: stream, Data: strings.ToValidUTF8(text, "\uFFFD")})
	if err != nil {
		fmt.Fprintf(os.Stderr, "%d bytes of the %s of Run %s are not in its log: %v\n", len(text), stream, r.Run, err)
	}
	return err
}

// wholeCharacters returns where text ends without a character that may go on
// after it.
func wholeCharacters(text string) int {
	for i := len(text) - 1; i >= max(0, len(text)-utf8.UTFMax); i-- {
		if utf8.RuneStart(text[i]) {
			if !utf8.FullRuneInString(text[i:]) {
				return i
			}
			break
		}
	}
	return len(text)
}

// Progress says how far the Run has come. A negative percent is left out.
func (r *Request) Progress(message string, percent int) error {
	p := progressParams{RunToken: r.token, Message: message}
	if percent >= 0 {
		p.Percent = &percent
	}
	return r.conn.Notify(methodRunProgress, p)
}

// SetStatus writes the status of an object whose kind the plugin owns. The
// status is the whole of what the plugin wants there; members left out are
// removed. It returns the resourceVersion after the write.
func (r *Request) SetStatus(ctx context.Context, ref ObjectRef, status map[string]any) (string, error) {
	var res statusResult
	err := r.conn.Call(ctx, methodObjectStatus, statusParams{RunToken: r.token, Object: ref, Status: status}, &res)
	if err != nil {
		return "", err
	}
	return res.ResourceVersion, nil
}

// GetObject reads, within the Run, its target or an object the target
// refers to directly through a field with x-up1x-ref, with its effective
// spec as the kernel holds it now. The kernel refuses any other object with
// an *Error.
func (r *Request) GetObject(ctx context.Context, ref ObjectRef) (Object, error) {
	var res objectGetResult
	err := r.conn.Call(ctx, methodObjectGet, objectGetParams{RunToken: r.token, Object: ref}, &res)
	if err != nil {
		return Object{}, kernelError(err)
	}
	return res.Object, nil
}

// CreateRun asks the kernel for a child Run of this Run. It needs the
// permission runs:create for the kind of the target. The kernel refuses
// with an *Error.
func (r *Request) CreateRun(ctx context.Context, n NewRun) (CreatedRun, error) {
	return createRun(ctx, r.conn, r.token, n)
}

// CreateRun asks the kernel for a Run outside any Run, such as one that
// corrects a drift or answers an event, on behalf of n.OnBehalfOf. It
// needs the permission runs:create for the kind of the target. The kernel
// refuses with an *Error.
func (s *Server) CreateRun(ctx context.Context, n NewRun) (CreatedRun, error) {
	conn, err := s.connection("CreateRun")
	if err != nil {
		return CreatedRun{}, err
	}
	return createRun(ctx, conn, "", n)
}

// EmitEvent adds the CloudEvent ev to the event log of the kernel, within
// this Run: the kernel names the Run in the attribute up1xrun and masks
// its secrets. It needs the permission events:emit.
func (r *Request) EmitEvent(ctx context.Context, ev map[string]any) error {
	return kernelError(r.conn.Call(ctx, methodEventEmit, eventEmitParams{RunToken: r.token, Event: ev}, nil))
}

// EmitEvent adds the CloudEvent ev to the event log of the kernel, outside
// any Run. Its source is the name of an object of a kind the plugin owns.
// An event with the source and id of one already in the log is kept once.
// It needs the permission events:emit.
func (s *Server) EmitEvent(ctx context.Context, ev map[string]any) error {
	conn, err := s.connection("EmitEvent")
	if err != nil {
		return err
	}
	return kernelError(conn.Call(ctx, methodEventEmit, eventEmitParams{Event: ev}, nil))
}

// WatchEvents reads the event log as w says. The kernel waits a while for
// an event when there is none yet, and then returns none; call it again
// with the Cursor it returned. It needs the permission events:watch.
func (s *Server) WatchEvents(ctx context.Context, w EventWatch) (Events, error) {
	conn, err := s.connection("WatchEvents")
	if err != nil {
		return Events{}, err
	}
	var res Events
	if err := conn.Call(ctx, methodEventWatch, w, &res); err != nil {
		return Events{}, kernelError(err)
	}
	return res, nil
}

// connection returns the connection to the kernel, once Serve has made it.
func (s *Server) connection(what string) (*rpc.Conn, error) {
	s.mu.Lock()
	conn := s.conn
	s.mu.Unlock()
	if conn == nil {
		return nil, errors.New("sdk: " + what + " before Serve")
	}
	return conn, nil
}

func createRun(ctx context.Context, conn *rpc.Conn, token string, n NewRun) (CreatedRun, error) {
	var target any = n.Target
	if n.TargetRef != "" {
		target = n.TargetRef
	}
	p := runCreateParams{
		RunToken: token, Target: target, Action: n.Action, Inputs: n.Inputs, DryRun: n.DryRun,
		IdempotencyKey: n.IdempotencyKey, OnBehalfOf: n.OnBehalfOf, Event: n.Event,
		TimeoutMs: n.Timeout.Milliseconds(),
	}
	var res runCreateResult
	if err := conn.Call(ctx, methodRunCreate, p, &res); err != nil {
		return CreatedRun{}, kernelError(err)
	}
	return CreatedRun(res), nil
}

// Traceparent returns the W3C traceparent that the kernel sent with the
// request whose handler got ctx, or "" when it sent none.
func Traceparent(ctx context.Context) string { return rpc.Traceparent(ctx) }
