// Package api answers the methods of the resource API that every client of
// the kernel uses: the command line, the TUI, the MCP adaptor and the web.
//
// The principal and the surface of a call come from its connection, never
// from its params. A client reaches the store only through these methods.
package api

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/rbac"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/value"
)

// Methods of the API.
const (
	MethodGet            = "api/get"
	MethodList           = "api/list"
	MethodWatch          = "api/watch"
	MethodApply          = "api/apply"
	MethodApplyWorkspace = "api/applyWorkspace"
	MethodRevert         = "api/revert"
	MethodUpdateLock     = "api/updateLock"
	MethodTrust          = "api/trust"
	MethodDelete         = "api/delete"
	MethodAdopt          = "api/adopt"
	MethodRun            = "api/run"
	MethodAnswer         = "api/answer"
	MethodCancel         = "api/cancel"
	MethodDiscover       = "api/discover"
	MethodSchema         = "api/schema"
	MethodExplain        = "api/explain"
	MethodFilesSchema    = "api/filesSchema"
	MethodExpand         = "api/expand"
	MethodCheck          = "api/check"
	MethodSetSecretValue = "api/setSecretValue"
	MethodSudoRules      = "api/sudoRules"
	MethodBackup         = "api/backup"
	MethodAudit          = "api/audit"

	// MethodWatchEvent is the notification that api/watch sends for each
	// change.
	MethodWatchEvent = "api/watchEvent"
)

// ReasonNotLoaded refuses a call that needs what the workspace installs
// while the kernel has nothing installed.
const ReasonNotLoaded = run.ConditionWorkspaceNotLoaded

// ReasonStopping refuses a call that asks for Runs, as makesRuns says, while the
// kernel waits for those that are Running to end before it stops, and an answer once
// they have.
const ReasonStopping = "KernelStopping"

// makesRuns are the methods that ask for Runs.
var makesRuns = []string{MethodApply, MethodApplyWorkspace, MethodRevert, MethodUpdateLock, MethodDelete, MethodAdopt, MethodRun}

// needsInstalled are the methods that need what the workspace installs, but for those
// that install it.
var needsInstalled = []string{
	MethodApply, MethodRevert, MethodDelete, MethodAdopt, MethodRun,
	MethodDiscover, MethodSchema, MethodExplain, MethodFilesSchema, MethodSudoRules,
}

func stopping() error {
	return &jsonrpc.Error{
		Code: jsonrpc.CodeWaiting, Message: "the kernel stops once the Runs that are Running have ended, and takes no new work until then; ask again after that",
		Data: &jsonrpc.ErrorData{Reason: ReasonStopping, Retryable: true},
	}
}

// Caller is who calls, as the connection tells.
type Caller struct {
	Principal principal.Principal
	Surface   principal.Surface
	// Notify sends a notification to the caller, for api/watch.
	Notify func(ctx context.Context, method string, params any) error
}

// Server answers the API for one workspace.
type Server struct {
	Store     *store.Store
	Workspace *apply.Workspace
	Executor  *run.Executor
	// Secrets writes the values of Secrets.
	Secrets *secret.Values
	// Passwords holds the answers to the Inputs that ask for the password
	// of a privilege, in memory only.
	Passwords *run.Passwords
	// Followed holds what Runs with ephemeral logs write.
	Followed *run.Followed
	// Owner is the name of the owner.
	Owner string
	// Installed returns what the kernel has installed, or nil and the
	// reason when it has nothing installed.
	Installed func() (*apply.Installed, error)
	// Install makes in what the kernel has installed, after an apply of
	// the workspace stored it.
	Install func(ctx context.Context, in *apply.Installed) error
	// Reload, when not nil, installs what the latest apply installed when that loads by
	// now, while the kernel has nothing installed.
	Reload func(ctx context.Context) error
	// Now returns the current time. Nil means time.Now.
	Now func() time.Time
	// Validate asks plugins whether the objects an apply changes are
	// valid; nil asks none.
	Validate apply.ValidateFunc
	// Reconciled waits until the status of the objects of a kind is what this kernel
	// saw, not the one before; nil waits for nothing.
	Reconciled func(ctx context.Context, apiVersion, kind string)
	// Serve is true for the kernel of a server, which many users share: each
	// call is judged by the rights that the Roles of the workspace give its
	// caller. A local kernel, which serves one user, judges none.
	Serve bool
	// OpenMethods are the methods of the kernel process that a server answers to
	// anyone who said hello, and on its socket before that too.
	OpenMethods []string

	// mu serializes applies of the workspace with the install that
	// follows each, so the next one sees what the previous one installed.
	// Other writes hold it for reading, so none runs on what an apply of
	// the workspace is replacing.
	mu sync.RWMutex
}

// Handle answers method with params for caller.
func (s *Server) Handle(ctx context.Context, caller Caller, method string, params jsontext.Value) (any, error) {
	res, err := s.handle(ctx, caller, method, params)
	return res, wireError(err)
}

func (s *Server) handle(ctx context.Context, caller Caller, method string, params jsontext.Value) (any, error) {
	if err := s.mayCall(ctx, caller, method); err != nil {
		return nil, err
	}
	if slices.Contains(makesRuns, method) && s.Executor.Draining() {
		return nil, stopping()
	}
	if slices.Contains(needsInstalled, method) {
		if err := s.Load(ctx); err != nil {
			return nil, err
		}
	}
	switch method {
	case MethodGet:
		return callAs(ctx, caller, params, s.get)
	case MethodList:
		return callAs(ctx, caller, params, s.list)
	case MethodWatch:
		var p WatchParams
		if err := decode(params, &p); err != nil {
			return nil, err
		}
		return nil, s.watch(ctx, caller, p)
	case MethodApply:
		return callAs(ctx, caller, params, s.apply)
	case MethodApplyWorkspace:
		return callAs(ctx, caller, params, s.applyWorkspace)
	case MethodRevert:
		return callAs(ctx, caller, params, s.revert)
	case MethodUpdateLock:
		return callAs(ctx, caller, params, s.updateLock)
	case MethodTrust:
		return callAs(ctx, caller, params, s.trust)
	case MethodDelete:
		return callAs(ctx, caller, params, s.delete)
	case MethodAdopt:
		return callAs(ctx, caller, params, s.adopt)
	case MethodRun:
		return callAs(ctx, caller, params, s.run)
	case MethodAnswer:
		return callAs(ctx, caller, params, s.answer)
	case MethodCancel:
		return callAs(ctx, caller, params, s.cancel)
	case MethodDiscover:
		return s.discover(ctx)
	case MethodSchema:
		return call(ctx, params, s.schema)
	case MethodExplain:
		return call(ctx, params, s.explain)
	case MethodFilesSchema:
		return s.filesSchema()
	case MethodExpand:
		return call(ctx, params, s.expand)
	case MethodCheck:
		return callAs(ctx, caller, params, s.check)
	case MethodSetSecretValue:
		return callAs(ctx, caller, params, s.setSecretValue)
	case MethodSudoRules:
		return s.sudoRules(ctx)
	case MethodBackup:
		return callAs(ctx, caller, params, s.backup)
	case MethodAudit:
		return call(ctx, params, s.audit)
	}
	return nil, jsonrpc.NewError(jsonrpc.CodeMethodNotFound, "", "method "+method+" not found")
}

func call[P, R any](ctx context.Context, params jsontext.Value, fn func(context.Context, P) (R, error)) (any, error) {
	var p P
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	return fn(ctx, p)
}

func callAs[P, R any](ctx context.Context, caller Caller, params jsontext.Value, fn func(context.Context, Caller, P) (R, error)) (any, error) {
	var p P
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	return fn(ctx, caller, p)
}

func decode(params jsontext.Value, dst any) error {
	if len(params) == 0 {
		return nil
	}
	if err := value.Unmarshal(params, dst); err != nil {
		return jsonrpc.NewError(jsonrpc.CodeInvalidParams, "InvalidParams", err.Error())
	}
	return nil
}

func (s *Server) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// installed returns what the kernel has installed, or the error a call
// that needs it gives.
func (s *Server) installed() (*apply.Installed, error) {
	in, err := s.Installed()
	if in == nil {
		msg := "the kernel has nothing installed; run up1x apply"
		if err != nil {
			msg = err.Error()
		}
		return nil, &jsonrpc.Error{
			Code: jsonrpc.CodeWaiting, Message: msg,
			Data: &jsonrpc.ErrorData{Reason: ReasonNotLoaded, Retryable: true},
		}
	}
	return in, nil
}

// Load tries again to install what the latest apply installed, while the kernel has
// nothing installed: the files that kept it from that may be fixed. It tries each
// time that it is asked for, as only loading them tells whether they are.
func (s *Server) Load(ctx context.Context) error {
	if in, _ := s.Installed(); in != nil || s.Reload == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if in, _ := s.Installed(); in != nil {
		return nil
	}
	return s.Reload(ctx)
}

// wireError returns err as the *jsonrpc.Error that the client gets.
func wireError(err error) error {
	if err == nil {
		return nil
	}
	if je, ok := errors.AsType[*jsonrpc.Error](err); ok {
		return je
	}
	if fe, ok := errors.AsType[*rbac.Error](err); ok {
		return jsonrpc.NewError(jsonrpc.CodeDenied, rbac.ReasonForbidden, fe.Message)
	}
	if ae, ok := errors.AsType[*apply.Error](err); ok {
		return &jsonrpc.Error{Code: ae.Code, Message: ae.Message, Data: &jsonrpc.ErrorData{Reason: ae.Reason, Details: ae.Details}}
	}
	if re, ok := errors.AsType[*run.Error](err); ok {
		return &jsonrpc.Error{Code: jsonrpc.Code(re.Code), Message: re.Message, Data: &jsonrpc.ErrorData{Reason: re.Reason, Retryable: re.Retryable}}
	}
	switch {
	case errors.Is(err, store.ErrNotFound):
		return jsonrpc.NewError(jsonrpc.CodeNotFound, "NotFound", err.Error())
	case errors.Is(err, store.ErrConflict), errors.Is(err, store.ErrExists):
		return jsonrpc.NewError(jsonrpc.CodeConflict, "Conflict", err.Error())
	case errors.Is(err, store.ErrCompacted):
		return jsonrpc.NewError(jsonrpc.CodeExpired, "Compacted", err.Error())
	case errors.Is(err, store.ErrInvalid):
		return jsonrpc.NewError(jsonrpc.CodeInvalidParams, "InvalidParams", err.Error())
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return jsonrpc.NewError(jsonrpc.CodeTimeout, "", err.Error())
	}
	return err
}

func invalid(format string, args ...any) error {
	return jsonrpc.NewError(jsonrpc.CodeInvalidParams, "InvalidParams", fmt.Sprintf(format, args...))
}
