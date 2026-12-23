package overlay

import (
	"cmp"
	"encoding/json/jsontext"
	"fmt"
	"maps"
	"slices"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/manifest"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/value"
	"github.com/up1x/up1x/kernel/workspace"
	"github.com/up1x/up1x/kernel/yamlval"
)

// Origin says where an Overlay is written.
type Origin string

// Origins.
const (
	// OriginRootFile is an Overlay of the root files of the workspace: the
	// entry file, an included file or the file of the active layer.
	OriginRootFile Origin = "RootFile"
	// OriginAPI is an Overlay written through the API.
	OriginAPI Origin = "API"
)

// Source is an Overlay to apply and where it is written. An Overlay
// written through the API has a manifest without a document, so its
// problems have no position; they name the Overlay instead.
type Source struct {
	Manifest manifest.Manifest
	Origin   Origin
}

// FromFiles returns the Overlays of the root files of a workspace and of
// its active layer, whose Overlays LoadLayer returns, as sources.
func FromFiles(files *workspace.Files, layer []manifest.Manifest) []Source {
	var out []Source
	for _, m := range slices.Concat(files.Manifests, layer) {
		if m.Object.APIVersion == kinds.APIVersion && m.Object.Kind == kinds.Overlay {
			out = append(out, Source{Manifest: m, Origin: OriginRootFile})
		}
	}
	return out
}

// Set is the Overlays of a workspace, checked and in the order they apply.
type Set struct {
	overlays []*entry
}

// entry is an Overlay of a set.
type entry struct {
	src  Source
	spec kinds.OverlaySpec
	kind *catalog.Kind
}

func (e *entry) name() string {
	return e.src.Manifest.Object.Metadata.Name
}

func (e *entry) position(ptr string) yamlval.Position {
	return e.src.Manifest.Position(ptr)
}

// New checks the Overlays sources against the kinds of the catalog cat and
// returns them as a set. The manifests have been validated already. The
// kind an Overlay targets is written Kind, when exactly one installed kind
// has that Kind, or group/Kind, and it is a kind from a Package. An
// Overlay is declared once. Problems are returned together as a
// yamlval.Errors.
func New(cat *catalog.Catalog, sources []Source) (*Set, error) {
	var errs yamlval.Errors
	s := &Set{}
	seen := map[object.Key]*entry{}
	for _, src := range sources {
		e := &entry{src: src}
		if err := value.UnmarshalValue(src.Manifest.Object.Spec, &e.spec); err != nil {
			errs.Add(e.position("/spec"), fmt.Sprintf("Overlay %s: %v", e.name(), err))
			continue
		}
		key := src.Manifest.Object.Key()
		if first, dup := seen[key]; dup {
			errs.Add(e.position("/metadata/name"), fmt.Sprintf("Overlay %s is declared twice; it is first declared at %s", e.name(), where(first)))
			continue
		}
		seen[key] = e
		k, err := cat.Kind(e.spec.Target.Kind)
		switch {
		case err != nil:
			errs.Add(e.position("/spec/target/kind"), fmt.Sprintf("Overlay %s: %v", e.name(), err))
			continue
		case k.Origin == kinds.OriginKernel:
			errs.Add(e.position("/spec/target/kind"), fmt.Sprintf("Overlay %s targets %s, a kernel kind; an Overlay patches objects of kinds from Packages only", e.name(), k.Names.Kind))
			continue
		}
		e.kind = k
		s.overlays = append(s.overlays, e)
	}
	if len(errs) > 0 {
		errs.Sort()
		return nil, errs
	}
	slices.SortFunc(s.overlays, func(a, b *entry) int { return cmp.Compare(a.name(), b.name()) })
	return s, nil
}

// where returns where the Overlay e is written, for a problem.
func where(e *entry) string {
	if pos := e.position("/metadata/name"); pos.File != "" {
		return pos.String()
	}
	return "through the API"
}

// Target returns the kind that the Overlay named name targets and its target,
// or false when the set has no such Overlay.
func (s *Set) Target(name string) (*catalog.Kind, kinds.OverlayTarget, bool) {
	for _, e := range s.overlays {
		if e.name() == name {
			return e.kind, e.spec.Target, true
		}
	}
	return nil, kinds.OverlayTarget{}, false
}

// Targets reports whether the set has an Overlay named name that targets
// obj, by its declared labels.
func (s *Set) Targets(name string, obj object.Object) bool {
	return slices.ContainsFunc(s.overlays, func(e *entry) bool { return e.name() == name && e.targets(obj) })
}

// Names returns the names of the Overlays of the set that target obj, by its
// declared labels.
func (s *Set) Names(obj object.Object) []string {
	var out []string
	for _, e := range s.overlays {
		if e.targets(obj) {
			out = append(out, e.name())
		}
	}
	return out
}

// Applied is an Overlay that patched an object, and what its patch writes.
type Applied struct {
	Name   string
	Origin Origin
	// Spec are the top-level fields of the spec that the patch writes,
	// and Labels and Annotations the keys it writes, each sorted.
	Spec        []string
	Labels      []string
	Annotations []string
}

// Result is an object with the Overlays that target it applied.
type Result struct {
	Object object.Object
	// Overlays are the Overlays that patched the object, in the order they
	// applied.
	Overlays []Applied
}

// Apply applies the Overlays of the set to objs, objects of kinds from
// Packages as they are declared, and returns the results in the same
// order. An Overlay that targets no object is a warning. A label that an
// Overlay writes with another value than the object has, from its
// declaration or from an earlier Overlay, is a problem; problems are
// returned together as a yamlval.Errors.
func (s *Set) Apply(objs []object.Object) ([]Result, yamlval.Errors, error) {
	var errs, warns yamlval.Errors
	hits := make([]int, len(s.overlays))
	results := make([]Result, len(objs))
	for i, obj := range objs {
		res := Result{Object: copyObject(obj)}
		for j, e := range s.overlays {
			if !e.targets(obj) {
				continue
			}
			hits[j]++
			if a, ok := e.apply(&res.Object, &errs); ok {
				res.Overlays = append(res.Overlays, a)
			}
		}
		results[i] = res
	}
	for j, e := range s.overlays {
		if hits[j] == 0 {
			warns.Add(e.position("/spec/target"), fmt.Sprintf("Overlay %s patches nothing: no %s matches its target", e.name(), e.kind.Name()))
		}
	}
	warns.Sort()
	if len(errs) > 0 {
		errs.Sort()
		return nil, warns, errs
	}
	return results, warns, nil
}

// targets reports whether the Overlay targets obj, by its declared labels.
func (e *entry) targets(obj object.Object) bool {
	group, _, err := object.ParseAPIVersion(obj.APIVersion)
	if err != nil || group != e.kind.Group || obj.Kind != e.kind.Names.Kind {
		return false
	}
	if namespace(obj.Metadata.Namespace) != namespace(e.src.Manifest.Object.Metadata.Namespace) {
		return false
	}
	t := e.spec.Target
	if t.LabelSelector == nil {
		return obj.Metadata.Name == t.Name
	}
	for k, v := range t.LabelSelector {
		if got, ok := obj.Metadata.Labels[k]; !ok || got != v {
			return false
		}
	}
	return true
}

func namespace(ns string) string {
	if ns == "" {
		return object.DefaultNamespace
	}
	return ns
}

// apply applies the patch of the Overlay to obj, adds a problem to errs for
// each label it would change, and returns what it writes. It reports
// whether the patch applied.
func (e *entry) apply(obj *object.Object, errs *yamlval.Errors) (Applied, bool) {
	patch := e.spec.Patch
	a := Applied{Name: e.name(), Origin: e.src.Origin}
	meta, _ := patch["metadata"].(map[string]any)
	labels, _ := meta["labels"].(map[string]any)
	ok := true
	for _, k := range slices.Sorted(maps.Keys(labels)) {
		v, isString := labels[k].(string)
		old, exists := obj.Metadata.Labels[k]
		switch {
		case !isString:
			errs.Add(e.labelPosition(k), fmt.Sprintf("Overlay %s only adds labels; label %q must be a string", e.name(), k))
			ok = false
		case exists && old != v:
			errs.Add(e.labelPosition(k), fmt.Sprintf("Overlay %s would change label %q of %s %s from %q to %q; an Overlay only adds labels", e.name(), k, obj.Kind, obj.Metadata.Name, old, v))
			ok = false
		}
	}
	if !ok {
		return Applied{}, false
	}
	for _, k := range slices.Sorted(maps.Keys(labels)) {
		if obj.Metadata.Labels == nil {
			obj.Metadata.Labels = map[string]string{}
		}
		obj.Metadata.Labels[k] = labels[k].(string)
		a.Labels = append(a.Labels, k)
	}
	annotations, _ := meta["annotations"].(map[string]any)
	for _, k := range slices.Sorted(maps.Keys(annotations)) {
		a.Annotations = append(a.Annotations, k)
		v, isString := annotations[k].(string)
		if !isString {
			delete(obj.Metadata.Annotations, k)
			continue
		}
		if obj.Metadata.Annotations == nil {
			obj.Metadata.Annotations = map[string]string{}
		}
		obj.Metadata.Annotations[k] = v
	}
	if spec, isMap := patch["spec"].(map[string]any); isMap {
		a.Spec = slices.Sorted(maps.Keys(spec))
		obj.Spec, _ = MergePatch(obj.Spec, spec).(map[string]any)
	}
	return a, true
}

// labelPosition returns where the patch of the Overlay writes label k.
func (e *entry) labelPosition(k string) yamlval.Position {
	return e.position(string(jsontext.Pointer("/spec/patch/metadata/labels").AppendToken(k)))
}

// copyObject returns a copy of obj whose spec, labels and annotations share
// nothing with it.
func copyObject(obj object.Object) object.Object {
	if obj.Spec != nil {
		obj.Spec, _ = value.Clone(obj.Spec).(map[string]any)
	}
	obj.Metadata.Labels = maps.Clone(obj.Metadata.Labels)
	obj.Metadata.Annotations = maps.Clone(obj.Metadata.Annotations)
	return obj
}
