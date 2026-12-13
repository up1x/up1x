// Command testplugin is the plugin the kernel's tests run. It misbehaves on
// purpose, as told by a config file and by the inputs of each Run.
//
// The config is read from the file named like the program plus ".json",
// when it exists:
//
//	{
//	  "kinds": ["Widget"],          // the kinds it announces
//	  "actions": ["run", "read"],   // the actions of every kind, all alike
//	  "capabilities": {"x": {}},    // the capabilities it announces
//	  "ignoreShutdown": true,       // never answers shutdown and keeps running
//	  "ignoreHealth": true,         // never answers $/health
//	  "ignoreCancel": true          // keeps running actions after action/cancel
//	}
//
// Every action (by default only "run") does what inputs.do says, or, for a
// Run without inputs.do, what spec.test of its object says:
//
//	wait        waits until the file inputs.file exists, then succeeds
//	succeed     outputs inputs.outputs, or {"ok": true}
//	fail        fails with inputs.code, inputs.reason and inputs.retryable
//	crash       exits at once with status 2; with inputs.untilAttempt n only
//	            while the attempt is below n, and succeeds after
//	hang        waits until cancelled
//	bignumber   outputs {"n": 9007199254740993}
//	log         writes inputs.lines to stdout and stderr through run/log
//	status      writes inputs.status as the status of inputs.object, or of
//	            the target object; with inputs.bigOutput, with the output
//	            {"n": 9007199254740993}
//	stale       writes a status with the runToken of the previous Run this
//	            program served, which is dead
//	env         outputs the environment as {"env": {...}}
//	procstatus  outputs the lines of /proc/self/status as {"status": "..."}
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/up1x/up1x/sdk"
)

type config struct {
	Kinds          []string       `json:"kinds"`
	Actions        []string       `json:"actions"`
	Capabilities   map[string]any `json:"capabilities"`
	IgnoreShutdown bool           `json:"ignoreShutdown"`
	IgnoreHealth   bool           `json:"ignoreHealth"`
	IgnoreCancel   bool           `json:"ignoreCancel"`
}

func main() { os.Exit(run()) }

func run() int {
	cfg, err := readConfig()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	s := sdk.NewServer(sdk.Info{Name: "testplugin", Version: "0.1.0", Kinds: cfg.Kinds, Capabilities: cfg.Capabilities})
	for _, k := range cfg.Kinds {
		for _, a := range cfg.Actions {
			s.Action(k, a, act)
			s.DryRun(k, a, func(context.Context, *sdk.Request) (sdk.Plan, error) {
				return sdk.Plan{"changes": []any{map[string]any{"target": "widgets/w", "op": "update", "summary": "change w"}}}, nil
			})
		}
	}
	var drop []string
	if cfg.IgnoreShutdown {
		drop = append(drop, `"method":"shutdown"`)
	}
	if cfg.IgnoreHealth {
		drop = append(drop, `"method":"$/health"`)
	}
	if cfg.IgnoreCancel {
		drop = append(drop, `"method":"action/cancel"`)
	}
	in := io.Reader(os.Stdin)
	if len(drop) > 0 {
		in = dropLines(os.Stdin, drop)
	}
	if err := s.Serve(context.Background(), in, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if cfg.IgnoreShutdown {
		select {} // keep running until killed
	}
	return 0
}

func readConfig() (config, error) {
	cfg := config{Kinds: []string{"Widget"}, Actions: []string{"run"}}
	exe, err := os.Executable()
	if err != nil {
		return cfg, err
	}
	data, err := os.ReadFile(exe + ".json") //nolint:gosec // the config sits next to the program
	if errors.Is(err, os.ErrNotExist) {
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	if err := jsonv2.Unmarshal(data, &cfg); err != nil {
		return cfg, fmt.Errorf("read %s.json: %w", exe, err)
	}
	return cfg, nil
}

// dropLines passes on the lines of r that contain none of the markers.
func dropLines(r io.Reader, markers []string) io.Reader {
	pr, pw := io.Pipe()
	go func() {
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 64<<10), 17<<20)
		for sc.Scan() {
			line := sc.Bytes()
			if !containsAny(line, markers) {
				if _, err := pw.Write(append(bytes.Clone(line), '\n')); err != nil {
					return
				}
			}
		}
		_ = pw.CloseWithError(sc.Err())
	}()
	return pr
}

func containsAny(line []byte, markers []string) bool {
	for _, m := range markers {
		if bytes.Contains(line, []byte(m)) {
			return true
		}
	}
	return false
}

// previous is the last Request this program served.
var previous struct {
	sync.Mutex
	r *sdk.Request
}

func act(ctx context.Context, r *sdk.Request) (*sdk.Result, error) {
	previous.Lock()
	old := previous.r
	previous.r = r
	previous.Unlock()
	do := what(r)
	switch do {
	case "wait":
		file, _ := r.Inputs["file"].(string)
		return waitFor(ctx, file)
	case "", "succeed":
		out, ok := r.Inputs["outputs"].(map[string]any)
		if !ok {
			out = map[string]any{"ok": true}
		}
		return &sdk.Result{Outputs: out}, nil
	case "fail":
		code := sdk.CodeInternalError
		if n, ok := r.Inputs["code"].(json.Number); ok {
			c, _ := n.Int64()
			code = int(c)
		}
		reason, _ := r.Inputs["reason"].(string)
		retryable, _ := r.Inputs["retryable"].(bool)
		return nil, &sdk.Error{Code: code, Reason: reason, Message: "failed on purpose", Retryable: retryable}
	case "crash":
		until := int64(0)
		if n, ok := r.Inputs["untilAttempt"].(json.Number); ok {
			until, _ = n.Int64()
		}
		if until == 0 || int64(r.Attempt) < until {
			os.Exit(2)
		}
		return &sdk.Result{Outputs: map[string]any{"attempt": json.Number(fmt.Sprint(r.Attempt))}}, nil
	case "hang":
		<-ctx.Done()
		return nil, ctx.Err()
	case "bignumber":
		return &sdk.Result{Outputs: map[string]any{"n": json.Number("9007199254740993")}}, nil
	case "log":
		lines, _ := r.Inputs["lines"].([]any)
		for _, l := range lines {
			s, _ := l.(string)
			if err := r.Log("stdout", s+"\n"); err != nil {
				return nil, err
			}
			if err := r.Log("stderr", "err "+s+"\n"); err != nil {
				return nil, err
			}
		}
		return &sdk.Result{Outputs: map[string]any{"text": strings.Join(toStrings(lines), "\n")}}, nil
	case "status":
		return writeStatus(ctx, r)
	case "stale":
		return writeStale(ctx, old)
	case "env":
		env := map[string]any{}
		for _, kv := range os.Environ() {
			k, v, _ := strings.Cut(kv, "=")
			env[k] = v
		}
		return &sdk.Result{Outputs: map[string]any{"env": env, "workspace": r.Workspace}}, nil
	case "procstatus":
		data, err := os.ReadFile("/proc/self/status")
		if err != nil {
			return nil, err
		}
		return &sdk.Result{Outputs: map[string]any{"status": string(data)}}, nil
	}
	return nil, &sdk.Error{Code: sdk.CodeInvalidInput, Reason: "UnknownBehavior", Message: "unknown do: " + do}
}

func toStrings(xs []any) []string {
	out := make([]string, 0, len(xs))
	for _, x := range xs {
		s, _ := x.(string)
		out = append(out, s)
	}
	return out
}

func writeStatus(ctx context.Context, r *sdk.Request) (*sdk.Result, error) {
	st, _ := r.Inputs["status"].(map[string]any)
	if r.Inputs["bigOutput"] == true {
		st["outputs"] = map[string]any{"n": json.Number("9007199254740993")}
	}
	ref := r.Object.Ref()
	if o, ok := r.Inputs["object"].(map[string]any); ok {
		ref.APIVersion, _ = o["apiVersion"].(string)
		ref.Kind, _ = o["kind"].(string)
		ref.Name, _ = o["name"].(string)
	}
	rv, err := r.SetStatus(ctx, ref, st)
	if err != nil {
		return nil, err
	}
	return &sdk.Result{Outputs: map[string]any{"resourceVersion": rv}}, nil
}

func writeStale(ctx context.Context, old *sdk.Request) (*sdk.Result, error) {
	if old == nil {
		return nil, &sdk.Error{Code: sdk.CodeInvalidInput, Reason: "NoPreviousRun", Message: "no previous run"}
	}
	if _, err := old.SetStatus(ctx, old.Object.Ref(), map[string]any{}); err != nil {
		return nil, err
	}
	return &sdk.Result{}, nil
}

// waitFor succeeds once file exists.
func waitFor(ctx context.Context, file string) (*sdk.Result, error) {
	for {
		if _, err := os.Stat(file); err == nil {
			return &sdk.Result{Outputs: map[string]any{"ok": true}}, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// what returns what r asks to do: inputs.do, or, for a Run without it,
// such as a converge, what spec.test of its object says, whose members
// then stand for the inputs.
func what(r *sdk.Request) string {
	if _, ok := r.Inputs["do"]; !ok {
		if t, ok := r.Object.Spec["test"].(map[string]any); ok {
			r.Inputs = t
		}
	}
	do, _ := r.Inputs["do"].(string)
	return do
}
