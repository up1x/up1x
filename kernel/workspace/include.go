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

	"github.com/up1x/up1x/kernel/yamlval"
)

// metaFolder is the folder at the root of a workspace that up1x keeps for
// itself.
const metaFolder = ".up1x"

var (
	errFolder     = errors.New("is a folder")
	errNotRegular = errors.New("is not a regular file")
)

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
			l.add(yamlval.Position{File: p}, "cannot read the folder: "+cause(err))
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
		l.add(yamlval.Position{File: "."}, "cannot read the workspace: "+cause(err))
		return
	}
	slices.Sort(matched)
	for _, p := range matched {
		data, err := readFile(l.root, p)
		switch {
		case errors.Is(err, errFolder):
			// A symbolic link to a folder is not entered.
		case err != nil:
			l.add(yamlval.Position{File: p}, "cannot read the file: "+cause(err))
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
	for _, name := range []string{"up1x.yaml", "up1x.yml"} {
		if _, err := l.root.Lstat(path.Join(dir, name)); err == nil {
			return false
		}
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
	stem, ok := strings.CutSuffix(p, ".yaml")
	if !ok {
		stem, ok = strings.CutSuffix(p, ".yml")
	}
	return ok && (stem == "up1x" || strings.HasPrefix(stem, "up1x.") && len(stem) > len("up1x."))
}

// readFile reads the regular file at p within root. It never opens anything
// else, so a named pipe cannot block it.
func readFile(root *os.Root, p string) ([]byte, error) {
	info, err := root.Stat(p)
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		return nil, errFolder
	}
	if !info.Mode().IsRegular() {
		return nil, errNotRegular
	}
	return root.ReadFile(p)
}

// cause returns the message of err without the operation and path that a
// *fs.PathError adds, since the position already names the file.
func cause(err error) string {
	if pe, ok := errors.AsType[*fs.PathError](err); ok {
		return pe.Err.Error()
	}
	return err.Error()
}
