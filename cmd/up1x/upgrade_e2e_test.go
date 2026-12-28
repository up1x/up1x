package main

import "testing"

func TestAnUpgradedPluginTakesOverWhatTheOldOneRan(t *testing.T) {
	t.Parallel()
	w, _ := serviceWorld(t, "web", "    backend: process\n")
	w.must("trust")
	w.must("apply")
	first := w.startedTimes(1)
	// Another up1x brings another version of its plugins.
	w.program = built.next
	w.must("trust")
	w.must("apply")
	// The old plugin ends, with its process; the controller of the new one
	// brings the Service back.
	if !eventually(func() bool { return !alive(first) }) {
		t.Errorf("process %d of the old plugin still runs", first)
	}
	if second := w.startedTimes(2); !eventually(func() bool { return w.readyReason("service/web") == "True Running" }) || !alive(second) {
		t.Errorf("status = %v, want Ready", w.object("service/web")["status"])
	}
}
