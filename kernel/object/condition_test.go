package object_test

import (
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/object"
)

func TestSetConditionKeepsTheTimeWhileTheStatusStays(t *testing.T) {
	t.Parallel()
	t1 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Hour)
	ready := object.Condition{Type: "Ready", Status: object.ConditionTrue}

	status := object.SetCondition(nil, ready, t1)
	want := map[string]any{"conditions": []any{
		map[string]any{"type": "Ready", "status": "True", "lastTransitionTime": "2026-12-01T10:00:00Z"},
	}}
	if diff := cmp.Diff(want, status); diff != "" {
		t.Fatalf("first condition (-want +got):\n%s", diff)
	}

	// The same status with another message keeps the time.
	again := object.SetCondition(status, object.Condition{Type: "Ready", Status: object.ConditionTrue, Message: "fine"}, t2)
	if got := again["conditions"].([]any)[0].(map[string]any); got["lastTransitionTime"] != "2026-12-01T10:00:00Z" || got["message"] != "fine" {
		t.Errorf("same status: %v", got)
	}

	// Another status takes the new time and keeps the other members and
	// conditions in their places.
	status["outputs"] = map[string]any{"host": "db"}
	status["conditions"] = append(status["conditions"].([]any), map[string]any{"type": "Degraded", "status": "False"})
	changed := object.SetCondition(status, object.Condition{Type: "Ready", Status: object.ConditionFalse, Reason: "RefsNotReady"}, t2)
	want = map[string]any{
		"outputs": map[string]any{"host": "db"},
		"conditions": []any{
			map[string]any{"type": "Ready", "status": "False", "reason": "RefsNotReady", "lastTransitionTime": "2026-12-01T11:00:00Z"},
			map[string]any{"type": "Degraded", "status": "False"},
		},
	}
	if diff := cmp.Diff(want, changed); diff != "" {
		t.Errorf("changed status (-want +got):\n%s", diff)
	}
	if len(status["conditions"].([]any)) != 2 || status["conditions"].([]any)[0].(map[string]any)["status"] != "True" {
		t.Errorf("SetCondition changed its input: %v", status)
	}
}

func TestSetConditionDropsDuplicates(t *testing.T) {
	t.Parallel()
	status := map[string]any{"conditions": []any{
		map[string]any{"type": "Ready", "status": "True"},
		map[string]any{"type": "Ready", "status": "False"},
	}}
	got := object.SetCondition(status, object.Condition{Type: "Ready", Status: object.ConditionTrue}, time.Unix(0, 0))
	if n := len(got["conditions"].([]any)); n != 1 {
		t.Errorf("got %d conditions, want 1: %v", n, got)
	}
}
