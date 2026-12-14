package run

import (
	"errors"
	"fmt"
	"testing"

	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/secret"
)

// Whatever error a dry run ends with, what it says of a secret is masked:
// an error the plugin answered, one of the kernel about the plan, or any
// other.
func TestEveryErrorOfADryRunIsMasked(t *testing.T) {
	t.Parallel()
	m := secret.NewMasker()
	m.Add("tok-0123456789")
	plain := errors.New("read tok-0123456789")
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"plugin", jsonrpc.NewError(jsonrpc.CodeInvalidInput, "Bad", "bad tok-0123456789"), "InvalidInput (-32016, Bad): bad ***"},
		{"plan", errorf(CodeInvalidInput, ReasonInvalidPlan, "the plan holds tok-0123456789"), ReasonInvalidPlan + ": the plan holds ***"},
		{"other", fmt.Errorf("dry run: %w", plain), "dry run: read ***"},
	} {
		got := maskError(m, tc.err)
		if got.Error() != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got.Error(), tc.want)
		}
	}
	if got := maskError(m, fmt.Errorf("dry run: %w", plain)); !errors.Is(got, plain) {
		t.Error("a masked error is no longer the error it was")
	}
	if got := maskError(m, errorf(CodeInvalidInput, ReasonInvalidPlan, "x")); !errors.Is(got, errorf(CodeInvalidInput, ReasonInvalidPlan, "")) {
		t.Error("a masked kernel error lost its code and reason")
	}
}
