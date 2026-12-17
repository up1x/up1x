package main

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"

	"github.com/up1x/up1x/sdk"
)

// kernelStatus are the members of a status that only the kernel writes.
var kernelStatus = []string{"results", "convergedGeneration", "ownership", "deletionRequested"}

// kernelConditions are the conditions that only the kernel writes.
var kernelConditions = []string{"DeletionBlocked", "PruneDenied", "PruneRejected"}

// serviceReconcile reads the container of the Service o and writes the
// condition Ready. Whose mark it carries is left to the Run it asks for.
// A container that is gone, or that stopped though its restart policy
// would have run it again, asks for a Run of apply on behalf of o. The
// controller leaves o alone while it is being removed, while the converge
// of its spec has not succeeded, and after its converge failed: the next
// apply tries again then.
func (p *plugin) serviceReconcile(ctx context.Context, o sdk.Object) error {
	if o.Metadata["deletionTimestamp"] != nil || o.Status["deletionRequested"] != nil {
		return nil
	}
	converged, ok := number(o.Status["convergedGeneration"])
	if gen, _ := number(o.Metadata["generation"]); !ok || gen > converged {
		return nil
	}
	if readyOf(o.Status)["reason"] == "ConvergeFailed" {
		return nil
	}
	c, err := find(ctx, p.docker, "container", o.Name())
	if err != nil {
		return err
	}
	status, reason, repair := "False", "", false
	switch {
	case c == nil:
		reason, repair = "ContainerMissing", true
	case c.State.Restarting:
		// Docker runs it again itself.
		reason = "Restarting"
	case !c.State.Running && restarts(c):
		reason, repair = "ContainerStopped", true
	case !c.State.Running:
		reason = "ContainerExited"
	case c.State.Health != nil && c.State.Health.Status == "starting":
		reason = "Starting"
	case c.State.Health != nil && c.State.Health.Status == "unhealthy":
		reason = "Unhealthy"
	default:
		status, reason = "True", "Running"
	}
	if prev := readyOf(o.Status); prev["status"] != status || prev["reason"] != reason {
		if _, err := p.setStatus(ctx, o.Ref(), withReady(o.Status, status, reason)); err != nil {
			return err
		}
	}
	if !repair {
		return nil
	}
	_, err = p.createRun(ctx, sdk.NewRun{Target: o.Ref(), Action: "apply", OnBehalfOf: "service/" + o.Name()})
	if e, ok := errors.AsType[*sdk.Error](err); ok && e.Reason == "ConvergePending" {
		// The converge of a new spec runs the container anyway.
		return nil
	}
	return err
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
