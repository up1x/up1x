package render

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/expr"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/schema"
)

// How an object refers to another.
const (
	// ViaRefs is a key of refs that a template reads.
	ViaRefs = "refs"
	// ViaRef is a field with x-up1x-ref to a kind.
	ViaRef = "ref"
	// ViaSlot is a field with x-up1x-ref to an Interface: a slot.
	ViaSlot = "slot"
)

// secretKind is the kind of a Secret, as x-up1x-ref names it.
const secretKind = kinds.Group + "/" + kinds.Secret

// refDecl is the value of x-up1x-ref.
type refDecl struct {
	// kind is the kind, <group>/<Kind>, of a reference to an object.
	kind string
	// iface is the Interface, <group>/v<N>, of a slot; with many, the value
	// is an array of references.
	iface string
	many  bool
}

// refSpec returns the x-up1x-ref of n, which install has checked.
func refSpec(n schema.Node) (refDecl, bool) {
	for _, v := range n.Keyword(catalog.KeywordRef) {
		if d, ok := declOf(v); ok {
			return d, true
		}
	}
	return refDecl{}, false
}

// declOf reads v, the value of an x-up1x-ref.
func declOf(v any) (refDecl, bool) {
	m, ok := v.(map[string]any)
	if !ok {
		return refDecl{}, false
	}
	d := refDecl{}
	d.kind, _ = m["kind"].(string)
	d.iface, _ = m["interface"].(string)
	d.many, _ = m["many"].(bool)
	return d, true
}

// refItems returns the references that v, the value of a field with the
// x-up1x-ref d, holds: the elements of the array of a slot with many, or v
// itself. A value that is null or not known yet holds none.
func refItems(d refDecl, v any) []any {
	if _, unknown := expr.Unknown(v); unknown || v == nil {
		return nil
	}
	if d.iface != "" && d.many {
		items, _ := v.([]any)
		return items
	}
	return []any{v}
}

// resolveRef returns the object that the reference item names. A reference
// to a Secret is {secret, key}. Any other reference is <kind>/<name>, with
// the kind written as a key of refs writes it: for a field that refers to a
// kind, that kind, and for a slot, a kind that implements its Interface.
func (r *Renderer) resolveRef(d refDecl, item any) (ObjectRef, error) {
	if d.kind == secretKind {
		if !isSecretRef(item) {
			return ObjectRef{}, errors.New("a reference to a Secret is {secret, key}")
		}
		name := item.(map[string]any)["secret"].(string)
		if err := object.CheckName(name); err != nil {
			return ObjectRef{}, fmt.Errorf("secret: %w", err)
		}
		k, err := r.Catalog.Kind(secretKind)
		if err != nil {
			return ObjectRef{}, err
		}
		return refTo(k, name), nil
	}
	s, ok := item.(string)
	if !ok {
		return ObjectRef{}, errors.New("a reference is written <kind>/<name>, such as host/local")
	}
	kindName, name, ok := strings.Cut(s, "/")
	if !ok {
		return ObjectRef{}, fmt.Errorf("reference %q is not written <kind>/<name>, such as host/local", s)
	}
	if err := object.CheckName(name); err != nil {
		return ObjectRef{}, fmt.Errorf("reference %q: %w", s, err)
	}
	if d.kind != "" {
		k, err := r.Catalog.Kind(d.kind)
		if err != nil {
			return ObjectRef{}, err
		}
		if kindName != singularOf(k) && kindName != singularOf(k)+"."+k.Group {
			return ObjectRef{}, fmt.Errorf("reference %q names a %s, but the field refers to a %s; write it %s/<name>", s, kindName, k.Name(), singularOf(k))
		}
		return refTo(k, name), nil
	}
	k, err := r.kindByName(kindName)
	if err != nil {
		return ObjectRef{}, fmt.Errorf("reference %q: %w", s, err)
	}
	iface, err := r.Catalog.Interface(d.iface)
	if err != nil {
		return ObjectRef{}, err
	}
	if k.Implementation(iface) == nil {
		return ObjectRef{}, fmt.Errorf("reference %q names a %s, which does not implement the Interface %s of the slot", s, k.Name(), d.iface)
	}
	return refTo(k, name), nil
}

// references returns the objects that the fields with x-up1x-ref of the
// effective spec refer to, as they are now, in the order of the fields.
func (p *Prepared) references(ctx context.Context, spec map[string]any, ps *problems) []Reference {
	var out []Reference
	walk(p.kind.Schema.Root(), spec, "", func(n schema.Node, v any, ptr string) bool {
		d, ok := refSpec(n)
		if !ok {
			return true
		}
		if n.Flag(catalog.KeywordSensitive) && !isSecretRef(v) {
			// validate reports the value written as it is.
			return false
		}
		via := ViaRef
		if d.iface != "" {
			via = ViaSlot
		}
		items := refItems(d, v)
		if d.iface != "" && d.many {
			if _, isArray := v.([]any); !isArray && v != nil {
				ps.add("/spec"+ptr, "a slot that holds many objects is an array of references, each written <kind>/<name>")
				return false
			}
		}
		for i, item := range items {
			at := ptr
			if d.iface != "" && d.many {
				at = appendIndex(ptr, i)
			}
			ref, err := p.r.resolveRef(d, item)
			if err != nil {
				ps.add("/spec"+at, "%v", err)
				continue
			}
			out = append(out, p.reference(ctx, via, at, ref, ps))
		}
		return false
	})
	return out
}

// reference reads the object ref that the field at the JSON Pointer at
// refers to.
func (p *Prepared) reference(ctx context.Context, via, at string, ref ObjectRef, ps *problems) Reference {
	out := Reference{Via: via, Path: at, Object: ref}
	k, err := p.r.Catalog.ForObject(ref.APIVersion, ref.Kind)
	if err != nil {
		ps.add("/spec"+at, "%v", err)
		return out
	}
	t, ok, err := p.r.Objects.Get(ctx, k, ref.Name)
	switch {
	case err != nil:
		ps.add("/spec"+at, "read %s: %v", ref, err)
	case !ok:
		out.Missing = true
	default:
		out.UID = t.Object.Metadata.UID
		out.Digest = t.Digest
	}
	return out
}

// SecretRef is a reference to the key of a Secret in an effective spec.
type SecretRef struct {
	// Path is the JSON Pointer of the field within the spec.
	Path   string
	Secret string
	Key    string
	// Privilege reports a field marked x-up1x-privilege-secret: the
	// password of a privilege, which only the Run that needs it resolves.
	Privilege bool
}

// SecretRefs returns the references to keys of Secrets that the fields of
// spec, an effective spec of the kind k, hold, in the order of the fields.
// Only fields whose x-up1x-ref is the kind Secret count; a value of such a
// field that is not {secret, key} is none.
func SecretRefs(k *catalog.Kind, spec map[string]any) []SecretRef {
	if k == nil || k.Schema == nil {
		return nil
	}
	var out []SecretRef
	walk(k.Schema.Root(), spec, "", func(n schema.Node, v any, ptr string) bool {
		d, ok := refSpec(n)
		if !ok {
			return true
		}
		if d.kind == secretKind && isSecretRef(v) {
			m := v.(map[string]any)
			out = append(out, SecretRef{
				Path: ptr, Secret: m["secret"].(string), Key: m["key"].(string),
				Privilege: n.Flag(catalog.KeywordPrivilegeSecret),
			})
		}
		return false
	})
	return out
}

// PrivilegeScope returns the JSON Pointer of the field of spec, an
// effective spec of the kind k, that is marked x-up1x-privilege-scope and
// holds a reference: the object where an action of the target raises its
// privileges. It returns false when no such field holds one.
func PrivilegeScope(k *catalog.Kind, spec map[string]any) (string, bool) {
	if k == nil || k.Schema == nil {
		return "", false
	}
	path, found := "", false
	walk(k.Schema.Root(), spec, "", func(n schema.Node, v any, ptr string) bool {
		if found {
			return false
		}
		if _, ok := refSpec(n); !ok {
			return true
		}
		if n.Flag(catalog.KeywordPrivilegeScope) && v != nil {
			if _, unknown := expr.Unknown(v); !unknown {
				path, found = ptr, true
			}
		}
		return false
	})
	return path, found
}

// HasPrivilegeSecret reports whether the spec schema of the kind k marks a
// field x-up1x-privilege-secret, so that an object of the kind is itself
// the place where its actions raise their privileges.
func HasPrivilegeSecret(k *catalog.Kind) bool {
	if k == nil || k.Schema == nil {
		return false
	}
	for _, u := range k.Schema.Uses(catalog.KeywordPrivilegeSecret) {
		if on, _ := u.Value.(bool); on {
			return true
		}
	}
	return false
}

// PrivilegeNopasswd reports whether spec, an effective spec of the kind k,
// holds true in a field marked x-up1x-privilege-nopasswd: raising
// privileges in the object takes no password.
func PrivilegeNopasswd(k *catalog.Kind, spec map[string]any) bool {
	if k == nil || k.Schema == nil {
		return false
	}
	found := false
	walk(k.Schema.Root(), spec, "", func(n schema.Node, v any, _ string) bool {
		if found {
			return false
		}
		if n.Flag(catalog.KeywordPrivilegeNopasswd) {
			found = v == true
			return false
		}
		return true
	})
	return found
}
