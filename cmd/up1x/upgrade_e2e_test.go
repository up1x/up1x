package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAnUpgradedPluginTakesOverWhatTheOldOneRan(t *testing.T) {
	t.Parallel()
	w, _ := serviceWorld(t, "web", "    backend: process\n")
	w.must("trust")
	w.must("apply")
	first := w.startedTimes(1)
	// Another content of the Package is another version of it, with the
	// kernel running on.
	manifest := filepath.Join(w.repo, "plugins", "runtime", "up1x-package.yaml")
	data, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifest, []byte(strings.Replace(string(data), "description: ", "description: Upgraded. ", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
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
