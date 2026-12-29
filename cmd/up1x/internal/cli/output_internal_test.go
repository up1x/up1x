package cli

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"errors"
	"net"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/ids"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/render"
	kernelrun "github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/value"
)

// colors matches the escapes that paint writes.
var colors = regexp.MustCompile("\x1b\\[(31|32|33|0)m")

func change(op apply.Op, name string, more func(*apply.Change)) apply.Change {
	c := apply.Change{Target: render.ObjectRef{Kind: "App", Name: name}, Op: op}
	if more != nil {
		more(&c)
	}
	return c
}

func TestChangesShowTheirFieldsInColorOnlyWhereItMay(t *testing.T) {
	t.Parallel()
	light := kinds.Traits{Effect: kinds.EffectRead, Reversibility: kinds.Reversible, Idempotent: new(true), DryRun: new(true), Privilege: kinds.PrivilegeUser}
	changes := []apply.Change{
		change(apply.OpCreate, "new", func(c *apply.Change) {
			c.Diff = []apply.PatchOp{{Op: "add", Path: "/image", Value: "a"}}
			c.Converge = &apply.RunRef{Action: "up", Traits: light}
		}),
		change(apply.OpUpdate, "web", func(c *apply.Change) {
			c.Diff = []apply.PatchOp{{Op: "add", Path: "/a", Value: true}, {Op: "remove", Path: "/b"}, {Op: "replace", Path: "/ports", Value: []any{"9:80"}}}
			c.Warnings = []string{"careful"}
		}),
		change(apply.OpDelete, "old", func(c *apply.Change) { c.Prune = &apply.RunRef{Action: "down", Traits: light} }),
	}
	for _, tc := range []struct {
		name         string
		styled, plan bool
		want         string
	}{
		{name: "plain", want: `create App/new (up)
update App/web
  add /a true
  remove /b
  replace /ports ["9:80"]
  warning: careful
delete App/old (prune, reversible)
`},
		{name: "a plan", plan: true, want: `create App/new (up)
  add /image "a"
  run up: read, reversible, idempotent, dry run, user
update App/web
  add /a true
  remove /b
  replace /ports ["9:80"]
  warning: careful
delete App/old (prune, reversible)
  run down: read, reversible, idempotent, dry run, user
`},
		{name: "in color", styled: true, want: "\x1b[32mcreate\x1b[0m App/new (up)\n\x1b[33mupdate\x1b[0m App/web\n" +
			"  \x1b[32madd\x1b[0m /a true\n  \x1b[31mremove\x1b[0m /b\n  \x1b[33mreplace\x1b[0m /ports [\"9:80\"]\n  \x1b[33mwarning:\x1b[0m careful\n" +
			"\x1b[31mdelete\x1b[0m App/old (prune, reversible)\n"},
	} {
		var out bytes.Buffer
		printChanges(&session{env: &Env{Stdout: &out}, styled: tc.styled}, changes, tc.plan)
		if out.String() != tc.want {
			t.Errorf("%s: changes =\n%q\nwant\n%q", tc.name, out.String(), tc.want)
		}
	}
}

func TestNothingOfAnObjectOrARunControlsTheTerminalAlsoInColor(t *testing.T) {
	t.Parallel()
	const evil = "x\x1b[2J\x1b[31m\r\ny\u202e"
	for _, styled := range []bool{false, true} {
		var out bytes.Buffer
		s := &session{env: &Env{Stdout: &out, Stderr: &out}, styled: styled}
		printChanges(s, []apply.Change{change(apply.OpUpdate, evil, func(c *apply.Change) {
			c.Diff = []apply.PatchOp{{Op: "replace", Path: "/" + evil, Value: map[string]any{evil: []any{evil}}}, {Op: "remove", Path: evil}}
			c.Warnings = []string{evil}
			c.Converge = &apply.RunRef{Action: evil}
			c.Prune = &apply.RunRef{Action: evil}
		})}, true)
		r := runObject{
			Spec:   kinds.RunSpec{Target: kinds.ObjectRef{Kind: evil, Name: evil}, Action: evil},
			Status: kinds.RunStatus{Phase: kinds.PhaseFailed, Error: &kinds.RunError{Reason: evil, Message: evil}},
		}
		if err := s.printEnd(t.Context(), ids.New(), r, true); err != nil {
			t.Fatal(err)
		}
		screen := &screen{out: &out, width: 400, most: 10}
		screen.draw([]string{titleOf(r)})
		// The error of the kernel keeps its two lines.
		report(s.env, jsonrpc.NewError(jsonrpc.CodeConflict, "", evil))
		if got := colors.ReplaceAllString(out.String(), ""); strings.ContainsAny(got, "\x1b\r\u202e") || strings.Count(got, "\n") != 10 {
			t.Errorf("styled %v: printed %q, want 10 lines without control characters", styled, got)
		}
	}
}

func TestTheRefusalOfAnAnswerNeverControlsTheTerminal(t *testing.T) {
	t.Parallel()
	near, far := net.Pipe()
	refuse := jsonrpc.HandlerFunc(func(context.Context, string, jsontext.Value) (any, error) {
		return nil, jsonrpc.NewError(jsonrpc.CodeDenied, kernelrun.ReasonNotAsked, "not \x1b[2J\rasked\u202e")
	})
	server, client := jsonrpc.New(far, far, jsonrpc.Options{Handler: refuse}), jsonrpc.New(near, near, jsonrpc.Options{})
	go func() { _ = server.Serve(t.Context()) }()
	go func() { _ = client.Serve(t.Context()) }()
	t.Cleanup(func() { _, _ = near.Close(), far.Close() })
	var out bytes.Buffer
	s := &session{env: &Env{Stdout: &out, Stderr: &out}, asked: map[string]bool{}, client: &daemon.Client{Conn: client}}
	counted, err := s.give(t.Context(), api.AnswerParams{Input: "i"})
	if counted || err != nil {
		t.Fatalf("give = %v, %v, want an answer that does not count", counted, err)
	}
	if got := out.String(); !strings.Contains(got, "asked") || strings.ContainsAny(got, "\x1b\r\u202e") {
		t.Errorf("the refusal is printed as %q, want it without control characters", got)
	}
}

func TestTheSummaryOfAnApplyCountsWhatIsNotZero(t *testing.T) {
	t.Parallel()
	pruned := func(run string) func(*apply.Change) {
		return func(c *apply.Change) { c.Prune = &apply.RunRef{Name: run} }
	}
	changes := []apply.Change{
		change(apply.OpCreate, "a", nil), change(apply.OpCreate, "b", nil), change(apply.OpUpdate, "c", nil), change(apply.OpNone, "d", nil),
		change(apply.OpDelete, "forgotten", nil), change(apply.OpDelete, "gone", pruned("r1")), change(apply.OpDelete, "kept", pruned("r2")), change(apply.OpDelete, "asked", pruned("r3")),
	}
	for _, tc := range []struct {
		changes []apply.Change
		runs    []string
		codes   []int
		want    string
	}{
		{changes, []string{"r1", "r2", "r3", "r4"}, []int{ExitSucceeded, ExitFailed, ExitAwaiting, ExitUnknown}, "2 created, 1 updated, 2 deleted, 2 failed, 1 awaiting an answer\n"},
		{changes[:1], []string{"r"}, []int{ExitSucceeded}, "1 created\n"},
		{changes[3:4], []string{"r"}, []int{ExitSucceeded}, ""},
		{nil, []string{"r"}, []int{ExitDenied}, "1 failed\n"},
	} {
		var out bytes.Buffer
		printSummary(&session{env: &Env{Stdout: &out}}, tc.changes, tc.runs, tc.codes)
		if out.String() != tc.want {
			t.Errorf("summary = %q, want %q", out.String(), tc.want)
		}
	}
}

func TestEscapesAreOnlyForAPersonAtATerminalThatTakesThem(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		terminal, agent bool
		environ         []string
		want            bool
	}{
		{"a terminal", true, false, []string{"TERM=xterm"}, true},
		{"NO_COLOR without a value", true, false, []string{"TERM=xterm", "NO_COLOR="}, true},
		{"no terminal", false, false, []string{"TERM=xterm"}, false},
		{"an agent", true, true, []string{"TERM=xterm"}, false},
		{"NO_COLOR", true, false, []string{"TERM=xterm", "NO_COLOR=1"}, false},
		{"a dumb terminal", true, false, []string{"TERM=dumb"}, false},
	} {
		e := &Env{Terminal: func() bool { return tc.terminal }, Environ: tc.environ}
		if got := e.styles(tc.agent); got != tc.want {
			t.Errorf("%s: escapes are allowed: %v, want %v", tc.name, got, tc.want)
		}
	}
	// A buffer is no terminal, whatever stdin is.
	if (&Env{Stdout: &bytes.Buffer{}}).styles(false) {
		t.Error("escapes go to what is no terminal")
	}
}

// display is what a terminal shows after it got the text s, as far as it
// understands the escapes of a screen.
func display(t *testing.T, s string) []string {
	t.Helper()
	lines, row, col := [][]rune{nil}, 0, 0
	for s = colors.ReplaceAllString(s, ""); s != ""; {
		switch {
		case strings.HasPrefix(s, "\x1b[K"):
			lines[row] = lines[row][:min(col, len(lines[row]))]
			s = s[3:]
			continue
		case strings.HasPrefix(s, "\x1b[A"):
			row--
			s = s[3:]
			continue
		case s[0] == '\x1b':
			t.Fatalf("unknown escape at %q", s)
		}
		r := []rune(s)[0]
		s = s[len(string(r)):]
		switch r {
		case '\r':
			col = 0
		case '\n':
			row, col = row+1, 0
			if row == len(lines) {
				lines = append(lines, nil)
			}
		default:
			for len(lines[row]) <= col {
				lines[row] = append(lines[row], ' ')
			}
			lines[row][col] = r
			col++
		}
	}
	var out []string
	for _, l := range lines {
		out = append(out, string(l))
	}
	return out
}

func TestTheLinesOfAScreenGiveWayToWhateverIsWritten(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	s := &session{env: &Env{Stdout: &out, Stderr: &out}, styled: true}
	stop := s.showProgress()
	want := func(lines ...string) {
		t.Helper()
		if got := display(t, out.String()); !slices.Equal(got, lines) {
			t.Fatalf("the terminal shows %q, want %q", got, lines)
		}
	}
	s.screen.width = 12
	s.screen.draw([]string{"one", "two", "three"})
	want("one", "two", "three")
	n := out.Len()
	s.screen.draw([]string{"one", "two", "three"})
	if out.Len() != n {
		t.Error("the same lines are written again")
	}
	s.screen.draw([]string{"one 1s", "a line that is too long"})
	want("one 1s", "a line that", "")
	say(s.env.Stderr, "log\n")
	want("log", "", "")
	s.screen.draw([]string{"one 2s"})
	want("log", "one 2s", "")
	say(s.env.Stdout, "Approve? [y/N] ")
	want("log", "Approve? [y/N] ", "")
	// Nothing runs into the question, until its answer ended the line.
	s.screen.draw([]string{"one 3s"})
	want("log", "Approve? [y/N] ", "")
	say(&out, "y\n")
	s.screen.typed()
	s.screen.draw([]string{"one 4s", "two"})
	want("log", "Approve? [y/N] y", "one 4s", "two")
	stop()
	want("log", "Approve? [y/N] y", "", "")
	if s.screen != nil || s.env.Stdout != &out {
		t.Error("the screen is left after its end")
	}
}

func TestTheLinesOfAScreenFitATerminalThatGetsNarrower(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	s := &session{env: &Env{Stdout: &out, Stderr: &out}, styled: true}
	defer s.showProgress()()
	width := 80
	s.screen.size = func() (int, int, error) { return width, 4, nil }
	s.screen.draw([]string{"a line that fits"})
	width = 12
	s.screen.draw([]string{"a line that does not"})
	if got := display(t, out.String()); !slices.Equal(got, []string{"a line that"}) || s.screen.most != 3 {
		t.Errorf("the terminal shows %q, %d lines at most; want the line cut to 12 columns, and 3", got, s.screen.most)
	}
}

func TestARunThatEndedLeavesTheScreenAtOnce(t *testing.T) {
	t.Parallel()
	run := func(name string) runObject {
		r := runObject{Spec: kinds.RunSpec{Target: kinds.ObjectRef{Kind: "Job", Name: name}, Action: "do"}, Status: kinds.RunStatus{Phase: kinds.PhaseRunning}}
		r.Metadata.Name = name
		return r
	}
	kernel := func(_ context.Context, _ string, params jsontext.Value) (any, error) {
		var p api.GetParams
		err := value.Unmarshal(params, &p)
		return run(p.Name), err
	}
	var out bytes.Buffer
	s := sessionOn(t, kernel, &out, true, "")
	s.styled = true
	defer s.showProgress()()
	shown := map[string]*shownLog{"a": {}, "b": {}, "c": {}}
	names := func() (names []string) {
		for _, l := range s.screen.lines {
			names = append(names, strings.Fields(l)[0])
		}
		return names
	}
	s.tellProgress(t.Context(), []string{"a", "b", "c"}, []runObject{run("a")}, shown)
	if got := names(); !slices.Equal(got, []string{"Job/a", "Job/b", "Job/c"}) {
		t.Fatalf("lines = %q, want one for each Run", got)
	}
	// The command printed how a and b ended, less than a second later.
	s.tellProgress(t.Context(), []string{"c"}, []runObject{run("c")}, shown)
	if got := names(); !slices.Equal(got, []string{"Job/c"}) {
		t.Errorf("lines = %q, want c alone", got)
	}
}

func TestHowLongARunTook(t *testing.T) {
	t.Parallel()
	for d, want := range map[time.Duration]string{0: "0s", 3249 * time.Millisecond: "3.2s", 59900 * time.Millisecond: "59.9s", 65400 * time.Millisecond: "1m5s"} {
		if got := tookText(d); got != want {
			t.Errorf("tookText(%v) = %s, want %s", d, got, want)
		}
	}
}

func TestAnErrorOfTheCommandLineKeepsItsText(t *testing.T) {
	t.Parallel()
	if got := errorText(errors.New("a\n\tb")); got != "a\n\tb" {
		t.Errorf("errorText = %q", got)
	}
}
