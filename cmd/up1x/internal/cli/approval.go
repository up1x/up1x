package cli

import (
	"context"
	"strings"

	"github.com/up1x/up1x/cmd/up1x/internal/outcome"
	"github.com/up1x/up1x/cmd/up1x/internal/steps"
	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/render"
	kernelrun "github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/sudoers"
)

// showApproval writes, once, what the approvals of the Run named name are about,
// which is the same for each of them, such as in.
func (s *session) showApproval(ctx context.Context, name string, in inputObject) error {
	if s.shown[name] {
		return nil
	}
	s.shown[name] = true
	var r runObject
	if err := s.call(ctx, api.MethodGet, api.GetParams{APIVersion: kinds.APIVersion, Kind: kinds.Run, Name: name}, &r); err != nil {
		return err
	}
	s.printApproval(name, r, in.Spec.Plan, s.shapes(ctx))
	return nil
}

// askApproval shows what the approval in of the Run named name is about and asks for it. It
// returns approve, reject, or errLater, whichever command asks.
func (s *session) askApproval(ctx context.Context, name string, in inputObject) (string, error) {
	if err := s.showApproval(ctx, name, in); err != nil {
		return "", err
	}
	say(s.env.Stdout, "\n")
	return s.askFor(ctx, msg(msgApproveQuestion), func(line string) (string, bool) {
		switch strings.ToLower(strings.TrimSpace(line)) {
		case "y", "yes":
			return kinds.AnswerApprove, true
		case "n", "no":
			return kinds.AnswerReject, true
		}
		return "", false
	})
}

// leave keeps the command from asking for the answers to pending, which the person left for
// later.
func (s *session) leave(pending []inputObject) {
	if s.postponed == nil {
		s.postponed = map[string]bool{}
	}
	for _, in := range pending {
		s.postponed[in.Spec.RunRef] = true
		s.asked[in.Metadata.Name] = true
	}
}

// rejects reports whether the answer p rejects the Input in, which denies its Run.
func rejects(in inputObject, p api.AnswerParams) bool {
	return p.Reject || in.Spec.Type == kinds.InputApproval && p.Value == kinds.AnswerReject
}

// tellRejected tells what follows from the rejection of the Input in of the Run named name,
// where the end of that Run does not show it, and how to go on. What the caller may not read
// is left out.
func (s *session) tellRejected(ctx context.Context, name string, in inputObject) {
	r, err := s.run(ctx, name)
	if err != nil {
		return
	}
	if t := r.Spec.Target; r.Spec.ParentRun == "" && r.Metadata.Labels[kernelrun.LabelLifecycle] == render.LifecycleDelete &&
		r.Spec.CausedBy != nil && r.Spec.CausedBy.Apply != nil {
		s.env.note(msg(msgPruneStays, sudoers.Printable(outcome.Target(t.Kind, t.Name))))
		return
	}
	// A step is run again with the whole that it is of.
	top, err := s.topOf(ctx, r)
	if err != nil {
		return
	}
	switch id := shortID(top.Metadata.Name); {
	case !steps.Has(top):
	case top.Metadata.Name != name:
		s.env.note(msg(msgStepRejected, titleOf(top), id))
	case requested(in):
		s.env.note(msg(msgAskRejected, id))
	}
}
