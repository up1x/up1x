package cli

import (
	"cmp"
	"context"
	"errors"
	"os"
	"slices"
	"strings"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/workspace"
)

// cmdStatus writes how the workspace is: the objects of the kinds from Packages,
// those that are not Ready first and those that are stopped by themselves, the Runs
// that have not ended, and the Inputs that await an answer. It leaves out what there
// is none of, and on a server what the caller may not list. It says so first when an
// agent at the command line counts as the user. It only reads.
func cmdStatus(ctx context.Context, s *session, _ *flags) error {
	var d api.Discovery
	notLoaded := s.call(ctx, api.MethodDiscover, nil, &d)
	if je, ok := errors.AsType[*jsonrpc.Error](notLoaded); notLoaded != nil && (!ok || je.Reason() != api.ReasonNotLoaded) {
		return notLoaded
	}
	trusted, err := s.agentsTrusted()
	if err != nil {
		return err
	}
	if trusted != "" {
		say(s.env.Stdout, "%s\n\n", trusted)
	}
	if notLoaded != nil {
		return s.printNotLoaded(notLoaded)
	}
	s.notLoaded = d.NotLoaded
	s.warnNotLoaded()
	objs, err := s.objectsOfPackages(ctx, d.Kinds)
	if err != nil {
		return err
	}
	var ended []string
	for _, p := range finalPhases {
		ended = append(ended, "status.phase!="+string(p))
	}
	runs, err := listAs[runObject](ctx, s, kinds.Run, strings.Join(ended, ","))
	if err != nil {
		return err
	}
	inputs, err := listAs[inputObject](ctx, s, kinds.Input, "status.phase="+string(kinds.InputPending))
	if err != nil {
		return err
	}

	var parts []string
	part := func(title string, rows [][]string) {
		if len(rows) == 1 {
			return
		}
		var b strings.Builder
		say(&b, "%s\n", title)
		printRows(&b, rows)
		parts = append(parts, b.String())
	}
	var running, stopped []object.Object
	for _, o := range objs {
		if isStopped(o) {
			stopped = append(stopped, o)
		} else {
			running = append(running, o)
		}
	}
	part(msg(msgStatusObjects), objectRows(running))
	part(msg(msgStatusStopped), stoppedRows(stopped))
	part(msg(msgStatusRuns), runRows(runs))
	part(msg(msgStatusInputs), inputRows(inputs, runs))
	if len(parts) == 0 {
		parts = append(parts, msg(msgStatusNothing)+"\n")
	}
	say(s.env.Stdout, "%s", strings.Join(parts, "\n"))
	return nil
}

// finalPhases are the phases of a Run that has ended.
var finalPhases = []kinds.Phase{
	kinds.PhaseSucceeded, kinds.PhaseFailed, kinds.PhaseCancelled, kinds.PhaseDenied, kinds.PhaseExpired, kinds.PhaseStale, kinds.PhaseCompensated,
}

// printNotLoaded says what to do for a kernel that has nothing installed, as
// notLoaded, its error, tells: a workspace with Packages from outside that the user
// does not trust yet is trusted before it is applied.
func (s *session) printNotLoaded(notLoaded error) error {
	if s.remote == nil {
		folder, err := userFolder()
		if err != nil {
			return err
		}
		if _, known, err := folder.Lookup(s.entry.Dir); err != nil {
			return err
		} else if !known && s.needsTrust() {
			say(s.env.Stdout, "%s\n", msg(msgNotTrusted, s.entry.Dir))
			return nil
		}
	}
	je, _ := errors.AsType[*jsonrpc.Error](notLoaded)
	say(s.env.Stdout, "%s\n", printableLines(je.Message))
	return nil
}

// needsTrust reports whether the files of the workspace, which trust.yaml does not
// have, list a Package from outside that no rule of the user trusts.
func (s *session) needsTrust() bool {
	root, err := os.OpenRoot(s.entry.Dir)
	if err != nil {
		return false
	}
	defer func() { _ = root.Close() }()
	files, err := workspace.Load(root, s.entry.Name)
	if err != nil {
		return false
	}
	items, err := apply.OutsideItems(files)
	if err != nil || len(items) == 0 {
		return false
	}
	rule, err := apply.TrustedBy(s.cfg, s.entry.Dir, files)
	return err == nil && rule == ""
}

// objectsOfPackages returns the objects of those of all that come from Packages.
func (s *session) objectsOfPackages(ctx context.Context, all []api.KindInfo) ([]object.Object, error) {
	var objs []object.Object
	for _, k := range all {
		if k.Package == "" || k.Abstract {
			continue
		}
		list, err := s.listMine(ctx, api.ListParams{APIVersion: k.APIVersion, Kind: k.Names.Kind})
		if err != nil {
			return nil, err
		}
		objs = append(objs, list...)
	}
	return objs, nil
}

// listMine returns every object that p selects, or none of a kind that the
// caller may not list.
func (s *session) listMine(ctx context.Context, p api.ListParams) ([]object.Object, error) {
	list, err := s.list(ctx, p)
	if je, ok := errors.AsType[*jsonrpc.Error](err); ok && je.Code == jsonrpc.CodeDenied {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return list.Items, nil
}

// listAs returns the objects of a kernel kind that fields selects, as T.
func listAs[T any](ctx context.Context, s *session, kind, fields string) ([]T, error) {
	list, err := s.listMine(ctx, api.ListParams{APIVersion: kinds.APIVersion, Kind: kind, FieldSelector: fields})
	if err != nil {
		return nil, err
	}
	out := make([]T, len(list))
	for i, o := range list {
		if err := convert(o, &out[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// objectRows returns the table of objs: those that are not Ready first, with
// why, and the others in the order they have.
func objectRows(objs []object.Object) [][]string {
	head := []string{"KIND", "NAME", "READY", "AGE", ""}
	rows := [][]string{head}
	var fine [][]string
	for _, o := range objs {
		ready, why := readyOf(o)
		row := []string{o.Kind, o.Metadata.Name, cmp.Or(ready, "-"), ageOfObject(o), ""}
		if ready == "" || ready == string(object.ConditionTrue) {
			fine = append(fine, row)
			continue
		}
		head[4], row[4] = "MESSAGE", why
		rows = append(rows, row)
	}
	return append(rows, fine...)
}

// isStopped reports whether o is stopped as its suspend says, and nothing else is
// wrong with it. A kind that tells whether it is Ready says so there.
func isStopped(o object.Object) bool {
	ready, _ := readyOf(o)
	if ready == "" {
		return o.Spec[fieldSuspend] == true
	}
	return ready != string(object.ConditionTrue) && readyCondition(o)["reason"] == render.ReasonSuspended
}

func stoppedRows(objs []object.Object) [][]string {
	rows := [][]string{{"KIND", "NAME", "AGE"}}
	for _, o := range objs {
		rows = append(rows, []string{o.Kind, o.Metadata.Name, ageOfObject(o)})
	}
	return rows
}

func runRows(runs []runObject) [][]string {
	rows := [][]string{{"RUN", "TARGET", "ACTION", "PHASE", "FOR"}}
	for _, r := range runs {
		rows = append(rows, []string{
			shortID(r.Metadata.Name), r.Spec.Target.Kind + "/" + r.Spec.Target.Name, r.Spec.Action, string(r.Status.Phase), shortDuration(ageOfRun(r)),
		})
	}
	return rows
}

// inputRows returns the table of inputs, with the command that answers each.
// runs has the Runs that they are of, but for those that the caller may not see.
func inputRows(inputs []inputObject, runs []runObject) [][]string {
	rows := [][]string{{"TARGET", "ACTION", "TYPE", "ANSWER WITH"}}
	for _, in := range inputs {
		row := []string{"-", "-", in.Spec.Type, "up1x approve " + in.Spec.RunRef}
		if i := slices.IndexFunc(runs, func(r runObject) bool { return r.Metadata.Name == in.Spec.RunRef }); i >= 0 {
			target := runs[i].Spec.Target
			row[0], row[1] = target.Kind+"/"+target.Name, runs[i].Spec.Action
		}
		rows = append(rows, row)
	}
	return rows
}
