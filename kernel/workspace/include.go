package workspace

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/bmatcuk/doublestar/v4"

	"github.com/up1x/up1x/kernel/internal/rootfile"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/yamlval"
)

// metaFolder is the folder at the root of a workspace that up1x keeps for
// itself.
const metaFolder = ".up1x"

// pattern is a valid include pattern.
type pattern struct {
	glob string
	// base is the folder the pattern cannot match outside of.
	base string
}

// includePatterns returns the valid include patterns of the Project and adds
// a problem for each invalid one. The schema of the Project reports a value
// that is not a list of strings.
func (l *loader) includePatterns() []pattern {
	list, _ := l.project.Object.Spec["include"].([]any)
	var ps []pattern
	for i, v := range list {
		glob, ok := v.(string)
		if !ok {
			continue
		}
		if msg := patternProblem(glob); msg != "" {
			l.add(l.project.Position(fmt.Sprintf("/spec/include/%d", i)), msg)
			continue
		}
		base, _ := doublestar.SplitPattern(glob)
		ps = append(ps, pattern{glob: glob, base: base})
	}
	return ps
}

// patternProblem returns why glob cannot be an include pattern, or "".
func patternProblem(glob string) string {
	switch {
	case glob == "":
		return "an include pattern cannot be empty"
	case strings.HasPrefix(glob, "/"):
		return fmt.Sprintf("include pattern %q must be relative to the workspace", glob)
	case !doublestar.ValidatePattern(glob):
		return fmt.Sprintf("include pattern %q is not a valid glob", glob)
	}
	for part := range strings.SplitSeq(glob, "/") {
		switch part {
		case "..":
			return fmt.Sprintf("include pattern %q must stay inside the workspace; .. is not allowed", glob)
		case ".", "":
			return fmt.Sprintf("include pattern %q must be a clean path, without ./ or //", glob)
		}
	}
	return ""
}

// loadIncludes reads the files the include patterns of the Project match, in
// path order.
func (l *loader) loadIncludes() {
	patterns := l.includePatterns()
	if len(patterns) == 0 {
		return
	}
	var matched []string
	err := fs.WalkDir(l.root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == "." {
				return err
			}
			l.add(yamlval.Position{File: p}, "cannot read the folder: "+rootfile.Cause(err))
			return nil
		}
		if d.IsDir() {
			if p != "." && !l.enter(p, patterns) {
				return fs.SkipDir
			}
			return nil
		}
		if !l.neverIncluded(p) && slices.ContainsFunc(patterns, func(pt pattern) bool {
			ok, _ := doublestar.Match(pt.glob, p)
			return ok
		}) {
			matched = append(matched, p)
		}
		return nil
	})
	if err != nil {
		l.add(yamlval.Position{File: "."}, "cannot read the workspace: "+rootfile.Cause(err))
		return
	}
	slices.Sort(matched)
	for _, p := range matched {
		data, err := rootfile.Read(l.root, p)
		switch {
		case errors.Is(err, rootfile.ErrFolder):
			// A symbolic link to a folder is not entered.
		case err != nil:
			l.add(yamlval.Position{File: p}, "cannot read the file: "+rootfile.Cause(err))
		default:
			l.files.Paths = append(l.files.Paths, p)
			l.loadInclude(p, data)
		}
	}
}

// enter reports whether the walk goes into the folder dir: it is not the
// folder of up1x, not another workspace, and some pattern can match a file in
// it.
func (l *loader) enter(dir string, patterns []pattern) bool {
	if dir == metaFolder {
		return false
	}
	if _, nested := nestedEntry(l.root, dir); nested {
		return false
	}
	return slices.ContainsFunc(patterns, func(pt pattern) bool {
		return pt.base == "." || dir == pt.base ||
			strings.HasPrefix(dir, pt.base+"/") || strings.HasPrefix(pt.base, dir+"/")
	})
}

// neverIncluded reports whether the file at p is left out whatever the
// patterns: the entry file, and the entry and layer files at the root.
func (l *loader) neverIncluded(p string) bool {
	if p == l.entry {
		return true
	}
	if strings.Contains(p, "/") {
		return false
	}
	if p == "up1x.yaml" || p == "up1x.yml" {
		return true
	}
	_, layer := layerFile(p)
	return layer
}

// nestedEntry returns the path of the entry file in the folder dir, and whether
// it has one.
func nestedEntry(root *os.Root, dir string) (string, bool) {
	for _, name := range entryNames {
		p := path.Join(dir, name)
		if _, err := root.Lstat(p); err == nil {
			return p, true
		}
	}
	return "", false
}

// Nested returns the entry files of the workspaces in the folders of the
// workspace at root, in path order. It does not look into them, nor into
// .up1x, .git and node_modules. A folder that cannot be read is left out.
func Nested(root *os.Root) []string {
	var out []string
	_ = fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return fs.SkipDir
		}
		if !d.IsDir() || p == "." {
			return nil
		}
		if slices.Contains([]string{metaFolder, ".git", "node_modules"}, d.Name()) {
			return fs.SkipDir
		}
		if entry, ok := nestedEntry(root, p); ok {
			out = append(out, entry)
			return fs.SkipDir
		}
		return nil
	})
	return out
}

// globEscaper writes the name of a file as the include pattern that matches it alone.
var globEscaper = strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`, `]`, `\]`, `{`, `\{`, `}`, `\}`)

// Includable returns the include patterns, one for each and sorted, of the files that lie
// directly in dir and that a workspace there could include: the .yaml and .yml files that
// hold nothing but manifests, at least one of them of a group that known reports. groups
// are the other groups of their manifests, sorted. Any other file, also one that cannot be
// read, is left out.
func Includable(dir string, known func(group string) bool) (patterns, groups []string, err error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, nil, fmt.Errorf("look for manifests: %w", err)
	}
	defer func() { _ = root.Close() }()
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return nil, nil, fmt.Errorf("look for manifests: %w", err)
	}
	for _, e := range entries {
		name := e.Name()
		l := &loader{root: root, declared: map[object.Key]yamlval.Position{}}
		if ext := path.Ext(name); ext != ".yaml" && ext != ".yml" || l.neverIncluded(name) {
			continue
		}
		data, err := rootfile.Read(root, name)
		if err != nil {
			continue
		}
		l.loadInclude(name, data)
		var others []string
		for i := range l.files.Manifests {
			if group, _, _ := strings.Cut(l.files.Manifests[i].Object.APIVersion, "/"); !known(group) {
				others = append(others, group)
			}
		}
		if len(l.errs) > 0 || len(others) == len(l.files.Manifests) {
			continue
		}
		patterns, groups = append(patterns, globEscaper.Replace(name)), append(groups, others...)
	}
	slices.Sort(groups)
	return patterns, slices.Compact(groups), nil
}
