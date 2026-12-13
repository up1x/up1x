package jsonrpc

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"regexp"

	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/value"
)

// metaKey is the params member that carries what belongs to the message
// rather than to the method.
const metaKey = "_meta"

type traceparentKey struct{}

// WithTraceparent returns a context whose calls and notifications carry the
// W3C traceparent tp.
func WithTraceparent(ctx context.Context, tp string) context.Context {
	return context.WithValue(ctx, traceparentKey{}, tp)
}

// Traceparent returns the traceparent carried by ctx, or "" when there is
// none. A handler's context carries the traceparent of its message.
func Traceparent(ctx context.Context) string {
	tp, _ := ctx.Value(traceparentKey{}).(string)
	return tp
}

// encodeParams returns the canonical form of params, with the traceparent of
// ctx in _meta. Params must encode as a JSON object, or be nil.
func encodeParams(ctx context.Context, params any) (jsontext.Value, error) {
	tp := Traceparent(ctx)
	if params == nil && tp == "" {
		return nil, nil
	}
	m := map[string]any{}
	if params != nil {
		b, err := jcs.Marshal(params)
		if err != nil {
			return nil, fmt.Errorf("encode params: %w", err)
		}
		v, err := value.Decode(b)
		if err != nil {
			return nil, fmt.Errorf("encode params: %w", err)
		}
		obj, ok := v.(map[string]any)
		if !ok {
			return nil, errors.New("encode params: params must be an object")
		}
		m = obj
	}
	if tp != "" {
		m[metaKey] = map[string]any{"traceparent": tp}
	}
	b, err := jcs.Marshal(m)
	if err != nil {
		return nil, fmt.Errorf("encode params: %w", err)
	}
	return b, nil
}

// traceparentRE is the form of a W3C traceparent.
var traceparentRE = regexp.MustCompile(`^[0-9a-f]{2}-[0-9a-f]{32}-[0-9a-f]{16}-[0-9a-f]{2}$`)

// takeMeta removes _meta from params and returns the rest, with a context
// carrying the traceparent found there. Params that are absent stay absent.
func takeMeta(ctx context.Context, params jsontext.Value) (jsontext.Value, context.Context, error) {
	if len(params) == 0 || params.Kind() != '{' {
		if len(params) > 0 {
			return nil, ctx, errors.New("params must be an object")
		}
		return params, ctx, nil
	}
	v, err := value.Decode(params)
	if err != nil {
		return nil, ctx, err
	}
	m, _ := v.(map[string]any)
	meta, ok := m[metaKey]
	if !ok {
		return params, ctx, nil
	}
	delete(m, metaKey)
	if mm, ok := meta.(map[string]any); ok {
		// A traceparent that is not in the W3C form is dropped, so nothing
		// else ever reaches the Runs and the audit it is written to.
		if tp, ok := mm["traceparent"].(string); ok && traceparentRE.MatchString(tp) {
			ctx = WithTraceparent(ctx, tp)
		}
	}
	b, err := jcs.Marshal(m)
	if err != nil {
		return nil, ctx, err
	}
	return b, ctx, nil
}
