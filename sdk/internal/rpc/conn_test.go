package rpc_test

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"net"
	"strings"
	"testing"

	"github.com/up1x/up1x/sdk/internal/rpc"
)

// serving returns a connection whose other end answers with h.
func serving(t *testing.T, h rpc.Handler) *rpc.Conn {
	t.Helper()
	l, r := net.Pipe()
	left, right := rpc.New(l, l, nil), rpc.New(r, r, h)
	served := make(chan struct{}, 2)
	for _, c := range []*rpc.Conn{left, right} {
		go func() {
			_ = c.Serve(context.WithoutCancel(t.Context()))
			served <- struct{}{}
		}()
	}
	t.Cleanup(func() {
		_, _ = l.Close(), r.Close()
		<-served
		<-served
	})
	return left
}

func TestAResponseOverTheSizeLimitIsAnsweredWithAnError(t *testing.T) {
	big := strings.Repeat("a", rpc.MaxMessageSize)
	left := serving(t, func(_ context.Context, method string, _ jsontext.Value) (any, error) {
		switch method {
		case "result":
			return big, nil
		case "error":
			return nil, &rpc.Error{Code: rpc.CodeInvalidParams, Message: big}
		}
		return "small", nil
	})
	for _, method := range []string{"result", "error"} {
		err := left.Call(t.Context(), method, nil, nil)
		e, ok := errors.AsType[*rpc.Error](err)
		if !ok || e.Code != rpc.CodeInternalError || e.Data == nil || e.Data.Reason != "MessageTooLarge" || e.Data.Retryable || !strings.Contains(e.Message, "16777216") {
			t.Errorf("a large %s = %.200v, want MessageTooLarge with the limit", method, err)
		}
	}
	// The connection goes on.
	var got string
	if err := left.Call(t.Context(), "next", nil, &got); err != nil || got != "small" {
		t.Errorf("the next call = %q, %v, want its answer", got, err)
	}
}

func TestAResponseThatCannotBeEncodedIsAnsweredWithAnError(t *testing.T) {
	left := serving(t, func(_ context.Context, method string, _ jsontext.Value) (any, error) {
		switch method {
		case "text":
			return nil, errors.New("bad \xff\xfe output")
		case "message":
			return nil, &rpc.Error{Code: rpc.CodeInvalidParams, Message: "bad \xff output"}
		case "details":
			return nil, &rpc.Error{Code: rpc.CodeInvalidParams, Message: "no", Data: &rpc.ErrorData{Reason: "No", Details: map[string]any{"said": "\xff"}}}
		case "result":
			return map[string]any{"n": func() {}}, nil
		}
		return "small", nil
	})
	for _, tc := range []struct {
		method       string
		code         int
		reason, text string
	}{
		{"text", rpc.CodeInternalError, "InternalError", "bad \uFFFD output"},
		{"message", rpc.CodeInvalidParams, "", "bad \uFFFD output"},
		{"details", rpc.CodeInternalError, "InvalidMessage", "may have taken effect"},
		{"result", rpc.CodeInternalError, "InvalidMessage", "may have taken effect"},
	} {
		err := left.Call(t.Context(), tc.method, nil, nil)
		e, ok := errors.AsType[*rpc.Error](err)
		if !ok || e.Code != tc.code || !strings.Contains(e.Message, tc.text) {
			t.Errorf("%s = %v, want code %d with %q", tc.method, err, tc.code, tc.text)
			continue
		}
		if e.Data != nil && (e.Data.Reason != tc.reason || e.Data.Retryable) {
			t.Errorf("%s: data = %+v, want the reason %s, not retryable", tc.method, e.Data, tc.reason)
		}
		// The connection goes on.
		var got string
		if err := left.Call(t.Context(), "next", nil, &got); err != nil || got != "small" {
			t.Errorf("the call after %s = %q, %v, want its answer", tc.method, got, err)
		}
	}
}
