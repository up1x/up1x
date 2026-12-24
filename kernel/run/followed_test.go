package run_test

import (
	"strings"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
)

// startedAt returns a Run that began at at, as it is stored.
func startedAt(name string, at time.Time) run.Created {
	c := run.Created{Status: kinds.RunStatus{Phase: kinds.PhaseRunning, StartedAt: at.UTC().Format(time.RFC3339Nano)}}
	c.Record.Object.Metadata.Name = name
	return c
}

// text joins the data of entries.
func text(entries []store.LogEntry) string {
	var b strings.Builder
	for _, e := range entries {
		b.Write(e.Data)
	}
	return b.String()
}

const noLongerHeld = "no longer held"

func TestAFollowedLogHoldsTheLatestAndSaysWhatWent(t *testing.T) {
	t.Parallel()
	clk := &clock{now: time.Now()}
	f := run.NewFollowed(clk.Now)
	c := startedAt("r", clk.Now())
	if entries, more := f.Read(c, 0, 1000, 1<<20); len(entries) != 0 || more {
		t.Errorf("a Run that wrote nothing = %v, %v; want no entry", entries, more)
	}
	f.Add("r", "stdout", "first\n")
	f.Add("r", "progress", "half way")
	first, _ := f.Read(c, 0, 1000, 1<<20)
	if text(first) != "first\n" {
		t.Fatalf("log = %q, want the first line alone", text(first))
	}
	// Five times what is held, in one go and then line by line.
	f.Add("r", "stdout", strings.Repeat("€", run.MaxFollowed))
	for range 20_000 {
		f.Add("r", "stderr", "x\n")
	}
	f.Add("r", "stdout", "last\n")
	for name, after := range map[string]int64{"from the start": 0, "after the first line": first[0].Seq} {
		var all strings.Builder
		notes, held := 0, 0
		for more := true; more; {
			var entries []store.LogEntry
			entries, more = f.Read(c, after, 1000, 1<<20)
			for _, e := range entries {
				if e.Seq <= after {
					t.Fatalf("%s: entry %d follows %d", name, e.Seq, after)
				}
				after = e.Seq
				if strings.Contains(string(e.Data), noLongerHeld) {
					notes++
					if all.Len() != 0 {
						t.Errorf("%s: the note comes after %d bytes", name, all.Len())
					}
					continue
				}
				held += len(e.Data)
			}
			all.WriteString(text(entries))
		}
		if notes != 1 || held > run.MaxFollowed || !strings.HasSuffix(all.String(), "x\nlast\n") {
			t.Errorf("%s: %d notes and %d bytes that end in %q; want one, at most %d, and the last line", name, notes, held, all.String()[max(0, all.Len()-10):], run.MaxFollowed)
		}
	}
}

func TestAFollowedLogSaysThatAnotherKernelHeldWhatCameBefore(t *testing.T) {
	t.Parallel()
	clk := &clock{now: time.Now()}
	before := run.NewFollowed(clk.Now)
	c := startedAt("r", clk.Now())
	before.Add("r", "stdout", "from the previous kernel\n")
	read, _ := before.Read(c, 0, 1000, 1<<20)
	clk.add(time.Second)
	f := run.NewFollowed(clk.Now)
	f.Add("r", "stdout", "from this one\n")
	for name, after := range map[string]int64{"from the start": 0, "on from what the previous gave": read[0].Seq} {
		entries, _ := f.Read(c, after, 1000, 1<<20)
		if len(entries) != 2 || !strings.Contains(string(entries[0].Data), noLongerHeld) || string(entries[1].Data) != "from this one\n" {
			t.Fatalf("%s: log = %q, want the note and the new line", name, text(entries))
		}
		if entries, _ = f.Read(c, entries[0].Seq, 1000, 1<<20); text(entries) != "from this one\n" {
			t.Errorf("%s: log after the note = %q, want the new line alone", name, text(entries))
		}
	}
	// A Run of this kernel lost nothing.
	f.Add("s", "stdout", "all\n")
	if entries, _ := f.Read(startedAt("s", clk.Now()), 0, 1000, 1<<20); text(entries) != "all\n" {
		t.Errorf("log of a Run of this kernel = %q, want its line alone", text(entries))
	}
}

func TestAFollowedLogGoesAWhileAfterItsRunEnded(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	clk := &clock{now: time.Now()}
	f := run.NewFollowed(clk.Now)
	web := kerneltest.Object(t, e.ws.Catalog, "web.example.com/Service", "web", `{"image": "nginx"}`)
	made := e.mustCreate(t, e.request(t, web, "status"))
	name := made.Record.Object.Metadata.Name
	c := startedAt(name, clk.Now())
	f.Add(name, "stdout", "line\n")
	f.Add("gone", "stdout", "of a Run that is no more\n")
	read := func() string {
		if err := f.Sweep(t.Context(), e.store); err != nil {
			t.Fatal(err)
		}
		entries, _ := f.Read(c, 0, 1000, 1<<20)
		return text(entries)
	}
	clk.add(time.Hour)
	if got := read(); got != "line\n" {
		t.Errorf("log of a Run that goes on = %q, want its line", got)
	}
	if entries, _ := f.Read(startedAt("gone", clk.Now()), 0, 1000, 1<<20); len(entries) != 0 {
		t.Errorf("log of a Run that is gone = %q, want none", text(entries))
	}
	finishAt(t, e, made, kinds.PhaseSucceeded, clk.Now())
	c.Status.Phase, c.Status.FinishedAt = kinds.PhaseSucceeded, clk.Now().UTC().Format(time.RFC3339Nano)
	clk.add(run.FollowedFor - time.Second)
	if got := read(); got != "line\n" {
		t.Errorf("log of a Run that just ended = %q, want its line", got)
	}
	clk.add(time.Second)
	if got := read(); strings.Contains(got, "line\n") || !strings.Contains(got, noLongerHeld) {
		t.Errorf("log of a Run that ended a while ago = %q, want the note alone", got)
	}
}

// ephemeralEnv runs Machines whose action diffed, which is approved with its
// plan, has ephemeral logs.
func ephemeralEnv(t *testing.T) *execEnv {
	t.Helper()
	f := machineFiles()
	def := "pkgs/machines/defs/machine.yaml"
	f[def] = strings.Replace(f[def], "- name: diffed\n      inputs: "+widgetInputs, "- name: diffed\n      logs: ephemeral\n      inputs: { type: object, additionalProperties: true }", 1)
	return newExecEnvWith(t, execSetup{files: f, kinds: []string{"Machine"}, actions: execActionNames})
}

// planned submits a Run of the action diffed whose plugin writes a line as it
// plans and one as it runs, and waits for its approval.
func (e *execEnv) planned(machine string) string {
	e.t.Helper()
	name := e.submit(e.machine(machine, ""), "diffed", runOptions{inputs: map[string]any{
		"do": "secret", "plan": map[string]any{"changes": []any{}}, "planLines": []any{"planned"}, "lines": []any{"ran"},
	}})
	e.awaitPhase(name, kinds.PhaseAwaitingInput)
	return name
}

func (e *execEnv) followedText(name string) string {
	e.t.Helper()
	entries, _ := e.followed.Read(e.get(name), 0, 1000, 1<<20)
	return text(entries)
}

func TestWhatAnEphemeralRunWritesAsItPlansIsFollowedToo(t *testing.T) {
	t.Parallel()
	e := ephemeralEnv(t)
	e.start()
	name := e.planned("m1")
	if got := e.followedText(name); got != "planned\n" {
		t.Errorf("log while the Run awaits its approval = %q, want what it wrote as it planned", got)
	}
	e.approve(name)
	e.awaitPhase(name, kinds.PhaseSucceeded)
	if got := e.followedText(name); got != "planned\nran\n" {
		t.Errorf("log of the Run that ended = %q, want both lines", got)
	}
	// One that is cancelled before it began wrote all the same.
	cancelled := e.planned("m2")
	if _, err := e.executor.Cancel(t.Context(), cancelled); err != nil {
		t.Fatal(err)
	}
	e.awaitPhase(cancelled, kinds.PhaseCancelled)
	if got := e.followedText(cancelled); got != "planned\n" {
		t.Errorf("log of the cancelled Run = %q, want what it wrote as it planned", got)
	}
	waits := e.planned("m3")
	e.stop()
	// The names of Runs have the real time, which the clock is behind of.
	e.clock.add(time.Hour)
	e.restart()
	if got := e.followedText(waits); strings.Contains(got, "planned") || !strings.Contains(got, noLongerHeld) {
		t.Errorf("log after a restart = %q, want the note alone", got)
	}
}

// A Run may wait for its approval while the kernel is upgraded from one that did
// not note in its status that its logs are ephemeral.
func TestARunOfAnOlderKernelSaysThatItsLogsAreEphemeralOnceItRuns(t *testing.T) {
	t.Parallel()
	e := ephemeralEnv(t)
	e.start()
	name := e.planned("m1")
	if err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		c, err := run.Get(t.Context(), tx, name)
		if err != nil {
			return err
		}
		if c.Status.Logs != kinds.LogsEphemeral {
			t.Errorf("logs = %q, want %s", c.Status.Logs, kinds.LogsEphemeral)
		}
		c.Status.Logs = ""
		return c.Save(t.Context(), tx)
	}); err != nil {
		t.Fatal(err)
	}
	e.approve(name)
	if c := e.awaitPhase(name, kinds.PhaseSucceeded); c.Status.Logs != kinds.LogsEphemeral {
		t.Errorf("logs of the Run that ran = %q, want %s", c.Status.Logs, kinds.LogsEphemeral)
	}
}
