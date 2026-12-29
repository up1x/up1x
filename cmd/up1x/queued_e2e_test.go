package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// waitsFor returns what the kernel says that the Run r waits for its lease for.
func waitsFor(r map[string]any) string {
	st, _ := r["status"].(map[string]any)
	conditions, _ := st["conditions"].([]any)
	for _, c := range conditions {
		if m, _ := c.(map[string]any); m["type"] == "WaitingForLock" {
			text, _ := m["message"].(string)
			return text
		}
	}
	return ""
}

func TestACommandWhoseRunWaitsForAnotherSaysOnceWhichOne(t *testing.T) {
	t.Parallel()
	gate := filepath.Join(t.TempDir(), "gate")
	w := scripted(t, map[string]string{
		"slow": "echo started; while [ ! -e '" + gate + "' ]; do sleep 0.05; done",
		"free": "echo free",
	})
	first, second := make(chan result, 1), make(chan result, 1)
	go func() { first <- w.up1x(nil, "run", "slow") }()
	var holder string
	if !eventually(func() bool {
		runs := w.runsOf("slow", "run")
		if len(runs) == 1 && phaseOf(runs[0]) == "Running" {
			holder = runNameOf(runs[0])
		}
		return holder != ""
	}) {
		t.Fatal("the first Run does not start")
	}
	go func() { second <- w.up1x(nil, "run", "slow") }()
	waits := false
	for end := time.Now().Add(20 * time.Second); !waits && time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		for _, r := range w.runsOf("slow", "run") {
			waits = waits || runNameOf(r) != holder && strings.HasPrefix(waitsFor(r), "waits for run/"+holder+",")
		}
	}
	// Its command says so a second later, as does one at a terminal.
	short := "waits for run/…" + holder[len(holder)-8:]
	p := w.onTerminal("run", "slow")
	p.sees(short)
	time.Sleep(2 * time.Second)
	if r := w.must("run", "free"); strings.Contains(r.stderr, "waits for") {
		t.Errorf("a Run that waits for none printed %q", r.stderr)
	}
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if r := <-first; r.code != 0 || strings.Contains(r.stderr, "waits for") {
		t.Errorf("the first run = %d %q %q, want no word of waiting", r.code, r.stdout, r.stderr)
	}
	r := <-second
	want := "Command/slow run " + short + ", which runs on the same object\n"
	if !waits || r.code != 0 || r.stdout != "started\n" || !strings.HasPrefix(r.stderr, want) || strings.Count(r.stderr, "waits for") != 1 || !strings.Contains(r.stderr, "Command/slow run Succeeded") {
		t.Errorf("the second run = %d %q %q, want %q once, and only the program on standard output", r.code, r.stdout, r.stderr, want)
	}
	if code := p.ends(); code != 0 {
		t.Errorf("the run at a terminal = %d:\n%s", code, p.screen())
	}
}
