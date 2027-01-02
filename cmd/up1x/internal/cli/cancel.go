package cli

import (
	"context"
	"strings"

	"github.com/up1x/up1x/cmd/up1x/internal/outcome"
	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	kernelrun "github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/sudoers"
)

// cmdCancel cancels a Run, or the only one on an object that has not ended.
func cmdCancel(ctx context.Context, s *session, f *flags) error {
	name, err := s.runOr(ctx, f.args[0], s.openRun)
	if err != nil {
		return err
	}
	var res api.RunResult
	if err := s.call(ctx, api.MethodCancel, api.CancelParams{Run: name}, &res); err != nil {
		return err
	}
	if s.env.doc != nil {
		r := s.outcomeOf(ctx, name)
		switch {
		case r.Phase.Final():
		case res.Run.Status["cancelling"] == true:
			r.Say("To end it at once: up1x cancel " + name + ".")
		default:
			r.Say("It is asked to stop, and may still end otherwise.")
		}
		return s.print(r)
	}
	// A Run being invoked is only asked to stop, and one the caller may not
	// read has no status.
	which := shortID(name)
	var r runObject
	if err := convert(res.Run, &r); err == nil && r.Spec.Target.Name != "" {
		which = titleOf(r) + " (" + which + ")"
	}
	text := msg(msgCancelRequested, which)
	if res.Run.Status["phase"] == string(kinds.PhaseCancelled) {
		text = msg(msgRunCancelled, which)
	} else if res.Run.Status["cancelling"] == true {
		text = msg(msgCancelFinally, which, shortID(name))
	}
	say(s.env.Stdout, "%s\n", text)
	return nil
}

// openRun returns the name of the only Run on the object ref that has not ended and is no step.
// The error says which there are, what a step belongs to, or how the last Run ended.
func (s *session) openRun(ctx context.Context, ref api.Ref) (string, error) {
	var o object.Object
	if err := s.call(ctx, api.MethodGet, api.GetParams{Ref: ref}, &o); err != nil {
		return "", err
	}
	// One that has not ended may be older than any page of the newest ones.
	list, err := s.list(ctx, api.ListParams{
		APIVersion: kinds.APIVersion, Kind: kinds.Run, LabelSelector: kernelrun.LabelTarget + "=" + o.Metadata.UID, FieldSelector: notEnded(),
	})
	if err != nil {
		return "", err
	}
	var own, steps []runObject
	for _, item := range list.Items {
		var r runObject
		if err := convert(item, &r); err != nil {
			return "", err
		}
		if r.Spec.ParentRun == "" {
			own = append(own, r)
		} else {
			steps = append(steps, r)
		}
	}
	name := sudoers.Printable(outcome.Target(o.Kind, o.Metadata.Name))
	switch {
	case len(own) == 1:
		return own[0].Metadata.Name, nil
	case len(own) > 1:
		var all []string
		for _, r := range own {
			all = append(all, shortID(r.Metadata.Name)+" ("+titleOf(r)+" "+word(r.Status.Phase)+")")
		}
		return "", usage("%s", msg(msgCancelWhich, name, len(own), strings.Join(all, ", ")))
	case len(steps) > 0:
		top, err := s.topOf(ctx, steps[0])
		whole, id := titleOf(top), top.Metadata.Name
		if err != nil {
			// The caller may not read what is above it.
			whole, id = outcome.Target(kinds.Run, shortID(top.Spec.ParentRun)), top.Spec.ParentRun
		}
		return "", usage("%s", msg(msgCancelStep, name, whole, shortID(id)))
	}
	last, err := s.newestRun(ctx, o.Metadata.UID)
	if err != nil {
		return "", err
	}
	if last == nil {
		return "", usage("%s", msg(msgCancelNone, name))
	}
	return "", usage("%s", msg(msgCancelEnded, standsText(*last)))
}
