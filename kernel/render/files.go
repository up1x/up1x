package render

import (
	"context"
	"errors"
	"maps"
	"slices"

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
// holds it. A path that cannot be read is a problem of the spec.
func (p *Prepared) readFiles(ctx context.Context, res *Result, ps *problems) error {
	match := func(n schema.Node, v any) bool { return fileFormat(n, v) != "" }
	formats := map[string]string{}
	bad := false
	walk(p.kind.Schema.Root(), res.Spec, "", func(n schema.Node, v any, ptr string) bool {
		if formatOf(n) == "" {
			return true
		}
		// A path that a template gives could change without an apply, when
		// the outputs it reads do.
		if isUnknown(v) || p.spec.Template(ptr) {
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
