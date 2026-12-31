package sdk

import (
	"context"
	"errors"

	"github.com/up1x/up1x/sdk/internal/rpc"
)

// SecretRef refers to the key of a Secret, as a field of a spec writes it:
// {"secret": "<name>", "key": "<key>"}.
type SecretRef struct {
	Secret string `json:"secret"`
	Key    string `json:"key"`
}

// SecretRefOf returns the reference that v, the value of a field of a
// spec, holds, and whether it holds one.
func SecretRefOf(v any) (SecretRef, bool) {
	m, ok := v.(map[string]any)
	if !ok || len(m) != 2 {
		return SecretRef{}, false
	}
	secret, ok1 := m["secret"].(string)
	key, ok2 := m["key"].(string)
	if !ok1 || !ok2 || secret == "" || key == "" {
		return SecretRef{}, false
	}
	return SecretRef{Secret: secret, Key: key}, true
}

// ResolveSecret returns the value of the key of a Secret. The kernel gives
// it only for a reference that the effective spec of the target holds, or
// that of an object the target refers to directly, or for one in an input marked
// x-up1x-sensitive that the Run may have; it refuses any other
// with an *Error. From then on the kernel masks the value in all the Run
// writes: its log, progress, outputs, statuses and errors. Keep the value
// out of anything else.
func (r *Request) ResolveSecret(ctx context.Context, ref SecretRef) (string, error) {
	var res secretResolveResult
	err := r.conn.Call(ctx, methodSecretResolve, secretResolveParams{RunToken: r.token, Secret: ref.Secret, Key: ref.Key}, &res)
	if err != nil {
		return "", kernelError(err)
	}
	return res.Value, nil
}

// Mask asks the kernel to mask values derived from secrets, such as a token
// made from a resolved password or the value in another encoding, in all
// the Run writes from now on. Register a value before writing it anywhere, and
// again in every invoke that uses it, also one that reads it from the planRef,
// the checkpoint or from outside: a kernel that was restarted since does not
// know it any more.
func (r *Request) Mask(ctx context.Context, values ...string) error {
	if values == nil {
		values = []string{}
	}
	return kernelError(r.conn.Call(ctx, methodSecretMask, secretMaskParams{RunToken: r.token, Values: values}, nil))
}

// Privilege says how an action that runs with privilege root raises its
// privileges.
type Privilege struct {
	// Password is true when the kernel gives a password through
	// ResolvePrivilege, and false when the place where the action raises
	// its privileges takes none: sudo that asks for one then fails the Run
	// with ReasonSudoPasswordRequired.
	Password bool `json:"password"`
}

// ReasonSudoPasswordRequired fails a Run whose sudo asked for a password
// that the Run was not given.
const ReasonSudoPasswordRequired = "SudoPasswordRequired"

// ResolvePrivilege returns the password of the privilege of the Run, which
// the kernel picks from wherever it holds it. Call it only once sudo asks
// for the password, and write it to the standard input of sudo, never to
// argv or the environment. From then on the kernel masks the value in all
// the Run writes.
func (r *Request) ResolvePrivilege(ctx context.Context) (string, error) {
	var res secretResolveResult
	err := r.conn.Call(ctx, methodSecretResolve, secretResolveParams{RunToken: r.token, Privilege: true}, &res)
	if err != nil {
		return "", kernelError(err)
	}
	return res.Value, nil
}

// PrivilegeAccepted tells the kernel that sudo accepted the password that
// ResolvePrivilege gave, so that the kernel may keep it for the next Runs.
// Call it only once sudo has accepted it: a password sudo refused is never
// kept.
func (r *Request) PrivilegeAccepted(ctx context.Context) error {
	return kernelError(r.conn.Call(ctx, methodPrivilegeAccepted, privilegeAcceptedParams{RunToken: r.token}, nil))
}

// kernelError returns an error the kernel answered a call with as an
// *Error, so that a handler can read its code and reason. Returned from the
// handler, it fails the Run as the kernel answered.
func kernelError(err error) error {
	e, ok := errors.AsType[*rpc.Error](err)
	if !ok {
		return err
	}
	out := &Error{Code: e.Code, Message: e.Message}
	if e.Data != nil {
		out.Reason, out.Retryable, out.Details = e.Data.Reason, e.Data.Retryable, e.Data.Details
	}
	return out
}
