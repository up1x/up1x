package cli

import (
	"context"
	"errors"
	"slices"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/render"
	kernelrun "github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/sudoers"
)

// fieldSuspend is the field of the spec that stops an object. It is also the
// field manager that writes it here: an apply is the whole intent of one, so that
// of the command line would drop what else it wrote.
const fieldSuspend = "suspend"

// reasonSuspended is the reason of the condition Ready=False of an object that is
// stopped as suspend says.
const reasonSuspended = "Suspended"

func cmdStop(ctx context.Context, s *session, f *flags) error  { return s.suspend(ctx, f, true) }
func cmdStart(ctx context.Context, s *session, f *flags) error { return s.suspend(ctx, f, false) }

// suspend stops the objects that f names, or takes that back, and waits for the
// Runs that make it real. With --all it leaves out, saying why, what it would
// refuse by name.
func (s *session) suspend(ctx context.Context, f *flags, stop bool) error {
	if f.all == (len(f.args) > 0) {
		return usage("name the objects, or give --all")
	}
	objs, err := s.named(ctx, f)
	if err != nil {
		return err
	}
	if f.all {
		if objs, err = s.objectsToSuspend(ctx, stop); err != nil {
			return err
		}
	}
	var probes, send []object.Object
	for _, o := range objs {
		why := notSuspendable(o)
		if why != "" && !f.all {
			return usage("%s", why)
		}
		if why == "" && f.all {
			// By name the kernel says it, as the change of the object is refused.
			if why, err = s.doesNotRender(ctx, o); err != nil {
				return err
			}
		}
		if why != "" {
			s.skip(why)
			continue
		}
		send = append(send, o)
		if is, ok := o.Spec[fieldSuspend].(bool); ok && (stop || is) {
			probes = append(probes, suspendOf(o, !is))
		}
	}
	if send, err = s.notOwned(ctx, probes, send, f.all); err != nil {
		return err
	}
	if len(send) == 0 {
		say(s.env.Stdout, "%s\n", msg(msgNoChanges))
		return nil
	}
	p := api.ApplyParams{FieldManager: fieldSuspend}
	for _, o := range send {
		if stop {
			p.Objects = append(p.Objects, suspendOf(o, true))
			continue
		}
		p.Objects = append(p.Objects, object.Object{APIVersion: o.APIVersion, Kind: o.Kind, Metadata: object.Meta{Name: o.Metadata.Name}})
	}
	var res apply.Result
	if err := s.call(ctx, api.MethodApply, p, &res); err != nil {
		return err
	}
	printChanges(s, res.Changes, false)
	err = s.awaitAll(ctx, res.Runs, f.wait)
	if terr := s.tookEffect(ctx, send, stop); err == nil {
		err = terr
	}
	return err
}

// skip tells of an object that --all leaves out.
func (s *session) skip(why string) {
	say(s.env.Stdout, "%s\n", sudoers.Printable(msg(msgSkipped, why)))
}

// suspendOf returns o as an apply of suspend alone declares it.
func suspendOf(o object.Object, on bool) object.Object {
	return object.Object{APIVersion: o.APIVersion, Kind: o.Kind, Metadata: object.Meta{Name: o.Metadata.Name}, Spec: map[string]any{fieldSuspend: on}}
}

// named returns the objects that the arguments of f name, each once, which must be
// of kinds that have suspend.
func (s *session) named(ctx context.Context, f *flags) ([]object.Object, error) {
	var out []object.Object
	for _, a := range f.args {
		ref, err := s.target(ctx, a)
		if err != nil {
			return nil, err
		}
		if has, err := s.hasSuspend(ctx, ref.APIVersion, ref.Kind); err != nil {
			return nil, err
		} else if !has {
			return nil, usage("%s", msg(msgNoSuspend, a, ref.Kind))
		}
		var o object.Object
		if err := s.call(ctx, api.MethodGet, api.GetParams{Ref: ref}, &o); err != nil {
			return nil, err
		}
		if !slices.ContainsFunc(out, func(p object.Object) bool { return p.Key() == o.Key() }) {
			out = append(out, o)
		}
	}
	return out, nil
}

// objectsToSuspend returns every object of the kinds from Packages that have
// suspend, or only those that are stopped to start them.
func (s *session) objectsToSuspend(ctx context.Context, stop bool) ([]object.Object, error) {
	var d api.Discovery
	if err := s.call(ctx, api.MethodDiscover, nil, &d); err != nil {
		return nil, err
	}
	all := d.Kinds
	d.Kinds = nil
	for _, k := range all {
		if k.Package == "" || k.Abstract {
			continue
		}
		has, err := s.hasSuspend(ctx, k.APIVersion, k.Names.Kind)
		if err != nil {
			return nil, err
		}
		if has {
			d.Kinds = append(d.Kinds, k)
		}
	}
	objs, err := s.objectsOfPackages(ctx, d.Kinds)
	if !stop {
		objs = slices.DeleteFunc(objs, func(o object.Object) bool { return o.Spec[fieldSuspend] != true })
	}
	return objs, err
}

// hasSuspend reports whether the spec of a kind has suspend, a boolean.
func (s *session) hasSuspend(ctx context.Context, apiVersion, kind string) (bool, error) {
	var ex api.Explanation
	err := s.call(ctx, api.MethodExplain, api.ExplainParams{APIVersion: apiVersion, Kind: kind, Field: "spec." + fieldSuspend}, &ex)
	if je, ok := errors.AsType[*jsonrpc.Error](err); ok && je.Code == jsonrpc.CodeNotFound {
		return false, nil
	}
	return ex.FieldSchema["type"] == "boolean", err
}

// notSuspendable returns why o cannot be stopped or started, or nothing.
func notSuspendable(o object.Object) string {
	name := o.Kind + "/" + o.Metadata.Name
	switch {
	case o.Metadata.Labels[render.LabelParent] != "":
		return msg(msgSuspendOfParent, name, o.Metadata.Labels[render.LabelParent])
	case o.Metadata.Ownership == object.Observed:
		return msg(msgSuspendObserved, name)
	case o.Status[kernelrun.StatusDeletionRequested] != nil:
		return msg(msgSuspendDeleted, name)
	}
	return ""
}

// notOwned returns those of objs whose suspend nothing else writes: probes write
// another value in a dry run, which the kernel refuses for the others. By name
// that ends the command, and with all they are left out.
func (s *session) notOwned(ctx context.Context, probes, objs []object.Object, all bool) ([]object.Object, error) {
	if len(probes) == 0 {
		return objs, nil
	}
	err := s.call(ctx, api.MethodApply, api.ApplyParams{Objects: probes, FieldManager: fieldSuspend, DryRun: true}, nil)
	je, ok := errors.AsType[*jsonrpc.Error](err)
	if !ok || je.Reason() != apply.ReasonFieldConflict {
		return objs, err
	}
	var d apply.ConflictDetails
	if cerr := convert(je.Data.Details, &d); cerr != nil {
		return nil, cerr
	}
	for _, c := range d.Conflicts {
		id := msgSuspendOfAPI
		if apply.ReservedManager(c.Owner) {
			id = msgSuspendOfFiles
		}
		why := msg(id, c.Target.Kind+"/"+c.Target.Name, c.Owner)
		if !all {
			say(s.env.Stderr, "%s\n", sudoers.Printable(why))
			continue
		}
		s.skip(why)
		objs = slices.DeleteFunc(objs, func(o object.Object) bool { return o.Key() == c.Target.Key() })
	}
	if !all {
		return nil, err
	}
	return objs, nil
}

// renderedOf returns what the kernel rendered of o.
func (s *session) renderedOf(ctx context.Context, o object.Object) (r api.Rendered, err error) {
	ref := api.Ref{APIVersion: o.APIVersion, Kind: o.Kind, Name: o.Metadata.Name}
	return r, s.call(ctx, api.MethodGet, api.GetParams{Ref: ref, Subresource: api.SubRendered}, &r)
}

// doesNotRender returns why o does not render, which refuses every change of it, or
// nothing.
func (s *session) doesNotRender(ctx context.Context, o object.Object) (string, error) {
	r, err := s.renderedOf(ctx, o)
	why, _ := r.Generated["failed"].(string)
	if err != nil || why == "" {
		return "", err
	}
	return msg(msgSuspendFailed, o.Kind+"/"+o.Metadata.Name, why), nil
}

// tookEffect fails the command, saying why, for each of objs whose effective spec
// is not stopped, or started, though its declared one says so by now.
func (s *session) tookEffect(ctx context.Context, objs []object.Object, stop bool) error {
	done := "started"
	if stop {
		done = "stopped"
	}
	var codes []int
	for _, o := range objs {
		r, err := s.renderedOf(ctx, o)
		if err != nil {
			return err
		}
		if (r.Spec[fieldSuspend] == true) == stop {
			continue
		}
		name := o.Kind + "/" + o.Metadata.Name
		if r.Generated["waiting"] != true {
			codes = append(codes, ExitUsage)
			say(s.env.Stderr, "up1x: %s\n", sudoers.Printable(msg(msgSuspendOverlay, name, done)))
			continue
		}
		// It keeps the spec that it rendered last.
		codes = append(codes, ExitFailed)
		var now object.Object
		if err := s.call(ctx, api.MethodGet, api.GetParams{APIVersion: o.APIVersion, Kind: o.Kind, Name: o.Metadata.Name}, &now); err != nil {
			return err
		}
		_, why := readyOf(now)
		say(s.env.Stderr, "up1x: %s\n", sudoers.Printable(msg(msgSuspendWaits, name, done, why)))
	}
	if len(codes) > 0 {
		return &exitError{code: worst(codes)}
	}
	return nil
}
