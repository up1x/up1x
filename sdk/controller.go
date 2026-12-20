package sdk

import (
	"context"
	"encoding/json/jsontext"
	"maps"
	"slices"

	"github.com/up1x/up1x/sdk/internal/rpc"
)

// ReconcileFunc compares o, an object of a kind the plugin serves as a
// controller, with its effective spec and its status, with the tool. It is
// called outside a Run: once when the kernel starts, whenever the spec or
// the status of o changes, and again now and then. It only reads the tool
// and writes what it found with Server.SetStatus, such as a condition Ready
// that is False on a drift. Every change to the tool goes through a Run it
// asks for with Server.CreateRun, on behalf of o: while that Run has not
// ended, asking again returns it. An error is logged by the kernel, which
// calls again later. It is never called for an object while a call for the
// same object still runs.
type ReconcileFunc func(ctx context.Context, o Object) error

// Reconcile registers the controller of the objects of kind. The kind must
// be one of Info.Kinds, and the manifest of the Package must name it in
// roles.controllers.
func (s *Server) Reconcile(kind string, h ReconcileFunc) {
	s.checkKind(kind)
	s.recs[kind] = h
}

func (s *Server) controllerKinds() []string { return slices.Sorted(maps.Keys(s.recs)) }

// reconcile answers object/reconcile.
func (s *Server) reconcile(ctx context.Context, params jsontext.Value) (any, error) {
	var p reconcileParams
	if err := rpc.Unmarshal(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	h := s.recs[p.Object.Kind]
	if h == nil {
		return nil, &rpc.Error{Code: CodeNotFound, Message: "no controller for kind " + p.Object.Kind, Data: &rpc.ErrorData{Reason: "NoHandler"}}
	}
	ref := p.Object.Ref()
	s.mu.Lock()
	busy := s.reconciling[ref]
	s.reconciling[ref] = true
	s.mu.Unlock()
	if busy {
		// The kernel gave up on the first, which nothing cancels.
		return nil, &rpc.Error{
			Code: CodeConflict, Message: "a reconcile of " + ref.Kind + " " + ref.Name + " still runs",
			Data: &rpc.ErrorData{Reason: "AlreadyReconciling", Retryable: true},
		}
	}
	defer func() {
		s.mu.Lock()
		delete(s.reconciling, ref)
		s.mu.Unlock()
	}()
	if err := h(ctx, p.Object); err != nil {
		return nil, wireError(ctx, err)
	}
	return empty{}, nil
}

// GetObject reads, outside any Run, an object of a kind the plugin owns,
// with its effective spec and its status. Values of Secrets are never in
// it. The kernel refuses any other kind with an *Error.
func (s *Server) GetObject(ctx context.Context, ref ObjectRef) (Object, error) {
	conn, err := s.connection("GetObject")
	if err != nil {
		return Object{}, err
	}
	var res objectGetResult
	if err := conn.Call(ctx, methodObjectGet, objectGetParams{Object: ref}, &res); err != nil {
		return Object{}, kernelError(err)
	}
	return res.Object, nil
}

// ListObjects returns every object of a kind the plugin owns, with their
// effective specs, and the resourceVersion to watch their changes from
// with WatchObjects.
func (s *Server) ListObjects(ctx context.Context, apiVersion, kind string) ([]Object, string, error) {
	conn, err := s.connection("ListObjects")
	if err != nil {
		return nil, "", err
	}
	var out []Object
	rv := ""
	p := objectListParams{APIVersion: apiVersion, Kind: kind}
	for {
		var res objectListResult
		if err := conn.Call(ctx, methodObjectList, p, &res); err != nil {
			return nil, "", kernelError(err)
		}
		if rv == "" {
			// Changes made while the later pages are read follow from it.
			rv = res.ResourceVersion
		}
		out = append(out, res.Items...)
		if res.Continue == "" {
			return out, rv, nil
		}
		p.Continue = res.Continue
	}
}

// ObjectEvent is a change of an object: ADDED or MODIFIED with the object
// as it stands now, or DELETED with its kind and metadata only.
type ObjectEvent struct {
	Type   string `json:"type"`
	Object Object `json:"object"`
}

// ObjectEvents is what WatchObjects found: the changes, none when the wait
// ended without one, and the resourceVersion to watch from next.
type ObjectEvents struct {
	Events          []ObjectEvent `json:"events"`
	ResourceVersion string        `json:"resourceVersion"`
}

// WatchObjects waits for the changes of the objects of a kind the plugin
// owns after resourceVersion, or from now on when it is "". The kernel
// waits a while for a change, and then returns none; call it again with
// the ResourceVersion it returned. A resourceVersion whose changes are no
// longer kept is refused with an *Error of code CodeExpired: list the
// objects again.
func (s *Server) WatchObjects(ctx context.Context, apiVersion, kind, resourceVersion string) (ObjectEvents, error) {
	conn, err := s.connection("WatchObjects")
	if err != nil {
		return ObjectEvents{}, err
	}
	var res ObjectEvents
	p := objectWatchParams{APIVersion: apiVersion, Kind: kind, ResourceVersion: resourceVersion}
	if err := conn.Call(ctx, methodObjectWatch, p, &res); err != nil {
		return ObjectEvents{}, kernelError(err)
	}
	return res, nil
}
