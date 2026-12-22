package apply

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/files"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/manifest"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/overlay"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/value"
)

// Renderer renders stored objects with the objects and the Overlays of the
// store as one transaction sees them.
type Renderer struct {
	tx       *store.Tx
	r        render.Renderer
	overlays *overlay.Set
}

// NewRenderer returns a Renderer for the objects of the kinds of cat in the
// store as tx sees it, with the Overlays stored there. An Overlay declared
// by the root files counts as theirs, any other as written through the API.
// It reads the files and folders that specs name from the workspace of the
// store, as an apply does, within tx (see files.Reader for that shortcut).
func NewRenderer(ctx context.Context, tx *store.Tx, cat *catalog.Catalog, project render.Project) (*Renderer, error) {
	set, err := storedOverlays(ctx, tx, cat)
	if err != nil {
		return nil, err
	}
	r := render.Renderer{Catalog: cat, Project: project, Objects: render.StoreObjects(tx, cat), Files: &files.Reader{Dir: tx.Workspace(), Tx: tx}}
	return &Renderer{tx: tx, r: r, overlays: set}, nil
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

func storedOverlays(ctx context.Context, tx *store.Tx, cat *catalog.Catalog) (*overlay.Set, error) {
	var sources []overlay.Source
	opts := store.ListOptions{APIVersion: kinds.APIVersion, Kind: kinds.Overlay}
	for {
		page, err := tx.List(ctx, opts)
		if err != nil {
			return nil, fmt.Errorf("list overlays: %w", err)
		}
		for _, rec := range page.Items {
			origin := overlay.OriginAPI
			if rec.Owners.Object == render.FieldManagerRootFiles {
				origin = overlay.OriginRootFile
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
	obj := declared(rec.Object)
	in := render.Input{Object: obj, Owners: rec.Owners, Files: rec.Files}
	if err := withCalls(ctx, rec, &in); err != nil {
		return nil, err
	}
	if k, err := r.r.Catalog.ForObject(obj.APIVersion, obj.Kind); err == nil && k.Origin == kinds.OriginPackage {
		res, _, err := r.overlays.Apply([]object.Object{obj})
		if err != nil {
			return nil, invalidObject(obj, err)
		}
		in.Object, in.Overlays = res[0].Object, res[0].Overlays
	}
	p, err := r.r.Prepare(ctx, in)
	if err != nil {
		return nil, renderError(obj, err)
	}
	return p, nil
}

// Render renders the declared object of rec, as Prepare and
// render.Prepared.Render do.
func (r *Renderer) Render(ctx context.Context, rec store.Record) (*render.Result, error) {
	if render.IsChild(rec) {
		return r.renderChild(ctx, rec)
	}
	p, err := r.Prepare(ctx, rec)
	if err != nil {
		return nil, err
	}
	res, err := p.Render(ctx)
	if err != nil {
		if _, ok := errors.AsType[*render.NotReadyError](err); ok {
			return nil, err
		}
		return nil, renderError(rec.Object, err)
	}
	return res, nil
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
	p, err := r.Prepare(ctx, *rec)
	if err != nil {
		return err
	}
	res, err := p.Render(ctx)
	nr, notReady := errors.AsType[*render.NotReadyError](err)
	switch {
	case notReady:
		rendered, _, err := render.ReadRendered(*rec)
		if err != nil {
			return err
		}
		rendered.APIContribution, rendered.Waiting = nr.Contribution, true
		if rec.Rendered, err = toValue(rendered); err != nil {
			return err
		}
		if nr.Files != nil {
			// Those that its effective spec holds meanwhile are kept.
			rec.Files = maps.Clone(rec.Files)
			if rec.Files == nil {
				rec.Files = map[string]any{}
			}
			maps.Copy(rec.Files, nr.Files)
		}
		rec.DependsOn = nil
		for _, d := range p.DependsOn() {
			rec.DependsOn = append(rec.DependsOn, d.Key())
		}
		rec.Object.Status = object.SetCondition(rec.Object.Status, object.Condition{
			Type: render.ConditionReady, Status: object.ConditionFalse, Reason: render.ReasonRefsNotReady, Message: nr.Error(),
		}, now)
		return nil
	case err != nil:
		return renderError(rec.Object, err)
	}
	if err := res.Write(rec, now); err != nil {
		return err
	}
	if res.Status == nil {
		// The plugin writes the condition Ready of an object of its kind; the
		// kernel takes back only the one it wrote while the object waited.
		rec.Object.Status = dropNotReady(rec.Object.Status)
	}
	return nil
}

// renderChild renders rec, the record of a child of a Composition, as its
// parent renders it: a child is never rendered on its own, since its labels
// and what it depends on come from its parent.
func (r *Renderer) renderChild(ctx context.Context, rec store.Record) (*render.Result, error) {
	key, uid := render.ParentKey(rec)
	parent, err := r.tx.Get(ctx, key)
	if errors.Is(err, store.ErrNotFound) || (err == nil && parent.Object.Metadata.UID != uid) {
		return nil, invalid("%s: its parent %s %s is gone", describe(rec.Object), key.Kind, key.Name)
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
		return nil, invalid("%s: its parent %s %s no longer has it", describe(rec.Object), key.Kind, key.Name)
	}
	return c.Result, nil
}

// dropNotReady removes the condition Ready=False with the reason
// RefsNotReady from status.
func dropNotReady(status map[string]any) map[string]any {
	conds, _ := status["conditions"].([]any)
	kept := slices.DeleteFunc(slices.Clone(conds), func(c any) bool {
		m, _ := c.(map[string]any)
		return m["type"] == render.ConditionReady && m["reason"] == render.ReasonRefsNotReady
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
// annotations, ownership and spec.
func declared(obj object.Object) object.Object {
	m := obj.Metadata
	return object.Object{
		APIVersion: obj.APIVersion, Kind: obj.Kind, Spec: obj.Spec,
		Metadata: object.Meta{
			Name: m.Name, Namespace: m.Namespace, UID: m.UID,
			Labels: m.Labels, Annotations: m.Annotations, Ownership: m.Ownership,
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

func invalid(format string, args ...any) *Error {
	return errorf(jsonrpc.CodeInvalidInput, ReasonInvalidSpec, format, args...)
}

// invalidObject returns err, about the object obj, as an apply refused for an
// invalid spec.
func invalidObject(obj object.Object, err error) *Error {
	e := invalid("%s: %v", describe(obj), err)
	e.target = obj.Key()
	return e
}

func describe(obj object.Object) string {
	return obj.Kind + "/" + obj.Metadata.Name
}

func refOf(obj object.Object) render.ObjectRef {
	return render.ObjectRef{APIVersion: obj.APIVersion, Kind: obj.Kind, Name: obj.Metadata.Name}
}
