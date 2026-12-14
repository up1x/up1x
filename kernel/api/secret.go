package api

import (
	"context"
	"errors"

	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/secret"
)

// ReasonSecretKey fails a call that needs the key of the store, which
// cannot be read.
const ReasonSecretKey = "SecretKeyUnavailable"

// ReasonSecretKeptByKernel refuses to write the value of a Secret that the
// kernel keeps for a sensitive value of another object.
const ReasonSecretKeptByKernel = "SecretKeptByKernel"

// SetSecretValueParams are the params of api/setSecretValue.
type SetSecretValueParams struct {
	// Name and Namespace name the Secret.
	Name      string `json:"name"`
	Namespace string `json:"namespace,omitzero"`
	// Key is the key of the Secret; empty is value, the one key of a
	// Secret that declares none.
	Key string `json:"key,omitzero"`
	// Value is the value. It is never given back.
	Value string `json:"value"`
}

// SetSecretValueResult is the result of api/setSecretValue: what was
// written to, never the value.
type SetSecretValueResult struct {
	Secret object.Key `json:"secret"`
	Key    string     `json:"key"`
}

func (s *Server) setSecretValue(ctx context.Context, c Caller, p SetSecretValueParams) (SetSecretValueResult, error) {
	if p.Name == "" {
		return SetSecretValueResult{}, invalid("name is needed")
	}
	if s.Secrets == nil {
		return SetSecretValueResult{}, jsonrpc.NewError(jsonrpc.CodeInternalError, "", "this kernel keeps no values of Secrets")
	}
	key := object.Key{APIVersion: kinds.APIVersion, Kind: kinds.Secret, Namespace: p.Namespace, Name: p.Name}
	if key.Namespace == "" {
		key.Namespace = object.DefaultNamespace
	}
	if p.Key == "" {
		p.Key = kinds.DefaultSecretKey
	}
	err := s.Secrets.Set(ctx, secret.SetRequest{
		Secret: key, Key: p.Key, Value: secret.NewValue([]byte(p.Value)),
		Principal: c.Principal, Surface: c.Surface,
	})
	if ke, ok := errors.AsType[*secret.KeyError](err); ok {
		return SetSecretValueResult{}, jsonrpc.NewError(jsonrpc.CodeInternalError, ReasonSecretKey, ke.Error())
	}
	if errors.Is(err, secret.ErrKeptByKernel) {
		return SetSecretValueResult{}, jsonrpc.NewError(jsonrpc.CodeDenied, ReasonSecretKeptByKernel, err.Error())
	}
	if err != nil {
		return SetSecretValueResult{}, err
	}
	return SetSecretValueResult{Secret: key, Key: p.Key}, nil
}

// sealer returns a Sealer for the values the kernel keeps in Secrets of
// its own: sensitive inputs and the answers to secret Inputs.
func (s *Server) sealer(ctx context.Context) (*secret.Sealer, error) {
	if s.Secrets == nil {
		return nil, jsonrpc.NewError(jsonrpc.CodeInternalError, ReasonSecretKey, "this kernel keeps no values of Secrets")
	}
	sealer, err := s.Secrets.Sealer(ctx)
	if ke, ok := errors.AsType[*secret.KeyError](err); ok {
		return nil, jsonrpc.NewError(jsonrpc.CodeInternalError, ReasonSecretKey, ke.Error())
	}
	return sealer, err
}
