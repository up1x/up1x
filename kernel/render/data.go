package render

import (
	"maps"
	"strings"
	"time"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/schema"
	"github.com/up1x/up1x/kernel/value"
)

// ConditionReady is the type of the condition that says whether an object
// is ready.
const ConditionReady = "Ready"

// dataStatus returns the status of an object of the data kind k whose
// effective spec is spec and whose fields with x-up1x-ref refer to refs.
func dataStatus(k *catalog.Kind, spec map[string]any, refs []Reference) *Status {
	out := &Status{Ready: object.Condition{Type: ConditionReady, Status: object.ConditionTrue}}
	var missing []string
	for _, r := range refs {
		if r.Missing {
			missing = append(missing, r.Object.String())
		}
	}
	if len(missing) > 0 {
		out.Ready = object.Condition{
			Type: ConditionReady, Status: object.ConditionFalse, Reason: ReasonRefsNotReady,
			Message: "it refers to objects that do not exist: " + strings.Join(missing, ", "),
		}
	}
	out.Outputs, _ = withoutSensitive(k.Schema.Root(), spec).(map[string]any)
	return out
}

// Apply returns the status of an object whose status is prev: prev with the
// condition Ready and the outputs of s, or without outputs when s has none.
// The condition keeps its lastTransitionTime while its status stays the
// same.
func (s *Status) Apply(prev map[string]any, now time.Time) map[string]any {
	return s.withOutputs(object.SetCondition(prev, s.Ready, now))
}

// withOutputs returns a copy of status with the outputs of s, or without any when
// s has none.
func (s *Status) withOutputs(status map[string]any) map[string]any {
	out := map[string]any{}
	maps.Copy(out, status)
	delete(out, "outputs")
	if s.Outputs != nil {
		out["outputs"] = value.Clone(s.Outputs)
	}
	return out
}

// withoutSensitive returns a copy of v, which n describes, without the
// values that the schema marks with x-up1x-sensitive.
func withoutSensitive(n schema.Node, v any) any {
	switch val := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, item := range val {
			child := n.Property(k)
			if child.Flag(catalog.KeywordSensitive) {
				continue
			}
			out[k] = withoutSensitive(child, item)
		}
		return out
	case []any:
		out := make([]any, 0, len(val))
		for i, item := range val {
			child := n.Item(i)
			if child.Flag(catalog.KeywordSensitive) {
				continue
			}
			out = append(out, withoutSensitive(child, item))
		}
		return out
	}
	return v
}
