package cli

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/up1x/up1x/cmd/up1x/internal/outcome"
	"github.com/up1x/up1x/cmd/up1x/internal/steps"
	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/kinds"
	kernelrun "github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/sudoers"
)

// awaitRun waits for the Run named name, whose log goes to standard output and
// standard error as the plugin wrote it. What the command says itself goes to
// standard error, so that standard output is what the program printed and nothing
// else. With -o how the Run stands is the document instead, with the end of its log. With questions,
// which up1x approve asked on standard output as standard error is no terminal, all goes to
// standard output, and what is asked next is asked there too.
func (s *session) awaitRun(ctx context.Context, name string, f *flags, questions bool) error {
	if s.env.doc != nil {
		return s.printOutcome(ctx, name, s.awaitAll(ctx, []string{name}, f.wait))
	}
	out := &written{Writer: s.env.Stdout}
	s.program = out
	back := func() {}
	if !questions {
		back = s.toStderr()
	}
	err := s.awaitAll(ctx, []string{name}, f.wait)
	back()
	s.program = nil
	if err != nil || out.any {
		return err
	}
	return s.printOutputs(ctx, name)
}

// written is a writer that knows whether anything was written to it, and whether that ended
// within a line.
type written struct {
	io.Writer
	any, inLine bool
}

func (w *written) Write(b []byte) (int, error) {
	if len(b) > 0 {
		w.any, w.inLine = true, b[len(b)-1] != '\n'
	}
	return w.Writer.Write(b)
}

// printOutputs prints the outputs of the Run named name, which succeeded and whose program
// wrote nothing to its standard output, as YAML: they are then what it gave. They are indented
// below the conclusion, which is the same YAML. The exit code alone says nothing.
func (s *session) printOutputs(ctx context.Context, name string) error {
	var r runObject
	if err := s.call(ctx, api.MethodGet, api.GetParams{APIVersion: kinds.APIVersion, Kind: kinds.Run, Name: name}, &r); err != nil {
		return err
	}
	for k := range r.Status.Outputs {
		if k != "exitCode" {
			b, err := yamlOf(r.Status.Outputs)
			if err != nil {
				return err
			}
			for line := range strings.Lines(string(b)) {
				if line != "\n" {
					line = "  " + line
				}
				say(s.env.Stdout, "%s", line)
			}
			return nil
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

// printHeld prints what the log of the Run named name holds after what l says
// was printed, or keeps its end for the document of a command with -o. The logs of a Run
// that are ephemeral are gone soon after it ended. Of one that ended it prints all that is
// left.
func (s *session) printHeld(ctx context.Context, name string, l *shownLog, ended bool) error {
	out, errOut := s.env.Stdout, s.env.Stderr
	if s.program != nil {
		out = s.program
	}
	if s.env.doc != nil {
		out, errOut = &l.tail, &l.tail
		defer func() { s.held[name] = l.tail.End() }()
	}
	for !l.done {
		logs, err := s.printLog(ctx, name, &l.after, out, errOut)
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
	// tail is what the document of a command with -o may have of it.
	tail outcome.Tail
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

// printTail prints the end of the log of the Run named name, which failed, on standard
// error, each line behind indent. It is part of what the command says of many Runs, so
// nothing in it controls the terminal or passes for a line of the command.
//
// shortcut: it reads the whole log for its end; let api/get take a tail when the logs
// of failed Runs take long to read.
func (s *session) printTail(ctx context.Context, name, indent string) error {
	var tail tailWriter
	if held, ok := s.held[name]; ok {
		_, _ = tail.Write([]byte(held.Text))
	} else {
		for after, ended := int64(0), false; !ended; {
			logs, err := s.printLog(ctx, name, &after, &tail, &tail)
			if err != nil {
				return err
			}
			ended = logs.Ended
		}
	}
	// What stands in for a control character is longer than that.
	text := steps.LogEnd([]byte(printableLines(strings.TrimSuffix(string(tail), "\n"))), tailBytes)
	if len(text) == 0 {
		return nil
	}
	for line := range strings.SplitSeq(string(text), "\n") {
		say(s.env.Stderr, "%s\n", strings.TrimRight(indent+s.env.signs(line), " "))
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
	*t = slices.Clone(steps.LogEnd(all[from+1:], tailBytes))
	return len(b), nil
}

// awaitAll waits for each Run and returns the exit code they give.
func (s *session) awaitAll(ctx context.Context, runs []string, wait time.Duration) error {
	codes, err := s.awaitEach(ctx, runs, wait)
	if err != nil {
		return err
	}
	return s.exit(codes)
}

// awaitChanges is awaitAll for the Runs that changes made, and concludes the command.
func (s *session) awaitChanges(ctx context.Context, runs []string, changes []apply.Change, wait time.Duration) error {
	codes, err := s.awaitEach(ctx, runs, wait)
	if err != nil {
		return err
	}
	conclude(s, "", false, changes)
	return s.exit(codes)
}

// awaitEach waits for each Run and returns the exit code that each gives. On a
// terminal it tells meanwhile how they go. The Runs go on without the command, so from
// here on it outlasts a restart of the kernel.
func (s *session) awaitEach(ctx context.Context, runs []string, wait time.Duration) ([]int, error) {
	return s.awaitWith(ctx, runs, wait, false)
}

// awaitWith is awaitEach, and with follow waits too for what follows from each Run that ended,
// as steps.Caused says, and for what follows from that in turn. It returns the code of each Run
// that it waited for; waited and codes of s have these Runs and codes, as far as it came.
func (s *session) awaitWith(ctx context.Context, runs []string, wait time.Duration, follow bool) ([]int, error) {
	if len(runs) > 0 {
		s.gap()
	}
	defer func() { s.listed = s.listed || len(runs) > 0 }()
	defer s.showProgress()()
	s.patience, s.unsure = cmp.Or(s.patience, daemon.StartTimeout), map[api.AnswerParams]string{}
	s.held = map[string]outcome.End{}
	codes, ended := []int{}, []runObject{}
	defer func() { s.waited, s.codes = runs, codes }()
	shown := map[string]*shownLog{}
	for _, name := range runs {
		shown[name] = &shownLog{after: s.passed[name]}
	}
	for i := 0; i < len(runs); i++ {
		code, err := s.await(ctx, runs[i:], wait, shown)
		if err == nil && follow {
			var r runObject
			var caused []string
			r, caused, err = s.causedBy(ctx, runs[i])
			ended = append(ended, r)
			for _, name := range caused {
				if !slices.Contains(runs, name) {
					runs, shown[name] = append(slices.Clip(runs), name), &shownLog{}
				}
			}
		}
		if err != nil && ctx.Err() != nil {
			return nil, interrupted(runs[i:])
		}
		if err != nil {
			return nil, err
		}
		codes = append(codes, code)
	}
	for i, r := range ended {
		if replaced(r, ended) {
			codes[i] = ExitSucceeded
		}
	}
	return codes, nil
}

// causedBy returns the Run named name, which await waited for, and once it ended the names of
// the Runs that follow from it.
func (s *session) causedBy(ctx context.Context, name string) (runObject, []string, error) {
	for {
		r, err := s.run(ctx, name)
		if err != nil || !r.Status.Phase.Final() {
			return r, nil, err
		}
		caused, all, err := steps.Caused(ctx, s.call, r)
		if err != nil {
			return r, nil, err
		}
		if all {
			var names []string
			for _, c := range caused {
				names = append(names, c.Metadata.Name)
			}
			return r, names, nil
		}
		if err := sleep(ctx); err != nil {
			return r, nil, err
		}
	}
}

// replaced reports whether a later one of runs took the place of r before r did anything, as
// an output that its target reads changed once more: how that one ends is what counts.
func replaced(r runObject, runs []runObject) bool {
	return r.Status.Error != nil && r.Status.Error.Reason == kernelrun.ReasonSuperseded &&
		slices.ContainsFunc(runs, func(o runObject) bool {
			// The name of a Run begins with the time it was made at.
			return o.Spec.Target.UID == r.Spec.Target.UID && o.Metadata.Name > r.Metadata.Name
		})
}

// interrupted is the error of a command that the user stopped while it waited for
// runs, which stops none of them.
func interrupted(runs []string) error {
	if len(runs) == 1 {
		return errors.New(msg(msgInterrupted, shortID(runs[0]), shortID(runs[0])))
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
// counted, and the person left none for later. Each refusal has been told.
func (s *session) uncounted() error {
	if s.answered > 0 || len(s.postponed) > 0 || s.refused == nil {
		return nil
	}
	if s.env.doc != nil {
		return s.refused
	}
	return &exitError{code: errorCode(s.refused)}
}

// await waits for the first of runs to end, or to await an Input, and
// returns its exit code. On a terminal, a person is asked to approve; an
// agent, a command without a terminal, or a person who gave every answer
// that is theirs to give or left one for later, waits up to wait for someone else to answer, from when
// it first sees each question. The questions of the steps of the Run are asked and waited
// for in the same way, as long as nothing else of it goes on, and so is a Run that waits for
// one that awaits an answer. It prints what each of runs whose log printsLog says writes meanwhile, after what
// shown says was printed, how its steps ended, as tellEnded says, the end of the log of any
// other that failed, and what the plan of a dry run warns of.
func (s *session) await(ctx context.Context, runs []string, wait time.Duration, shown map[string]*shownLog) (int, error) {
	name := runs[0]
	own := answerWait{seen: map[string]bool{}}
	below := stepsWait{seen: map[string]bool{}, queues: map[string]*queue{}}
	for {
		r, err := s.look(ctx, runs, shown)
		if err == nil {
			err = s.lookBelow(ctx, &r, &below)
		}
		if err != nil {
			return 0, err
		}
		var answered, over bool
		phase := r.Status.Phase
		switch {
		case phase.Final():
			if err := s.printEnd(ctx, r, shown[name].prints); err != nil {
				return 0, err
			}
			s.ended.Skip(name)
			return phaseCode(phase), nil
		case phase == kinds.PhaseUnknown:
			s.tellOpen(r)
			return ExitUnknown, nil
		case phase == kinds.PhaseAwaitingInput:
			if answered, over, err = s.askOwn(ctx, name, r, &own, wait); err != nil {
				return 0, err
			}
			if over {
				return ExitAwaiting, nil
			}
		default:
			if answered, over, err = s.askSteps(ctx, r, &below, wait); err != nil {
				return 0, err
			}
			if over {
				s.tellOpen(r)
				return ExitAwaiting, nil
			}
		}
		// What r says is old once an answer was given.
		if !answered {
			s.tellProgress(ctx, runs, append([]runObject{r}, below.open...), shown)
		}
		if err := sleep(ctx); err != nil {
			return 0, err
		}
	}
}

// answerWait is the Inputs that await saw, and until when it waits for an answer to them.
type answerWait struct {
	seen     map[string]bool
	deadline time.Time
}

// askOwn asks the person at the terminal what the Run r, named name, asks itself. It reports
// whether an answer was given, so that r is old, and whether the wait for one of someone
// else, whom it then tells how to give it, is over.
func (s *session) askOwn(ctx context.Context, name string, r runObject, w *answerWait, wait time.Duration) (answered, over bool, err error) {
	if s.interactive() {
		if others, err := s.askInputs(ctx, name); err != nil || !others {
			return err == nil, false, err
		}
	}
	pending, err := s.pendingInputs(ctx, name)
	if err != nil {
		return false, false, err
	}
	if anew := addNew(w.seen, pending); anew || w.deadline.IsZero() {
		w.deadline = time.Now().Add(wait)
	}
	if time.Now().Before(w.deadline) {
		return false, false, nil
	}
	s.printAwaiting(pending, name, r)
	return false, true, nil
}

// stepsWait is what await knows of the steps of the Run that it waits for: their Inputs, and
// how long each, and that Run itself, waits for another Run.
type stepsWait struct {
	answerWait
	queues map[string]*queue
	// open are the steps that have not ended, and rests is set when all of them await an
	// answer, as steps.Open says, or when the Run itself is behind one.
	open  []runObject
	rests bool
}

// lookBelow reads into w the steps of the Run r as they are now, and into r whose answers it
// is behind, and tells of the steps that ended.
func (s *session) lookBelow(ctx context.Context, r *runObject, w *stepsWait) (err error) {
	w.open, w.rests = nil, false
	if !r.Status.Phase.Final() {
		if w.open, w.rests, err = steps.Open(ctx, s.call, *r); err != nil {
			return err
		}
		if r.Behind, err = steps.Behind(ctx, s.call, *r); err != nil {
			return err
		}
		w.rests = w.rests || len(r.Behind) > 0
	}
	return s.tellEnded(ctx, *r, w)
}

// tellEnded lists the steps of the Run r itself that ended, once each did, when the command
// waits for that Run alone or tellsSteps is set. Those further down are only told below one
// that failed. Of any that failed it keeps the end of a log that the kernel lets go of soon.
func (s *session) tellEnded(ctx context.Context, r runObject, w *stepsWait) error {
	if !s.whole() && s.env.doc == nil {
		return nil
	}
	var own []runObject
	for _, above := range append(slices.Clone(w.open), r) {
		ended, err := s.ended.Below(ctx, s.call, above)
		if err != nil {
			return err
		}
		for _, step := range ended {
			s.hold(ctx, step)
			if step.Spec.ParentRun == r.Metadata.Name {
				own = append(own, step)
			}
		}
	}
	if s.env.doc != nil || !steps.Has(r) {
		return nil
	}
	return s.tellSteps(ctx, r, own)
}

// hold keeps the end of the log of the Run r, which failed, when the kernel lets go of it soon.
func (s *session) hold(ctx context.Context, r runObject) {
	name := r.Metadata.Name
	if _, held := s.held[name]; !held && outcome.Failed(r.Status.Phase) && r.Status.Logs == kinds.LogsEphemeral {
		s.held[name] = s.reader().LogEnd(ctx, name)
	}
}

// whole reports whether the command tells of each Run that it waits for as a whole, with its
// steps, as up1x run does, rather than in a line of a list.
func (s *session) whole() bool { return s.program != nil || s.tellsSteps }

// askSteps asks the person at the terminal what the steps that w holds ask, and tells once of
// each question that is left to someone else, and of r, the Run above them, and each step that
// waits for another Run.
// It reports whether an answer was given, so that w is old, and whether nothing goes on
// without an answer and the wait for that is over.
func (s *session) askSteps(ctx context.Context, r runObject, w *stepsWait, wait time.Duration) (answered, over bool, err error) {
	rests := w.rests
	for _, step := range append([]runObject{r}, w.open...) {
		name := step.Metadata.Name
		if step.Status.Phase != kinds.PhaseAwaitingInput {
			if w.queues[name] == nil {
				w.queues[name] = &queue{}
			}
			if w.queues[name].tell(s, step) {
				w.deadline = time.Now().Add(wait)
			}
			continue
		}
		pending, err := s.pendingInputs(ctx, name)
		switch {
		case steps.Refused(err):
			// That it waits is all that the caller may know.
			pending = []inputObject{{Metadata: step.Metadata}}
		case err != nil:
			return false, false, err
		case len(pending) == 0:
			// Answered since, so it goes on.
			rests = false
		case s.interactive():
			others, err := s.askInputs(ctx, name)
			if err != nil || !others {
				return err == nil, false, err
			}
		}
		if addNew(w.seen, pending) {
			w.deadline = time.Now().Add(wait)
			s.printAwaiting(pending, name, step)
		}
	}
	return false, rests && !time.Now().Before(w.deadline), nil
}

// queueQuiet is how long a Run waits for another before the command says so.
const queueQuiet = time.Second

// queue is how long a Run was seen to wait for another one, whether that was told, and whose
// answers it was last told to be behind.
type queue struct {
	since  time.Time
	told   bool
	behind []string
}

// tell says once, on standard error, which Run r waits for when it does for longer than
// queueQuiet. When that one awaits an answer it says at once how to give it, and reports that
// it did: nothing else ends the wait.
func (q *queue) tell(s *session, r runObject) (asks bool) {
	was := q.behind
	if q.behind = r.Behind; len(r.Behind) > 0 {
		if slices.Equal(was, r.Behind) {
			return false
		}
		q.told = true
		asks := make([]string, len(r.Behind))
		for i, name := range r.Behind {
			asks[i] = shortID(name)
		}
		say(s.env.Stderr, "%s\n", msg(msgWaitsForAnswer, stepTitle(r), shortID(kernelrun.WaitsForRun(r.Status)), strings.Join(asks, " and up1x approve ")))
		return true
	}
	why := kernelrun.WaitsFor(r.Status)
	switch {
	case why == "" || q.told:
		q.since = time.Time{}
	case q.since.IsZero():
		q.since = time.Now()
	case time.Since(q.since) >= queueQuiet:
		q.told = true
		say(s.env.Stderr, "%s\n", msg(msgWaitsFor, stepTitle(r), shortRuns(sudoers.Printable(why))))
	}
	return false
}

// runNames matches the whole names of Runs in a text of the kernel.
var runNames = regexp.MustCompile(`\brun/[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}\b`)

// shortRuns returns text with the names of Runs as a command writes them.
func shortRuns(text string) string {
	return runNames.ReplaceAllStringFunc(text, func(name string) string { return shortID(strings.TrimPrefix(name, "run/")) })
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
// In a list it is the line of r.
func (s *session) printAwaiting(pending []inputObject, name string, r runObject) {
	asksOutcome := slices.ContainsFunc(pending, unknown)
	if !s.whole() {
		note := "up1x approve " + shortID(name)
		if asksOutcome {
			note = word(kinds.PhaseUnknown) + afterWord(kinds.PhaseUnknown, kernelrun.ConditionMessage(r.Status, kernelrun.ConditionAwaitingInput)) + "; " + note
		}
		say(s.env.Stdout, "%s\n", s.row(0, signWaits, []column{{stepTitle(r), titleWidth}, {"", tookWidth}}, note))
		return
	}
	if !asksOutcome {
		id := msgAwaitingApproval
		if slices.ContainsFunc(pending, requested) {
			id = msgAwaitingAnswer
		}
		say(s.env.Stdout, "%s %s\n", s.sign(signWaits), msg(id, stepTitle(r), shortID(name)))
		return
	}
	why := kernelrun.ConditionMessage(r.Status, kernelrun.ConditionAwaitingInput)
	if why != "" {
		why = ": " + sudoers.Printable(why)
	}
	say(s.env.Stdout, "%s %s\n", s.sign(signWaits), msg(msgAwaitingUnknown, stepTitle(r), why, shortID(name)))
}

// printEnd prints how the Run r, which the command waited for, ended, as tellRun says; logged
// says that its log was printed. What the plan of a dry run warns of follows. For the document
// of a command with -o it only keeps the end of a log that the kernel lets go of soon.
func (s *session) printEnd(ctx context.Context, r runObject, logged bool) error {
	if s.env.doc != nil {
		s.hold(ctx, r)
		return nil
	}
	if s.screen != nil && s.screen.inLine {
		// The program did not end its last line.
		say(s.env.Stderr, "\n")
	}
	if err := s.tellRun(ctx, r, logged); err != nil {
		return err
	}
	if r.Spec.DryRun {
		list, _ := r.Status.Plan["warnings"].([]any)
		for _, w := range list {
			text, _ := w.(string)
			printWarnings(s, []string{text})
		}
	}
	return nil
}

// hint tells the person at the terminal, in one line, what to run next.
func (s *session) hint(command string) {
	if s.interactive() {
		say(s.env.Stderr, "%s\n", msg(msgNext, command))
	}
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
