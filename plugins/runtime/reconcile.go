package runtime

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

// The reasons of a Service that is suspended: its program is stopped, or runs all
// the same, as someone started it outside up1x.
const (
	reasonSuspended = "Suspended"
	reasonStillRuns = "RunningWhileSuspended"
)

// isObserved says whether up1x only reads what o describes.
func isObserved(o *sdk.Object) bool {
	annotations, _ := o.Metadata["annotations"].(map[string]any)
	return annotations["up1x.dev/ownership"] == "observed"
}

// isHeld says whether o is no concern of its controller now: a Run removes
// it, or is about to, or the kernel says that its spec does not render, or
// waits for what it reads, and takes that back itself.
func isHeld(o *sdk.Object) bool {
	reason := readyOf(o.Status)["reason"]
	return o.Metadata["deletionTimestamp"] != nil || o.Status["deletionRequested"] != nil || reason == "RefsNotReady" || reason == "RenderFailed"
}

// resourceReconcile returns the controller of the networks or volumes
// (what), which writes the condition Ready and the outputs, and never asks
// for a Run. No Run gives an observed one outputs, so it has them only while
// it is there: what refers to one waits for them. A managed one, which is
// left alone as a Service is, keeps those of its converge.
func (p *plugin) resourceReconcile(what string) sdk.ReconcileFunc {
	return func(ctx context.Context, o sdk.Object) error {
		if isHeld(&o) || !isObserved(&o) && !converged(&o) {
			return nil
		}
		name := dockerName(&o)
		r, err := find(ctx, p.docker, what, name)
		value, reason := "True", "Found"
		var outputs map[string]any
		if !isObserved(&o) {
			outputs = mapOf(o.Status["outputs"])
		}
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
// Ready, and the outputs of a container. Whose mark it carries is left to
// the Run it asks for. A program that is gone, or that stopped though its
// restart policy would have run it again, asks for a Run of apply on behalf
// of o. The
// controller leaves o alone while it is being removed, while its spec does not
// render or waits for what it reads, while the converge of its spec has not succeeded, and
// after its converge failed: the next apply tries again then. An observed object has no converge: it is always
// read, and never repaired. One that is suspended is never repaired either, nor
// stopped when it runs all the same.
func (p *plugin) serviceReconcile(ctx context.Context, o sdk.Object) error {
	if isHeld(&o) {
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
	if isSuspended(&o) && !isObserved(&o) {
		seen = seen.suspended()
	}
	if seen.outputs == nil && (!isObserved(&o) || seen.reason != containerMissing) {
		seen.outputs = mapOf(o.Status["outputs"])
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
		return p.containerState(ctx, o)
	}
}

// suspended returns o as seen of a Service that is suspended.
func (o observed) suspended() observed {
	runs := o.ready || o.pid != 0 || slices.Contains([]string{"Restarting", "Starting", "Unhealthy"}, o.reason)
	o.ready, o.repair, o.reason = false, false, reasonSuspended
	if runs {
		o.reason = reasonStillRuns
	}
	return o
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
	delete(out, "outputs")
	if o.outputs != nil {
		out["outputs"] = o.outputs
	}
	prev := readyOf(st)
	same := prev["status"] == value && prev["reason"] == o.reason && maps.Equal(mapOf(st["outputs"]), o.outputs)
	for _, k := range []string{"state", "pid", "restarts"} {
		same = same && fmt.Sprint(st[k]) == fmt.Sprint(out[k])
	}
	if same {
		return nil
	}
	return out
}

// containerMissing is the reason of a Service without its container.
const containerMissing = "ContainerMissing"

// containerState reads the container of o: the one its last apply ran, whose name
// holds the scope of the Store and so is not known outside a Run, or, when an
// observed Service has none such, the one of its name. One that another tool made
// under the name gives a managed Service no outputs: its next converge refuses it.
func (p *plugin) containerState(ctx context.Context, o *sdk.Object) (observed, error) {
	name, _ := mapOf(o.Status["outputs"])["host"].(string)
	var c *resource
	var err error
	if name != "" {
		c, err = find(ctx, p.docker, "container", name)
	}
	if err == nil && c == nil && isObserved(o) {
		name = o.Name()
		c, err = find(ctx, p.docker, "container", name)
	}
	if err != nil {
		return observed{}, err
	}
	if c == nil {
		return observed{reason: containerMissing, repair: true}, nil
	}
	var seen observed
	if isObserved(o) || marked(c, "container", name) == nil {
		seen.outputs = serviceResult(name, c.ID).Outputs
	}
	switch {
	case c.State.Restarting:
		// Docker runs it again itself.
		seen.reason = "Restarting"
	case !c.State.Running && restarts(c):
		seen.reason, seen.repair = "ContainerStopped", true
	case !c.State.Running:
		seen.reason = "ContainerExited"
	case c.State.Health != nil && c.State.Health.Status == "starting":
		seen.reason = "Starting"
	case c.State.Health != nil && c.State.Health.Status == "unhealthy":
		seen.reason = "Unhealthy"
	default:
		seen.ready, seen.reason = true, "Running"
	}
	return seen, nil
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
