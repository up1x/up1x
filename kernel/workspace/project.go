package workspace

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/similar"
	"github.com/up1x/up1x/kernel/storeloc"
	"github.com/up1x/up1x/kernel/userconfig"
)

// known is a workspace of this machine, by a name that chooses it. entry is the
// file that the Project was applied from, when it is another than up1x.yaml or
// up1x.yml, by which the workspace is found.
type known struct{ project, dir, entry string }

// knownWorkspaces returns the workspaces that the user may choose by name:
// those in projects in the up1x folder, by the names of their folders, and
// those that have a store there, by the names of their Projects.
func knownWorkspaces() ([]known, error) {
	projects, err := projectsDir()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(projects)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("list the projects: %w", err)
	}
	var out []known
	for _, e := range entries {
		dir := filepath.Join(projects, e.Name())
		// One with an entry file that cannot be used is there all the same, and
		// opening it says what is wrong.
		if _, ok, err := entryIn(dir); (ok || err != nil) && object.CheckName(e.Name()) == nil {
			out = append(out, known{project: e.Name(), dir: dir})
		}
	}
	stores, err := storeloc.Stores()
	if err != nil {
		return nil, err
	}
	for _, st := range stores {
		// The folder of a store left behind is no longer that workspace.
		if gone, err := st.Orphaned(); err == nil && gone {
			continue
		}
		if st.Project == "" {
			// The kernel has not written yet what the first apply installed.
			st.Project = projectOf(st.Workspace)
		}
		if st.Project != "" {
			k := known{project: st.Project, dir: st.Workspace}
			if st.Entry != "" && !slices.Contains(entryNames, st.Entry) {
				k.entry = st.Entry
			}
			out = append(out, k)
		}
	}
	return out, nil
}

func projectsDir() (string, error) {
	dir, err := userconfig.Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "projects"), nil
}

// projectOf returns the name of the Project that the files of the workspace in
// dir declare, or "" when they do not say.
func projectOf(dir string) string {
	e, ok, err := entryIn(dir)
	if err != nil || !ok {
		return ""
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return ""
	}
	defer func() { _ = root.Close() }()
	f, err := Load(root, e.Name)
	if err != nil {
		return ""
	}
	return f.Project.Object.Metadata.Name
}

// foldersOf returns the folders of the workspaces whose Project is called name,
// each once.
func foldersOf(all []known, name string) []string {
	var dirs []string
	for _, k := range all {
		if k.project != name {
			continue
		}
		dir := k.dir
		if resolved, err := filepath.EvalSymlinks(dir); err == nil {
			dir = resolved
		}
		if !slices.Contains(dirs, dir) {
			dirs = append(dirs, dir)
		}
	}
	return dirs
}

// named returns the entry file of the workspace whose Project is called name.
// It never chooses among several: a clone could take the name of any Project.
func named(name string) (Entry, error) {
	if err := object.CheckName(name); err != nil {
		return Entry{}, fmt.Errorf("find the workspace: %w", err)
	}
	all, err := knownWorkspaces()
	if err != nil {
		return Entry{}, err
	}
	dirs := foldersOf(all, name)
	switch len(dirs) {
	case 0:
		var names []string
		for _, k := range all {
			names = append(names, k.project)
		}
		slices.Sort(names)
		return Entry{}, fmt.Errorf("%w: no Project on this machine is called %q%s; run up1x -p %s init to make it",
			ErrNoEntry, name, similar.Suggest(name, slices.Compact(names)), name)
	case 1:
		// The usual file beside another one may be of any Project.
		called := func(k known) bool { return k.project == name }
		usual := func(k known) bool { return called(k) && k.entry == "" }
		if !slices.ContainsFunc(all, usual) {
			file := all[slices.IndexFunc(all, called)].entry
			return Entry{}, fmt.Errorf("the Project %q was applied from another file than up1x.yaml; choose it with -f %s", name, filepath.Join(dirs[0], file))
		}
		e, ok, err := entryIn(dirs[0])
		if err == nil && !ok {
			err = fmt.Errorf("%w: the workspace %s of the Project %q has no up1x.yaml; give its entry file with -f", ErrNoEntry, dirs[0], name)
		}
		return e, err
	}
	return Entry{}, fmt.Errorf("%d workspaces have a Project that is called %q; choose one with -C:\n  %s", len(dirs), name, strings.Join(dirs, "\n  "))
}

// NewProjectDir returns the folder, in projects in the up1x folder, of a new
// workspace whose Project is to be called name, which no Project on this
// machine may be yet.
func NewProjectDir(name string) (string, error) {
	if err := object.CheckName(name); err != nil {
		return "", fmt.Errorf("make the workspace: %w", err)
	}
	all, err := knownWorkspaces()
	if err != nil {
		return "", err
	}
	if dirs := foldersOf(all, name); len(dirs) > 0 {
		return "", fmt.Errorf("the Project %q is there already, in %s", name, strings.Join(dirs, " and "))
	}
	dir, err := projectsDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, name), nil
}
