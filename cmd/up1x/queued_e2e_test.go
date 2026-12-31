package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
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

// behind is what a command says of a Run of what that waits for the Run named holder, which
// goes on once the Run named asks is answered.
func behind(what, holder, asks string) string {
	return what + " run waits for run/…" + holder[len(holder)-8:] + ", which awaits an answer; run: up1x approve " + asks + "\n"
}

func TestARunBehindOneThatAwaitsAnAnswerIsLeftToGoOnByItself(t *testing.T) {
	t.Parallel()
	w, _ := withSteps(t)
	step := awaited(t, w.up1x(nil, "run", "release"))
	holder := runNameOf(w.lastRunOf("release"))
	want := behind("Workflow/release", holder, step)
	for _, args := range [][]string{{"run", "release"}, {"run", "release", "--wait", "2s"}} {
		from := time.Now()
		r := w.up1x(nil, args...)
		if r.code != 4 || r.stdout != "" || !strings.HasPrefix(r.stderr, want+"Workflow/release run Pending (run/…") {
			t.Errorf("%q = %d %q %q, want 4, %q and that it is Pending", args, r.code, r.stdout, r.stderr, want)
		}
		if took := time.Since(from); len(args) > 2 && took < 2*time.Second {
			t.Errorf("%q ends after %s", args, took)
		}
	}
	p := w.onTerminal("run", "release")
	if code := p.ends(); code != 4 || !strings.Contains(strings.ReplaceAll(p.screen(), "\r", ""), want) || strings.Contains(p.screen(), question) {
		t.Errorf("run at a terminal = %d, want 4 and %q:\n%s", code, want, p.screen())
	}
	// So is a Workflow whose step waits.
	if r := w.up1x(nil, "run", "outer"); r.code != 4 || !strings.HasPrefix(r.stderr, "release: "+want+"Workflow/outer run Running (run/…") {
		t.Errorf("run of a Workflow whose step waits = %d %q %q, want 4, %q and that it is Running", r.code, r.stdout, r.stderr, want)
	}
	a := w.agent()
	outer := runNameOf(w.lastRunOf("outer"))
	for what, tc := range map[string]struct{ tool, target, next string }{
		"a Run":             {"up1x_run", "workflow/release", "The Run waits for run/" + holder},
		"a Run with a step": {"up1x_get", "run/" + outer, "Its step release: Workflow/release run waits for run/" + holder},
		"a Run behind that": {"up1x_run", "workflow/outer", "The Run waits for run/" + outer},
	} {
		from := time.Now()
		r := a.call(tc.tool, `{"up1x_target":"`+tc.target+`"}`)
		next := tc.next + ", which awaits an answer. A person gives it in their own terminal: up1x approve " + step + ". You cannot approve it. "
		if took := time.Since(from); took > 9*time.Second || !strings.HasPrefix(r.Next, next) || len(r.Why) == 0 {
			t.Errorf("%s behind one that asks = %+v after %s, want at once next %q, and why it asks", what, r, took, next)
		}
	}
	// The Runs go on without their commands.
	w.must("approve", step)
	if !eventually(func() bool { return phaseOf(w.object("run/"+holder)) == "Succeeded" }) {
		t.Fatal("the Workflow that was answered does not end")
	}
	// Any of them may be the first. Of that of the agent, the step test asks already.
	if !eventually(func() bool {
		return slices.ContainsFunc(append(w.runsOf("test", "run"), w.runsOf("deploy", "run")...), func(r map[string]any) bool { return phaseOf(r) == "AwaitingInput" })
	}) {
		t.Error("no Run that waited goes on")
	}
}

func TestARunBehindOneThatWasCutOffSaysWhatAnswersIt(t *testing.T) {
	t.Parallel()
	w := scripted(t, map[string]string{"slow": "echo $PPID >pid; exec sleep 600"})
	first := make(chan result, 1)
	go func() { first <- w.up1x(nil, "run", "slow") }()
	pid := 0
	if !eventually(func() bool {
		data, _ := os.ReadFile(filepath.Join(w.ws, "pid"))
		pid, _ = strconv.Atoi(strings.TrimSpace(string(data)))
		return pid != 0
	}) {
		t.Fatal("the command does not run")
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	holder := awaited(t, <-first)
	want := behind("Command/slow", holder, holder)
	if r := w.up1x(nil, "run", "slow"); r.code != 4 || !strings.HasPrefix(r.stderr, want) {
		t.Errorf("run = %d %q %q, want 4 and %q", r.code, r.stdout, r.stderr, want)
	}
}

func TestACommandSaysThatTheRunItWaitsForBeganToAwaitAnAnswer(t *testing.T) {
	t.Parallel()
	w, gate := withSteps(t)
	first := make(chan result, 1)
	go func() { first <- w.up1x(nil, "run", "later") }()
	if !eventually(func() bool { runs := w.runsOf("slow", "run"); return len(runs) == 1 && phaseOf(runs[0]) == "Running" }) {
		t.Fatal("the first step does not start")
	}
	holder := runNameOf(w.lastRunOf("later"))
	// Without a terminal as its input it asks nothing.
	p := w.typing(exec.CommandContext(t.Context(), "sh", "-c", `exec "$0" run later </dev/null`, built.up1x))
	works := "Workflow/later run waits for run/…" + holder[len(holder)-8:] + ", which runs on the same object"
	p.sees(works)
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	want := behind("Workflow/later", holder, awaited(t, <-first))
	code := p.ends()
	screen := strings.ReplaceAll(p.screen(), "\r", "")
	if code != 4 || strings.Count(screen, works) != 1 || strings.Count(screen, want) != 1 {
		t.Errorf("run = %d, want 4, and %q once after %q:\n%s", code, want, works, screen)
	}
}
