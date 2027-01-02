package cli

import (
	"cmp"
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/up1x/up1x/cmd/up1x/internal/outcome"
	"github.com/up1x/up1x/cmd/up1x/internal/steps"
	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/ids"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/render"
	kernelrun "github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/sudoers"
	"github.com/up1x/up1x/kernel/workspace"
)

// standing is how a workspace is, as up1x status reads it. Of a server it leaves out what the
// caller may not list.
type standing struct {
	// project is the name of the Project, and trusted the line that tells that an agent at the
	// command line counts as the user.
	project, trusted string
	// notSetUp says what to do for a kernel that has nothing to show, and is empty for any other.
	notSetUp string
	// kinds are all kinds, objs the objects of those from Packages, runs the Runs that have not
	// ended, and inputs the Inputs that await an answer.
	kinds  []api.KindInfo
	objs   []object.Object
	runs   []runObject
	inputs []inputObject
	// failed are the Runs that lastFailed gives, without those on objects that are gone.
	failed []runObject
}

// cmdStatus tells how the workspace is. It says so first when an agent at the command line
// counts as the user. It only reads.
func cmdStatus(ctx context.Context, s *session, f *flags) error {
	st, err := s.readStanding(ctx)
	if err != nil {
		return err
	}
	if f.output != "" {
		s.warnNotLoaded()
		return s.print(s.statusOf(st))
	}
	s.printStanding(ctx, st)
	return nil
}

// readStanding reads how the workspace is.
func (s *session) readStanding(ctx context.Context) (st standing, err error) {
	var d api.Discovery
	notLoaded := s.call(ctx, api.MethodDiscover, nil, &d)
	if je, ok := errors.AsType[*jsonrpc.Error](notLoaded); notLoaded != nil && (!ok || je.Reason() != api.ReasonNotLoaded) {
		return st, notLoaded
	}
	if st.trusted, err = s.agentsTrusted(); err != nil {
		return st, err
	}
	if notLoaded != nil {
		st.notSetUp, err = s.whyNotLoaded(notLoaded)
		return st, err
	}
	s.notLoaded = d.NotLoaded
	st.kinds = d.Kinds
	if st.objs, err = s.objectsOfPackages(ctx, d.Kinds); err != nil {
		return st, err
	}
	if st.runs, err = listAs[runObject](ctx, s, kinds.Run, notEnded()); err != nil {
		return st, err
	}
	if st.inputs, err = listAs[inputObject](ctx, s, kinds.Input, "status.phase="+string(kinds.InputPending)); err != nil {
		return st, err
	}
	if st.failed, err = lastFailed(ctx, s.call); err != nil {
		return st, err
	}
	// Nothing can succeed any more on an object that is gone. Those of a kernel kind are not listed.
	st.failed = slices.DeleteFunc(st.failed, func(r runObject) bool {
		t := r.Spec.Target
		return t.APIVersion != kinds.APIVersion && !slices.ContainsFunc(st.objs, func(o object.Object) bool {
			return o.APIVersion == t.APIVersion && o.Kind == t.Kind && o.Metadata.Name == t.Name
		})
	})
	projects, err := s.listMine(ctx, api.ListParams{APIVersion: kinds.APIVersion, Kind: kinds.Project})
	if len(projects) > 0 {
		st.project = projects[0].Metadata.Name
	}
	return st, err
}

// failedFor is how long up1x status tells of a Run that failed.
const failedFor = 7 * 24 * time.Hour

// lastFailed returns, the newest first, each Run of the last days that did not succeed and that
// is the last one to have ended of its action on its target. Left out are steps, as the Run above
// them tells of them, dry runs, and the Runs of a lifecycle, which the condition Ready tells of. So
// are those that a person cancelled or denied. It reads no Run that is older.
func lastFailed(ctx context.Context, call steps.Call) ([]runObject, error) {
	// An object that was made again with the same name is the same to a person.
	type pair struct{ apiVersion, kind, name, action string }
	since, seen, failed := time.Now().Add(-failedFor), map[pair]bool{}, []runObject(nil)
	p := api.ListParams{
		APIVersion: kinds.APIVersion, Kind: kinds.Run, Reverse: true, Limit: 500,
		LabelSelector: "!" + kernelrun.LabelChildOf + ",!" + kernelrun.LabelLifecycle,
	}
	for {
		var page runPage
		if err := call(ctx, api.MethodList, p, &page); steps.Refused(err) {
			return nil, nil
		} else if err != nil {
			return nil, err
		}
		for _, r := range page.Items {
			if at, ok := ids.Time(r.Metadata.Name); ok && at.Before(since) {
				return failed, nil
			}
			t := r.Spec.Target
			of := pair{t.APIVersion, t.Kind, t.Name, r.Spec.Action}
			if r.Spec.DryRun || !r.Status.Phase.Final() || seen[of] {
				continue
			}
			seen[of] = true
			if slices.Contains([]kinds.Phase{kinds.PhaseFailed, kinds.PhaseExpired, kinds.PhaseStale}, r.Status.Phase) {
				failed = append(failed, r)
			}
		}
		if p.Continue = page.Continue; p.Continue == "" {
			return failed, nil
		}
	}
}

// whyFailed returns why the Run r did not succeed, behind the name of the step that made it fail
// and those of the steps in that. Without the right to read a step the error of r tells it.
func (s *session) whyFailed(ctx context.Context, r runObject) string {
	if at := failedAt(r); at != "" {
		below, _ := s.failedBelow(ctx, r)
		for _, step := range slices.Backward(below) {
			if stepName(r, step) == at {
				return at + ": " + cmp.Or(s.whyFailed(ctx, step), word(step.Status.Phase))
			}
		}
	}
	return s.noteOf(r, nil)
}

// The most that up1x status prints of what failed, and of the objects of a kind.
const mostFailed, mostNames = 10, 20

// statusLine is a line of a part of up1x status: title names what it is about, by says who asked
// for it and when, or why it is not Ready, and note is what follows. Below it is why it failed.
type statusLine struct{ title, by, note, why string }

// printStanding writes st: first what needs a person, which is what awaits an answer, failed or is
// not Ready, then what runs and what is stopped, and last the names of all objects. It leaves out
// what there is none of.
func (s *session) printStanding(ctx context.Context, st standing) {
	if st.trusted != "" {
		say(s.env.Stdout, "%s\n\n", st.trusted)
	}
	if st.notSetUp != "" {
		say(s.env.Stdout, "%s\n", st.notSetUp)
		return
	}
	s.warnNotLoaded()
	where := s.entry.Dir
	if s.remote != nil {
		where = "server " + s.remote.Name
	}
	head := where + ", kernel running"
	if st.project != "" {
		head = st.project + "  " + head
	}
	say(s.env.Stdout, "%s\n", s.env.signs(sudoers.Printable(head)))

	var failed, notReady, stopped []statusLine
	for _, r := range st.failed[:min(len(st.failed), mostFailed)] {
		failed = append(failed, statusLine{calledOf(r), askedAgo(r), "up1x logs " + shortID(r.Metadata.Name), s.whyFailed(ctx, r)})
	}
	for _, o := range st.objs {
		name := outcome.Target(o.Kind, o.Metadata.Name)
		if isStopped(o) {
			stopped = append(stopped, statusLine{title: name})
		} else if isNotReady(o) {
			_, why := readyOf(o)
			notReady = append(notReady, statusLine{title: name, by: why})
		}
	}
	s.listed = true
	s.printPart(signWaits, msg(msgStatusWaits), waitingLines(st.inputs, st.runs))
	s.printPart(signFailed, msg(msgStatusFailed), failed)
	if more := len(st.failed) - mostFailed; more > 0 {
		say(s.env.Stdout, "      %s\n", msg(msgStatusMoreFailed, more))
	}
	s.printPart(signFailed, msg(msgStatusNotReady), notReady)
	s.printPart(signRunning, msg(msgStatusRunning), runningLines(st.inputs, st.runs))
	s.printPart(signSkipped, msg(msgStatusStopped), stopped)
	s.listed = true
	s.printNames(st)
	if len(st.objs)+len(st.runs)+len(st.inputs)+len(st.failed) == 0 {
		s.gap()
		say(s.env.Stdout, "%s\n", msg(msgStatusNothing))
	}
}

// printPart writes lines below title, which c begins where the locale has it. The first part
// that has lines stands apart from what is above.
func (s *session) printPart(c sign, title string, lines []statusLine) {
	if len(lines) == 0 {
		return
	}
	s.gap()
	if !s.env.ascii() {
		title = s.sign(c) + " " + title
	}
	say(s.env.Stdout, "  %s\n", title)
	for _, l := range s.statusLines(lines) {
		say(s.env.Stdout, "      %s\n", l)
	}
}

// statusLines returns lines as they are printed, in columns.
func (s *session) statusLines(lines []statusLine) (out []string) {
	title, by := titleWidth, askedWidth
	for _, l := range lines {
		if n := utf8.RuneCountInString(l.title); n <= mostTarget {
			title = max(title, n)
		}
	}
	for _, l := range lines {
		columns := []column{{l.title, title}}
		if l.by != "" {
			columns = append(columns, column{l.by, by})
		}
		out = append(out, s.cells(columns, l.note))
		if l.why != "" {
			out = append(out, s.env.signs(sudoers.Printable(l.why)))
		}
	}
	return out
}

// printNames writes a line for each kind of st that has objects: its plural and their names.
func (s *session) printNames(st standing) {
	width := nameWidth
	lines := map[string][]string{}
	var plurals []string
	for _, k := range st.kinds {
		var names []string
		for _, o := range st.objs {
			if o.APIVersion == k.APIVersion && o.Kind == k.Names.Kind {
				names = append(names, sudoers.Printable(o.Metadata.Name))
			}
		}
		if len(names) == 0 {
			continue
		}
		if more := len(names) - mostNames; more > 0 {
			names = append(names[:mostNames], msg(msgMoreProblems, more))
		}
		plural := sudoers.Printable(k.Names.Plural)
		plurals, width = append(plurals, plural), max(width, utf8.RuneCountInString(plural))
		lines[plural] = append(lines[plural], strings.Join(names, "  "))
	}
	if len(plurals) > 0 {
		s.gap()
	}
	slices.Sort(plurals)
	for _, plural := range slices.Compact(plurals) {
		for _, names := range lines[plural] {
			say(s.env.Stdout, "  %s   %s\n", pad(plural, width), names)
		}
	}
}

// askedAgo tells who or what asked for the Run r, and when.
func askedAgo(r runObject) string {
	at, ok := ids.Time(r.Metadata.Name)
	if !ok {
		return askedBy(r)
	}
	return askedBy(r) + ", " + ago(at)
}

// waitingLines returns a line for each Run that inputs are of, with the command that answers them.
// runs has those Runs, but for the ones that the caller may not see.
func waitingLines(inputs []inputObject, runs []runObject) (lines []statusLine) {
	told := map[string]bool{}
	for _, in := range inputs {
		name := in.Spec.RunRef
		if told[name] {
			continue
		}
		told[name] = true
		l := statusLine{title: outcome.Target(kinds.Run, shortID(name)), note: "up1x approve " + shortID(name)}
		if i := slices.IndexFunc(runs, func(r runObject) bool { return r.Metadata.Name == name }); i >= 0 {
			l.title, l.by = calledOf(runs[i]), askedAgo(runs[i])
		}
		lines = append(lines, l)
	}
	return lines
}

// runningLines returns a line for each of runs, which have not ended, but for those that inputs
// are of and for the steps of another one.
func runningLines(inputs []inputObject, runs []runObject) (lines []statusLine) {
	for _, r := range runs {
		asks := slices.ContainsFunc(inputs, func(in inputObject) bool { return in.Spec.RunRef == r.Metadata.Name })
		if asks || slices.ContainsFunc(runs, func(above runObject) bool { return above.Metadata.Name == r.Spec.ParentRun }) {
			continue
		}
		l := statusLine{title: calledOf(r), by: askedAgo(r)}
		if r.Status.Phase != kinds.PhaseRunning {
			l.note = word(r.Status.Phase)
		}
		lines = append(lines, l)
	}
	return lines
}

// status is what up1x status answers with -o.
type status struct {
	// Workspace is the folder, which a server does not tell.
	Workspace string `json:"workspace,omitzero"`
	Project   string `json:"project,omitzero"`
	Kernel    string `json:"kernel"`
	// NotLoaded says why the kernel has nothing installed.
	NotLoaded string `json:"notLoaded,omitzero"`
	// TrustsAgents is set while an agent at the command line counts as the user.
	TrustsAgents bool            `json:"trustsAgents,omitzero"`
	Waiting      []waitingRun    `json:"waiting"`
	Failed       []failedRun     `json:"failed"`
	NotReady     []statusObject  `json:"notReady"`
	Stopped      []statusObject  `json:"stopped"`
	Running      []outcome.Brief `json:"running"`
	Objects      []statusObject  `json:"objects"`
}

// statusObject is an object as a person names it, with its condition Ready.
type statusObject struct {
	Target  string    `json:"target"`
	Ready   string    `json:"ready,omitzero"`
	Reason  string    `json:"reason,omitzero"`
	Message string    `json:"message,omitzero"`
	Created time.Time `json:"created,omitzero"`
}

// waitingRun is a Run that asks something: Type is that of the Input, and Next the command
// that answers it. Of a Run that the caller may not see there is only the name.
type waitingRun struct {
	outcome.Brief
	Type string `json:"type"`
	Next string `json:"next"`
}

// failedRun is a Run that lastFailed gives, with why it failed, and Next the command that prints
// its log.
type failedRun struct {
	outcome.Brief
	Error *kinds.RunError `json:"error,omitzero"`
	Next  string          `json:"next"`
}

// statusOf returns st as the document of up1x status has it.
func (s *session) statusOf(st standing) status {
	out := status{
		Workspace: validText(s.entry.Dir), Project: st.project, Kernel: "running", NotLoaded: cmp.Or(st.notSetUp, s.notLoaded), TrustsAgents: st.trusted != "",
		Waiting: []waitingRun{}, Failed: []failedRun{}, NotReady: []statusObject{}, Stopped: []statusObject{}, Running: []outcome.Brief{}, Objects: []statusObject{},
	}
	for _, o := range st.objs {
		c := readyCondition(o)
		x := statusObject{Target: outcome.Target(o.Kind, o.Metadata.Name), Created: outcome.CreatedAt(o.Metadata.UID)}
		x.Ready, _ = c["status"].(string)
		x.Reason, _ = c["reason"].(string)
		x.Message, _ = c["message"].(string)
		out.Objects = append(out.Objects, x)
		switch {
		case isStopped(o):
			out.Stopped = append(out.Stopped, x)
		case isNotReady(o):
			out.NotReady = append(out.NotReady, x)
		}
	}
	for _, r := range st.runs {
		out.Running = append(out.Running, outcome.BriefOf(r))
	}
	for _, r := range st.failed {
		out.Failed = append(out.Failed, failedRun{outcome.BriefOf(r), r.Status.Error, "up1x logs " + r.Metadata.Name})
	}
	for _, in := range st.inputs {
		w := waitingRun{Run: in.Spec.RunRef, Type: in.Spec.Type, Next: "up1x approve " + in.Spec.RunRef}
		if i := slices.IndexFunc(out.Running, func(r outcome.Brief) bool { return r.Run == in.Spec.RunRef }); i >= 0 {
			w.Brief = out.Running[i]
		}
		out.Waiting = append(out.Waiting, w)
	}
	return out
}

// finalPhases are the phases of a Run that has ended.
var finalPhases = []kinds.Phase{
	kinds.PhaseSucceeded, kinds.PhaseFailed, kinds.PhaseCancelled, kinds.PhaseDenied, kinds.PhaseExpired, kinds.PhaseStale, kinds.PhaseCompensated,
}

// notEnded selects the Runs that have not ended.
func notEnded() string {
	var not []string
	for _, p := range finalPhases {
		not = append(not, "status.phase!="+string(p))
	}
	return strings.Join(not, ",")
}

// whyNotLoaded returns what to do for a kernel that has nothing installed, as
// notLoaded, its error, tells: a workspace with Packages from outside that the user
// does not trust yet is trusted before it is applied.
func (s *session) whyNotLoaded(notLoaded error) (string, error) {
	if s.remote == nil {
		folder, err := userFolder()
		if err != nil {
			return "", err
		}
		if _, known, err := folder.Lookup(s.entry.Dir); err != nil {
			return "", err
		} else if !known && s.needsTrust() {
			return msg(msgNotTrusted, validText(s.entry.Dir)), nil
		}
	}
	je, _ := errors.AsType[*jsonrpc.Error](notLoaded)
	return printableLines(je.Message), nil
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

// isNotReady reports whether o says that it is not Ready, without being stopped.
func isNotReady(o object.Object) bool {
	ready, _ := readyOf(o)
	return ready != "" && ready != string(object.ConditionTrue) && !isStopped(o)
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
