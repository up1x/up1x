package kinds

import (
	"fmt"
	"slices"
	"strings"
	"time"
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
	// Calls maps an Action of a Composition to calls of its children or
	// slots, run in the order written.
	Calls []Call `json:"calls,omitzero"`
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

// Call is one step of an Action of a Composition. Exactly one of Child and
// Slot is set.
type Call struct {
	ID     string `json:"id"`
	Child  string `json:"child,omitzero"`
	Slot   string `json:"slot,omitzero"`
	Action string `json:"action,omitzero"`
	// With sets the inputs of the call that the parent's inputs of the same
	// name do not.
	With map[string]any `json:"with,omitzero"`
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
