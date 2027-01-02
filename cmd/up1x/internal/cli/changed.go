package cli

import (
	"cmp"
	"context"
	"errors"
	"time"

	"github.com/up1x/up1x/cmd/up1x/internal/outcome"
	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/kinds"
)

// changed is what a command that changes objects answers with -o: what it changed, how the
// Runs of that stand, and how many of each there are.
type changed struct {
	DryRun  bool             `json:"dryRun,omitzero"`
	ApplyID string           `json:"applyId,omitzero"`
	Changes []outcome.Change `json:"changes"`
	Runs    []outcome.Run    `json:"runs"`
	Summary summary          `json:"summary"`
	// Held are the objects that no file declares any more and that stay all the same.
	Held              []held              `json:"held,omitzero"`
	PrunePostponed    int                 `json:"prunePostponed,omitzero"`
	LockChanges       []string            `json:"lockChanges,omitzero"`
	NeedsConfirmation *apply.InstallTable `json:"needsConfirmation,omitzero"`
}

// held is an apply.HeldPrune with the object as a person names it.
type held struct {
	apply.HeldPrune
	Target string `json:"target"`
}

// resultOf returns res, what the API answered to objects, as what it answers to files.
func resultOf(res apply.Result) *apply.WorkspaceResult {
	return &apply.WorkspaceResult{ApplyID: res.ApplyID, Changes: res.Changes, Runs: res.Runs}
}

// planned returns what the dry run res would change.
func planned(res *apply.WorkspaceResult) changed {
	out := changed{
		DryRun: true, Changes: outcome.Changes(res.Changes, true), Runs: []outcome.Run{}, Summary: summaryOf(res.Changes, nil, nil),
		PrunePostponed: res.PrunePostponed, LockChanges: res.LockChanges, NeedsConfirmation: res.NeedsConfirmation,
	}
	for _, h := range res.Held {
		out.Held = append(out.Held, held{h, outcome.Target(h.Target.Kind, h.Target.Name)})
	}
	return out
}

// answering does what a command that changes objects does, with do, which returns what the
// API answered, or nil when it did nothing, and the exit code of the Runs as an *exitError, or
// why it could not wait for them. With -o that is the document, with how the Runs stand that
// the command waited for.
func (s *session) answering(ctx context.Context, f *flags, do func() (*apply.WorkspaceResult, error)) error {
	res, err := do()
	if s.env.doc == nil || res == nil {
		return err
	}
	out := planned(res)
	if !f.dryRun {
		out.DryRun, out.ApplyID, out.Changes = false, res.ApplyID, outcome.Changes(res.Changes, false)
		runs := s.waited
		if runs == nil {
			runs = res.Runs
		}
		out.Summary = summaryOf(res.Changes, runs, s.codes)
		ctx, cancel := lastLook(ctx, err)
		defer cancel()
		for _, name := range runs {
			r := s.outcomeOf(ctx, name)
			out.Runs = append(out.Runs, r)
			if s.waited == nil && r.Phase == kinds.PhaseAwaitingInput {
				out.Summary.Waiting++
			}
		}
	}
	return cmp.Or(s.print(out), err)
}

// printOutcome makes how the Run named name stands the document of a command with -o, which
// waited for that Run until err, and returns err.
func (s *session) printOutcome(ctx context.Context, name string, err error) error {
	ctx, cancel := lastLook(ctx, err)
	defer cancel()
	return cmp.Or(s.print(s.outcomeOf(ctx, name)), err)
}

// lastLook returns the context to read in how the Runs stand that a command waited for until
// err. When it did not wait for their end, as it was interrupted or lost the kernel, that
// takes no more than a moment.
func lastLook(ctx context.Context, err error) (context.Context, context.CancelFunc) {
	if _, ended := errors.AsType[*exitError](err); err == nil || ended {
		return ctx, func() {}
	}
	return context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
}

// outcomeOf returns how the Run named name stands. It is made already, so when that cannot be
// read, it says so.
func (s *session) outcomeOf(ctx context.Context, name string) outcome.Run {
	r, err := s.reader().Read(ctx, name, s.held)
	if err != nil {
		r.Say("The Run is made. How it stands could not be read: " + errorText(err))
	}
	return r
}

// reader reads how Runs stand, for who reads the document of a command.
func (s *session) reader() outcome.Reader {
	return outcome.Reader{Call: s.call, Words: outcome.Words{
		Again: func(run string, goes bool) string {
			if goes {
				return "Follow it with up1x logs " + run + " --follow."
			}
			return ""
		},
		Log:   func(run string) string { return "There is more of its log: read it with up1x logs " + run + "." },
		Steps: func(run string) string { return "It has more steps: list them with up1x get run/" + run + " --runs." },
	}}
}
