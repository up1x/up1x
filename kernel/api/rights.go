package api

import (
	"context"
	"errors"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/expr"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/rbac"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
)

// right says who may call a method on a server.
type right int

const (
	// ownerOnly is a method that no verb of a Role stands for: only an owner
	// calls it. A method that rights does not list is one too.
	ownerOnly right = iota
	// judged is a method that judges, itself, the verb of a Role on each
	// object it reads or acts on.
	judged
	// bound is a method that tells of kinds, not of objects: anyone calls it
	// whom a RoleBinding names.
	bound
)

// rights holds each method with who may call it on a server.
var rights = map[string]right{
	MethodGet:    judged, // get
	MethodList:   judged, // list
	MethodWatch:  judged, // watch
	MethodApply:  judged, // apply, and use and get for what the objects refer to
	MethodRevert: judged, // the same, as it is an apply
	MethodDelete: judged, // delete
	MethodAdopt:  judged, // adopt
	MethodRun:    judged, // run
	MethodAnswer: judged, // approve
	MethodCancel: judged, // cancel

	MethodDiscover: bound,
	MethodSchema:   bound,
	MethodExplain:  bound,

	MethodApplyWorkspace: ownerOnly,
	MethodUpdateLock:     ownerOnly,
	MethodTrust:          ownerOnly,
	MethodFilesSchema:    ownerOnly,
	MethodExpand:         ownerOnly,
	MethodCheck:          ownerOnly,
	MethodSetSecretValue: ownerOnly,
	MethodSudoRules:      ownerOnly,
	MethodBackup:         ownerOnly,
	MethodAudit:          ownerOnly,
}

// mayCall refuses method on a server unless c is an owner, or rights says
// that the method judges c itself or is for everyone with a Role. It refuses
// anyone whom no RoleBinding names before the method says anything.
func (s *Server) mayCall(ctx context.Context, c Caller, method string) error {
	if !s.Serve {
		return nil
	}
	return s.Store.Tx(ctx, func(tx *store.Tx) error {
		j, err := s.judge(ctx, tx, c)
		if err != nil {
			return err
		}
		if rights[method] != ownerOnly {
			return j.Bound("call " + method)
		}
		return j.Owner("call " + method)
	})
}

// IsOwner reports whether c is an owner, as everyone is on a local kernel.
func (s *Server) IsOwner(ctx context.Context, c Caller) (ok bool, err error) {
	if !s.Serve {
		return true, nil
	}
	err = s.Store.Tx(ctx, func(tx *store.Tx) error {
		j, err := s.judge(ctx, tx, c)
		ok = err == nil && j.IsOwner()
		return err
	})
	return ok, err
}

// judge returns the Judge of c by the Roles that tx sees, or nil on a local
// kernel, which judges no rights.
func (s *Server) judge(ctx context.Context, tx *store.Tx, c Caller) (*rbac.Judge, error) {
	if !s.Serve {
		return nil, nil //nolint:nilnil // nil is a local kernel.
	}
	var cat *catalog.Catalog
	if in, _ := s.Installed(); in != nil {
		cat = in.Catalog
	}
	set, err := rbac.Load(ctx, tx, cat, s.Owner, expr.Options{Now: s.Now})
	if err != nil {
		return nil, err
	}
	return set.For(c.Principal, c.Surface), nil
}

// may refuses verb, with action for run, on the object of key, which reading
// it gave as rec or err, unless j, nil on a local kernel, grants it.
func may(j *rbac.Judge, verb kinds.Verb, key object.Key, action string, rec store.Record, err error) error {
	if j == nil {
		return nil
	}
	return j.MayOn(verb, key, action, rec, err)
}

// mayRead is may for get and watch, where a Run or an Input is judged by the
// target of the Run.
func mayRead(ctx context.Context, tx *store.Tx, j *rbac.Judge, verb kinds.Verb, key object.Key, rec store.Record, err error) error {
	if j == nil {
		return nil
	}
	return j.MayRead(ctx, tx, verb, key, rec, err)
}

// seen returns obj, a Run or an Input that a call of c acted on, or only its
// name when c may not get it: the right to run, approve or cancel is not one to
// read what others asked for.
func (s *Server) seen(ctx context.Context, tx *store.Tx, c Caller, rec store.Record) (object.Object, error) {
	j, err := s.judge(ctx, tx, c)
	if err != nil {
		return object.Object{}, err
	}
	obj := rec.Object
	err = mayRead(ctx, tx, j, kinds.VerbGet, obj.Key(), rec, nil)
	if _, ok := errors.AsType[*rbac.Error](err); ok {
		return object.Object{APIVersion: obj.APIVersion, Kind: obj.Kind, Metadata: object.Meta{Name: obj.Metadata.Name, Namespace: obj.Metadata.Namespace}}, nil
	}
	return obj, err
}

// renderError is why an object does not render, without what the error quotes.
type renderError struct{ err error }

func (e renderError) Error() string { return "ask someone who may read it what is wrong" }

func (e renderError) Unwrap() error { return e.err }

// hideRender returns err, from rendering target, without its details unless j,
// nil on a local kernel, may get target.
func hideRender(j *rbac.Judge, target store.Record, err error) error {
	if err == nil || may(j, kinds.VerbGet, target.Object.Key(), "", target, nil) == nil {
		return err
	}
	return renderError{err}
}

// mayOnRun refuses verb to c on the target of the Run named name, for a call
// that asked for as. It judges nothing on a local kernel.
func (s *Server) mayOnRun(ctx context.Context, tx *store.Tx, c Caller, verb kinds.Verb, name string, as object.Key) error {
	j, err := s.judge(ctx, tx, c)
	if err != nil || j == nil {
		return err
	}
	return j.MayOnRun(ctx, tx, verb, name, as)
}

func runKey(kind, name string) object.Key {
	return object.Key{APIVersion: kinds.APIVersion, Kind: kind, Namespace: object.DefaultNamespace, Name: name}
}

// answerer refuses c, on a server, unless it may approve on the target of the
// Run of the Input named name, and returns the groups that c is in, which the
// from of an approval names.
func (s *Server) answerer(ctx context.Context, tx *store.Tx, c Caller, name string) ([]string, error) {
	j, err := s.judge(ctx, tx, c)
	if err != nil || j == nil {
		return nil, err
	}
	in, err := run.GetInput(ctx, tx, name)
	if re, ok := errors.AsType[*run.Error](err); ok && re.Code == run.CodeNotFound {
		err = nil // Only an owner learns that there is no such Input.
	}
	if err != nil {
		return nil, err
	}
	if err := j.MayOnRun(ctx, tx, kinds.VerbApprove, in.Spec.RunRef, runKey(kinds.Input, name)); err != nil {
		return nil, err
	}
	return j.Groups(), nil
}

// notAsked returns err, which refuses the answer of c to the Input named name,
// without whom the Input asks when c may not get it.
func (s *Server) notAsked(ctx context.Context, tx *store.Tx, c Caller, name string, err error) error {
	re, ok := errors.AsType[*run.Error](err)
	if !ok || re.Reason != run.ReasonNotAsked {
		return err
	}
	j, jerr := s.judge(ctx, tx, c)
	if jerr != nil {
		return jerr
	}
	key := runKey(kinds.Input, name)
	rec, rerr := tx.Get(ctx, key)
	if mayRead(ctx, tx, j, kinds.VerbGet, key, rec, rerr) == nil {
		return err
	}
	return &run.Error{Code: re.Code, Reason: re.Reason, Message: "input " + name + " asks for the approval of others than " + c.Principal.String()}
}

// owner returns on whose behalf the built-in objects of Packages are applied:
// the owner of a local kernel, or on a server the owner that calls, also through
// an agent: no agent wrote them.
func (s *Server) owner(c Caller) principal.Principal {
	if s.Serve {
		return principal.User(c.Principal.Name)
	}
	return principal.User(s.Owner)
}
