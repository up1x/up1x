package run

import (
	"errors"
	"testing"

	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/plugin"
)

// A plugin instance cannot use the runToken of a Run invoked on another
// instance, even one that is live, to reach its secrets.
func TestSecretCallsRefuseTheTokenOfAnotherInstance(t *testing.T) {
	t.Parallel()
	iv := NewInvoker(InvokerOptions{})
	mine, other := new(plugin.Instance), new(plugin.Instance)
	b, err := iv.bind("run-a", "uid-a", 1, mine, target{}, false)
	if err != nil {
		t.Fatal(err)
	}
	wantInvalidToken := func(what string, err error) {
		t.Helper()
		e, ok := errors.AsType[*jsonrpc.Error](err)
		if !ok || e.Code != jsonrpc.CodeDenied || e.Data == nil || e.Data.Reason != "InvalidRunToken" {
			t.Errorf("%s: %v, want -32010 InvalidRunToken", what, err)
		}
	}
	_, err = iv.resolveSecret(t.Context(), other, plugin.SecretResolveParams{RunToken: b.token, Secret: "s", Key: "value"})
	wantInvalidToken("resolve from another instance", err)
	_, err = iv.maskSecrets(other, plugin.SecretMaskParams{RunToken: b.token, Values: []string{"x"}})
	wantInvalidToken("mask from another instance", err)
	iv.unbind(b)
	_, err = iv.resolveSecret(t.Context(), mine, plugin.SecretResolveParams{RunToken: b.token, Secret: "s", Key: "value"})
	wantInvalidToken("resolve after the invoke ended", err)
}
