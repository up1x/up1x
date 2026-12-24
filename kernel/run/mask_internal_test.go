package run

import (
	"errors"
	"fmt"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/schema"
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

// A name is declared wherever the schema of the value says it, at any depth
// and also in a branch, and only there.
func TestANameThatTheSchemaDeclaresIsNotMasked(t *testing.T) {
	t.Parallel()
	m := secret.NewMasker()
	m.Add("password")
	for name, tc := range map[string]struct{ schema, in, want string }{
		"in properties":        {`{"properties": {"password": {}}}`, `{"password": 1}`, `{"password": 1}`},
		"in required":          {`{"required": ["password"]}`, `{"password": 1}`, `{"password": 1}`},
		"by a reference":       {`{"$ref": "#/$defs/db", "$defs": {"db": {"properties": {"password": {}}}}}`, `{"password": 1}`, `{"password": 1}`},
		"in a branch":          {`{"oneOf": [{"properties": {"password": {}}}, {"required": ["token"]}]}`, `{"password": 1}`, `{"password": 1}`},
		"in a condition":       {`{"if": {"required": ["user"]}, "then": {"required": ["password"]}}`, `{"password": 1}`, `{"password": 1}`},
		"below a branch":       {`{"properties": {"db": {}}, "anyOf": [{"properties": {"db": {"properties": {"password": {}}}}}]}`, `{"db": {"password": 1}}`, `{"db": {"password": 1}}`},
		"of a map":             {`{"additionalProperties": {"properties": {"password": {}}}}`, `{"password": {"password": 1}}`, `{"***": {"password": 1}}`},
		"of the first element": {`{"prefixItems": [{"properties": {"password": {}}}]}`, `[{"password": 1}, {"password": 1}]`, `[{"password": 1}, {"***": 1}]`},
		"by a pattern":         {`{"patternProperties": {"^p": {}}}`, `{"password": 1}`, `{"***": 1}`},
		"elsewhere":            {`{"properties": {"db": {"properties": {"password": {}}}}}`, `{"password": {"password": 1}, "db": {"password": 1}}`, `{"***": {"***": 1}, "db": {"password": 1}}`},
		"by no schema":         {`true`, `{"password": 1}`, `{"***": 1}`},
	} {
		s, err := schema.Compile(kerneltest.Map(t, `{"s": `+tc.schema+`}`)["s"])
		if err != nil {
			t.Fatal(err)
		}
		in, want := kerneltest.Map(t, `{"v": `+tc.in+`}`)["v"], kerneltest.Map(t, `{"v": `+tc.want+`}`)["v"]
		if diff := cmp.Diff(want, maskNames(m, s.Root(), in)); diff != "" {
			t.Errorf("%s (-want +got):\n%s", name, diff)
		}
	}
}
