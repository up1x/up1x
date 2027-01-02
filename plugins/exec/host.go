package exec

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/up1x/up1x/sdk"
)

const (
	kindHost    = "Host"
	kindCommand = "Command"
	// hostAPIVersion is the apiVersion of Host.
	hostAPIVersion = "exec.up1x.dev/v1alpha1"
	// ReasonInvalidOutput is that of a program that wrote more than the output value takes.
	// The kernel says the same of one that is not of its type.
	ReasonInvalidOutput = "InvalidOutput"
)

// hostExec runs the program of inputs.argv in the workspace, for the
// actions exec and exec-root: the traits of the Run say whether it runs as
// root. With inputs.output, what the program writes becomes the output value, of the type
// that it says, in place of the log. The kernel checks that type.
func hostExec(ctx context.Context, r *sdk.Request) (*sdk.Result, error) {
	h, err := hostOf(r.Object)
	if err != nil {
		return nil, err
	}
	argv, err := stringList(r.Inputs["argv"], "argv")
	if err != nil {
		return nil, err
	}
	if len(argv) == 0 {
		return nil, invalid("NoProgram", "argv names no program")
	}
	p := program{argv: argv, env: map[string]string{}}
	workdir, _ := r.Inputs["workdir"].(string)
	switch {
	case h == nil && workdir == "":
		p.dir = r.Workspace
	case h == nil:
		if p.dir, err = inWorkspace(r.Workspace, "workdir", workdir); err != nil {
			return nil, err
		}
	case workdir != "":
		return nil, invalid(ReasonWorkdirOnRemoteHost, "workdir is a folder of the workspace, which "+h.name+" does not have; the program runs in the home of the user there")
	}
	env, _ := r.Inputs["env"].(map[string]any)
	for k, v := range env {
		p.env[k], _ = v.(string)
	}
	if err := addStepSecrets(ctx, r, h, p.env); err != nil {
		return nil, err
	}
	if in, ok := r.Inputs["stdin"]; ok {
		if p.stdin, err = inputText(in); err != nil {
			return nil, err
		}
	}
	typ, typed := r.Inputs["output"]
	if !typed {
		return runOn(ctx, r, h, p)
	}
	p.stdout = &captured{}
	res, err := runOn(ctx, r, h, p)
	text := strings.ToValidUTF8(string(p.stdout.b), "\uFFFD")
	if err == nil && p.stdout.more {
		err = sdk.Errorf(ReasonInvalidOutput, fmt.Sprintf("%s wrote more than %d KiB, the most that output takes; have it write to a file", argv[0], maxCaptured>>10))
	}
	if err != nil {
		// It has no value then, and what it wrote may say why. What was cut may end within a
		// secret, which the kernel would not know to mask.
		if p.stdout.more {
			text = fmt.Sprintf("up1x: what %s wrote is not in this log, as it is more than %d KiB\n", argv[0], maxCaptured>>10)
		}
		_ = r.Log("stdout", text)
		return nil, err
	}
	res.Outputs["value"] = valueOf(typ, text)
	return res, nil
}

// addStepSecrets adds to env the variables of inputs.secrets. The kernel gives what the step
// that r runs may have, and also the key of the Host h, which is for ssh alone.
func addStepSecrets(ctx context.Context, r *sdk.Request, h *remote, env map[string]string) error {
	secrets, _ := r.Inputs["secrets"].(map[string]any)
	for _, name := range slices.Sorted(maps.Keys(secrets)) {
		if _, both := env[name]; both {
			return invalid("InvalidInput", name+" is in env and in secrets; write it in one of them")
		}
		if ref, _ := sdk.SecretRefOf(secrets[name]); h != nil && h.identity != nil && ref == *h.identity {
			return &sdk.Error{Code: sdk.CodeDenied, Reason: "SecretNotReferenced", Message: "secrets." + name + " refers to the key that up1x logs in to " + h.name + " with, which no program gets"}
		}
	}
	return resolveInto(ctx, r, secrets, "InvalidInput", env)
}

// valueOf reads text, what a program wrote, as typ says: as a text for string, and else as
// JSON. What is no JSON stays a text, for the kernel to say that it is not of the type.
func valueOf(typ any, text string) any {
	text = strings.TrimRight(text, "\r\n")
	if s, ok := typ.(map[string]any); ok {
		typ = s["type"]
	}
	if typ == "string" {
		return text
	}
	d := json.NewDecoder(strings.NewReader(text))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return text
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return text
	}
	return v
}

// hostWrite writes a file on this machine. One that is new is for its owner alone, and one
// that is there keeps who may read it.
func hostWrite(_ context.Context, r *sdk.Request) (*sdk.Result, error) {
	h, err := hostOf(r.Object)
	if err != nil {
		return nil, err
	}
	if h != nil {
		return nil, invalid("NotSupported", "write is not supported yet on "+h.name+", a Host with ssh; run a program there that writes the file, with stdin")
	}
	path, _ := r.Inputs["path"].(string)
	if !filepath.IsAbs(path) {
		path = filepath.Join(r.Workspace, path)
	}
	text, err := inputText(r.Inputs["content"])
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, sdk.Errorf("WriteFailed", err.Error())
	}
	// shortcut: a write that is cut off loses what the file held; write beside it and rename once a file matters that much.
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		return nil, sdk.Errorf("WriteFailed", err.Error())
	}
	return &sdk.Result{Outputs: map[string]any{"path": path}}, nil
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
	var b strings.Builder
	e := json.NewEncoder(&b)
	// A person may read it, so & stays &.
	e.SetEscapeHTML(false)
	if err := e.Encode(v); err != nil {
		return "", fmt.Errorf("encode input: %w", err)
	}
	return strings.TrimSuffix(b.String(), "\n"), nil
}
