// Package steps reads, for the clients of the kernel, the Runs below another one: the
// steps of an orchestrator, such as a Workflow, or of a Composition, and what these
// run in turn.
package steps

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"unicode/utf8"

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
	// Behind is what the function Behind gives, for a Run that Open returned.
	Behind []string `json:"-"`
}

// Title returns the target and the action of r, after the name of the step that it is.
func Title(r Run) string {
	title := r.Spec.Target.Kind + "/" + r.Spec.Target.Name + " " + r.Spec.Action
	if step := r.Metadata.Labels[run.LabelStep]; step != "" {
		return step + ": " + title
	}
	return title
}

// Call calls a method of the API.
type Call func(ctx context.Context, method string, params, result any) error

// LogEnd returns the end of text, a log, of most bytes at most: whole lines, or of one line
// that takes more, whole characters.
func LogEnd(text []byte, most int) []byte {
	cut := len(text) - most
	if cut <= 0 {
		return text
	}
	// A line may begin right at the cut.
	if i := bytes.IndexByte(text[cut-1:len(text)-1], '\n'); i >= 0 {
		return text[cut+i:]
	}
	for cut < len(text) && !utf8.RuneStart(text[cut]) {
		cut++
	}
	return text[cut:]
}

// notEnded selects the Runs that have not ended.
const notEnded = "status.phase!=Succeeded,status.phase!=Failed,status.phase!=Cancelled,status.phase!=Denied," +
	"status.phase!=Expired,status.phase!=Stale,status.phase!=Compensated"

// hasEnded selects the Runs that ended.
const hasEnded = "status.phase!=Pending,status.phase!=AwaitingInput,status.phase!=Running,status.phase!=Unknown"

// Has reports whether r runs others below it.
func Has(r Run) bool { return r.Status.Orchestrator || r.Status.Composition }

// Open returns the Runs below r, at any depth, that have not ended, in the order they were
// made, each before those below it. It reports whether they all await an answer, or wait
// Behind a Run that does, so that nothing of r goes on until somebody gives one. What the
// caller may not list is left out, and r then counts as going on.
func Open(ctx context.Context, call Call, r Run) (open []Run, rests bool, err error) {
	return openBelow(ctx, call, r, []string{r.Metadata.Name})
}

// Behind returns the names of the Runs whose answers r waits for, as the Run that has the
// lease r waits for does not go on without them. It returns none when that one goes on, or
// when the caller may not read enough to know.
func Behind(ctx context.Context, call Call, r Run) ([]string, error) {
	return behind(ctx, call, r, []string{r.Metadata.Name})
}

// behind is Behind for a Run that was come to from the Runs named path. Two that wait for
// each other wait for no answer.
func behind(ctx context.Context, call Call, r Run, path []string) ([]string, error) {
	name := run.WaitsForRun(r.Status)
	if name == "" || slices.Contains(path, name) {
		return nil, nil
	}
	var holder Run
	err := call(ctx, api.MethodGet, api.GetParams{APIVersion: kinds.APIVersion, Kind: kinds.Run, Name: name}, &holder)
	if je, ok := errors.AsType[*jsonrpc.Error](err); ok && (je.Code == jsonrpc.CodeDenied || je.Code == jsonrpc.CodeNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if holder.Status.Phase == kinds.PhaseAwaitingInput {
		return []string{name}, nil
	}
	open, rests, err := openBelow(ctx, call, holder, append(slices.Clip(path), name))
	if err != nil || !rests {
		return nil, err
	}
	var asks []string
	for _, step := range open {
		names := step.Behind
		if step.Status.Phase == kinds.PhaseAwaitingInput {
			names = []string{step.Metadata.Name}
		}
		for _, n := range names {
			if !slices.Contains(asks, n) {
				asks = append(asks, n)
			}
		}
	}
	return asks, nil
}

// openBelow is Open for a Run that was come to from the Runs named path, itself the last.
func openBelow(ctx context.Context, call Call, r Run, path []string) (open []Run, rests bool, err error) {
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
		if c.Behind, err = behind(ctx, call, c, path); err != nil {
			return nil, false, err
		}
		open = append(open, c)
		rest := c.Status.Phase == kinds.PhaseAwaitingInput || len(c.Behind) > 0
		if !rest {
			var below []Run
			if below, rest, err = openBelow(ctx, call, c, append(slices.Clip(path), c.Metadata.Name)); err != nil {
				return nil, false, err
			}
			open = append(open, below...)
		}
		rests = rests && rest
		if rest {
			resting = append(resting, c.Metadata.Name)
		}
	}
	// A Composition runs its steps one after the other. An orchestrator goes on by itself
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
// step that ends, so that nothing is read while r is the same. With an error it returns those
// that it found until then, which it does not give again.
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
	e.init()
	var out []Run
	for _, c := range children {
		if e.given[c.Metadata.Name] {
			continue
		}
		below, err := e.Below(ctx, call, c)
		if out = append(out, below...); err != nil {
			return out, err
		}
		out = append(out, c)
		e.given[c.Metadata.Name] = true
	}
	e.read[name] = version
	return out, nil
}

// Skip makes e not give the Run named name, nor any below it.
func (e *Ended) Skip(name string) {
	e.init()
	e.given[name] = true
}

func (e *Ended) init() {
	if e.given == nil {
		e.given, e.read = map[string]bool{}, map[string]string{}
	}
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

// Caused returns the Runs that follow from r, which has ended: the converges of the objects
// that read what r, or a Run below it, gave. It reports whether these are all, as the kernel
// makes them a moment after the end of r. What the caller may not list is left out.
func Caused(ctx context.Context, call Call, r Run) (caused []Run, all bool, err error) {
	if r.Metadata.Labels[run.LabelSettle] != "" {
		return nil, false, nil
	}
	if caused, err = List(ctx, call, run.LabelCausedBy+"="+r.Metadata.Name, ""); err != nil {
		if Refused(err) {
			return nil, true, nil
		}
		return nil, false, err
	}
	below, err := Of(ctx, call, r)
	if err != nil {
		return nil, false, err
	}
	for _, b := range below {
		if !b.Status.Phase.Final() {
			continue // r was cancelled, and ends without it.
		}
		more, all, err := Caused(ctx, call, b)
		if err != nil || !all {
			return nil, false, err
		}
		caused = append(caused, more...)
	}
	return caused, true, nil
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
