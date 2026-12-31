package render

import (
	"context"
	"errors"
	"maps"
	"slices"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/expr"
	"github.com/up1x/up1x/kernel/files"
	"github.com/up1x/up1x/kernel/schema"
)

// FileReader reads the files and folders of the workspace that fields with
// the format up1x-file or up1x-dir name, as files.Reader does.
type FileReader interface {
	Read(ctx context.Context, format, path string) (map[string]any, error)
}

// fileFormat returns the format of n when it is that of a file or a folder
// and v is the path it names.
func fileFormat(n schema.Node, v any) string {
	if _, ok := v.(string); !ok {
		return ""
	}
	return formatOf(n)
}

// formatOf returns the format of n when it is that of a file or a folder.
func formatOf(n schema.Node) string {
	for _, f := range n.Keyword("format") {
		if f == files.FormatFile || f == files.FormatDir {
			return f.(string)
		}
	}
	return ""
}

// unknownPath is the problem of the path of a file or folder that is not
// known when the spec is applied.
const unknownPath = "the path of a file or folder is read when the spec is applied, so it must be known then: write it as it is, or take it from the spec of the parent, never from a template or the outputs of other objects"

// readFiles replaces each path in the effective spec of res that a field
// with the format up1x-file or up1x-dir names by what the file or folder
// holds now, as the Renderer reads it, or, without a FileReader, as Input
// holds it. A path that cannot be read is a problem of the spec. The spec of a child that
// is left holds what they held already.
func (p *Prepared) readFiles(ctx context.Context, res *Result, ps *problems) error {
	if p.left() {
		res.Files = maps.Clone(p.in.Files)
		return nil
	}
	match := func(n schema.Node, v any) bool { return fileFormat(n, v) != "" }
	formats := map[string]string{}
	bad := false
	walk(p.kind.Schema.Root(), res.Spec, "", func(n schema.Node, v any, ptr string) bool {
		if formatOf(n) == "" {
			return true
		}
		// A path that a template gives could change without an apply, when
		// the outputs it reads do.
		if isUnknown(v) || p.spec.Templated(ptr) {
			ps.add("/spec"+ptr, "%s", unknownPath)
			bad = true
			return false
		}
		if f := fileFormat(n, v); f != "" {
			formats[ptr] = f
		}
		return true
	})
	if bad {
		return nil
	}
	if len(formats) == 0 {
		return nil
	}
	out, _, err := replaceWhere(p.kind.Schema.Root(), res.Spec, "", match, func(ptr string, v any) (any, error) {
		format, path := formats[ptr], v.(string)
		got, err := p.readFile(ctx, format, path)
		if rf, ok := errors.AsType[files.RefusedError](err); ok {
			ps.add("/spec"+ptr, "%s", rf.Error())
			return v, nil
		}
		if err != nil {
			return nil, err
		}
		if res.Files == nil {
			res.Files = map[string]any{}
		}
		res.Files[files.Key(format, path)] = got
		return got, nil
	})
	if err != nil {
		return err
	}
	res.Spec, _ = out.(map[string]any)
	return nil
}

// readFile reads the file or folder path for a field with format.
func (p *Prepared) readFile(ctx context.Context, format, path string) (map[string]any, error) {
	if p.r.Files != nil {
		return p.r.Files.Read(ctx, format, path)
	}
	if v, ok := p.in.Files[files.Key(format, path)].(map[string]any); ok {
		return v, nil
	}
	return nil, files.RefusedError(path + " has not been read since the spec named it; apply again")
}

// filePaths returns spec, an effective spec of the kind k, with the path of each
// file and folder in place of what readFiles put there.
func filePaths(k *catalog.Kind, spec map[string]any) (map[string]any, error) {
	match := func(n schema.Node, v any) bool {
		_, read := v.(map[string]any)
		return read && formatOf(n) != ""
	}
	out, _, err := replaceWhere(k.Schema.Root(), spec, "", match, func(_ string, v any) (any, error) {
		return v.(map[string]any)["path"], nil
	})
	paths, _ := out.(map[string]any)
	return paths, err
}

// heldFiles returns read, files and folders by files.Key, with those that readFiles put into
// spec, an effective spec of the kind k.
func heldFiles(k *catalog.Kind, spec, read map[string]any) map[string]any {
	out := maps.Clone(read)
	if k.Schema == nil {
		return out
	}
	walk(k.Schema.Root(), spec, "", func(n schema.Node, v any, _ string) bool {
		format := formatOf(n)
		if format == "" {
			return true
		}
		held, _ := v.(map[string]any)
		if path, ok := held["path"].(string); ok {
			if out == nil {
				out = map[string]any{}
			}
			out[files.Key(format, path)] = held
		}
		return false
	})
	return out
}

// WaitingFiles returns the files and folders, by files.Key, that the object
// and its children name, though it does not render, or waits for the outputs of
// other objects. An error about some of them comes with the others.
// They are read now, as the rendering that follows those outputs does not
// read the workspace.
func (p *Prepared) WaitingFiles(ctx context.Context) (map[string]any, error) {
	if p.r.Files == nil {
		return nil, nil
	}
	res := &Result{Kind: p.kind}
	res.Spec, _ = p.spec.Value().(map[string]any)
	var ps problems
	if err := p.readFiles(ctx, res, &ps); err != nil {
		return nil, err
	}
	if comp := p.kind.Composition(); comp != nil {
		spec, err := p.spec.Eval(p.kind.Schema, map[string]any{"project": p.r.Project.value(), "refs": map[string]any{}}, expr.Attribute{"refs"})
		if err != nil {
			return nil, specError(err)
		}
		obj := p.in.Object
		self, _ := p.kind.Schema.Normalize(spec, isUnknown).(map[string]any)
		parent := childParent{name: obj.Metadata.Name, self: selfValue(p.metadataValue(), obj.APIVersion, obj.Kind, self)}
		if err := p.childFiles(ctx, comp, parent, res, &ps); err != nil {
			return nil, err
		}
	}
	return res.Files, ps.err()
}

// childFiles adds to the Files of res those that the children of comp name,
// to any depth, with each value that a child reads from another child not
// known yet.
func (p *Prepared) childFiles(ctx context.Context, comp *catalog.Composition, parent childParent, res *Result, ps *problems) error {
	unknown := make([]expr.Attribute, 0, len(comp.Children))
	for _, t := range comp.Children {
		unknown = append(unknown, expr.Attribute{t.ID})
	}
	for _, t := range comp.Children {
		v, err := t.Spec.Eval(t.Kind.Schema, map[string]any{"self": parent.self}, unknown...)
		if err != nil {
			childProblems(ps, t.ID, specError(err))
			continue
		}
		spec, _ := t.Kind.Schema.Normalize(v, isUnknown).(map[string]any)
		child := &Prepared{r: p.r, kind: t.Kind, spec: expr.PlainValues(spec)}
		cres := &Result{Kind: t.Kind, Spec: spec}
		var cps problems
		if err := child.readFiles(ctx, cres, &cps); err != nil {
			return err
		}
		if c := t.Kind.Composition(); c != nil {
			name := childName(parent.name, t)
			self := selfValue(map[string]any{"name": name, "uid": unknownUID()}, t.Kind.APIVersion(), t.Kind.Names.Kind, spec)
			if err := child.childFiles(ctx, c, childParent{name: name, self: self}, cres, &cps); err != nil {
				return err
			}
		}
		if err := cps.err(); err != nil {
			childProblems(ps, t.ID, err)
		}
		res.Children = append(res.Children, &Child{ID: t.ID, Result: cres})
	}
	mergeFiles(res)
	return nil
}

// mergeFiles adds the files of the children of res to its own.
func mergeFiles(res *Result) {
	for _, c := range res.Children {
		for _, k := range slices.Sorted(maps.Keys(c.Result.Files)) {
			if res.Files == nil {
				res.Files = map[string]any{}
			}
			res.Files[k] = c.Result.Files[k]
		}
	}
}
