package apply

import (
	"maps"
	"slices"
	"strings"

	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/value"
)

// merge returns the declared object that results when the field manager m
// applies in over the declared object cur, which is nil for a new object,
// with the owners of its parts. Each part that m sends becomes m's unless
// another field manager owns it: then the same value keeps its owner, and
// another value is a conflict, or moves the part to m with force. Each part
// that m owns and no longer sends is removed. The conflicts name the parts
// by their JSON Pointers, without a target.
func merge(cur *store.Record, in object.Object, m string, force bool) (object.Object, store.Owners, []Conflict, error) {
	out := in
	out.Metadata = object.Meta{Name: in.Metadata.Name, Namespace: in.Metadata.Namespace}
	var owners store.Owners
	var curSpec map[string]any
	var curLabels, curAnnotations map[string]string
	var curOwnership object.Ownership
	if cur != nil {
		out.Metadata = cur.Object.Metadata
		owners = cur.Owners
		curSpec = cur.Object.Spec
		curLabels = cur.Object.Metadata.Labels
		curAnnotations = cur.Object.Metadata.Annotations
		curOwnership = cur.Object.Metadata.Ownership
	} else {
		owners.Object = m
	}
	var conflicts []Conflict
	add := func(prefix string) func(string, string) {
		return func(key, owner string) {
			conflicts = append(conflicts, Conflict{Field: prefix + escape(key), Owner: owner})
		}
	}
	var err error
	out.Spec, owners.Spec, err = mergeMap(curSpec, owners.Spec, in.Spec, m, force, sameValue, add("/spec/"))
	if err != nil {
		return object.Object{}, store.Owners{}, nil, err
	}
	out.Metadata.Labels, owners.Labels, _ = mergeMap(curLabels, owners.Labels, in.Metadata.Labels, m, force, sameString, add("/metadata/labels/"))
	out.Metadata.Annotations, owners.Annotations, _ = mergeMap(curAnnotations, owners.Annotations, in.Metadata.Annotations, m, force, sameString, add("/metadata/annotations/"))

	// metadata.ownership is one part, sent when it is set.
	switch o := owners.Ownership; {
	case in.Metadata.Ownership == "":
		if o == m {
			out.Metadata.Ownership, owners.Ownership = "", ""
		}
	case o == "" || o == m || force:
		out.Metadata.Ownership, owners.Ownership = in.Metadata.Ownership, m
	case effectiveOwnership(curOwnership) != effectiveOwnership(in.Metadata.Ownership):
		conflicts = append(conflicts, Conflict{Field: "/metadata/ownership", Owner: o})
	}
	return out, owners, conflicts, nil
}

// mergeMap merges the entries in that the field manager m sends into cur,
// whose entries owners owns, as merge does, and calls conflict for each
// entry that another field manager owns with another value.
func mergeMap[V any](cur map[string]V, owners map[string]string, in map[string]V, m string, force bool, same func(a, b V) (bool, error), conflict func(key, owner string)) (map[string]V, map[string]string, error) {
	out := maps.Clone(cur)
	own := maps.Clone(owners)
	if out == nil {
		out = map[string]V{}
	}
	if own == nil {
		own = map[string]string{}
	}
	for _, k := range slices.Sorted(maps.Keys(in)) {
		v := in[k]
		o := own[k]
		old, exists := cur[k]
		if o != "" && o != m && exists && !force {
			eq, err := same(old, v)
			if err != nil {
				return nil, nil, err
			}
			if !eq {
				conflict(k, o)
			}
			continue
		}
		out[k] = v
		own[k] = m
	}
	for k, o := range own {
		if _, sent := in[k]; o == m && !sent {
			delete(out, k)
			delete(own, k)
		}
	}
	if len(out) == 0 {
		out = nil
	}
	if len(own) == 0 {
		own = nil
	}
	return out, own, nil
}

// writers returns store.Record.Writers of rec, which req made of cur, nil for a new
// object: the writer of what the field manager of req owns of the spec is the principal
// of req when it changed that, and stays who it was when it did not, whatever else changed.
// So a person who changes another part, or only stops and starts an object, does not take
// what an agent wrote for their own.
func writers(cur *store.Record, rec store.Record, req Request) (map[string]store.Writer, error) {
	out := map[string]store.Writer{}
	same := false
	if cur != nil {
		maps.Copy(out, cur.Writers)
		var err error
		if same, err = sameValue(ownedBy(*cur, req.FieldManager), ownedBy(rec, req.FieldManager)); err != nil {
			return nil, err
		}
	}
	if !same {
		out[req.FieldManager] = store.Writer{Principal: req.Principal.String(), Surface: string(req.Surface)}
	}
	owners := slices.Collect(maps.Values(rec.Owners.Spec))
	if len(owners) == 0 {
		owners = []string{rec.Owners.Object}
	}
	maps.DeleteFunc(out, func(m string, _ store.Writer) bool { return !slices.Contains(owners, m) })
	return out, nil
}

// ownedBy returns what the field manager m owns of the declared spec of rec.
func ownedBy(rec store.Record, m string) map[string]any {
	out := map[string]any{}
	for k, v := range rec.Object.Spec {
		if rec.Owners.Spec[k] == m {
			out[k] = v
		}
	}
	return out
}

// fieldSuspend is the field that, when true, stops what an object stands for and
// deletes nothing, in the spec of every kind that has it as a boolean.
const fieldSuspend = "suspend"

// ofFiles reports whether the field manager m writes what the files of the
// workspace, or a Package they list, declare.
func ofFiles(m string) bool {
	return m == render.FieldManagerRootFiles || strings.HasPrefix(m, FieldManagerPackagePrefix)
}

// resumed returns rec without the suspend that a write through the API gave its
// spec: that stops an object only until the files of the workspace, which declare
// it, are applied again.
func resumed(rec *store.Record) *store.Record {
	if _, ok := rec.Object.Spec[fieldSuspend].(bool); !ok || ofFiles(rec.Owners.Spec[fieldSuspend]) {
		return rec
	}
	out := *rec
	out.Object.Spec, out.Owners.Spec = maps.Clone(rec.Object.Spec), maps.Clone(rec.Owners.Spec)
	delete(out.Object.Spec, fieldSuspend)
	delete(out.Owners.Spec, fieldSuspend)
	return &out
}

// ReservedManager reports whether m is a field manager that only the kernel
// writes as: the root files, a Package, a Composition or the kernel itself.
func ReservedManager(m string) bool {
	return ofFiles(m) || m == render.FieldManagerComposition || m == render.FieldManagerKernel
}

// revertSpec returns the declared object of cur with the spec old, which the
// field manager m sets back, with the owners of its parts. A field that has
// the value it had keeps its owner; each other field, those that old does not
// have included, must have no owner or be m's, or with force that of any
// field manager that writes through the API. One that the kernel removed, as
// revs, the revisions of cur, tell, is the kernel's to bring back. The
// conflicts are those of merge.
func revertSpec(cur store.Record, revs []store.Revision, old map[string]any, m string, force bool) (object.Object, store.Owners, []Conflict, error) {
	out, owners := cur.Object, cur.Owners
	out.Spec, owners.Spec = maps.Clone(cur.Object.Spec), maps.Clone(cur.Owners.Spec)
	if out.Spec == nil {
		out.Spec = map[string]any{}
	}
	if owners.Spec == nil {
		owners.Spec = map[string]string{}
	}
	fields := maps.Clone(out.Spec)
	maps.Copy(fields, old)
	var conflicts []Conflict
	for _, k := range slices.Sorted(maps.Keys(fields)) {
		was, had := old[k]
		is, has := out.Spec[k]
		if had && has {
			same, err := sameValue(is, was)
			if err != nil {
				return object.Object{}, store.Owners{}, nil, err
			}
			if same {
				continue
			}
		}
		if o := owners.Spec[k]; o != "" && o != m && (!force || ReservedManager(o)) {
			conflicts = append(conflicts, Conflict{Field: "/spec/" + escape(k), Owner: o})
			continue
		}
		// An apply of the files takes back a suspend that was not its own.
		if o := remover(revs, k); !has && k != fieldSuspend && ReservedManager(o) {
			conflicts = append(conflicts, Conflict{Field: "/spec/" + escape(k), Owner: o})
			continue
		}
		if had {
			out.Spec[k], owners.Spec[k] = was, m
		} else {
			delete(out.Spec, k)
			delete(owners.Spec, k)
		}
	}
	if len(out.Spec) == 0 {
		out.Spec = nil
	}
	if len(owners.Spec) == 0 {
		owners.Spec = nil
	}
	return out, owners, conflicts, nil
}

// remover returns the field manager that last removed the field k, which the
// latest of revs does not have, or empty when none did. A field manager only
// removes its own fields, so k was its own.
func remover(revs []store.Revision, k string) string {
	for i := len(revs) - 1; i > 0; i-- {
		if _, ok := revs[i-1].Spec[k]; ok {
			return revs[i].Author.FieldManager
		}
	}
	return ""
}

func effectiveOwnership(o object.Ownership) object.Ownership {
	if o == "" {
		return object.Managed
	}
	return o
}

// sameValue reports whether a and b, values of the value model, are the
// same value, numbers compared by value.
func sameValue(a, b any) (bool, error) {
	da, err := jcs.Digest(value.Clone(a))
	if err != nil {
		return false, err
	}
	db, err := jcs.Digest(value.Clone(b))
	if err != nil {
		return false, err
	}
	return da == db, nil
}

func sameString(a, b string) (bool, error) {
	return a == b, nil
}

// escape escapes a token of a JSON Pointer, as RFC 6901 says.
func escape(tok string) string {
	return strings.ReplaceAll(strings.ReplaceAll(tok, "~", "~0"), "/", "~1")
}
