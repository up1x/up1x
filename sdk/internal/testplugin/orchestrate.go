package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/up1x/up1x/sdk"
)

// orchestration does what the behaviors orchestrate, flaky and checkpoint
// say.
func orchestration(ctx context.Context, do string, r, old *sdk.Request) (*sdk.Result, error) {
	switch do {
	case "flaky":
		return flaky(r)
	case "checkpoint":
		return keepCheckpoint(ctx, r, old)
	case "createAfterCancel":
		return createAfterCancel(ctx, r)
	}
	return orchestrate(ctx, r)
}

// orchestrate does what the behavior orchestrate says: it runs
// inputs.steps in order, each {id, target, action, inputs, retries, key,
// timeoutMs},
// as child Runs with the keys <run>/<id>, or key when it is given, and
// <run>/<id>/<n> for the nth retry. It waits with Waiting for a child that
// has not ended, keeps {"done": [ids], "tries": {id: n}} as its
// checkpoint, and skips the steps the checkpoint it got holds. A step that
// fails is run again up to retries times. With inputs.cheat it retries
// every failed step once, whatever retries says. With inputs.waiting it
// resolves inputs.refs and ends the first invoke with -32020 Waiting and
// those details instead. It
// outputs {"checkpoint": the checkpoint it got, "runs": {id: name},
// "deadline": the deadline of the invoke}, and
// fails with the code and reason of a step that failed for good or that
// the kernel refused.
func orchestrate(ctx context.Context, r *sdk.Request) (*sdk.Result, error) {
	if w, ok := r.Inputs["waiting"]; ok && r.Checkpoint == nil {
		if _, err := resolveAll(ctx, r); err != nil {
			return nil, err
		}
		if err := r.SaveCheckpoint(ctx, map[string]any{"waited": true}); err != nil {
			return nil, err
		}
		return nil, &sdk.Error{Code: sdk.CodeWaiting, Reason: "Waiting", Message: "waiting", Details: w}
	}
	steps, _ := r.Inputs["steps"].([]any)
	got := r.Checkpoint
	done, _ := got["done"].([]any)
	tries, _ := got["tries"].(map[string]any)
	if tries == nil {
		tries = map[string]any{}
	}
	runs := map[string]any{}
	for _, s := range steps {
		step, _ := s.(map[string]any)
		id, _ := step["id"].(string)
		if slices.Contains(done, any(id)) {
			continue
		}
		child, err := r.CreateRun(ctx, stepRun(r, step, count(tries[id])))
		if err != nil {
			return nil, err
		}
		phase, _ := child.Run.Status["phase"].(string)
		if phase == "Failed" || phase == "Cancelled" || phase == "Expired" || phase == "Denied" || phase == "Stale" {
			n := count(tries[id])
			if n >= retriesOf(step, r.Inputs["cheat"] == true) {
				return nil, &sdk.Error{Code: sdk.CodeInternalError, Reason: "StepFailed", Message: fmt.Sprintf("step %s ended %s", id, phase)}
			}
			tries[id] = json.Number(fmt.Sprint(n + 1))
			if err := r.SaveCheckpoint(ctx, map[string]any{"done": done, "tries": tries}); err != nil {
				return nil, err
			}
			if child, err = r.CreateRun(ctx, stepRun(r, step, n+1)); err != nil {
				return nil, err
			}
			phase, _ = child.Run.Status["phase"].(string)
		}
		runs[id] = child.Run.Name()
		if phase != "Succeeded" {
			return nil, sdk.Waiting(sdk.Wait{Runs: []string{child.Run.Name()}})
		}
		done = append(done, id)
		if err := r.SaveCheckpoint(ctx, map[string]any{"done": done, "tries": tries}); err != nil {
			return nil, err
		}
	}
	out := map[string]any{"runs": runs, "deadline": r.Deadline.UTC().Format(time.RFC3339Nano)}
	if got != nil {
		out["checkpoint"] = got
	}
	return &sdk.Result{Outputs: out}, nil
}

// createAfterCancel writes the file inputs.started when it is given, and
// waits to be cancelled, or for the file inputs.when to
// be there when it is given, then asks for the child Run of the first of
// inputs.steps, and writes the reason the kernel refused it with, or
// "created", to inputs.file.
func createAfterCancel(ctx context.Context, r *sdk.Request) (*sdk.Result, error) {
	if started, ok := r.Inputs["started"].(string); ok {
		if err := os.WriteFile(started, nil, 0o600); err != nil {
			return nil, err
		}
	}
	if when, ok := r.Inputs["when"].(string); ok {
		for {
			if _, err := os.Stat(when); err == nil {
				break
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(10 * time.Millisecond):
			}
		}
	} else {
		<-ctx.Done()
	}
	steps, _ := r.Inputs["steps"].([]any)
	step, _ := steps[0].(map[string]any)
	_, err := r.CreateRun(context.WithoutCancel(ctx), stepRun(r, step, 0))
	msg := "created"
	if e, ok := errors.AsType[*sdk.Error](err); ok {
		msg = e.Reason
	} else if err != nil {
		msg = err.Error()
	}
	file, _ := r.Inputs["file"].(string)
	if werr := os.WriteFile(file, []byte(msg), 0o600); werr != nil {
		return nil, werr
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return &sdk.Result{}, nil
}

// stepRun returns the child Run of step at its try, 0 for the first.
func stepRun(r *sdk.Request, step map[string]any, try int) sdk.NewRun {
	id, _ := step["id"].(string)
	key := r.StepKey(id)
	if k, ok := step["key"].(string); ok {
		key = k
	}
	if try > 0 {
		key += fmt.Sprintf("/%d", try)
	}
	n := sdk.NewRun{IdempotencyKey: key}
	t, _ := step["target"].(map[string]any)
	n.Target.APIVersion, _ = t["apiVersion"].(string)
	n.Target.Kind, _ = t["kind"].(string)
	n.Target.Name, _ = t["name"].(string)
	n.Action, _ = step["action"].(string)
	n.Inputs, _ = step["inputs"].(map[string]any)
	n.Timeout = time.Duration(count(step["timeoutMs"])) * time.Millisecond
	return n
}

func retriesOf(step map[string]any, cheat bool) int {
	if cheat {
		return 1
	}
	return count(step["retries"])
}

func count(v any) int {
	n, _ := v.(json.Number)
	i, _ := n.Int64()
	return int(i)
}

// calls names the calls of an object from spec.test.steps, or from
// spec.test.calls when it is given, each {target, apiVersion, kind, name, action,
// retry, timeoutMs, field}.
func calls(_ context.Context, o sdk.Object) ([]sdk.StaticCall, error) {
	t, _ := o.Spec["test"].(map[string]any)
	var out []sdk.StaticCall
	if list, ok := t["calls"].([]any); ok {
		for _, c := range list {
			m, _ := c.(map[string]any)
			sc := sdk.StaticCall{}
			sc.Target, _ = m["target"].(string)
			sc.APIVersion, _ = m["apiVersion"].(string)
			sc.Kind, _ = m["kind"].(string)
			sc.Name, _ = m["name"].(string)
			sc.Action, _ = m["action"].(string)
			sc.Retry, _ = m["retry"].(bool)
			sc.TimeoutMs = int64(count(m["timeoutMs"]))
			sc.Field, _ = m["field"].(string)
			out = append(out, sc)
		}
		return out, nil
	}
	steps, _ := t["steps"].([]any)
	for _, s := range steps {
		step, _ := s.(map[string]any)
		target, _ := step["target"].(map[string]any)
		sc := sdk.StaticCall{Retry: count(step["retries"]) > 0}
		sc.APIVersion, _ = target["apiVersion"].(string)
		sc.Kind, _ = target["kind"].(string)
		sc.Name, _ = target["name"].(string)
		sc.Action, _ = step["action"].(string)
		if sc.Kind == "" {
			return nil, errors.New("a step without a target")
		}
		out = append(out, sc)
	}
	return out, nil
}

// keepCheckpoint does what the behavior checkpoint says.
func keepCheckpoint(ctx context.Context, r, old *sdk.Request) (*sdk.Result, error) {
	values, err := resolveAll(ctx, r)
	if err != nil {
		return nil, err
	}
	cp, _ := r.Inputs["checkpoint"].(map[string]any)
	if cp == nil {
		cp = map[string]any{"value": strings.Join(values, ",")}
	}
	keeper := r
	if r.Inputs["stale"] == true {
		if old == nil {
			return nil, &sdk.Error{Code: sdk.CodeInvalidInput, Reason: "NoPreviousRun", Message: "no previous run"}
		}
		keeper = old
	}
	if err := keeper.SaveCheckpoint(ctx, cp); err != nil {
		return refused(err)
	}
	return &sdk.Result{Outputs: map[string]any{}}, nil
}

// flaky does what the behavior flaky says.
func flaky(r *sdk.Request) (*sdk.Result, error) {
	file, _ := r.Inputs["file"].(string)
	f, err := os.OpenFile(file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600) //nolint:gosec // the test names the file
	if err != nil {
		return nil, err
	}
	if _, err := f.WriteString("run\n"); err != nil {
		return nil, errors.Join(err, f.Close())
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(file) //nolint:gosec // the test names the file
	if err != nil {
		return nil, err
	}
	n := strings.Count(string(data), "\n")
	if n < count(r.Inputs["succeedAt"]) {
		return nil, &sdk.Error{Code: sdk.CodeInternalError, Reason: "Flaky", Message: fmt.Sprintf("failed on line %d", n)}
	}
	return &sdk.Result{Outputs: map[string]any{"lines": json.Number(fmt.Sprint(n))}}, nil
}
