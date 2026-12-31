package cli

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/up1x/up1x/cmd/up1x/internal/steps"
	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/ids"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	kernelrun "github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/sudoers"
)

func cmdLogs(ctx context.Context, s *session, f *flags) error {
	name, err := s.loggedRun(ctx, f.args[0])
	if err != nil {
		return err
	}
	out := &written{Writer: s.env.Stdout}
	s.program = out
	until := ""
	if f.follow {
		until = name
	}
	return s.printLogs(ctx, name, until, out)
}

// loggedRun returns the name of the Run whose log text asks for: the Run that it names, or
// else the last one on the object that it names.
func (s *session) loggedRun(ctx context.Context, text string) (string, error) {
	if kind, name, ok := strings.Cut(text, "/"); ok {
		k, err := s.kind(ctx, kind)
		if err != nil {
			return "", err
		}
		if k.Names.Kind == kinds.Run {
			return s.runName(ctx, name)
		}
		ref, err := s.target(ctx, text)
		if err != nil {
			return "", err
		}
		return s.lastRun(ctx, ref)
	}
	var noRun error
	if _, err := ids.Resolve(strings.TrimPrefix(text, "…"), nil); !errors.Is(err, ids.ErrInvalidRef) {
		var name string
		if name, noRun = s.runName(ctx, text); noRun == nil {
			return name, nil
		}
	}
	ref, err := s.runTarget(ctx, text)
	if err != nil {
		if noRun != nil {
			return "", noRun
		}
		return "", err
	}
	return s.lastRun(ctx, ref)
}

// lastRun returns the name of the last Run on the object ref that is no dry run, and says on
// standard error which that is. A Service has a log of its program instead, and the error
// then says where.
//
// shortcut: it reads every Run of the object; let api/list give the newest first when an
// object keeps so many that this takes long.
func (s *session) lastRun(ctx context.Context, ref api.Ref) (string, error) {
	var o object.Object
	if err := s.call(ctx, api.MethodGet, api.GetParams{Ref: ref}, &o); err != nil {
		return "", err
	}
	name := sudoers.Printable(o.Kind + "/" + o.Metadata.Name)
	out, _ := o.Status["outputs"].(map[string]any)
	if file, _ := out["log"].(string); file != "" {
		return "", usage("%s", msg(msgLogsFile, name, sudoers.Printable(file)))
	}
	if host, _ := out["host"].(string); host != "" && out["container"] != nil {
		return "", usage("%s", msg(msgLogsDocker, name, sudoers.Printable(host)))
	}
	runs, err := steps.List(ctx, s.call, kernelrun.LabelTarget+"="+o.Metadata.UID, "")
	if err != nil {
		return "", err
	}
	for _, r := range slices.Backward(runs) {
		if !r.Spec.DryRun {
			s.sayLogOf(r)
			return r.Metadata.Name, nil
		}
	}
	return "", usage("%s", msg(msgLogsNone, name))
}

// sayLogOf says on standard error that the log of the Run r comes.
func (s *session) sayLogOf(r runObject) {
	phase := string(r.Status.Phase)
	if at, err := time.Parse(time.RFC3339Nano, r.Status.FinishedAt); err == nil {
		phase = msg(msgPhaseAgo, phase, shortDuration(time.Since(at)))
	}
	say(s.env.Stderr, "%s\n", msg(msgRunEnded, titleOf(r), phase, shortID(r.Metadata.Name)))
}

// printLogs prints on out the log of the Run named name, and then those of its steps, in the
// order they were made, each after a line on standard error that says which. Unless until is
// empty, it goes on until the Run ends, or the one named until, which it is a step of: a step
// may await an answer for long after that.
func (s *session) printLogs(ctx context.Context, name, until string, out *written) error {
	var own shownLog
	told := map[string]bool{}
	for {
		over, err := s.hasEnded(ctx, until)
		if err != nil {
			return err
		}
		var r runObject
		if err := s.call(ctx, api.MethodGet, api.GetParams{APIVersion: kinds.APIVersion, Kind: kinds.Run, Name: name}, &r); err != nil {
			return err
		}
		// Read before its steps and its log, a Run that ended has no more of them.
		ended := r.Status.Phase.Final()
		if err := s.printHeld(ctx, name, &own, ended); err != nil {
			return err
		}
		below, err := steps.Of(ctx, s.call, r)
		if err != nil {
			return err
		}
		for _, step := range below {
			if told[step.Metadata.Name] {
				continue
			}
			told[step.Metadata.Name] = true
			if out.inLine && s.env.isTerminal(s.env.Stdout) {
				say(s.env.Stderr, "\n")
			}
			s.sayLogOf(step)
			// On a server the caller may know of a step and not read it.
			if err := s.printLogs(ctx, step.Metadata.Name, until, out); err != nil && !steps.Refused(err) {
				return err
			}
		}
		if ended || over {
			return nil
		}
		if err := sleep(ctx); err != nil {
			return err
		}
	}
}

// hasEnded reports whether the Run named name has ended. Without a name there is none to wait for.
func (s *session) hasEnded(ctx context.Context, name string) (bool, error) {
	if name == "" {
		return true, nil
	}
	var r runObject
	err := s.call(ctx, api.MethodGet, api.GetParams{APIVersion: kinds.APIVersion, Kind: kinds.Run, Name: name}, &r)
	return r.Status.Phase.Final(), err
}

// runsOf prints the Runs on the object ref, or the steps of ref when that is a Run.
func (s *session) runsOf(ctx context.Context, ref api.Ref, format string) error {
	var o object.Object
	if err := s.call(ctx, api.MethodGet, api.GetParams{Ref: ref}, &o); err != nil {
		return err
	}
	labels := kernelrun.LabelTarget + "=" + o.Metadata.UID
	if o.Kind == kinds.Run {
		labels = kernelrun.LabelChildOf + "=" + o.Metadata.Name
	}
	list, err := s.list(ctx, api.ListParams{APIVersion: kinds.APIVersion, Kind: kinds.Run, LabelSelector: labels})
	if err != nil {
		return err
	}
	if o.Kind == kinds.Run {
		// One that reads a Secret for its parent is no step.
		list.Items = slices.DeleteFunc(list.Items, func(o object.Object) bool { return o.Metadata.Labels[kernelrun.LabelResolvesFor] != "" })
	}
	if format != "" {
		return s.print(list, format)
	}
	k, err := s.kind(ctx, kinds.Run)
	if err != nil {
		return err
	}
	if o.Kind != kinds.Run {
		printObjects(s, k, list.Items)
		return nil
	}
	t := tableOf(k, list.Items)
	rows := [][]string{slices.Insert(t.head(), 1, "STEP")}
	for _, o := range list.Items {
		rows = append(rows, slices.Insert(t.row(o), 1, cmp.Or(o.Metadata.Labels[kernelrun.LabelStep], "-")))
	}
	printRows(s.env.Stdout, rows)
	return nil
}
