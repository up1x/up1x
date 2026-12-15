package secret

import (
	"fmt"
	"log/slog"
)

// redacted is what a Value shows wherever it is printed or logged.
const redacted = "[REDACTED]"

// Value is the value of a key of a Secret. It prints and logs as
// [REDACTED], whatever the verb, so it never reaches a log or an error by
// accident.
type Value struct {
	b []byte
}

// NewValue returns a Value holding a copy of b.
func NewValue(b []byte) Value { return Value{b: append([]byte(nil), b...)} }

// Bytes returns the value. The caller must not keep or print it beyond
// what it needs it for.
func (v Value) Bytes() []byte { return v.b }

// Clear overwrites the value with zeros, once nothing needs it any more.
// Every copy of v shares its bytes, so it clears them all; a string made
// from them is a copy, which Go cannot clear.
func (v Value) Clear() { clear(v.b) }

// Len returns the length of the value in bytes.
func (v Value) Len() int { return len(v.b) }

// String returns [REDACTED].
func (Value) String() string { return redacted }

// GoString returns [REDACTED].
func (Value) GoString() string { return redacted }

// Format writes [REDACTED] for every verb.
func (Value) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte(redacted)) }

// LogValue logs [REDACTED].
func (Value) LogValue() slog.Value { return slog.StringValue(redacted) }
