package kinds

import (
	"fmt"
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
	// Outputs is the JSON Schema of the Run outputs, or, for an Action of a
	// Composition, a map from output names to ${...} expressions.
	Outputs map[string]any `json:"outputs,omitzero"`
	// Traits is nil when the Definition does not write traits at all.
	Traits      *Traits      `json:"traits,omitzero"`
	TraitsWhen  []TraitsWhen `json:"traitsWhen,omitzero"`
	Compensate  string       `json:"compensate,omitzero"`
	Timeout     string       `json:"timeout,omitzero"`
	TimeoutFrom *TimeoutFrom `json:"timeoutFrom,omitzero"`
	Concurrency Concurrency  `json:"concurrency,omitzero"`
	KeepResult  bool         `json:"keepResult,omitzero"`
	// Orchestrates marks an Action that runs other Actions as child Runs.
	Orchestrates bool `json:"orchestrates,omitzero"`
	// Agentic claims that the Action lets an AI model choose other Actions.
	Agentic     bool `json:"agentic,omitzero"`
	Logs        Logs `json:"logs,omitzero"`
	Interactive bool `json:"interactive,omitzero"`
	// Calls maps an Action of a Composition to calls of its children or
	// slots, run in the order written.
	Calls []Call `json:"calls,omitzero"`
}

// TraitsWhen makes an Action's traits heavier when If, a CEL expression
// over the target object, is true.
type TraitsWhen struct {
	If  string `json:"if"`
	Set Traits `json:"set"`
}

// TimeoutFrom takes an Action's timeout from a field of the object's spec,
// bounded by Max.
type TimeoutFrom struct {
	Path string `json:"path"`
	Max  string `json:"max"`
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
	return parseDuration(a.Timeout)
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

// parseDuration parses a duration such as 10m or 1h30m. The kind schemas
// restrict the text to whole hours, minutes and seconds.
func parseDuration(s string) (time.Duration, error) {
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("parse duration %q: %w", s, err)
	}
	if d <= 0 {
		return 0, fmt.Errorf("duration %q is not positive", s)
	}
	return d, nil
}
