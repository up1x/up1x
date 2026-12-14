package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/user"
	"runtime"
	"time"

	"github.com/up1x/up1x/sdk"
)

const (
	kindHost    = "Host"
	kindCommand = "Command"
)

// hostExec runs the program of inputs.args in the workspace, for the
// actions exec and exec-root: the traits of the Run say whether it runs as
// root.
func hostExec(ctx context.Context, r *sdk.Request) (*sdk.Result, error) {
	if err := checkLocal(r.Object); err != nil {
		return nil, err
	}
	args, err := stringList(r.Inputs["args"], "args")
	if err != nil {
		return nil, err
	}
	if len(args) == 0 {
		return nil, invalid("NoProgram", "args names no program")
	}
	return execute(ctx, r, program{argv: args, dir: r.Workspace})
}

// hostProbe writes the facts of the machine into the status of the Host.
func hostProbe(ctx context.Context, r *sdk.Request) (*sdk.Result, error) {
	if err := checkLocal(r.Object); err != nil {
		return nil, err
	}
	facts, err := probe()
	if err != nil {
		return nil, err
	}
	status := map[string]any{
		"outputs": facts,
		"conditions": []any{map[string]any{
			"type": "Ready", "status": "True", "reason": "Probed",
			"lastTransitionTime": time.Now().UTC().Format(time.RFC3339),
		}},
	}
	if _, err := r.SetStatus(ctx, r.Object.Ref(), status); err != nil {
		return nil, fmt.Errorf("write status of host %s: %w", r.Object.Name(), err)
	}
	return &sdk.Result{Outputs: facts}, nil
}

func probe() (map[string]any, error) {
	host, err := os.Hostname()
	if err != nil {
		return nil, fmt.Errorf("read hostname: %w", err)
	}
	name := os.Getenv("USER")
	if u, err := user.Current(); err == nil {
		name = u.Username
	}
	return map[string]any{"os": runtime.GOOS, "arch": runtime.GOARCH, "hostname": host, "user": name}, nil
}

// checkLocal refuses a Host other than host/local: only the machine of
// the kernel can be reached for now.
func checkLocal(o sdk.Object) error {
	if o.Kind == kindHost && o.Name() != "local" {
		return invalid("UnsupportedHost", "only host/local can run programs for now, not host/"+o.Name())
	}
	return nil
}

func stringList(v any, field string) ([]string, error) {
	xs, ok := v.([]any)
	if !ok && v != nil {
		return nil, invalid("InvalidInput", field+" is not a list of strings")
	}
	out := make([]string, 0, len(xs))
	for _, x := range xs {
		s, ok := x.(string)
		if !ok {
			return nil, invalid("InvalidInput", field+" is not a list of strings")
		}
		out = append(out, s)
	}
	return out, nil
}

func invalid(reason, message string) *sdk.Error {
	return &sdk.Error{Code: sdk.CodeInvalidInput, Reason: reason, Message: message}
}

// inputText is how an input value reaches a program: a string as it is,
// any other value as JSON.
func inputText(v any) (string, error) {
	if s, ok := v.(string); ok {
		return s, nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("encode input: %w", err)
	}
	return string(b), nil
}
