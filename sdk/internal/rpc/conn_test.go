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

func TestAResponseOverTheSizeLimitIsAnsweredWithAnError(t *testing.T) {
	big := strings.Repeat("a", rpc.MaxMessageSize)
	l, r := net.Pipe()
	left := rpc.New(l, l, nil)
	right := rpc.New(r, r, func(_ context.Context, method string, _ jsontext.Value) (any, error) {
		switch method {
		case "result":
			return big, nil
		case "error":
			return nil, &rpc.Error{Code: rpc.CodeInvalidParams, Message: big}
		}
		return "small", nil
	})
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
