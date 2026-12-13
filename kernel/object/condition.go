package object

import (
	"maps"
	"time"
)

// SetCondition returns a copy of status, the status of an object in the
// value model, with the condition c in status.conditions. c replaces the
// condition of the same type, in its place, or comes last when there is
// none. Its lastTransitionTime is that of the condition it replaces when
// its status stays the same, and now otherwise. The copy shares the other
// members of status with it.
func SetCondition(status map[string]any, c Condition, now time.Time) map[string]any {
	out := make(map[string]any, len(status)+1)
	maps.Copy(out, status)
	at := now.UTC().Format(time.RFC3339Nano)
	list, _ := status["conditions"].([]any)
	conditions := make([]any, 0, len(list)+1)
	replaced := false
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok || m["type"] != c.Type {
			conditions = append(conditions, item)
			continue
		}
		if replaced {
			// A second condition of the same type is dropped.
			continue
		}
		if m["status"] == string(c.Status) {
			if prev, ok := m["lastTransitionTime"].(string); ok && prev != "" {
				at = prev
			}
		}
		conditions = append(conditions, conditionValue(c, at))
		replaced = true
	}
	if !replaced {
		conditions = append(conditions, conditionValue(c, at))
	}
	out["conditions"] = conditions
	return out
}

// conditionValue returns the condition c in the value model, with at as
// its lastTransitionTime.
func conditionValue(c Condition, at string) map[string]any {
	m := map[string]any{"type": c.Type, "status": string(c.Status), "lastTransitionTime": at}
	if c.Reason != "" {
		m["reason"] = c.Reason
	}
	if c.Message != "" {
		m["message"] = c.Message
	}
	return m
}
