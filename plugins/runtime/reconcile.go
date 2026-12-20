package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/up1x/up1x/sdk"
)

// kernelStatus are the members of a status that only the kernel writes.
var kernelStatus = []string{"results", "convergedGeneration", "ownership", "deletionRequested"}

// kernelConditions are the conditions that only the kernel writes.
var kernelConditions = []string{"DeletionBlocked", "PruneDenied", "PruneRejected"}

// isObserved says whether up1x only reads what o describes.
func isObserved(o *sdk.Object) bool { return o.Metadata["ownership"] == "observed" }

// resourceReconcile returns the controller of the networks or volumes (what)
// that were made outside up1x. No Run gives those outputs, so it writes
// them while the resource is there: what refers to one waits for them. It
// leaves the managed ones alone.
func (p *plugin) resourceReconcile(what string) sdk.ReconcileFunc {
	return func(ctx context.Context, o sdk.Object) error {
		if !isObserved(&o) {
			return nil
		}
		name := dockerName(&o)
		r, err := find(ctx, p.docker, what, name)
		value, reason := "True", "Found"
		var outputs map[string]any
		e, _ := errors.AsType[*sdk.Error](err)
		switch {
		case e != nil && e.Reason == "DockerMissing":
			// Not an error, which would be tried and logged every 30s.
			value, reason = "False", e.Reason
		case err != nil:
			return err
		case r == nil:
			value, reason = "False", o.Kind+"Missing"
		default:
			outputs = map[string]any{"name": name}
		}
		prev := readyOf(o.Status)
		if prev["status"] == value && prev["reason"] == reason && mapOf(o.Status["outputs"])["name"] == outputs["name"] {
			return nil
		}
		st := withReady(o.Status, value, reason)
		delete(st, "outputs")
		if outputs != nil {
			st["outputs"] = outputs
		}
		_, err = p.setStatus(ctx, o.Ref(), st)
		return err
	}
}

// serviceReconcile reads what runs the Service o and writes the condition
// Ready. Whose mark it carries is left to the Run it asks for. A program
// that is gone, or that stopped though its restart policy would have run it
// again, asks for a Run of apply on behalf of o. The
// controller leaves o alone while it is being removed, while the converge
// of its spec has not succeeded, and after its converge failed: the next
// apply tries again then. An observed object has no converge: it is always
// read, and never repaired.
func (p *plugin) serviceReconcile(ctx context.Context, o sdk.Object) error {
	if o.Metadata["deletionTimestamp"] != nil || o.Status["deletionRequested"] != nil {
		return nil
	}
	if isObserved(&o) {
		if was, _ := placeOf(o.Status); was == "" && o.Spec["backend"] != backendDocker {
			// No apply noted the name of its unit.
			return nil
		}
	} else if !converged(&o) {
		return nil
	}
	seen, err := p.observe(ctx, &o)
	if err != nil {
		return err
	}
	if st := seen.status(o.Status); st != nil {
		if _, err := p.setStatus(ctx, o.Ref(), st); err != nil {
			return err
		}
	}
	if !seen.repair || isObserved(&o) {
		return nil
	}
	_, err = p.createRun(ctx, sdk.NewRun{Target: o.Ref(), Action: "apply", OnBehalfOf: "service.runtime.up1x.dev/" + o.Name()})
	if e, ok := errors.AsType[*sdk.Error](err); ok && e.Reason == "ConvergePending" {
		// The converge of a new spec runs the program anyway.
		return nil
	}
	return err
}

// converged says whether the last converge of o succeeded, and was that of
// its spec.
func converged(o *sdk.Object) bool {
	done, ok := number(o.Status["convergedGeneration"])
	gen, _ := number(o.Metadata["generation"])
	return ok && gen <= done && readyOf(o.Status)["reason"] != "ConvergeFailed"
}

// observe reads what runs o, where its last apply put it.
func (p *plugin) observe(ctx context.Context, o *sdk.Object) (observed, error) {
	switch backend, system := placeOf(o.Status); backend {
	case backendProcess:
		return p.procs.state(o.Name()), nil
	case backendLaunchd, backendSystemd:
		name, _ := o.Status["unit"].(string)
		u := unit{backend, system, name}
		seen, err := p.unitState(ctx, u)
		restart, _ := o.Spec["restart"].(string)
		seen.repair = repairs(u, seen, restart)
		return seen, err
	default:
		return p.containerState(ctx, o.Name())
	}
}

// status returns st with what was seen, or nil when it holds that already.
func (o observed) status(st map[string]any) map[string]any {
	value := "False"
	if o.ready {
		value = "True"
	}
	out := withReady(st, value, o.reason)
	for k, v := range map[string]any{"state": o.detail, "pid": o.pid, "restarts": o.restarts} {
		out[k] = v
		if v == "" || v == 0 {
			delete(out, k)
		}
	}
	prev := readyOf(st)
	same := prev["status"] == value && prev["reason"] == o.reason
	for _, k := range []string{"state", "pid", "restarts"} {
		same = same && fmt.Sprint(st[k]) == fmt.Sprint(out[k])
	}
	if same {
		return nil
	}
	return out
}

// containerState reads the container name.
func (p *plugin) containerState(ctx context.Context, name string) (observed, error) {
	c, err := find(ctx, p.docker, "container", name)
	if err != nil {
		return observed{}, err
	}
	var o observed
	switch {
	case c == nil:
		o.reason, o.repair = "ContainerMissing", true
	case c.State.Restarting:
		// Docker runs it again itself.
		o.reason = "Restarting"
	case !c.State.Running && restarts(c):
		o.reason, o.repair = "ContainerStopped", true
	case !c.State.Running:
		o.reason = "ContainerExited"
	case c.State.Health != nil && c.State.Health.Status == "starting":
		o.reason = "Starting"
	case c.State.Health != nil && c.State.Health.Status == "unhealthy":
		o.reason = "Unhealthy"
	default:
		o.ready, o.reason = true, "Running"
	}
	return o, nil
}

// restarts says whether the restart policy of the stopped container c
// would have run it again: always, or on-failure after a failure. A
// container that ended by itself under the policy no stays stopped.
func restarts(c *resource) bool {
	switch c.HostConfig.RestartPolicy.Name {
	case "always", "unless-stopped":
		return true
	case "on-failure":
		return c.State.ExitCode != 0
	default:
		return false
	}
}

// number reads a number of an object as the SDK decodes it.
func number(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	}
	return 0, false
}

// readyOf returns the condition Ready of status, or nil.
func readyOf(status map[string]any) map[string]any {
	conds, _ := status["conditions"].([]any)
	for _, c := range conds {
		if m := mapOf(c); m["type"] == "Ready" {
			return m
		}
	}
	return nil
}

// withReady returns status with the condition Ready set, less what only
// the kernel writes, which it keeps itself.
func withReady(status map[string]any, value, reason string) map[string]any {
	out := maps.Clone(status)
	if out == nil {
		out = map[string]any{}
	}
	for _, k := range kernelStatus {
		delete(out, k)
	}
	conds := []any{map[string]any{"type": "Ready", "status": value, "reason": reason}}
	old, _ := status["conditions"].([]any)
	for _, c := range old {
		if t, _ := mapOf(c)["type"].(string); t != "Ready" && !slices.Contains(kernelConditions, t) {
			conds = append(conds, c)
		}
	}
	out["conditions"] = conds
	return out
}
