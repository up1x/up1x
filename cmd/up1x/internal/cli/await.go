package cli

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"time"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/sudoers"
)

// awaitRun is awaitAll of the Run named name. With -o the Run is then printed as it
// is, alone on standard output: what the command says meanwhile goes to standard
// error.
func (s *session) awaitRun(ctx context.Context, name string, f *flags) error {
	if f.output == "" {
		return s.awaitAll(ctx, []string{name}, f.wait)
	}
	env := s.env
	s.env = env.writingTo(env.Stderr, env.Stderr)
	err := s.awaitAll(ctx, []string{name}, f.wait)
	s.env = env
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

// printHeld prints what the log of the Run named name holds after what l says
// was printed. The logs of a Run that are ephemeral are gone soon after it
// ended.
func (s *session) printHeld(ctx context.Context, name string, l *shownLog) error {
	for !l.done {
		logs, err := s.printLog(ctx, name, &l.after)
		if err != nil {
			return err
		}
		l.done = logs.Ended
		if len(logs.Entries) == 0 {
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

// printsLog reports whether a command that waits for r prints its log.
func printsLog(r runObject) bool {
	return r.Status.Logs == kinds.LogsEphemeral || r.Status.Orchestrator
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
			if l.prints = printsLog(r); !l.prints {
				l.done = true
				continue
			}
		}
		if err := s.printHeld(ctx, name, l); err != nil {
			return err
		}
	}
	return nil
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
// terminal it tells meanwhile how they go.
func (s *session) awaitEach(ctx context.Context, runs []string, wait time.Duration) ([]int, error) {
	defer s.showProgress()()
	codes := []int{}
	shown := map[string]*shownLog{}
	for _, name := range runs {
		shown[name] = &shownLog{}
	}
	for i := range runs {
		code, err := s.await(ctx, runs[i:], wait, shown)
		if err != nil {
			return nil, err
		}
		codes = append(codes, code)
	}
	return codes, nil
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
// that is theirs to give, waits up to wait for someone else to answer. It
// prints what each of runs with ephemeral logs, or of an orchestrator, writes
// meanwhile, after what shown says was printed, and what the plan of a dry run
// warns of.
func (s *session) await(ctx context.Context, runs []string, wait time.Duration, shown map[string]*shownLog) (int, error) {
	name := runs[0]
	deadline := time.Now().Add(wait)
	cut := false
	for {
		r, err := s.look(ctx, runs, shown)
		if errors.Is(err, jsonrpc.ErrClosed) && !cut {
			// The kernel stopped before it answered. The next one goes on with the Run.
			cut = true
			continue
		}
		if err != nil {
			return 0, err
		}
		cut = false
		answered := false
		phase := r.Status.Phase
		switch {
		case phase.Final():
			s.printEnd(name, r)
			return phaseCode(phase), nil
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
			if others && !time.Now().Before(deadline) {
				say(s.env.Stdout, "%s\n", msg(msgAwaitingApproval, titleOf(r), shortID(name), name))
				return ExitAwaiting, nil
			}
		}
		// What r says is old once an answer was given.
		if !answered {
			if err := s.tellProgress(ctx, runs, r, shown); err != nil {
				return 0, err
			}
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
	if printsLog(r) {
		if err := s.printHeld(ctx, runs[0], shown[runs[0]]); err != nil {
			return r, err
		}
	}
	return r, s.printWaiting(ctx, runs[1:], shown)
}

// printEnd prints how the Run r, named name, ended: what the plan of a dry run
// warns of, and the error of one that did not succeed.
func (s *session) printEnd(name string, r runObject) {
	s.printPhase(name, r)
	if r.Spec.DryRun {
		list, _ := r.Status.Plan["warnings"].([]any)
		for _, w := range list {
			text, _ := w.(string)
			printWarnings(s, []string{text})
		}
	}
	if r.Status.Error != nil && r.Status.Phase != kinds.PhaseSucceeded {
		say(s.env.Stderr, "%s\n", sudoers.Printable(r.Status.Error.Reason+": "+r.Status.Error.Message))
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
