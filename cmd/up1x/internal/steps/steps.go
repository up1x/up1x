// Package steps reads, for the clients of the kernel, the Runs below another one: the
// steps of an orchestrator, such as a Workflow, the calls of a Composition, and what these
// run in turn.
package steps

import (
	"context"
	"errors"
	"slices"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/run"
)

// Run is a Run as the API gives it.
type Run struct {
	APIVersion string          `json:"apiVersion"`
	Kind       string          `json:"kind"`
	Metadata   object.Meta     `json:"metadata"`
	Spec       kinds.RunSpec   `json:"spec"`
	Status     kinds.RunStatus `json:"status"`
}

// Call calls a method of the API.
type Call func(ctx context.Context, method string, params, result any) error

// notEnded selects the Runs that have not ended.
const notEnded = "status.phase!=Succeeded,status.phase!=Failed,status.phase!=Cancelled,status.phase!=Denied," +
	"status.phase!=Expired,status.phase!=Stale,status.phase!=Compensated"

// hasEnded selects the Runs that ended.
const hasEnded = "status.phase!=Pending,status.phase!=AwaitingInput,status.phase!=Running,status.phase!=Unknown"

// Has reports whether r runs others below it.
func Has(r Run) bool { return r.Status.Orchestrator || r.Status.Composition }

// Open returns the Runs below r, at any depth, that have not ended, in the order they were
// made, each before those below it. It reports whether they all await an answer, so
// that nothing of r goes on until somebody gives one. What the caller may not list is left
// out, and r then counts as going on.
func Open(ctx context.Context, call Call, r Run) (open []Run, rests bool, err error) {
	if !Has(r) {
		return nil, false, nil
	}
	children, err := childrenOf(ctx, call, r.Metadata.Name, notEnded)
	if err != nil {
		return nil, false, err
	}
	// Those that rest, and whether they are all.
	var resting []string
	rests = len(children) > 0
	for _, c := range children {
		open = append(open, c)
		rest := c.Status.Phase == kinds.PhaseAwaitingInput
		if !rest {
			var below []Run
			if below, rest, err = Open(ctx, call, c); err != nil {
				return nil, false, err
			}
			open = append(open, below...)
		}
		rests = rests && rest
		if rest {
			resting = append(resting, c.Metadata.Name)
		}
	}
	// A Composition makes its calls one after the other. An orchestrator goes on by itself
	// while it is invoked, once a time comes, and once a Run it waits for ended.
	if w := r.Status.Waiting; r.Status.Orchestrator {
		rests = rests && w != nil && w.WakeAt == "" &&
			!slices.ContainsFunc(w.Runs, func(name string) bool { return !slices.Contains(resting, name) })
	}
	return open, rests, nil
}

// Ended gives each Run below others once it ended. Its zero value has given none.
type Ended struct {
	given map[string]bool
	// read is the version of each Run with steps as those that ended were read last.
	read map[string]string
}

// Below returns the Runs below r, as it is now, that ended and that e has not given yet, in
// the order they were made, each after those below it. Those below a Run that has not ended
// are only found by asking about that one. An orchestrator and a Composition change with each
// step that ends, so that nothing is read while r is the same.
func (e *Ended) Below(ctx context.Context, call Call, r Run) ([]Run, error) {
	name, version := r.Metadata.Name, r.Metadata.ResourceVersion
	if !Has(r) || version != "" && e.read[name] == version {
		return nil, nil
	}
	children, err := childrenOf(ctx, call, name, hasEnded)
	if err != nil {
		return nil, err
	}
	children = slices.DeleteFunc(children, noStep)
	if e.given == nil {
		e.given, e.read = map[string]bool{}, map[string]string{}
	}
	var out []Run
	for _, c := range children {
		if e.given[c.Metadata.Name] {
			continue
		}
		below, err := e.Below(ctx, call, c)
		if err != nil {
			return nil, err
		}
		out = append(append(out, below...), c)
		e.given[c.Metadata.Name] = true
	}
	e.read[name] = version
	return out, nil
}

// noStep reports whether r, a child Run, reads a Secret for its parent and is no step of it.
func noStep(r Run) bool { return r.Metadata.Labels[run.LabelResolvesFor] != "" }

// Of returns the steps of the Run r, in the order they were made, or none when the caller may
// not list Runs.
func Of(ctx context.Context, call Call, r Run) ([]Run, error) {
	if !Has(r) {
		return nil, nil
	}
	children, err := childrenOf(ctx, call, r.Metadata.Name, "")
	return slices.DeleteFunc(children, noStep), err
}

// childrenOf returns the child Runs of the Run named parent that fields selects, in the
// order they were made, or none when the caller may not list Runs.
func childrenOf(ctx context.Context, call Call, parent, fields string) ([]Run, error) {
	runs, err := List(ctx, call, run.LabelChildOf+"="+parent, fields)
	if Refused(err) {
		return nil, nil
	}
	return runs, err
}

// List returns the Runs that labels and fields select, in the order they were made.
func List(ctx context.Context, call Call, labels, fields string) ([]Run, error) {
	p := api.ListParams{APIVersion: kinds.APIVersion, Kind: kinds.Run, LabelSelector: labels, FieldSelector: fields}
	var all []Run
	for {
		var page struct {
			Items           []Run  `json:"items"`
			ResourceVersion string `json:"resourceVersion"`
			Continue        string `json:"continue"`
		}
		if err := call(ctx, api.MethodList, p, &page); err != nil {
			return nil, err
		}
		all = append(all, page.Items...)
		if page.Continue == "" {
			return all, nil
		}
		p.Continue = page.Continue
	}
}

// Refused reports whether err says that the caller has no right to what it asked for.
func Refused(err error) bool {
	je, ok := errors.AsType[*jsonrpc.Error](err)
	return ok && je.Code == jsonrpc.CodeDenied
}
