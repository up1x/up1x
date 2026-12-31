package render

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/expr"
	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/schema"
)

// Uses is what an object, with the children it renders, makes use of: what
// whoever applies it needs a right on where rights are judged.
type Uses struct {
	// Refs are the objects whose outputs its templates read, sorted.
	Refs []ObjectRef
	// Secrets are its references to the keys of Secrets.
	Secrets []SecretRef
	// Objects are the objects that its fields with x-up1x-ref refer to,
	// slots included and Secrets left out.
	Objects []Reference
	// Later are the fields that may refer to a Secret, or to an object that
	// does, once a value they take is known, by the JSON Pointer of the
	// field, each with the digest of what is written there.
	Later map[string]string
	// Written is the digest of what is written: the declared spec with the
	// Overlays applied, and its templates as they are.
	Written string
}

// Refs returns the objects whose outputs the templates of p read, sorted.
func (p *Prepared) Refs() []ObjectRef {
	refs := map[ObjectRef]bool{}
	for _, t := range p.refs {
		refs[refTo(t.kind, t.name)] = true
	}
	return slices.SortedFunc(maps.Keys(refs), compareRefs)
}

// Uses returns what p makes use of. A field that a template gives counts in
// Later even when its value is known now: it may change without an apply. An
// error comes with what was found before it, such as what is written as it is
// in an object that does not render.
func (p *Prepared) Uses(ctx context.Context) (Uses, error) {
	u := Uses{Later: map[string]string{}}
	if p.kind.Schema == nil {
		return u, nil
	}
	u.Refs = p.Refs()
	// What templates give is not known here, so that it goes to Later.
	written := p.spec.Value()
	var err error
	if u.Written, err = jcs.Digest(written); err != nil {
		return Uses{}, fmt.Errorf("digest what is written: %w", err)
	}
	spec, err := p.known()
	if err != nil {
		return Uses{}, err
	}
	if err := p.r.uses(ctx, p.kind, spec, "", written, &u); err != nil {
		return Uses{}, err
	}
	if comp := p.kind.Composition(); comp != nil {
		self, _ := spec.(map[string]any)
		obj := p.in.Object
		parent := childParent{name: obj.Metadata.Name, self: selfValue(p.metadataValue(), obj.APIVersion, obj.Kind, self)}
		if err := p.r.childUses(ctx, comp, parent, "", []any{written}, &u); err != nil {
			return Uses{}, err
		}
	}
	res, err := p.Render(ctx)
	if _, ok := errors.AsType[*NotReadyError](err); ok {
		return u, nil
	}
	if err != nil {
		return u, err
	}
	if err := p.r.resultUses(ctx, res, "", written, &u); err != nil {
		return Uses{}, err
	}
	// What is written as it is was found both times.
	u.Secrets, u.Objects = unique(u.Secrets), unique(u.Objects)
	return u, nil
}

func unique[T comparable](list []T) []T {
	var out []T
	for _, v := range list {
		if !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}

// resultUses adds to u what res and its children make use of. written is the
// declared spec of the object that Uses is of.
func (r *Renderer) resultUses(ctx context.Context, res *Result, at string, written any, u *Uses) error {
	if err := r.uses(ctx, res.Kind, res.Spec, at, written, u); err != nil {
		return err
	}
	for _, c := range res.Children {
		// Anything written in the parent may be what a child takes, so it
		// counts as a whole: lookup finds nothing deeper in a list.
		if err := r.resultUses(ctx, c.Result, appendToken(at, c.ID), []any{written}, u); err != nil {
			return err
		}
	}
	return nil
}

// childUses adds to u what the children of comp, to any depth, make use of,
// as far as the parent, with values not known in its self, tells: what a child
// takes from a template of the parent, or from another child, goes to Later.
func (r *Renderer) childUses(ctx context.Context, comp *catalog.Composition, parent childParent, at string, written any, u *Uses) error {
	unknown := make([]expr.Attribute, 0, len(comp.Children))
	for _, t := range comp.Children {
		unknown = append(unknown, expr.Attribute{t.ID})
	}
	for _, t := range comp.Children {
		ptr := appendToken(at, t.ID)
		v, err := t.Spec.Eval(t.Kind.Schema, map[string]any{"self": parent.self}, unknown...)
		if err != nil {
			// The rendering tells what is wrong with it, once the values are
			// known.
			if err := u.later(ptr, written); err != nil {
				return err
			}
			continue
		}
		spec, _ := t.Kind.Schema.Normalize(v, isUnknown).(map[string]any)
		if err := r.uses(ctx, t.Kind, spec, ptr, written, u); err != nil {
			return err
		}
		if c := t.Kind.Composition(); c != nil {
			name := childName(parent.name, t)
			self := selfValue(map[string]any{"name": name, "uid": unknownUID()}, t.Kind.APIVersion(), t.Kind.Names.Kind, spec)
			if err := r.childUses(ctx, c, childParent{name: name, self: self}, ptr, written, u); err != nil {
				return err
			}
		}
	}
	return nil
}

// later records that the field at the JSON Pointer at, where v is written,
// may come to refer to a Secret.
func (u *Uses) later(at string, v any) error {
	d, err := jcs.Digest(v)
	if err != nil {
		return fmt.Errorf("digest what is written at %s: %w", at, err)
	}
	u.Later[at] = d
	return nil
}

// uses adds to u what the fields of spec, of the kind k, refer to. at is
// the JSON Pointer of the object below the one that Uses is of.
func (r *Renderer) uses(ctx context.Context, k *catalog.Kind, spec any, at string, written any, u *Uses) error {
	if k.Schema == nil {
		return nil
	}
	var errs error
	walk(k.Schema.Root(), spec, at, func(n schema.Node, v any, ptr string) bool {
		d, isRef := refSpec(n)
		switch {
		case isUnknown(v) && isRef:
			// refItems finds no reference in it.
			errs = errors.Join(errs, r.use(ctx, d, v, ptr, written, u))
			return false
		case isUnknown(v):
			if holdsMore(n) && r.reachesSecret(k) {
				errs = errors.Join(errs, u.later(ptr, lookup(written, ptr)))
			}
			return false
		case !isRef:
			return true
		}
		for i, item := range refItems(d, v) {
			field := ptr
			if d.iface != "" && d.many {
				field = appendIndex(ptr, i)
			}
			errs = errors.Join(errs, r.use(ctx, d, item, field, written, u))
		}
		return false
	})
	return errs
}

// use adds to u what item, in the field with the x-up1x-ref d at the JSON
// Pointer at, refers to.
func (r *Renderer) use(ctx context.Context, d refDecl, item any, at string, written any, u *Uses) error {
	// A reference with a part that is not known yet, such as the name of a
	// Secret, is as little known as one that a template gives as a whole.
	if expr.ContainsUnknown(item) {
		if !r.mayReach(d) {
			return nil
		}
		return u.later(at, lookup(written, at))
	}
	if d.kind == secretKind {
		// The patch of an Overlay may write a part of a reference, and the
		// object that it patches the rest. Rendering refuses one left so.
		m, _ := item.(map[string]any)
		name, _ := m["secret"].(string)
		key, _ := m["key"].(string)
		switch {
		case name != "":
			u.Secrets = append(u.Secrets, SecretRef{Path: at, Secret: name, Key: key})
		case key != "":
			return u.later(at, lookup(written, at))
		}
		return nil
	}
	ref, err := r.resolveRef(d, item)
	if err != nil {
		return nil //nolint:nilerr // The rendering refuses it.
	}
	via := ViaRef
	if d.iface != "" {
		via = ViaSlot
	}
	var ps problems
	u.Objects = append(u.Objects, (&Prepared{r: r}).reference(ctx, via, at, ref, &ps))
	return ps.err()
}

// PatchUses returns what patch, a patch of the spec of the objects of the
// kind k as an Overlay writes it, makes them use. Its templates are not
// resolved, so what they give goes to Later.
func (r *Renderer) PatchUses(ctx context.Context, k *catalog.Kind, patch any) (Uses, error) {
	u := Uses{Later: map[string]string{}, Refs: r.patchRefs(ctx, k, patch)}
	var err error
	if u.Written, err = jcs.Digest(patch); err != nil {
		return Uses{}, fmt.Errorf("digest the patch: %w", err)
	}
	return u, r.uses(ctx, k, templatesUnknown(patch), "", patch, &u)
}

// patchRefs returns the objects whose outputs the templates of patch read,
// sorted. A key of refs whose kind is not known now gives one with a name alone.
func (r *Renderer) patchRefs(ctx context.Context, k *catalog.Kind, patch any) []ObjectRef {
	if k.Schema == nil {
		return nil
	}
	refs := map[ObjectRef]bool{}
	env := expr.Spec(expr.Options{}, func(key string) (*schema.Schema, error) {
		ref := ObjectRef{Name: key}
		if k, name, err := r.resolveKey(ctx, key); err == nil {
			ref = refTo(k, name)
		}
		refs[ref] = true
		return nil, nil
	})
	// A template that does not compile renders nothing, so it reads nothing.
	_, _ = expr.CompileValues(env, patch, catalog.PlainFields(k.Schema.Root(), patch)...)
	return slices.SortedFunc(maps.Keys(refs), compareRefs)
}

// templatesUnknown returns v with each string that is a template in place of
// a value not known yet.
func templatesUnknown(v any) any {
	switch x := v.(type) {
	case string:
		if expr.IsTemplate(x) {
			return map[string]any{expr.UnknownKey: []any{"refs"}}
		}
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = templatesUnknown(e)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = templatesUnknown(e)
		}
		return out
	}
	return v
}

// holdsMore reports whether the value that n describes may be an object or
// an array, which may hold references.
func holdsMore(n schema.Node) bool {
	types, ok := n.Types()
	return !ok || slices.Contains(types, "object") || slices.Contains(types, "array")
}

// mayReach reports whether a reference d may lead to a Secret: to one, or to
// an object whose spec may refer to one.
func (r *Renderer) mayReach(d refDecl) bool {
	if d.kind == secretKind || d.kind == "" {
		return true
	}
	k, err := r.Catalog.Kind(d.kind)
	return err != nil || MayHoldSecret(k)
}

// reachesSecret reports whether a field of the kind k may lead to a Secret.
func (r *Renderer) reachesSecret(k *catalog.Kind) bool {
	return slices.ContainsFunc(refDecls(k), r.mayReach)
}

// MayHoldSecret reports whether the spec of an object of the kind k may refer
// to a Secret.
func MayHoldSecret(k *catalog.Kind) bool {
	return slices.ContainsFunc(refDecls(k), func(d refDecl) bool { return d.kind == secretKind })
}

// refDecls returns each x-up1x-ref in the schema of the spec of k.
func refDecls(k *catalog.Kind) []refDecl {
	if k == nil || k.Schema == nil {
		return nil
	}
	var out []refDecl
	for _, use := range k.Schema.Uses(catalog.KeywordRef) {
		if d, ok := declOf(use.Value); ok {
			out = append(out, d)
		}
	}
	return out
}

// lookup returns the value within v at the JSON Pointer ptr, or the last one
// on the way there: what is written where a template gives more.
func lookup(v any, ptr string) any {
	if ptr == "" {
		return v
	}
	for tok := range jsontext.Pointer(ptr).Tokens() {
		switch x := v.(type) {
		case map[string]any:
			e, ok := x[tok]
			if !ok {
				return v
			}
			v = e
		default:
			return v
		}
	}
	return v
}

// Known returns the object of p as far as its declaration tells: with the
// Overlays applied, and each value that its templates read from another
// object not known yet, as expr.Unknown reports.
func (p *Prepared) Known() (object.Object, error) {
	spec, err := p.known()
	if err != nil {
		return object.Object{}, err
	}
	obj := p.in.Object
	obj.Spec, _ = spec.(map[string]any)
	return obj, nil
}

func (p *Prepared) known() (any, error) {
	spec, err := p.spec.Eval(p.kind.Schema, map[string]any{"project": p.r.Project.value(), "refs": map[string]any{}}, expr.Attribute{"refs"})
	if err != nil {
		return nil, specError(err)
	}
	if p.kind.Schema == nil {
		return spec, nil
	}
	return p.kind.Schema.Normalize(spec, isUnknown), nil
}
