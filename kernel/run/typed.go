package run

import (
	"fmt"
	"maps"
	"slices"

	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/schema"
	"github.com/up1x/up1x/kernel/secret"
)

// maxShown is how many characters of an output of the wrong type its error shows.
const maxShown = 200

// typeOf compiles v, the type that a caller writes in an input for an output: the name of
// a JSON type, or a JSON Schema.
func typeOf(v any) (*schema.Schema, error) {
	if name, ok := v.(string); ok {
		v = map[string]any{"type": name}
	}
	return schema.Compile(v)
}

// checkTypes refuses inputs that hold no type where typed, as Kind.TypedOutputs gives
// it, says that one is, so that nothing runs for a result that nobody can check.
func checkTypes(typed map[string]string, inputs map[string]any) error {
	for _, output := range slices.Sorted(maps.Keys(typed)) {
		input := typed[output]
		v, ok := inputs[input]
		if !ok {
			continue
		}
		if _, err := typeOf(v); err != nil {
			return errorf(CodeInvalidInput, ReasonInvalidInputs, "input %s is not the type of output %s, the name of a JSON type or a JSON Schema: %v", input, output, err)
		}
	}
	return nil
}

// checkTyped checks the outputs that typed names against the types that inputs give them.
// The error shows the start of one that does not fit, once m masked it: a secret that is
// cut is none that m knows.
func checkTyped(m *secret.Masker, typed map[string]string, inputs, outputs map[string]any) error {
	for _, output := range slices.Sorted(maps.Keys(typed)) {
		t, ok := inputs[typed[output]]
		if !ok {
			continue
		}
		s, err := typeOf(t)
		if err != nil {
			return err
		}
		v, ok := outputs[output]
		if !ok {
			return fmt.Errorf("there is no output %s, which input %s asks for", output, typed[output])
		}
		if s.Validate(v) == nil {
			continue
		}
		// What the schema says of a value may quote it.
		v = maskNames(m, schema.Node{}, v)
		why := "not of its type"
		if err := s.Validate(v); err != nil {
			why = startOf(err.Error())
		}
		text, isText := v.(string)
		if !isText {
			b, err := jcs.Marshal(v)
			if err != nil {
				return err
			}
			text = string(b)
		}
		return fmt.Errorf("output %s is not what input %s asks for (%s): %q", output, typed[output], why, startOf(text))
	}
	return nil
}

// startOf returns text, or its first maxShown characters and that there is more.
func startOf(text string) string {
	n := 0
	for i := range text {
		if n == maxShown {
			return text[:i] + "..."
		}
		n++
	}
	return text
}
