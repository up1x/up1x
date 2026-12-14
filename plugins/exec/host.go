package main

import (
	"context"
	"encoding/json"
	"errors"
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
	// hostAPIVersion is the apiVersion of Host.
	hostAPIVersion = "exec.up1x.dev/v1alpha1"
)

// hostExec runs the program of inputs.args in the workspace, for the
// actions exec and exec-root: the traits of the Run say whether it runs as
// root.
func hostExec(ctx context.Context, r *sdk.Request) (*sdk.Result, error) {
	h, err := hostOf(r.Object)
	if err != nil {
		return nil, err
	}
	args, err := stringList(r.Inputs["args"], "args")
	if err != nil {
		return nil, err
	}
	if len(args) == 0 {
		return nil, invalid("NoProgram", "args names no program")
	}
	if h != nil {
		return executeRemote(ctx, r, h, program{argv: args})
	}
	return execute(ctx, r, program{argv: args, dir: r.Workspace})
}

// hostProbe writes the facts of the machine into the status of the Host.
// A Host that cannot be reached, or whose login shell is not POSIX, is
// written not Ready, with the reason, and the Run fails.
func hostProbe(ctx context.Context, r *sdk.Request) (*sdk.Result, error) {
	facts, err := probeHost(ctx, r)
	if err != nil {
		reason, msg := "PluginError", err.Error()
		if e, ok := errors.AsType[*sdk.Error](err); ok && e.Reason != "" {
			reason = e.Reason
		}
		status := map[string]any{"conditions": []any{ready("False", reason, msg)}}
		if old, ok := r.Object.Status["outputs"]; ok {
			status["outputs"] = old
		}
		if _, serr := r.SetStatus(ctx, r.Object.Ref(), status); serr != nil && ctx.Err() == nil {
			return nil, errors.Join(err, fmt.Errorf("write status of host %s: %w", r.Object.Name(), serr))
		}
		return nil, err
	}
	status := map[string]any{"outputs": facts, "conditions": []any{ready("True", "Probed", "")}}
	if _, err := r.SetStatus(ctx, r.Object.Ref(), status); err != nil {
		return nil, fmt.Errorf("write status of host %s: %w", r.Object.Name(), err)
	}
	return &sdk.Result{Outputs: facts}, nil
}

func probeHost(ctx context.Context, r *sdk.Request) (map[string]any, error) {
	h, err := hostOf(r.Object)
	if err != nil {
		return nil, err
	}
	if h != nil {
		return probeRemote(ctx, r, h)
	}
	return probe()
}

// ready returns the condition Ready.
func ready(status, reason, message string) map[string]any {
	c := map[string]any{
		"type": "Ready", "status": status, "reason": reason,
		"lastTransitionTime": time.Now().UTC().Format(time.RFC3339),
	}
	if message != "" {
		c["message"] = message
	}
	return c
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
