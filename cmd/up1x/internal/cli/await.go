package cli

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json/jsontext"
	"errors"
	"io"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/ids"
	"github.com/up1x/up1x/kernel/kinds"
	kernelrun "github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/sudoers"
)

// awaitRun waits for the Run named name, whose log goes to standard output and
// standard error as the plugin wrote it. What the command says itself goes to
// standard error, so that standard output is what the program printed and nothing
// else. With -o the log goes to standard error too, and the Run is then printed as
// it is, alone on standard output. With questions, which up1x approve asked on standard
// output as standard error is no terminal, all goes to standard output, and what is asked
// next is asked there too.
func (s *session) awaitRun(ctx context.Context, name string, f *flags, questions bool) error {
	out := &written{Writer: s.env.Stdout}
	if f.output != "" {
		out.Writer = s.env.Stderr
	}
	s.program = out
	back := func() {}
	if !questions {
		back = s.toStderr()
	}
	err := s.awaitAll(ctx, []string{name}, f.wait)
	back()
	s.program = nil
	switch {
	case f.output != "":
	case err != nil || out.any:
		return err
	default:
		return s.printOutputs(ctx, name)
	}
	if _, ok := errors.AsType[*exitError](err); err != nil && !ok {
		return err
	}
	var raw jsontext.Value
	ref := api.Ref{APIVersion: kinds.APIVersion, Kind: kinds.Run, Name: name}
	if err := s.call(ctx, api.MethodGet, api.GetParams{Ref: ref}, &raw); err != nil {
		return err
	}
	if err := s.printRaw(raw, f.output); err != nil {
		return err
	}
	return err
}

// written is a writer that knows whether anything was written to it.
type written struct {
	io.Writer
	any bool
}

func (w *written) Write(b []byte) (int, error) {
	w.any = w.any || len(b) > 0
	return w.Writer.Write(b)
}

// printOutputs prints the outputs of the Run named name, which succeeded and whose program
// wrote nothing to its standard output, as YAML: they are then what it gave. The exit code
// alone says nothing.
func (s *session) printOutputs(ctx context.Context, name string) error {
	var r runObject
	if err := s.call(ctx, api.MethodGet, api.GetParams{APIVersion: kinds.APIVersion, Kind: kinds.Run, Name: name}, &r); err != nil {
		return err
	}
	for k := range r.Status.Outputs {
		if k != "exitCode" {
			return s.printYAML(r.Status.Outputs)
		}
	}
	return nil
}

// toStderr makes the command say all on standard error, until the function that it
// returns ends that.
func (s *session) toStderr() (back func()) {
	env, styled := s.env, s.styled
	s.env = env.writingTo(env.Stderr, env.Stderr)
	if !env.isTerminal(env.Stderr) {
		// Nobody would see a question there.
		s.env.Terminal, s.styled = func() bool { return false }, false
	}
	return func() { s.env, s.styled = env, styled }
}

// answering does what a command does, with do, which returns what the API answered, or
// nil when it did nothing, and the exit code of the Runs as an *exitError, or why it could
// not wait for them. With -o the command then prints that answer, alone on standard
// output, and says all else on standard error.
func (s *session) answering(f *flags, do func() (answer any, err error)) error {
	if f.output == "" {
		_, err := do()
		return err
	}
	back := s.toStderr()
	answer, err := do()
	back()
	if answer == nil {
		return err
	}
	return cmp.Or(s.print(answer, f.output), err)
}

// printHeld prints what the log of the Run named name holds after what l says
// was printed. The logs of a Run that are ephemeral are gone soon after it
// ended. Of one that ended it prints all that is left.
func (s *session) printHeld(ctx context.Context, name string, l *shownLog, ended bool) error {
	out := s.env.Stdout
	if s.program != nil {
		out = s.program
	}
	for !l.done {
		logs, err := s.printLog(ctx, name, &l.after, out, s.env.Stderr)
		if err != nil {
			return err
		}
		l.done = logs.Ended
		if len(logs.Entries) == 0 && !ended {
			break
		}
	}
	return nil
}

// shownLog is how much of the log of a Run a command has printed.
type shownLog struct {
	after int64
	// prints is set once the Run is known to be one whose log is printed, and done
	// once nothing of its log is left to print here: it is only stored, or printed
	// to its end.
	prints, done bool
	// ended is set once the Run is known to have ended.
	ended bool
}

// printsLog reports whether a command that waits for r prints its log: up1x run
// always, and any other only one that is gone soon after, or that tells of the
// steps of an orchestrator.
func (s *session) printsLog(r runObject) bool {
	return s.program != nil || r.Status.Logs == kinds.LogsEphemeral || r.Status.Orchestrator
}

// printWaiting prints what the Runs named names, which the command waits for
// later, wrote so far when their logs are ephemeral, which may be gone by then,
// or tell of the steps of an orchestrator, which must be read as they come.
func (s *session) printWaiting(ctx context.Context, names []string, shown map[string]*shownLog) error {
	for _, name := range names {
		l := shown[name]
		if l.done {
			continue
		}
		if !l.prints {
			var r runObject
			err := s.call(ctx, api.MethodGet, api.GetParams{APIVersion: kinds.APIVersion, Kind: kinds.Run, Name: name}, &r)
			if err != nil {
				return err
			}
			if l.prints = s.printsLog(r); !l.prints {
				l.done = true
				continue
			}
		}
		if err := s.printHeld(ctx, name, l, false); err != nil {
			return err
		}
	}
	return nil
}

const (
	// tailLines is how many of the last lines of its log a command prints of a Run
	// that failed, and tailBytes the most that they take.
	tailLines = 20
	tailBytes = 16 << 10
)

// printTail prints the end of the log of the Run named name, which failed, on
// standard error. It is part of what the command says of many Runs, so nothing in
// it controls the terminal.
//
// shortcut: it reads the whole log for its end; let api/get take a tail when the logs
// of failed Runs take long to read.
func (s *session) printTail(ctx context.Context, name string) error {
	var tail tailWriter
	for after, ended := int64(0), false; !ended; {
		logs, err := s.printLog(ctx, name, &after, &tail, &tail)
		if err != nil {
			return err
		}
		ended = logs.Ended
	}
	// What stands in for a control character is longer than that.
	if text := lastOf([]byte(printableLines(strings.TrimSuffix(string(tail), "\n"))), tailBytes); len(text) > 0 {
		say(s.env.Stderr, "%s\n", text)
	}
	return nil
}

// tailWriter keeps the last lines of what is written to it, whole ones unless one
// alone takes more than tailBytes.
type tailWriter []byte

func (t *tailWriter) Write(b []byte) (int, error) {
	all := slices.Concat(*t, b)
	from := len(all)
	if from > 0 && all[from-1] == '\n' {
		from--
	}
	for n := 0; n < tailLines && from >= 0; n++ {
		from = bytes.LastIndexByte(all[:from], '\n')
	}
	*t = slices.Clone(lastOf(all[from+1:], tailBytes))
	return len(b), nil
}

// lastOf returns the end of text, of most bytes at most: whole lines, or of one line
// that takes more, whole characters.
func lastOf(text []byte, most int) []byte {
	cut := len(text) - most
	if cut <= 0 {
		return text
	}
	if i := bytes.IndexByte(text[cut:len(text)-1], '\n'); i >= 0 {
		return text[cut+i+1:]
	}
	for cut < len(text) && !utf8.RuneStart(text[cut]) {
		cut++
	}
	return text[cut:]
}

// awaitAll waits for each Run and returns the exit code they give.
func (s *session) awaitAll(ctx context.Context, runs []string, wait time.Duration) error {
	codes, err := s.awaitEach(ctx, runs, wait)
	if err != nil {
		return err
	}
	return s.exit(codes)
}

// awaitEach waits for each Run and returns the exit code that each gives. On a
// terminal it tells meanwhile how they go. The Runs go on without the command, so from
// here on it outlasts a restart of the kernel.
func (s *session) awaitEach(ctx context.Context, runs []string, wait time.Duration) ([]int, error) {
	defer s.showProgress()()
	s.patience, s.unsure = cmp.Or(s.patience, daemon.StartTimeout), map[api.AnswerParams]string{}
	codes := []int{}
	shown := map[string]*shownLog{}
	for _, name := range runs {
		shown[name] = &shownLog{}
	}
	for i := range runs {
		code, err := s.await(ctx, runs[i:], wait, shown)
		if err != nil && ctx.Err() != nil {
			return nil, interrupted(runs[i:])
		}
		if err != nil {
			return nil, err
		}
		codes = append(codes, code)
	}
	return codes, nil
}

// interrupted is the error of a command that the user stopped while it waited for
// runs, which stops none of them.
func interrupted(runs []string) error {
	if len(runs) == 1 {
		return errors.New(msg(msgInterrupted, shortID(runs[0]), ids.Short(runs[0], nil)))
	}
	return errors.New(msg(msgInterruptedAll, len(runs)))
}

// exit ends a command whose Runs gave codes.
func (s *session) exit(codes []int) error {
	c := worst(codes)
	if c == ExitAwaiting {
		if err := s.uncounted(); err != nil {
			return err
		}
	}
	if c != ExitSucceeded {
		return &exitError{code: c}
	}
	return nil
}

// uncounted fails the command with the first refusal of an answer when none
// counted. Each refusal has been told.
func (s *session) uncounted() error {
	if s.answered > 0 || s.refused == nil {
		return nil
	}
	return &exitError{code: errorCode(s.refused)}
}

// await waits for the first of runs to end, or to await an Input, and
// returns its exit code. On a terminal, a person is asked to approve; an
// agent, a command without a terminal, or a person who gave every answer
// that is theirs to give, waits up to wait for someone else to answer, from when
// it first sees each question. It prints what each of runs whose log printsLog says writes meanwhile, after what
// shown says was printed, the end of the log of any other that failed, and what the
// plan of a dry run warns of.
func (s *session) await(ctx context.Context, runs []string, wait time.Duration, shown map[string]*shownLog) (int, error) {
	name := runs[0]
	var deadline time.Time
	seen := map[string]bool{}
	for {
		r, err := s.look(ctx, runs, shown)
		if err != nil {
			return 0, err
		}
		answered := false
		phase := r.Status.Phase
		switch {
		case phase.Final():
			return phaseCode(phase), s.printEnd(ctx, name, r, shown[name].prints)
		case phase == kinds.PhaseUnknown:
			s.printPhase(name, r)
			return ExitUnknown, nil
		case phase == kinds.PhaseAwaitingInput:
			others := true
			if s.interactive() {
				var err error
				if others, err = s.askInputs(ctx, name); err != nil {
					return 0, err
				}
				answered = !others
			}
			if !others {
				break
			}
			pending, err := s.pendingInputs(ctx, name)
			if err != nil {
				return 0, err
			}
			if anew := addNew(seen, pending); anew || deadline.IsZero() {
				deadline = time.Now().Add(wait)
			}
			if !time.Now().Before(deadline) {
				s.printAwaiting(pending, name, r)
				return ExitAwaiting, nil
			}
		}
		// What r says is old once an answer was given.
		if !answered {
			s.tellProgress(ctx, runs, r, shown)
		}
		if err := sleep(ctx, pollInterval); err != nil {
			return 0, err
		}
	}
}

// look returns the first of runs as it is now, and prints what they wrote
// meanwhile that await prints.
func (s *session) look(ctx context.Context, runs []string, shown map[string]*shownLog) (r runObject, err error) {
	p := api.GetParams{APIVersion: kinds.APIVersion, Kind: kinds.Run, Name: runs[0]}
	if err := s.call(ctx, api.MethodGet, p, &r); err != nil {
		return r, err
	}
	if l := shown[runs[0]]; s.printsLog(r) {
		l.prints = true
		if err := s.printHeld(ctx, runs[0], l, r.Status.Phase.Final()); err != nil {
			return r, err
		}
	}
	return r, s.printWaiting(ctx, runs[1:], shown)
}

// addNew adds the names of inputs to seen, and reports whether one was not there.
func addNew(seen map[string]bool, inputs []inputObject) bool {
	before := len(seen)
	for _, in := range inputs {
		seen[in.Metadata.Name] = true
	}
	return len(seen) > before
}

// printAwaiting prints what answers pending, the Inputs that the Run r, named name, awaits.
func (s *session) printAwaiting(pending []inputObject, name string, r runObject) {
	if !slices.ContainsFunc(pending, unknown) {
		say(s.env.Stdout, "%s\n", msg(msgAwaitingApproval, titleOf(r), shortID(name), name))
		return
	}
	why := kernelrun.ConditionMessage(r.Status, kernelrun.ConditionAwaitingInput)
	if why != "" {
		why = ": " + sudoers.Printable(why)
	}
	say(s.env.Stdout, "%s\n", msg(msgAwaitingUnknown, titleOf(r), shortID(name), why, name))
}

// printEnd prints how the Run r, named name, ended: the end of its log when it failed
// and logged says that its log was not printed, what the plan of a dry run warns of, and
// the error of one that did not succeed.
func (s *session) printEnd(ctx context.Context, name string, r runObject, logged bool) error {
	if phaseCode(r.Status.Phase) == ExitFailed && !logged {
		// What a kernel that went away did not tell is still in the log.
		if err := s.printTail(ctx, name); err != nil && !s.away(err) {
			return err
		}
	}
	if s.screen != nil && s.screen.inLine {
		// The program did not end its last line.
		say(s.env.Stderr, "\n")
	}
	s.printPhase(name, r)
	if r.Spec.DryRun {
		list, _ := r.Status.Plan["warnings"].([]any)
		for _, w := range list {
			text, _ := w.(string)
			printWarnings(s, []string{text})
		}
	}
	if r.Status.Error != nil && r.Status.Phase != kinds.PhaseSucceeded {
		say(s.env.Stderr, "up1x: %s\n", sudoers.Printable(r.Status.Error.Reason+": "+r.Status.Error.Message))
	}
	if phaseCode(r.Status.Phase) == ExitFailed && r.Status.Logs != kinds.LogsEphemeral {
		s.hint("up1x logs " + ids.Short(name, nil))
	}
	return nil
}

// hint tells the person at the terminal, in one line, what to run next.
func (s *session) hint(command string) {
	if s.interactive() {
		say(s.env.Stderr, "%s\n", msg(msgNext, command))
	}
}

// printPhase writes the phase of the Run r, named name, which the command waits
// for no longer, with how long the Run took when it ended.
func (s *session) printPhase(name string, r runObject) {
	phase := s.paint(phaseColor(r.Status.Phase), string(r.Status.Phase))
	from, err := time.Parse(time.RFC3339Nano, r.Status.StartedAt)
	to, err2 := time.Parse(time.RFC3339Nano, r.Status.FinishedAt)
	if err == nil && err2 == nil {
		phase = msg(msgPhaseIn, phase, tookText(to.Sub(from)))
	}
	say(s.env.Stdout, "%s\n", msg(msgRunEnded, titleOf(r), phase, shortID(name)))
}

// titleOf returns the target and the action of the Run r.
func titleOf(r runObject) string {
	return sudoers.Printable(r.Spec.Target.Kind + "/" + r.Spec.Target.Name + " " + r.Spec.Action)
}

// tookText returns how long something took, such as 3.2s or 1m5s.
func tookText(d time.Duration) string {
	if d < time.Minute {
		return d.Round(100 * time.Millisecond).String()
	}
	return d.Round(time.Second).String()
}

func phaseCode(p kinds.Phase) int {
	switch p {
	case kinds.PhaseSucceeded:
		return ExitSucceeded
	case kinds.PhaseDenied:
		return ExitDenied
	case kinds.PhaseStale, kinds.PhaseExpired, kinds.PhaseCancelled:
		return ExitEnded
	case kinds.PhaseUnknown:
		return ExitUnknown
	case kinds.PhaseAwaitingInput:
		return ExitAwaiting
	default:
		return ExitFailed
	}
}
