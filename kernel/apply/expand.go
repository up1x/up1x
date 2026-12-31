package apply

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/packages"
)

// Expand returns the objects that the root files of the workspace declare,
// from the entry file entry or that of w when empty, each written in full:
// the Project, with what is written under its shorthand keys and its
// policies as objects of their own, which name their kinds as group/Kind. As
// the documents of one entry file they declare what the root files declare.
// A policy that a Package proposes stays the reference it is. definitions are the
// Definitions of the local Packages, in full too, which no entry file declares.
//
// It stores and fetches nothing, so a Package from git that is not in the
// cache is an error, as is one that the user does not trust.
func (w *Workspace) Expand(ctx context.Context, entry string) (objs, definitions []object.Object, err error) {
	l, err := w.load(ctx, loadOptions{entry: entry, trusted: true, offline: true})
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = l.root.Close() }()

	out := l.declarations(nil).root
	declared := map[string]bool{}
	for _, obj := range out {
		if obj.APIVersion == kinds.APIVersion && obj.Kind == kinds.Policy {
			declared[obj.Metadata.Name] = true
		}
	}
	for _, p := range l.set.Policies {
		if p.Package != "" || declared[p.Name] {
			continue
		}
		obj := object.Object{APIVersion: kinds.APIVersion, Kind: kinds.Policy, Metadata: p.Metadata}
		if obj.Spec, err = toValue(p.Spec); err != nil {
			return nil, nil, fmt.Errorf("write Policy %s: %w", p.Name, err)
		}
		out = append(out, obj)
	}
	out[0].Spec = expandedProject(out[0].Spec)
	for _, p := range l.pkgs {
		if p.Source.Kind != packages.Local {
			continue
		}
		for _, d := range p.Definitions {
			definitions = append(definitions, d.Object)
		}
	}
	return out, definitions, nil
}

// expandedProject returns spec, that of a Project, without what Expand
// writes as objects: the shorthand keys, the files it includes, and its
// policies but for those that a Package proposes.
func expandedProject(spec map[string]any) map[string]any {
	out := maps.Clone(spec)
	maps.DeleteFunc(out, func(k string, _ any) bool { return !kinds.IsReservedKey(k) })
	delete(out, "include")
	items, _ := out["policies"].([]any)
	items = slices.DeleteFunc(slices.Clone(items), func(v any) bool {
		item, _ := v.(map[string]any)
		_, proposal := item["package"]
		return !proposal
	})
	delete(out, "policies")
	if len(items) > 0 {
		out["policies"] = items
	}
	return out
}
