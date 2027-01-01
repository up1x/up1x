package kinds

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/up1x/up1x/kernel/object"
)

// DefaultTimeout bounds one invoke of an Action that sets no timeout.
const DefaultTimeout = 5 * time.Minute

// Concurrency says how many write Runs of an Action may run at once.
type Concurrency string

// Concurrency values.
const (
	ConcurrencyObject Concurrency = "object"
	ConcurrencyKind   Concurrency = "kind"
	ConcurrencyNone   Concurrency = "none"
)

// Logs says whether a Run's log and text outputs are stored.
type Logs string

// Logs values.
const (
	LogsStored    Logs = "stored"
	LogsEphemeral Logs = "ephemeral"
)

// Action is an operation of a kind. It is always invoked through a Run.
type Action struct {
	Name        string `json:"name"`
	Description string `json:"description,omitzero"`
	// Inputs is the JSON Schema of the Run inputs.
	Inputs map[string]any `json:"inputs,omitzero"`
	// InputsFrom takes the JSON Schema of the Run inputs from a field of
	// the object's spec instead.
	InputsFrom *FieldRef `json:"inputsFrom,omitzero"`
	// Outputs is the JSON Schema of the Run outputs, or, for an Action of a
	// Composition, a map from output names to ${...} expressions.
	Outputs map[string]any `json:"outputs,omitzero"`
	// Traits is nil when the Definition does not write traits at all.
	Traits      *Traits      `json:"traits,omitzero"`
	TraitsWhen  []TraitsWhen `json:"traitsWhen,omitzero"`
	Compensate  string       `json:"compensate,omitzero"`
	Timeout     string       `json:"timeout,omitzero"`
	TimeoutFrom *TimeoutFrom `json:"timeoutFrom,omitzero"`
	// MaxTimeout is the longest timeout that a step, or a plugin, may give a Run
	// of the Action in place of its own: see LongestTimeout.
	MaxTimeout  string      `json:"maxTimeout,omitzero"`
	Concurrency Concurrency `json:"concurrency,omitzero"`
	KeepResult  bool        `json:"keepResult,omitzero"`
	// Orchestrates marks an Action that runs other Actions as child Runs.
	Orchestrates bool `json:"orchestrates,omitzero"`
	// Agentic claims that the Action lets an AI model choose other Actions.
	Agentic bool `json:"agentic,omitzero"`
	Logs    Logs `json:"logs,omitzero"`
	// LogsFrom takes the logs setting from a field of the object's spec.
	LogsFrom    *FieldRef `json:"logsFrom,omitzero"`
	Interactive bool      `json:"interactive,omitzero"`
	// Steps are what an Action of a Composition does, run in the order written
	// unless they say otherwise, and Finally the steps that run once those ended,
	// however they did.
	Steps   []StepItem `json:"steps,omitzero"`
	Finally []StepItem `json:"finally,omitzero"`
	// StepsFrom, FinallyFrom and OutputsFrom take Steps, Finally and the outputs, a map from
	// names to ${...} expressions, from fields of the object's spec instead. Such an Action
	// orchestrates: each of its steps is judged as it comes.
	StepsFrom   *FieldRef `json:"stepsFrom,omitzero"`
	FinallyFrom *FieldRef `json:"finallyFrom,omitzero"`
	OutputsFrom *FieldRef `json:"outputsFrom,omitzero"`
}

// TraitsWhen makes an Action's traits heavier when When, a CEL expression
// over the target object, is true.
type TraitsWhen struct {
	When string `json:"when"`
	Set  Traits `json:"set"`
}

// TimeoutFrom takes an Action's timeout from a field of the object's spec,
// bounded by Max.
type TimeoutFrom struct {
	Path string `json:"path"`
	Max  string `json:"max"`
}

// FieldRef names a field of the spec of an object, such as spec.logs.
type FieldRef struct {
	Path string `json:"path"`
}

// SpecPath returns the names of the members on the way from the spec of an
// object to the field that path names, such as [logs] for spec.logs, and
// false when path is not written spec.<name>, maybe with more names after
// dots.
func SpecPath(path string) ([]string, bool) {
	rest, ok := strings.CutPrefix(path, "spec.")
	if !ok {
		return nil, false
	}
	names := strings.Split(rest, ".")
	if slices.Contains(names, "") {
		return nil, false
	}
	return names, true
}

// SpecField returns the value of the field at path in spec, and false when
// spec does not have it or path is not written as SpecPath reads it.
func SpecField(spec map[string]any, path string) (any, bool) {
	names, ok := SpecPath(path)
	if !ok {
		return nil, false
	}
	var v any = spec
	for _, n := range names {
		m, isMap := v.(map[string]any)
		if !isMap {
			return nil, false
		}
		if v, ok = m[n]; !ok {
			return nil, false
		}
	}
	return v, true
}

// StepItem is an item of the steps of an Action: a step, or with Parallel, and nothing else,
// several that run side by side.
type StepItem struct {
	Step     `json:",embed"`
	Parallel []Step `json:"parallel,omitzero"`
}

// Step is one step of an Action of a Composition: it runs Action on the object that
// Target names, as up1x run <target> <action> does.
type Step struct {
	// Name is what the steps after it read its phase and outputs by: steps.<name>.
	Name string `json:"name,omitzero"`
	// Target is written as ParseTarget reads it.
	Target string `json:"target,omitzero"`
	Action string `json:"action,omitzero"`
	// With holds the inputs of the Run.
	With map[string]any `json:"with,omitzero"`
	// When says whether the step runs: a bool, or a CEL expression that gives one.
	// Without it, the step runs.
	When any `json:"when,omitzero"`
	// Timeout is that of the Run, in place of the timeout of Action.
	Timeout string `json:"timeout,omitzero"`
	// Needs are the names of the steps that it runs after, in place of those of the item
	// written before it. Empty, it runs after none.
	Needs []string `json:"needs,omitzero"`
	// Retry runs it again when it fails.
	Retry *StepRetry `json:"retry,omitzero"`
	// ContinueOnError lets the others go on when it fails.
	ContinueOnError bool `json:"continueOnError,omitzero"`
	// Ask asks a person, in place of running an action. Only a step of a spec has it.
	Ask *StepAsk `json:"ask,omitzero"`
}

// StepAsk is the question of a step: its answer is steps.<name>.outputs.value.
type StepAsk struct {
	// Type is InputText or InputChoice.
	Type   string `json:"type"`
	Prompt string `json:"prompt"`
	// Options are what there is to choose from, for InputChoice.
	Options []string `json:"options,omitzero"`
}

// StepRetry says how often a step that fails runs again, at most, and how long after it
// ended.
type StepRetry struct {
	Max     int    `json:"max"`
	Backoff string `json:"backoff,omitzero"`
}

// PlacedStep is a step with its place among the others.
type PlacedStep struct {
	*Step
	// ID is its name, or step-<n> or finally-<n> without one, the nth of its list.
	ID string
	// Pointer is where its list has it, such as /2 or /2/parallel/0.
	Pointer string
	// Item is the index of the item of the list that it is, or is in with others.
	Item int
	// Finally tells that the list is that of finally.
	Finally bool
}

// PlaceSteps returns each step of the lists steps and finally, in the order written.
func PlaceSteps(steps, finally []StepItem) []PlacedStep {
	var out []PlacedStep
	for _, list := range []struct {
		items []StepItem
		id    string
	}{{steps, "step"}, {finally, "finally"}} {
		n := 0
		add := func(s *Step, item int, ptr string) {
			n++
			out = append(out, PlacedStep{Step: s, ID: cmp.Or(s.Name, fmt.Sprintf("%s-%d", list.id, n)), Pointer: ptr, Item: item, Finally: list.id == "finally"})
		}
		for i := range list.items {
			it, ptr := &list.items[i], fmt.Sprintf("/%d", i)
			if it.Parallel == nil {
				add(&it.Step, i, ptr)
			}
			for j := range it.Parallel {
				add(&it.Parallel[j], i, fmt.Sprintf("%s/parallel/%d", ptr, j))
			}
		}
	}
	return out
}

// StepTarget is what the target of a Step names: a child, a field of the spec, or an
// object by its kind and name.
type StepTarget struct {
	// Child is the id of a child of the Composition, for compose/<id>.
	Child string
	// Field is a field at the top of the spec, for ${self.spec.<field>}: that of the
	// object, or of the slot, that it refers to.
	Field string
	// Kind is a kind as a reference writes it, and Name the name of an object of it.
	Kind, Name string
}

// ParseTarget reads the target of the step.
func (s *Step) ParseTarget() (StepTarget, error) {
	if inner, ok := strings.CutPrefix(s.Target, "${"); ok && strings.HasSuffix(inner, "}") {
		field, ok := strings.CutPrefix(strings.TrimSpace(strings.TrimSuffix(inner, "}")), "self.spec.")
		if ok && field != "" && !strings.ContainsAny(field, ".[](){} ") {
			return StepTarget{Field: field}, nil
		}
	}
	kind, name, ok := strings.Cut(s.Target, "/")
	switch {
	case !ok || kind == "" || strings.Contains(kind, "${") || object.CheckName(name) != nil:
		return StepTarget{}, fmt.Errorf("a target is <kind>/<name>, such as host/local, compose/<id> for a child of the Composition, or ${self.spec.<field>} for the object that a field at the top of the spec refers to, not %q", s.Target)
	case kind == "compose":
		return StepTarget{Child: name}, nil
	}
	return StepTarget{Kind: kind, Name: name}, nil
}

// TimeoutOrDefault returns the timeout of one invoke, DefaultTimeout when
// none is written.
func (a *Action) TimeoutOrDefault() (time.Duration, error) {
	if a.Timeout == "" {
		return DefaultTimeout, nil
	}
	return ParseDuration(a.Timeout)
}

// LongestTimeout returns the longest timeout that what starts a Run of the Action may
// give it: MaxTimeout, or without it the longest that a field of the object may give, or
// else the timeout of the Action.
func (a *Action) LongestTimeout() (time.Duration, error) {
	switch {
	case a.MaxTimeout != "":
		return ParseDuration(a.MaxTimeout)
	case a.TimeoutFrom != nil:
		return ParseDuration(a.TimeoutFrom.Max)
	}
	return a.TimeoutOrDefault()
}

// ConcurrencyOrDefault returns the concurrency, object when none is written.
func (a *Action) ConcurrencyOrDefault() Concurrency {
	if a.Concurrency == "" {
		return ConcurrencyObject
	}
	return a.Concurrency
}

// LogsOrDefault returns the logs setting, stored when none is written.
func (a *Action) LogsOrDefault() Logs {
	if a.Logs == "" {
		return LogsStored
	}
	return a.Logs
}

// DurationText writes d as ParseDuration reads it, such as 10m rather than 10m0s.
func DurationText(d time.Duration) string {
	s := d.String()
	for _, zero := range []string{"m0s", "h0m"} {
		if strings.HasSuffix(s, zero) {
			s = s[:len(s)-2]
		}
	}
	return s
}

// ParseDuration parses a duration such as 10m or 1h30m. The kind schemas
// restrict the text to whole hours, minutes and seconds.
func ParseDuration(s string) (time.Duration, error) {
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("parse duration %q: %w", s, err)
	}
	if d <= 0 {
		return 0, fmt.Errorf("duration %q is not positive", s)
	}
	return d, nil
}
