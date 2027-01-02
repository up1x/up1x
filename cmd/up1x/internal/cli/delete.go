package cli

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/up1x/up1x/cmd/up1x/internal/outcome"
	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/render"
)

// errOtherDelete ends a delete when a Run of it is not the one that the person said
// yes to.
var errOtherDelete = errors.New("the delete changed since it was confirmed")

// deletePlan is what a delete would do, as a dry run tells it.
type deletePlan struct {
	res apply.Result
	// others are the changes of what stays and an Overlay that goes patched.
	others []apply.Change
	// uids are the UIDs of the objects as they were before the dry run.
	uids map[render.ObjectRef]string
	// rows is the table of it, in the order in which the objects go.
	rows [][]string
	// lasting counts the objects that cannot be brought back.
	lasting int
}

// confirmedRun is a Run of a delete as the person who confirmed it saw it in the
// table.
type confirmedRun struct{ uid, action, traits string }

// cmdDelete deletes objects. One that can be brought back goes at once, and an
// approval that a Policy asks for it is asked for as for any Run. Otherwise the
// command shows what goes, in one table, and asks once for all of it: the yes
// approves the Runs of the delete too.
func cmdDelete(ctx context.Context, s *session, f *flags) error {
	return s.answering(ctx, f, func() (*apply.WorkspaceResult, error) { return s.delete(ctx, f) })
}

// delete is cmdDelete, and returns what the API answered, or nil when nothing was
// deleted.
func (s *session) delete(ctx context.Context, f *flags) (*apply.WorkspaceResult, error) {
	if f.all == (len(f.args) > 0) {
		return nil, usage("name the objects, or give --all")
	}
	if f.all && s.agent {
		return nil, &deniedError{msg(msgAgentDeleteAll)}
	}
	refs, err := s.toDelete(ctx, f)
	if err != nil {
		return nil, err
	}
	if len(refs) == 0 {
		conclude(s, "", false, nil)
		return &apply.WorkspaceResult{}, nil
	}
	if f.dryRun {
		return s.dryDelete(ctx, refs)
	}
	// Once it asked, it asks about whatever the delete is by then too.
	asks := f.all || len(refs) > 1
	for {
		plan, err := s.planDelete(ctx, refs)
		if err != nil {
			return nil, err
		}
		asks = asks || plan.lasting > 0
		if asks {
			if err := s.confirmDelete(ctx, &plan); err != nil {
				return nil, err
			}
		}
		// Only what the plan says: when it is no longer that, nothing is deleted,
		// and the new plan is another one to look at.
		var res apply.Result
		err = s.call(ctx, api.MethodDelete, api.DeleteParams{Targets: refs, Expect: plan.res.Digest}, &res)
		if je, ok := errors.AsType[*jsonrpc.Error](err); ok && je.Reason() == apply.ReasonDiffChanged {
			if asks {
				say(s.env.Stdout, "%s\n", msg(msgDeleteChanged))
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		if asks {
			return resultOf(res), s.awaitDelete(ctx, res, &plan, f)
		}
		printChanges(s, res.Changes, false)
		return resultOf(res), s.awaitDelete(ctx, res, nil, f)
	}
}

// dryDelete prints what the delete of refs would do.
func (s *session) dryDelete(ctx context.Context, refs []render.ObjectRef) (*apply.WorkspaceResult, error) {
	var res apply.Result
	if err := s.call(ctx, api.MethodDelete, api.DeleteParams{Targets: refs, DryRun: true}, &res); err != nil {
		return nil, err
	}
	printChanges(s, res.Changes, false)
	conclude(s, "", true, res.Changes)
	return resultOf(res), nil
}

// toDelete returns the objects that f names, each once, or with --all every object
// of the kinds from Packages but the children of Compositions, which go with their
// parents.
func (s *session) toDelete(ctx context.Context, f *flags) ([]render.ObjectRef, error) {
	var out []render.ObjectRef
	for _, a := range f.args {
		ref, err := s.target(ctx, a)
		if err != nil {
			return nil, err
		}
		if r := (render.ObjectRef{APIVersion: ref.APIVersion, Kind: ref.Kind, Name: ref.Name}); !slices.Contains(out, r) {
			out = append(out, r)
		}
	}
	if !f.all {
		return out, nil
	}
	var d api.Discovery
	if err := s.call(ctx, api.MethodDiscover, nil, &d); err != nil {
		return nil, err
	}
	objs, err := s.objectsOfPackages(ctx, d.Kinds)
	for _, o := range objs {
		if o.Metadata.Labels[render.LabelParent] == "" {
			out = append(out, render.ObjectRef{APIVersion: o.APIVersion, Kind: o.Kind, Name: o.Metadata.Name})
		}
	}
	return out, err
}

// planDelete asks for a dry run of the delete of refs, and describes it.
func (s *session) planDelete(ctx context.Context, refs []render.ObjectRef) (deletePlan, error) {
	p := deletePlan{uids: map[render.ObjectRef]string{}, rows: [][]string{{"KIND", "NAME", "REVERSIBLE", "EFFECT"}}}
	for _, r := range refs {
		var o object.Object
		if err := s.call(ctx, api.MethodGet, api.GetParams{APIVersion: r.APIVersion, Kind: r.Kind, Name: r.Name}, &o); err != nil {
			// The delete says what is wrong, to who may delete it and not read it too.
			if _, ok := errors.AsType[*jsonrpc.Error](err); !ok {
				return p, err
			}
		}
		p.uids[r] = o.Metadata.UID
	}
	if err := s.call(ctx, api.MethodDelete, api.DeleteParams{Targets: refs, DryRun: true}, &p.res); err != nil {
		return p, err
	}
	p.res.Changes, p.others = deletes(p.res.Changes)
	about := map[string]*api.Explanation{}
	for _, c := range p.res.Changes {
		row, lasting, err := s.deleteRow(ctx, c, about)
		if err != nil {
			return p, err
		}
		if lasting {
			p.lasting++
		}
		p.rows = append(p.rows, row)
	}
	return p, nil
}

// deletes splits changes, those of a delete, into those of the objects that go and
// those of the objects that stay.
func deletes(changes []apply.Change) (gone, stay []apply.Change) {
	for _, c := range changes {
		if c.Op == apply.OpDelete {
			gone = append(gone, c)
		} else {
			stay = append(stay, c)
		}
	}
	return gone, stay
}

// deleteRow returns the row of the change c, of a delete, and whether the object
// cannot be brought back. about keeps what was asked of each kind.
func (s *session) deleteRow(ctx context.Context, c apply.Change, about map[string]*api.Explanation) (row []string, lasting bool, err error) {
	row = []string{c.Target.Kind, c.Target.Name, "yes", ""}
	if c.Prune == nil {
		row[3] = strings.Join(c.Warnings, "; ")
		if c.Target.APIVersion == kinds.APIVersion && c.Target.Kind == kinds.Secret {
			row[2], row[3] = "NO", msg(msgForgetsSecret)
			return row, true, nil
		}
		if c.Target.APIVersion == kinds.APIVersion && c.Target.Kind == kinds.Overlay {
			row[3] = msg(msgUnpatches)
		}
		return row, false, nil
	}
	switch r := c.Prune.Traits.Complete().Reversibility; r {
	case kinds.Reversible:
	case kinds.Compensable:
		row[2] = string(r)
	default:
		row[2], lasting = "NO", true
	}
	key := c.Target.APIVersion + "/" + c.Target.Kind
	if about[key] == nil {
		about[key] = &api.Explanation{}
		if err := s.call(ctx, api.MethodExplain, api.ExplainParams{APIVersion: c.Target.APIVersion, Kind: c.Target.Kind}, about[key]); err != nil {
			return nil, false, err
		}
	}
	if i := slices.IndexFunc(about[key].Actions, func(a api.ActionInfo) bool { return a.Name == c.Prune.Action }); i >= 0 {
		row[3] = about[key].Actions[i].Description
	}
	if row[3] == "" {
		if row[3], err = s.partsOf(ctx, c.Target); err != nil {
			return nil, false, err
		}
	}
	if row[3] == "" {
		row[3] = msg(msgRunsAction, c.Prune.Action)
	}
	return row, lasting, nil
}

// partsOf says of which objects the Composition ref is made, which go with it, or
// nothing for another object.
func (s *session) partsOf(ctx context.Context, ref render.ObjectRef) (string, error) {
	var r api.Rendered
	p := api.GetParams{APIVersion: ref.APIVersion, Kind: ref.Kind, Name: ref.Name, Subresource: api.SubRendered}
	if err := s.call(ctx, api.MethodGet, p, &r); err != nil {
		if je, ok := errors.AsType[*jsonrpc.Error](err); ok && je.Code == jsonrpc.CodeDenied {
			return "", nil
		}
		return "", err
	}
	composed, _ := r.Generated["composed"].([]any)
	if len(composed) == 0 {
		return "", nil
	}
	names := make([]string, len(composed))
	for i, c := range composed {
		entry, _ := c.(map[string]any)
		names[i] = field(entry, ".object.kind") + "/" + field(entry, ".object.name")
	}
	return msg(msgDeletesParts, strings.Join(names, ", ")), nil
}

// confirmDelete shows the table of plan and asks for a yes to all of it.
func (s *session) confirmDelete(ctx context.Context, plan *deletePlan) error {
	printRows(s.env.Stdout, plan.rows)
	if len(plan.others) > 0 {
		say(s.env.Stdout, "\n")
		printChanges(s, plan.others, false)
	}
	if !s.interactive() {
		return &usageError{msg: msg(msgDeleteNeedsConfirm), details: planned(&apply.WorkspaceResult{Changes: slices.Concat(plan.res.Changes, plan.others)})}
	}
	say(s.env.Stdout, "\n")
	s.listed = false
	if yes, err := s.ask(ctx, plan.question()); err != nil {
		return err
	} else if !yes {
		return &exitError{code: ExitFailed}
	}
	return nil
}

func (p *deletePlan) question() string {
	what, all := "1 object will be deleted", "it"
	n := len(p.res.Changes)
	if n > 1 {
		what, all = fmt.Sprintf("%d objects will be deleted", n), "them all"
	}
	switch {
	case p.lasting == n:
		what += " for good"
	case p.lasting > 0:
		what += fmt.Sprintf(", %d of them for good", p.lasting)
	}
	return msg(msgDeleteQuestion, what, all)
}

// run returns what the table says of the Run that deletes the object of c.
func (p *deletePlan) run(c apply.Change) confirmedRun {
	out := confirmedRun{uid: p.uids[c.Target]}
	if c.Prune != nil {
		out.action, out.traits = c.Prune.Action, traitsText(c.Prune.Traits.Complete(), false)
	}
	return out
}

// awaitDelete waits for the Runs of res, a delete, and tells which objects come back
// at the next apply. With plan, which a person confirmed, that approves each Run that
// is the one of the table, and only those: at the first other one it stops, and shows
// what is left as it is now.
func (s *session) awaitDelete(ctx context.Context, res apply.Result, plan *deletePlan, f *flags) error {
	runs := res.Runs
	gone, stay := deletes(res.Changes)
	if plan != nil {
		runs = nil
		s.confirmed = map[string]confirmedRun{}
		for _, c := range plan.res.Changes {
			i := slices.IndexFunc(gone, func(d apply.Change) bool { return d.Target == c.Target })
			// A delete that waited already has its Run too.
			if i >= 0 && gone[i].Prune != nil {
				name := gone[i].Prune.Name
				runs = append(runs, name)
				s.confirmed[name] = plan.run(c)
			}
		}
		for _, c := range stay {
			if c.Converge != nil {
				runs = append(runs, c.Converge.Name)
			}
		}
	}
	all := res.Changes
	res.Changes = gone
	codes, err := s.awaitEach(ctx, runs, f.wait)
	if errors.Is(err, errOtherDelete) {
		return s.showLeft(ctx, res)
	}
	if err != nil {
		return err
	}
	conclude(s, "", false, all)
	s.tellDeclared(ctx, res.Changes, runs, codes)
	return s.exit(codes)
}

// isConfirmed reports whether the Run named name, whose approvals wait, is still as
// want, what the person who confirmed the delete saw.
func (s *session) isConfirmed(ctx context.Context, name string, want confirmedRun) (bool, error) {
	var r runObject
	if err := s.call(ctx, api.MethodGet, api.GetParams{APIVersion: kinds.APIVersion, Kind: kinds.Run, Name: name}, &r); err != nil {
		return false, err
	}
	return want.uid != "" && want == confirmedRun{r.Spec.Target.UID, r.Spec.Action, traitsText(r.Status.Traits.Complete(), false)}, nil
}

// showLeft shows the table of the objects of res, a delete that stopped half way,
// that are still there, as they are now.
func (s *session) showLeft(ctx context.Context, res apply.Result) error {
	var left []render.ObjectRef
	for _, c := range res.Changes {
		err := s.call(ctx, api.MethodGet, api.GetParams{APIVersion: c.Target.APIVersion, Kind: c.Target.Kind, Name: c.Target.Name}, nil)
		if je, ok := errors.AsType[*jsonrpc.Error](err); ok && je.Code == jsonrpc.CodeNotFound {
			continue
		}
		if err != nil {
			return err
		}
		left = append(left, c.Target)
	}
	say(s.env.Stdout, "%s\n", msg(msgDeleteStopped))
	plan, err := s.planDelete(ctx, left)
	if err != nil {
		return err
	}
	printRows(s.env.Stdout, plan.rows)
	return &exitError{code: ExitAwaiting}
}

// tellDeclared names the objects of changes, a delete whose Runs runs ended with
// codes, that are gone but that the files of the workspace still declare. It says
// nothing where these cannot be read, as by who is not an owner of a server.
func (s *session) tellDeclared(ctx context.Context, changes []apply.Change, runs []string, codes []int) {
	var ex api.Expansion
	if err := s.call(ctx, api.MethodExpand, api.ExpandParams{Entry: s.entry.Name}, &ex); err != nil {
		return
	}
	var back []string
	for _, c := range changes {
		if c.Prune != nil {
			if i := slices.Index(runs, c.Prune.Name); i < 0 || codes[i] != ExitSucceeded {
				continue
			}
		}
		if slices.ContainsFunc(ex.Objects, func(o object.Object) bool {
			return o.APIVersion == c.Target.APIVersion && o.Kind == c.Target.Kind && o.Metadata.Name == c.Target.Name
		}) {
			back = append(back, outcome.Target(c.Target.Kind, c.Target.Name))
		}
	}
	if len(back) > 0 {
		say(s.env.Stdout, "%s\n", msg(msgStillDeclared, strings.Join(back, ", ")))
	}
}
