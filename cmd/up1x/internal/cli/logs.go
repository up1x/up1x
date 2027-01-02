package cli

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/up1x/up1x/cmd/up1x/internal/outcome"
	"github.com/up1x/up1x/cmd/up1x/internal/steps"
	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/ids"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	kernelrun "github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/sudoers"
)

func cmdLogs(ctx context.Context, s *session, f *flags) error {
	if f.follow && f.output != "" {
		return usage("--follow prints a log as it comes, and -o one document; give one of them")
	}
	name, err := s.runOr(ctx, f.args[0], s.lastRun)
	if err != nil {
		return err
	}
	if f.output != "" {
		reader := s.reader()
		reader.Whole = true
		r, err := reader.Read(ctx, name, nil)
		if err != nil {
			return err
		}
		return s.print(r)
	}
	out := &written{Writer: s.env.Stdout}
	s.program = out
	until := ""
	if f.follow {
		until = name
	}
	return s.printLogs(ctx, name, until, 0, nil, out)
}

// runOr returns the name of the Run that text names, or else what of returns for the object
// that it names. An id that more than one Run has is an error, whatever else has that name.
func (s *session) runOr(ctx context.Context, text string, of func(context.Context, api.Ref) (string, error)) (string, error) {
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
		return of(ctx, ref)
	}
	var noRun error
	if _, err := ids.Resolve(text, nil); !errors.Is(err, ids.ErrInvalidRef) {
		var name string
		if name, noRun = s.runName(ctx, text); noRun == nil {
			return name, nil
		}
		if ue, ok := errors.AsType[*usageError](noRun); ok && ue.ambiguous {
			return "", noRun
		}
	}
	ref, err := s.runTarget(ctx, text)
	if err != nil {
		if noRun != nil {
			return "", noRun
		}
		return "", err
	}
	return of(ctx, ref)
}

// runPage is a page of a list of Runs.
type runPage struct {
	Items           []runObject `json:"items"`
	ResourceVersion string      `json:"resourceVersion"`
	Continue        string      `json:"continue"`
}

// lastRun returns the name of the last Run on the object ref that is no dry run, and says on
// standard error which that is. A Service has a log of its program instead, and the error
// then says where.
func (s *session) lastRun(ctx context.Context, ref api.Ref) (string, error) {
	var o object.Object
	if err := s.call(ctx, api.MethodGet, api.GetParams{Ref: ref}, &o); err != nil {
		return "", err
	}
	name := sudoers.Printable(outcome.Target(o.Kind, o.Metadata.Name))
	out, _ := o.Status["outputs"].(map[string]any)
	if file, _ := out["log"].(string); file != "" {
		return "", usage("%s", msg(msgLogsFile, name, sudoers.Printable(file)))
	}
	if host, _ := out["host"].(string); host != "" && out["container"] != nil {
		return "", usage("%s", msg(msgLogsDocker, name, sudoers.Printable(host)))
	}
	r, err := s.newestRun(ctx, o.Metadata.UID)
	if err != nil {
		return "", err
	}
	if r == nil {
		return "", usage("%s", msg(msgLogsNone, name))
	}
	say(s.env.Stderr, "%s %s\n", s.sign(signOf(r.Status.Phase)), standsText(*r))
	return r.Metadata.Name, nil
}

// newestRun returns the last Run on the object uid that is no dry run, or nil without one.
func (s *session) newestRun(ctx context.Context, uid string) (*runObject, error) {
	p := api.ListParams{APIVersion: kinds.APIVersion, Kind: kinds.Run, LabelSelector: kernelrun.LabelTarget + "=" + uid, Reverse: true, Limit: 20}
	for {
		var page runPage
		if err := s.call(ctx, api.MethodList, p, &page); err != nil {
			return nil, err
		}
		for i := range page.Items {
			if !page.Items[i].Spec.DryRun {
				return &page.Items[i], nil
			}
		}
		if p.Continue = page.Continue; p.Continue == "" {
			return nil, nil //nolint:nilnil // the caller says that there is none
		}
	}
}

// standsText tells how the Run r stands or ended and when, with its id.
func standsText(r runObject) string {
	text := titleOf(r) + " " + word(r.Status.Phase)
	if at, ok := timeOf(r.Status.FinishedAt); ok {
		text += " " + ago(at)
	}
	return text + " (" + shortID(r.Metadata.Name) + ")"
}

// sayLogOfStep says on standard error with line, that of a step, that its log comes on out.
func (s *session) sayLogOfStep(line string, out *written) {
	if out.inLine && s.env.isTerminal(s.env.Stdout) {
		line, out.inLine = "\n"+line, false
	}
	say(s.env.Stderr, "%s\n", line)
}

// printLogs prints on out the log of the Run named name, and then those of its steps, in the
// order they were made, each after its line on standard error. These are steps at level of list,
// which is nil for that of the Run itself. Unless until is empty, it goes on until the Run ends,
// or the one named until, which it is a step of: a step may await an answer for long after that.
func (s *session) printLogs(ctx context.Context, name, until string, level int, list *stepList, out *written) error {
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
		if list == nil && len(below) > 0 {
			list = s.listOf(ctx, r)
		}
		for _, step := range below {
			if told[step.Metadata.Name] {
				continue
			}
			told[step.Metadata.Name] = true
			s.sayLogOfStep(s.stepRow(list, level, stepName(r, step), step, s.noteOf(step, nil)), out)
			// On a server the caller may know of a step and not read it.
			if err := s.printLogs(ctx, step.Metadata.Name, until, level+1, list, out); err != nil && !steps.Refused(err) {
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
		return s.printAPI(list)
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
