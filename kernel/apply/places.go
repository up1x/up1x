package apply

import (
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/manifest"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/overlay"
	"github.com/up1x/up1x/kernel/schema"
	"github.com/up1x/up1x/kernel/workspace"
	"github.com/up1x/up1x/kernel/yamlval"
)

// places tells where in the files of a workspace the values of its objects are
// written.
type places struct {
	// declared are the manifests of the root files and of the active layer.
	declared map[object.Key]manifest.Manifest
	// overlays are the Overlays among them, by the name that patches gives.
	overlays map[string]manifest.Manifest
	patches  *overlay.Set
}

// placesOf returns the places of the files of l with the Overlays of its active
// layer.
func placesOf(cat *catalog.Catalog, l *loaded, layer []manifest.Manifest) places {
	p := places{declared: map[object.Key]manifest.Manifest{}, overlays: map[string]manifest.Manifest{}}
	for _, m := range slices.Concat([]manifest.Manifest{l.files.Project}, l.files.Manifests, l.resolved, layer) {
		p.declared[m.Object.Key()] = m
	}
	sources := overlay.FromFiles(l.files, layer)
	for _, s := range sources {
		p.overlays[s.Manifest.Object.Metadata.Name] = s.Manifest
	}
	// Overlays that are not valid are told of where they are applied.
	p.patches, _ = overlay.New(cat, sources)
	return p
}

// of returns where the value at the JSON Pointer ptr within the object of key is
// written: in the last Overlay that patches it, or else in the object. It is zero
// when no file writes it, as when it came through the API.
func (p places) of(key object.Key, ptr string) yamlval.Position {
	m, ok := p.declared[key]
	if !ok {
		return yamlval.Position{}
	}
	in, isSpec := strings.CutPrefix(ptr, "/spec/")
	if !isSpec {
		return m.Position(ptr)
	}
	if p.patches != nil {
		for _, name := range slices.Backward(p.patches.Names(m.Object)) {
			o := p.overlays[name]
			patch, _ := o.Object.Spec["patch"].(map[string]any)
			if writes(patch["spec"], in) {
				return o.Position("/spec/patch" + ptr)
			}
		}
	}
	if !writes(m.Object.Spec, in) {
		return yamlval.Position{}
	}
	return m.Position(ptr)
}

// near is of, but for a field that a plugin tells of and that effective, the effective
// spec of the object, does not have: that is written nowhere, so it returns where the
// deepest value around it is, that a file writes.
func (p places) near(key object.Key, ptr string, effective map[string]any) yamlval.Position {
	pos := p.of(key, ptr)
	in, isSpec := strings.CutPrefix(ptr, "/spec/")
	if effective == nil || !isSpec || writes(effective, in) {
		return pos
	}
	for pos.File == "" && ptr != "" {
		ptr = ptr[:strings.LastIndexByte(ptr, '/')]
		pos = p.of(key, ptr)
	}
	return pos
}

// writes reports whether v, a value as it is written, holds what is at the tokens of
// ptr, or a value such as a template that gives it.
func writes(v any, ptr string) bool {
	tok, rest, more := strings.Cut(ptr, "/")
	switch val := v.(type) {
	case nil:
		return false
	case map[string]any:
		next, ok := val[strings.ReplaceAll(strings.ReplaceAll(tok, "~1", "/"), "~0", "~")]
		return ok && (!more || writes(next, rest))
	case []any:
		i, err := strconv.Atoi(tok)
		return err == nil && i >= 0 && i < len(val) && (!more || writes(val[i], rest))
	}
	return true
}

// place adds to err, which refuses an apply for an object of the files, where in
// them what is wrong is written. It returns any other error as it is.
func (p places) place(err error) error {
	ae, ok := errors.AsType[*Error](err)
	if !ok {
		return err
	}
	if d, ok := ae.Details.(InvalidDetails); ok {
		for i, o := range d.Objects {
			for j, fp := range o.Problems {
				pos := p.of(o.Target.Key(), fp.Field)
				d.Objects[i].Problems[j].File, d.Objects[i].Problems[j].Line, d.Objects[i].Problems[j].Column = pos.File, pos.Line, pos.Column
			}
		}
		return err
	}
	if _, ok := p.declared[ae.target]; !ok || ae.target.Kind == "" {
		return err
	}
	out := *ae
	if ae.Details != nil || len(ae.problems) == 0 {
		at := schema.Problem{}
		if len(ae.problems) > 0 {
			at = ae.problems[0]
		}
		if pos := p.near(ae.target, at.Pointer, ae.effective); pos.File != "" {
			out.Message = pos.String() + ": " + ae.Message
		}
		return &out
	}
	d, lines := ProblemDetails{}, make([]string, len(ae.problems))
	for i, prob := range ae.problems {
		pos := p.of(ae.target, prob.Pointer)
		msg := ae.target.Kind + "/" + ae.target.Name + ": " + prob.String()
		d.Problems = append(d.Problems, Problem{File: pos.File, Line: pos.Line, Column: pos.Column, Message: msg})
		if lines[i] = msg; pos.File != "" {
			lines[i] = pos.String() + ": " + msg
		}
	}
	out.Message, out.Details = strings.Join(lines, "\n"), d
	return &out
}

// place is places.place for the files of l with the layer that res makes active.
func (l *loaded) place(err error, res *WorkspaceResult) error {
	if err == nil {
		return nil
	}
	var layer []manifest.Manifest
	if res.Layer.To != "" {
		// A layer that does not load is what err tells.
		layer, _ = workspace.LoadLayer(l.root, res.Layer.To)
	}
	return placesOf(l.cat, l, layer).place(err)
}
