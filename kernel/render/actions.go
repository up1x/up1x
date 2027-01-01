package render

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/schema"
)

// selfValue returns the object obj with the effective spec spec, in the
// shape the conditions of traitsWhen read it.
func selfValue(meta map[string]any, apiVersion, kind string, spec map[string]any) map[string]any {
	return map[string]any{"apiVersion": apiVersion, "kind": kind, "metadata": meta, "spec": spec}
}

// metadataValue returns the metadata of the object as self has it: its name
// and UID.
func (p *Prepared) metadataValue() map[string]any {
	meta := p.in.Object.Metadata
	return map[string]any{"name": meta.Name, "uid": meta.UID}
}

// actions derives the effective traits, timeout, logs and inputs schema of
// each action of the kind for the effective spec of res.
func (p *Prepared) actions(ctx context.Context, res *Result) error {
	k := p.kind
	if len(k.Spec.Actions) == 0 {
		return nil
	}
	obj := p.in.Object
	self := selfValue(p.metadataValue(), obj.APIVersion, obj.Kind, res.Spec)
	res.Actions = map[string]Action{}
	var ps problems
	for i := range k.Spec.Actions {
		a := &k.Spec.Actions[i]
		traits, claim, err := p.traits(ctx, res, a, self)
		if err != nil {
			ps.add("/spec", "%v", err)
			continue
		}
		out := Action{Traits: traits, Assumed: traits.Assumed, IdempotentAssumed: traits.IdempotentAssumed, Claim: claim, Agentic: k.Agentic(a.Name), CallsUnknown: p.callsUnknown(ctx, res, a), CallerDir: p.callerDir(ctx, res, a)}
		timeout, err := timeoutOf(a, res.Spec)
		if err != nil {
			at := "/spec"
			if a.TimeoutFrom != nil {
				at = specPointer(a.TimeoutFrom.Path)
			}
			ps.add(at, "%v", err)
		} else if a.Orchestrates {
			// Its timeoutFrom, when set, bounds the whole Run; its
			// timeout one invoke.
			if _, empty := emptyField(res.Spec, fromPath(a)); !empty {
				out.TotalTimeoutMs = timeout.Milliseconds()
			}
			if timeout, err = a.TimeoutOrDefault(); err != nil {
				ps.add("/spec", "%v", err)
			}
		}
		out.TimeoutMs = timeout.Milliseconds()
		if out.Logs, err = logsOf(a, res.Spec); err != nil {
			ps.add(specPointer(a.LogsFrom.Path), "%v", err)
		}
		if a.InputsFrom != nil {
			doc, compiled, err := inputsOf(a, res.Spec)
			if err != nil {
				ps.add(specPointer(a.InputsFrom.Path), "%v", err)
			} else if doc != nil {
				out.Inputs = doc
				if res.inputs == nil {
					res.inputs = map[string]*schema.Schema{}
				}
				res.inputs[a.Name] = compiled
			}
		}
		res.Actions[a.Name] = out
	}
	if p.left() {
		// A field that the kind reads otherwise by now counts as one that is not set.
		return nil
	}
	return ps.err()
}

// traits returns the effective traits of the action a for self and, for one with steps, its
// Action.Claim: the same of what its Definition writes alone. Of a child that is left, each
// traitsWhen counts as holding when one cannot be told from what is stored.
func (p *Prepared) traits(ctx context.Context, res *Result, a *kinds.Action, self map[string]any) (traits, claim kinds.Traits, err error) {
	heavier := func(base kinds.Traits) (kinds.Traits, error) {
		t, err := p.kind.Traits(a.Name, base, self)
		if err != nil && p.left() {
			return p.kind.MostTraits(a.Name, base), nil
		}
		return t, err
	}
	if claim, err = heavier(a.Traits.Complete()); err != nil {
		return claim, claim, err
	}
	if comp := p.kind.Composition(); comp != nil && !a.Orchestrates {
		traits, err = heavier(p.composedTraits(ctx, res, comp, a, claim))
		return traits, claim, err
	}
	if a.Orchestrates {
		traits, err = heavier(orchestratedTraits(res, a))
		return traits, kinds.Traits{}, err
	}
	return claim, kinds.Traits{}, nil
}

// fromPath returns the path of the timeoutFrom of a, or "" without one.
func fromPath(a *kinds.Action) string {
	if a.TimeoutFrom == nil {
		return ""
	}
	return a.TimeoutFrom.Path
}

// specPointer returns the JSON Pointer of the field that path, such as
// spec.timeout, names within the object.
func specPointer(path string) string {
	names, ok := kinds.SpecPath(path)
	if !ok {
		return "/spec"
	}
	ptr := "/spec"
	for _, n := range names {
		ptr = appendToken(ptr, n)
	}
	return ptr
}

// emptyField reports whether the field of the spec at path is not set: it
// is missing, null or an empty string.
func emptyField(spec map[string]any, path string) (any, bool) {
	v, ok := kinds.SpecField(spec, path)
	if !ok || v == nil || v == "" {
		return nil, true
	}
	return v, false
}

// timeoutOf returns the timeout of the action a for the effective spec:
// the duration in the field that timeoutFrom names, which may not be
// longer than its max, or the timeout of the action when the field is not
// set.
func timeoutOf(a *kinds.Action, spec map[string]any) (time.Duration, error) {
	def, err := a.TimeoutOrDefault()
	if err != nil {
		return 0, err
	}
	if a.TimeoutFrom == nil {
		return def, nil
	}
	v, empty := emptyField(spec, a.TimeoutFrom.Path)
	if empty {
		return def, nil
	}
	s, ok := v.(string)
	if !ok {
		return def, fmt.Errorf("%s gives the timeout of action %s, so it is a duration such as 10m", a.TimeoutFrom.Path, a.Name)
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return def, fmt.Errorf("%s is %q, not a duration such as 10m or 1h30m", a.TimeoutFrom.Path, s)
	}
	limit, err := time.ParseDuration(a.TimeoutFrom.Max)
	if err == nil && d > limit {
		return def, fmt.Errorf("%s is %s, longer than %s, the longest timeout of action %s", a.TimeoutFrom.Path, s, a.TimeoutFrom.Max, a.Name)
	}
	return d, nil
}

// logsOf returns whether a Run of the action a for the effective spec
// keeps its log: the logs of the action, or the mode in the field that
// logsFrom names when the field is set. A field never makes the ephemeral
// logs of an action stored.
func logsOf(a *kinds.Action, spec map[string]any) (kinds.Logs, error) {
	logs := a.LogsOrDefault()
	if a.LogsFrom == nil || logs == kinds.LogsEphemeral {
		return logs, nil
	}
	v, empty := emptyField(spec, a.LogsFrom.Path)
	if empty {
		return logs, nil
	}
	switch v {
	case string(kinds.LogsStored):
		return kinds.LogsStored, nil
	case string(kinds.LogsEphemeral):
		return kinds.LogsEphemeral, nil
	}
	return logs, fmt.Errorf("%s is %v; the logs of action %s are %s or %s", a.LogsFrom.Path, v, a.Name, kinds.LogsStored, kinds.LogsEphemeral)
}

// inputsOf compiles the JSON Schema of the inputs of the action a from the
// field that inputsFrom names. It returns no schema when the field is not
// set.
func inputsOf(a *kinds.Action, spec map[string]any) (map[string]any, *schema.Schema, error) {
	v, empty := emptyField(spec, a.InputsFrom.Path)
	if empty {
		return nil, nil, nil
	}
	doc, ok := v.(map[string]any)
	if !ok {
		return nil, nil, fmt.Errorf("%s holds the JSON Schema of the inputs of action %s, so it is an object", a.InputsFrom.Path, a.Name)
	}
	compiled, err := schema.Compile(doc)
	if err != nil {
		if se, ok := errors.AsType[*schema.Error](err); ok {
			return nil, nil, fmt.Errorf("%s is not a valid JSON Schema for the inputs of action %s: %s", a.InputsFrom.Path, a.Name, joinProblems(se.Problems))
		}
		return nil, nil, fmt.Errorf("%s: %w", a.InputsFrom.Path, err)
	}
	for _, u := range compiled.Uses("format") {
		if f, _ := u.Value.(string); f == "up1x-file" || f == "up1x-dir" {
			return nil, nil, fmt.Errorf("%s: format %s is not supported yet", a.InputsFrom.Path, f)
		}
	}
	return doc, compiled, nil
}

func joinProblems(ps []schema.Problem) string {
	return (&Error{Problems: ps}).Error()
}
