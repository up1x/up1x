package apply

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"time"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/files"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/manifest"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/overlay"
	"github.com/up1x/up1x/kernel/rbac"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/schema"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/value"
)

// Renderer renders stored objects with the objects and the Overlays of the
// store as one transaction sees them.
type Renderer struct {
	tx       *store.Tx
	r        render.Renderer
	overlays *overlay.Set
	read     *reads
	// rights, when set, say which files an apply on a server may read for an
	// object, and what it is told of the Overlays that target it.
	rights *rights
	// pruned holds the objects that the apply is about to delete: see goes.
	pruned map[object.Key]bool
	// unpatched, when set, reports whether an object that is being deleted renders as it
	// is declared all the same, to see what it would be.
	unpatched func(object.Object) bool
	// judged holds, by UID, the objects that render as they were as a Run on them was
	// judged.
	judged map[string]*kinds.RunJudged
	// forRuns renders an object that reads outputs which a Run changed, and that waits to
	// render again for them, as it is stored: see waitsForRun.
	forRuns bool
}

// goes reports whether rec renders as it is stored, rather than as it is declared, with the
// Overlays of now: it is being deleted, and that takes what up1x made last. One that waits
// or fails was not rendered as it is stored.
func (r *Renderer) goes(rec store.Record) bool {
	if rec.Object.APIVersion == kinds.APIVersion || rec.Rendered == nil || render.Waits(rec) {
		return false
	}
	return r.r.ForDelete || r.pruned[rec.Object.Key()] ||
		deleting(rec) && (r.unpatched == nil || !r.unpatched(rec.Object))
}

// waitsForRun reports whether rec reads outputs that a Run changed, and renders again for
// them only once that has ended, and each Run above it whose steps it is one of. Until then
// Runs see rec as it is stored, so that a step does not change what the next one was judged by.
func (r *Renderer) waitsForRun(ctx context.Context, rec store.Record) (bool, error) {
	if !r.forRuns || render.IsChild(rec) || rec.Rendered == nil || render.Waits(rec) {
		return false, nil
	}
	stored, _, err := render.ReadRendered(rec)
	if err != nil {
		return false, err
	}
	for _, ref := range stored.References {
		if ref.Via != render.ViaRefs {
			continue
		}
		page, err := r.tx.List(ctx, store.ListOptions{
			APIVersion: kinds.APIVersion, Kind: kinds.Run, Limit: 1, Labels: map[string]string{run.LabelTarget: ref.UID, run.LabelSettle: run.SettleOutputs},
		})
		if err != nil || len(page.Items) > 0 {
			return err == nil, err
		}
	}
	return false, nil
}

// reads are the objects of the store, with the first error of reading one, or
// that refused to read a file. A rendering reports such an error as a problem of
// the object, which it is not: the object may render once the store can be read.
type reads struct {
	render.Objects
	err error
}

// Get implements render.Objects.
func (o *reads) Get(ctx context.Context, k *catalog.Kind, name string) (render.Target, bool, error) {
	t, ok, err := o.Objects.Get(ctx, k, name)
	if o.err == nil {
		o.err = err
	}
	return t, ok, err
}

// Kinds implements render.Objects.
func (o *reads) Kinds(ctx context.Context, name string) ([]*catalog.Kind, error) {
	ks, err := o.Objects.Kinds(ctx, name)
	if o.err == nil {
		o.err = err
	}
	return ks, err
}

// cause returns err, from rendering an object, or the error of reading that is
// behind it.
func (r *Renderer) cause(err error) error {
	if err != nil && r.read.err != nil {
		return r.read.err
	}
	return err
}

// NewRenderer returns a Renderer for the objects of the kinds of cat in the
// store as tx sees it, with the Overlays stored there. An Overlay that
// the root files declare counts as theirs while they own each field of its spec,
// any other as written through the API.
// It reads the files and folders that specs name from the workspace of the
// store, as an apply does, within tx (see files.Reader for that shortcut).
func NewRenderer(ctx context.Context, tx *store.Tx, cat *catalog.Catalog, project render.Project) (*Renderer, error) {
	set, err := storedOverlays(ctx, tx, cat)
	if err != nil {
		return nil, err
	}
	read := &reads{Objects: render.StoreObjects(tx, cat)}
	r := render.Renderer{Catalog: cat, Project: project, Objects: read, Files: &files.Reader{Dir: tx.Workspace(), Tx: tx}}
	return &Renderer{tx: tx, r: r, overlays: set, read: read}, nil
}

// AsApplied returns a copy of r that takes the files and folders that
// specs name as the latest apply read them, rather than read them again.
// Runs, deletions and the renderings that follow a change of the outputs
// of another object work on the content of the latest apply, so they do
// not read the workspace.
func (r *Renderer) AsApplied() *Renderer {
	c := *r
	c.r.Files = nil
	return &c
}

// ForDelete returns a copy of r, as AsApplied does, that renders objects, and the children
// of a Composition, as they are stored: a delete judges and deletes what there is.
func (r *Renderer) ForDelete() *Renderer {
	c := r.withCycles()
	c.r.ForDelete = true
	return c
}

// withCycles returns a copy of r, as AsApplied does, that also renders a
// Composition whose children depend on each other in a cycle: what there is of it
// can be deleted all the same. So can a child that its parent no longer has: see
// renderChild.
func (r *Renderer) withCycles() *Renderer {
	c := r.AsApplied()
	c.r.Cycles = true
	return c
}

// AsStored returns a copy of r, as AsApplied does, that renders the object with
// the UID uid, when it is a child of a Composition, as it is stored: what a Run
// on it is judged by is what its plugin gets, though its parent changed and has
// not converged since. So does an object that waitsForRun.
func (r *Renderer) AsStored(uid string) *Renderer {
	c := r.AsApplied()
	c.r.Stored, c.forRuns = uid, true
	return c
}

// Env returns env with what renders in it: r, as its Runs see it.
func (r *Renderer) Env(env run.Env) run.Env {
	r = r.AsApplied()
	r.forRuns = true
	env.Render, env.RenderDelete, env.Rewrite = r.Render, r.ForDelete().Render, r.Rewrite
	env.Overlays = r.overlayWriters
	env.Stored = func(uid string) (run.RenderFunc, run.RewriteFunc) {
		s := r.AsStored(uid)
		return s.Render, s.Rewrite
	}
	env.Judged = func(was map[string]*kinds.RunJudged) run.Env {
		j := *r
		j.judged = maps.Clone(was)
		maps.Copy(j.judged, r.judged)
		return j.Env(env)
	}
	return env
}

// overlayWriters returns store.Record.OverlayWriters of rec as r renders it: those of the
// Overlays of now or, for one that renders as it is stored, those that it was made with.
func (r *Renderer) overlayWriters(ctx context.Context, rec store.Record) (map[string]map[string]store.Writer, error) {
	if r.goes(rec) {
		return rec.OverlayWriters, nil
	}
	out := map[string]map[string]store.Writer{}
	for _, name := range r.overlays.Names(rec.Object) {
		o, err := r.tx.Get(ctx, object.Key{APIVersion: kinds.APIVersion, Kind: kinds.Overlay, Namespace: object.DefaultNamespace, Name: name})
		if err != nil {
			return nil, err
		}
		out[name] = o.Writers
	}
	return out, nil
}

func storedOverlays(ctx context.Context, tx *store.Tx, cat *catalog.Catalog) (*overlay.Set, error) {
	var sources []overlay.Source
	opts := store.ListOptions{APIVersion: kinds.APIVersion, Kind: kinds.Overlay}
	for {
		page, err := tx.List(ctx, opts)
		if err != nil {
			return nil, fmt.Errorf("list overlays: %w", err)
		}
		for _, rec := range page.Items {
			origin := overlay.OriginRootFile
			if rec.Owners.Object != render.FieldManagerRootFiles || ownsAnyOther(store.Owners{Spec: rec.Owners.Spec}, render.FieldManagerRootFiles) {
				origin = overlay.OriginAPI
			}
			obj := rec.Object
			obj.Metadata = object.Meta{Name: obj.Metadata.Name, Namespace: obj.Metadata.Namespace}
			obj.Status = nil
			sources = append(sources, overlay.Source{Manifest: manifest.New(obj, manifest.Source{}), Origin: origin})
		}
		if page.Continue == "" {
			break
		}
		opts.Continue = page.Continue
	}
	set, err := overlay.New(cat, sources)
	if err != nil {
		return nil, invalid("the stored Overlays: %v", err)
	}
	return set, nil
}

// Prepare checks the declared object of rec, with the Overlays that target
// it applied, and compiles its templates.
func (r *Renderer) Prepare(ctx context.Context, rec store.Record) (*render.Prepared, error) {
	p, err := r.prepare(ctx, rec)
	if err != nil {
		return nil, renderError(rec.Object, err)
	}
	return p, nil
}

// prepare is Prepare with the error as the render package gives it.
func (r *Renderer) prepare(ctx context.Context, rec store.Record) (*render.Prepared, error) {
	obj := declared(rec.Object)
	in := render.Input{Object: obj, Owners: rec.Owners, Files: rec.Files}
	if err := withCalls(ctx, rec, &in); err != nil {
		return nil, err
	}
	rr := r.r
	rr.Files = r.filesOf(rec)
	waits, err := r.waitsForRun(ctx, rec)
	if err != nil {
		return nil, err
	}
	if waits || r.goes(rec) {
		stored, _, err := render.ReadRendered(rec)
		if err != nil {
			return nil, err
		}
		in.Stored, in.Object.Spec = &stored, rec.Effective
		in.Object.Metadata.Labels, in.Object.Metadata.Annotations = render.PlainValues(stored.Labels), render.PlainValues(stored.Annotations)
		rr.Files = nil
	} else if k, err := r.r.Catalog.ForObject(obj.APIVersion, obj.Kind); err == nil && k.Origin == kinds.OriginPackage {
		res, _, err := r.overlays.Apply([]object.Object{obj})
		if err != nil {
			return nil, problem("%v", r.rights.patchable(r, obj, err))
		}
		in.Object, in.Overlays = res[0].Object, res[0].Overlays
	}
	p, err := rr.Prepare(ctx, in)
	return p, r.cause(err)
}

// Render renders the declared object of rec, as Prepare and
// render.Prepared.Render do. render.Reason tells whether an error is about the
// object.
func (r *Renderer) Render(ctx context.Context, rec store.Record) (*render.Result, error) {
	if j := r.judged[rec.Object.Metadata.UID]; j != nil {
		was, _, err := render.ReadRendered(store.Record{Rendered: j.Rendered})
		if err != nil {
			return nil, err
		}
		res, err := r.r.RenderAs(ctx, rec, was, j.Spec)
		return res, r.cause(err)
	}
	if render.IsChild(rec) {
		return r.renderChild(ctx, rec)
	}
	p, err := r.prepare(ctx, rec)
	if err != nil {
		return nil, err
	}
	res, err := p.Render(ctx)
	return res, r.cause(err)
}

// write renders rec and writes what the rendering derives into rec. An
// object that is not ready keeps its effective spec, gets the condition
// Ready=False with the reason RefsNotReady, and keeps how writes through
// the API shaped it, so that the objects that refer to it see that while it
// waits.
func (r *Renderer) write(ctx context.Context, rec *store.Record, now time.Time) error {
	if render.IsChild(*rec) {
		res, err := r.renderChild(ctx, *rec)
		if _, ok := errors.AsType[*render.NotReadyError](err); ok {
			// The child keeps what it was rendered as until its parent
			// renders.
			return nil
		}
		if err != nil {
			return err
		}
		return res.Write(rec, now)
	}
	p, err := r.prepare(ctx, *rec)
	if err != nil {
		return err
	}
	res, err := p.Render(ctx)
	if nr, ok := errors.AsType[*render.NotReadyError](err); ok {
		rendered, _, err := render.ReadRendered(*rec)
		if err != nil {
			return err
		}
		addFiles(rec, nr.Files)
		rec.DependsOn = nil
		for _, d := range p.DependsOn() {
			rec.DependsOn = append(rec.DependsOn, d.Key())
		}
		rendered.APIContribution = nr.Contribution
		return hold(rec, rendered, nr, now)
	}
	if err != nil {
		return r.cause(err)
	}
	if rec.Object.APIVersion != kinds.APIVersion {
		if rec.OverlayWriters, err = r.overlayWriters(ctx, *rec); err != nil {
			return err
		}
	}
	waited, digest := render.Waits(*rec), rec.Rendered["digest"]
	if err := res.Write(rec, now); err != nil {
		return err
	}
	if res.Status == nil {
		// The plugin writes the condition Ready of an object of its kind; the
		// kernel takes back only the one it wrote while the object did not
		// render.
		rec.Object.Status = dropNotReady(rec.Object.Status)
		if waited && res.Kind.ConvergesBySteps() && res.Digest == digest && run.ConvergedGeneration(*rec) >= rec.Object.Metadata.Generation {
			// It is what its last converge made of it, and no other one says so again.
			rec.Object.Status = object.SetCondition(rec.Object.Status, object.Condition{Type: render.ConditionReady, Status: object.ConditionTrue}, now)
		}
	}
	return nil
}

// Rewrite renders rec again and writes what that derives into rec, or that it
// does not render: see fail. j, nil on a local kernel, judges the Secrets that
// rec comes to use by it.
func (r *Renderer) Rewrite(ctx context.Context, rec *store.Record, j *rbac.Judge, now time.Time) error {
	return r.rewrite(ctx, rec, laterBy(r.r.Catalog, j), now)
}

func (r *Renderer) rewrite(ctx context.Context, rec *store.Record, rs *rights, now time.Time) error {
	err := r.write(ctx, rec, now)
	if err != nil {
		err = r.fail(ctx, rec, err, now)
	}
	if err != nil {
		return fmt.Errorf("render %s again: %w", describe(rec.Object), err)
	}
	return rs.regrant(ctx, r, *rec)
}

// fail writes into rec, whose rendering again gave err, that it does not
// render: Ready=False with the reason RenderFailed. As one that is not ready,
// it keeps its effective spec, and how writes through the API shaped it: what
// is known now besides what its last rendering found. It depends on what its
// declaration shows, and a Composition also on what it did before, since one
// that fails does not tell what its children refer to. An err that is not
// about the object is returned.
func (r *Renderer) fail(ctx context.Context, rec *store.Record, err error, now time.Time) error {
	if render.Reason(err) != render.ReasonRenderFailed {
		return err
	}
	if render.IsChild(*rec) {
		// Its parent, which renders it, says so.
		return nil
	}
	rendered, _, rerr := render.ReadRendered(*rec)
	if rerr != nil {
		return rerr
	}
	p, perr := r.prepare(ctx, *rec)
	if perr != nil {
		if render.Reason(perr) == "" {
			return perr
		}
		if r.r.Files != nil {
			// Which files it names is not known, so none is read again.
			rec.Files = unread(rec.Files, nil)
		}
		return hold(rec, rendered, err, now)
	}
	shaped, cerr := p.Contribution(ctx)
	if cerr != nil {
		return cerr
	}
	for _, c := range rendered.APIContribution {
		if !slices.ContainsFunc(shaped, func(s render.Contribution) bool { return reflect.DeepEqual(s, c) }) {
			shaped = append(shaped, c)
		}
	}
	rendered.APIContribution = shaped
	// What an apply reads counts once the object renders again: with a file
	// that cannot be read, it fails then too, rather than take the old one.
	read, ferr := p.WaitingFiles(ctx)
	switch {
	case ferr == nil:
		addFiles(rec, read)
	case render.Reason(ferr) == "":
		return ferr
	default:
		rec.Files = unread(rec.Files, read)
		err = &render.Error{Problems: mergeProblems(err, ferr)}
	}
	if p.Kind().Composition() == nil {
		rec.DependsOn = nil
	}
	rec.DependsOn = slices.Clone(rec.DependsOn)
	for _, d := range p.DependsOn() {
		if !slices.Contains(rec.DependsOn, d.Key()) {
			rec.DependsOn = append(rec.DependsOn, d.Key())
		}
	}
	return hold(rec, rendered, err, now)
}

// mergeProblems returns the problems of errs, errors about one object, each once.
func mergeProblems(errs ...error) []schema.Problem {
	var out []schema.Problem
	for _, err := range errs {
		ps := []schema.Problem{{Message: err.Error()}}
		if re, ok := errors.AsType[*render.Error](err); ok {
			ps = re.Problems
		}
		for _, p := range ps {
			if !slices.Contains(out, p) {
				out = append(out, p)
			}
		}
	}
	return out
}

// unread returns read with each other file and folder of was without what it
// held: the object still names it, though nothing is there to take.
func unread(was, read map[string]any) map[string]any {
	out := maps.Clone(read)
	for key := range was {
		if _, ok := out[key]; ok {
			continue
		}
		if out == nil {
			out = map[string]any{}
		}
		out[key] = nil
	}
	return out
}

// addFiles adds read to the Files of rec. Those that its effective spec holds
// meanwhile are kept.
func addFiles(rec *store.Record, read map[string]any) {
	if read == nil {
		return
	}
	rec.Files = maps.Clone(rec.Files)
	if rec.Files == nil {
		rec.Files = map[string]any{}
	}
	maps.Copy(rec.Files, read)
}

// hold writes into rec that it keeps rendered, of its last rendering, because
// of err, with which it did not render now.
func hold(rec *store.Record, rendered render.Rendered, err error, now time.Time) error {
	reason := render.Reason(err)
	rendered.Waiting, rendered.Failed = true, ""
	if reason == render.ReasonRenderFailed {
		rendered.Failed = err.Error()
	}
	v, verr := toValue(rendered)
	if verr != nil {
		return verr
	}
	rec.Rendered = v
	rec.Object.Status = notReady(rec.Object.Status, reason, err.Error(), now)
	return nil
}

// notReady returns status with the condition Ready=False.
func notReady(status map[string]any, reason, msg string, now time.Time) map[string]any {
	return object.SetCondition(status, object.Condition{Type: render.ConditionReady, Status: object.ConditionFalse, Reason: reason, Message: msg}, now)
}

// failure returns why rec does not render, as fail wrote it, or "". It does not
// read the condition Ready, which the plugin of the object may write over.
func failure(rec store.Record) string {
	msg, _ := rec.Rendered["failed"].(string)
	return msg
}

// renderChild renders rec, the record of a child of a Composition, as its
// parent renders it: a child is never rendered on its own, since its labels
// and what it depends on come from its parent. Only for a delete, one that its
// parent no longer has, or whose parent is gone, renders as it is stored; else that is a
// *leftError.
func (r *Renderer) renderChild(ctx context.Context, rec store.Record) (*render.Result, error) {
	left := func() (*render.Result, error) {
		res, err := r.r.RenderLeft(ctx, rec)
		return res, r.cause(err)
	}
	key, uid := render.ParentKey(rec)
	parent, err := r.tx.Get(ctx, key)
	if errors.Is(err, store.ErrNotFound) || (err == nil && parent.Object.Metadata.UID != uid) {
		if r.r.Cycles {
			return left()
		}
		return nil, &leftError{problem("its parent %s %s is gone", key.Kind, key.Name)}
	}
	if err != nil {
		return nil, err
	}
	res, err := r.Render(ctx, parent)
	if err != nil {
		return nil, err
	}
	c := res.Child(rec.Object.APIVersion, rec.Object.Kind, rec.Object.Metadata.Name)
	if c == nil {
		if r.r.Cycles {
			return left()
		}
		return nil, &leftError{problem("its parent %s %s no longer has it", key.Kind, key.Name)}
	}
	return c.Result, nil
}

// leftError is why a child of a Composition does not render: its parent no longer has it,
// or is gone.
type leftError struct{ error }

func (e *leftError) Unwrap() error { return e.error }

// isLeft reports whether err is, or wraps, a *leftError.
func isLeft(err error) bool {
	_, ok := errors.AsType[*leftError](err)
	return ok
}

// dropNotReady removes the condition Ready=False with the reason
// RefsNotReady or RenderFailed from status.
func dropNotReady(status map[string]any) map[string]any {
	conds, _ := status["conditions"].([]any)
	kept := slices.DeleteFunc(slices.Clone(conds), func(c any) bool {
		m, _ := c.(map[string]any)
		return m["type"] == render.ConditionReady && (m["reason"] == render.ReasonRefsNotReady || m["reason"] == render.ReasonRenderFailed)
	})
	if len(kept) == len(conds) {
		return status
	}
	out := value.Clone(status).(map[string]any)
	if len(kept) == 0 {
		delete(out, "conditions")
	} else {
		out["conditions"] = kept
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// declared returns the declared parts of obj: its identity, labels,
// annotations and spec.
func declared(obj object.Object) object.Object {
	m := obj.Metadata
	return object.Object{
		APIVersion: obj.APIVersion, Kind: obj.Kind, Spec: obj.Spec,
		Metadata: object.Meta{
			Name: m.Name, Namespace: m.Namespace, UID: m.UID,
			Labels: m.Labels, Annotations: m.Annotations,
		},
	}
}

func toValue(v any) (map[string]any, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("encode rendered: %w", err)
	}
	out, err := value.Decode(data)
	if err != nil {
		return nil, fmt.Errorf("encode rendered: %w", err)
	}
	m, _ := out.(map[string]any)
	return m, nil
}

// renderError returns err, from rendering obj, as an apply refused for an
// invalid spec when the object is at fault.
func renderError(obj object.Object, err error) error {
	var re *render.Error
	var ce *render.CycleError
	switch {
	case errors.As(err, &re):
		e := invalidObject(obj, err)
		e.problems = re.Problems
		return e
	case errors.As(err, &ce):
		return invalidObject(obj, err)
	}
	return fmt.Errorf("render %s: %w", describe(obj), err)
}

// problem returns an error about an object as a whole, as rendering it gives.
func problem(format string, args ...any) error {
	return &render.Error{Problems: []schema.Problem{{Message: fmt.Sprintf(format, args...)}}}
}

func invalid(format string, args ...any) *Error {
	return errorf(jsonrpc.CodeInvalidInput, ReasonInvalidSpec, format, args...)
}

// invalidObject returns err, about the object obj, as an apply refused for an
// invalid spec.
func invalidObject(obj object.Object, err error) *Error {
	e := invalid("%s: %v", describe(obj), err)
	e.target = obj.Key()
	if ve, ok := errors.AsType[*schema.ValidationError](err); ok {
		e.problems = ve.Problems
	}
	return e
}

func describe(obj object.Object) string {
	return obj.Kind + "/" + obj.Metadata.Name
}

func refOf(obj object.Object) render.ObjectRef {
	return render.ObjectRef{APIVersion: obj.APIVersion, Kind: obj.Kind, Name: obj.Metadata.Name}
}
