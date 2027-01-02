package cli

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"

	"github.com/up1x/up1x/cmd/up1x/internal/steps"
	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
)

// toApprove returns the Runs that up1x approve answers: those that the user names, or
// at a terminal all that await an answer of theirs. When there are none it says so.
func (s *session) toApprove(ctx context.Context, f *flags) ([]string, error) {
	switch {
	case f.applyID != "" && len(f.args) == 0:
		return s.runsOfApply(ctx, f.applyID)
	case f.applyID == "" && len(f.args) == 1:
		name, err := s.runName(ctx, f.args[0])
		return []string{name}, err
	case f.applyID != "":
		return nil, usage("name either a Run or, with --apply, an apply; see up1x approve --help")
	}
	inputs, err := listAs[inputObject](ctx, s, kinds.Input, "status.phase="+string(kinds.InputPending))
	if err != nil {
		return nil, err
	}
	if f.reject || !s.interactive() {
		return nil, s.unnamed(ctx, inputs)
	}
	// The name of an Input begins with the time it was made at.
	slices.SortFunc(inputs, func(a, b inputObject) int { return strings.Compare(a.Metadata.Name, b.Metadata.Name) })
	var runs []string
	for _, in := range inputs {
		if slices.Contains(runs, in.Spec.RunRef) {
			continue
		}
		mine, err := s.toAsk(ctx, []inputObject{in})
		if err != nil {
			return nil, err
		}
		if len(mine) > 0 {
			runs = append(runs, in.Spec.RunRef)
		}
	}
	// Whose each is to answer is asked again before its question: none of them was asked yet.
	clear(s.asked)
	if len(runs) == 0 {
		say(s.env.Stdout, "%s\n", msg(msgApproveNothing))
	}
	return runs, nil
}

// unnamed is the error of up1x approve that names no Run where it has to, and lists inputs,
// which await an answer.
func (s *session) unnamed(ctx context.Context, inputs []inputObject) error {
	text := msg(msgApproveUnnamed)
	if len(inputs) > 0 {
		runs, err := listAs[runObject](ctx, s, kinds.Run, "status.phase="+string(kinds.PhaseAwaitingInput))
		if err != nil {
			return err
		}
		text += "\n  " + msg(msgStatusWaits) + "\n      " + strings.Join(s.statusLines(waitingLines(inputs, runs)), "\n      ")
	}
	return usage("%s", text)
}

// run returns the Run named name.
func (s *session) run(ctx context.Context, name string) (r runObject, err error) {
	err = s.call(ctx, api.MethodGet, api.GetParams{APIVersion: kinds.APIVersion, Kind: kinds.Run, Name: name}, &r)
	return r, err
}

// topOf returns the Run at the top of those that r is a step of, however deep, or r itself.
// With an error it returns the last one that it could read.
func (s *session) topOf(ctx context.Context, r runObject) (runObject, error) {
	for r.Spec.ParentRun != "" {
		above, err := s.run(ctx, r.Spec.ParentRun)
		if err != nil {
			return r, err
		}
		r = above
	}
	return r, nil
}

// wholesOf returns the Run at the top of each of runs that is a step, by the name of the
// step, unless that has ended or the caller may not read it. What such a whole did so far is
// not told once the command waits for it.
func (s *session) wholesOf(ctx context.Context, runs []string) (map[string]string, error) {
	wholes := map[string]string{}
	s.passed = map[string]int64{}
	for _, name := range runs {
		r, err := s.run(ctx, name)
		if err != nil {
			return nil, err
		}
		top, err := s.topOf(ctx, r)
		if _, refused := errors.AsType[*jsonrpc.Error](err); err != nil && !refused {
			return nil, err
		}
		whole := top.Metadata.Name
		if whole == name || top.Status.Phase.Final() {
			continue
		}
		wholes[name] = whole
		if _, ok := s.passed[whole]; ok {
			continue
		}
		if err := s.pass(ctx, top); err != nil {
			return nil, err
		}
	}
	return wholes, nil
}

// pass reads, without telling, the steps of the Run r that ended and the log of r.
func (s *session) pass(ctx context.Context, r runObject) error {
	open, _, err := steps.Open(ctx, s.call, r)
	if err != nil {
		return err
	}
	for _, above := range append(open, r) {
		if _, err := s.ended.Below(ctx, s.call, above); err != nil {
			return err
		}
	}
	s.passSteps(ctx, r)
	var after int64
	for {
		logs, err := s.printLog(ctx, r.Metadata.Name, &after, io.Discard, io.Discard)
		if err != nil {
			return err
		}
		if logs.Ended || len(logs.Entries) == 0 {
			break
		}
	}
	s.passed[r.Metadata.Name] = after
	return nil
}

// toFollow returns the Runs that up1x approve waits for once it asked about runs: once each
// of wholes that a Run goes on in, which tells of its other steps too, and the others
// themselves. A Run that was rejected or left for later goes on in none.
func (s *session) toFollow(runs, rejected []string, wholes map[string]string) (out []string) {
	followed := map[string]bool{}
	for _, name := range runs {
		if !s.postponed[name] && !slices.Contains(rejected, name) {
			followed[wholes[name]] = true
		}
	}
	for _, name := range runs {
		if whole := wholes[name]; whole != "" && followed[whole] {
			name = whole
		}
		if !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}

// awaitStep waits for the Run named step as awaitRun does, and then for whole, which it is a
// step of. When the step still awaits an answer nothing of the whole is waited for.
func (s *session) awaitStep(ctx context.Context, step, whole string, f *flags, questions bool) error {
	s.follows = true
	err := s.awaitRun(ctx, step, f, questions)
	s.follows = false
	if ended, ok := errors.AsType[*exitError](err); err != nil && (!ok || ended.code == ExitAwaiting) {
		return err
	}
	if l := s.lists[whole]; l != nil {
		l.any = true // The line of the step is above those of the whole.
	}
	return s.awaitRun(ctx, whole, f, questions)
}
