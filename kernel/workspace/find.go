package workspace

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/up1x/up1x/kernel/internal/fileowner"
	"github.com/up1x/up1x/kernel/userconfig"
)

// EnvFile is the environment variable that names the entry file when the
// command line chooses no workspace.
const EnvFile = "UP1X_FILE"

// entryNames are the names an entry file is found by.
var entryNames = []string{"up1x.yaml", "up1x.yml"}

// ErrNoEntry is wrapped by the error of Find when no entry file is found.
var ErrNoEntry = errors.New("no workspace found")

// ownerOf tells who owns the file at a path. Tests replace it.
var ownerOf = func(_ string, info fs.FileInfo) (int64, bool) { return fileowner.UID(info) }

func self() int64 { return int64(os.Getuid()) }

// Query says where Find looks for the entry file. At most one of File, Global
// and Project is given.
type Query struct {
	// File is the entry file given on the command line, relative to Dir
	// unless absolute.
	File string
	// Dir is the folder to work in: the working folder, or the one given on
	// the command line. Empty means the working folder of the process.
	Dir string
	// Global selects the user workspace.
	Global bool
	// Project selects the workspace whose Project has this name.
	Project string
}

// Entry is a found entry file.
type Entry struct {
	// Dir is the absolute path of the folder of the entry file: the root of
	// the workspace.
	Dir string
	// Name is the name of the entry file in Dir.
	Name string
}

// Find returns the entry file of the workspace that q selects: File, the
// user workspace when Global is set, or the workspace of Project, then the
// file the UP1X_FILE environment variable names, then up1x.yaml or up1x.yml
// in Dir or the nearest folder above it. The search upward stops before the home folder,
// at the edge of the file system Dir is on, and before a folder that belongs
// to another user. It never falls back to the user workspace. An entry file
// that belongs to another user, or that is in the home folder, is an error.
func Find(q Query) (Entry, error) {
	dir := q.Dir
	if dir == "" {
		wd, err := os.Getwd()
		if err != nil {
			return Entry{}, fmt.Errorf("find the workspace: %w", err)
		}
		dir = wd
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return Entry{}, fmt.Errorf("find the workspace: %w", err)
	}
	file := q.File
	if file == "" && !q.Global && q.Project == "" {
		file = os.Getenv(EnvFile)
	}
	switch {
	case file != "":
		if !filepath.IsAbs(file) {
			file = filepath.Join(dir, file)
		}
		if isHome(filepath.Dir(file)) {
			return Entry{}, homeError(filepath.Dir(file))
		}
		if err := checkEntry(file); err != nil {
			return Entry{}, err
		}
		return Entry{Dir: filepath.Dir(file), Name: filepath.Base(file)}, nil
	case q.Global:
		wd, err := userconfig.GlobalDir()
		if err != nil {
			return Entry{}, err
		}
		e, ok, err := entryIn(wd)
		if err != nil {
			return Entry{}, err
		}
		if !ok {
			return Entry{}, fmt.Errorf("%w: the user workspace %s has no up1x.yaml; run up1x -g init to write one", ErrNoEntry, wd)
		}
		return e, nil
	case q.Project != "":
		return named(q.Project)
	}
	return search(dir)
}

// search looks for an entry file in dir and the folders above it.
func search(dir string) (Entry, error) {
	// The folders above a workspace that is reached through a link are those
	// of its real path.
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	if isHome(dir) {
		return Entry{}, fmt.Errorf("%w: %w", ErrNoEntry, homeError(dir))
	}
	start, err := os.Stat(dir)
	if err != nil {
		return Entry{}, fmt.Errorf("find the workspace: %w", err)
	}
	for d := dir; ; {
		if isHome(d) {
			return Entry{}, notFound(dir, "stopped before the home folder")
		}
		info, err := os.Stat(d)
		if err != nil {
			return Entry{}, fmt.Errorf("find the workspace: %w", err)
		}
		if uid, ok := ownerOf(d, info); !ok || uid != self() {
			return Entry{}, notFound(dir, fmt.Sprintf("stopped before %s, which belongs to another user", d))
		}
		if !fileowner.SameDevice(info, start) {
			return Entry{}, notFound(dir, fmt.Sprintf("stopped at %s, the edge of the file system", d))
		}
		e, ok, err := entryIn(d)
		if err != nil || ok {
			return e, err
		}
		parent := filepath.Dir(d)
		if parent == d {
			return Entry{}, notFound(dir, "")
		}
		d = parent
	}
}

// isHome reports whether dir is the home folder of the user, whatever path
// leads to it. That folder is never a workspace: its entry file would count
// for every folder below it, and its .up1x is the up1x folder of the user.
func isHome(dir string) bool {
	home, err := os.UserHomeDir()
	if err != nil {
		return false
	}
	h, err := os.Stat(home)
	if err != nil {
		return false
	}
	info, err := os.Stat(dir) //nolint:gosec // the user names the folder; this only compares it
	return err == nil && os.SameFile(h, info)
}

func homeError(dir string) error {
	return fmt.Errorf("%s is the home folder, which is never a workspace; use -g for the user workspace, which up1x -g init makes, or -C to choose a folder", dir)
}

func notFound(dir, why string) error {
	if why != "" {
		why = " (" + why + ")"
	}
	return fmt.Errorf("%w: no up1x.yaml in %s or the folders above it%s; "+
		"run up1x init to write one, or choose a folder with -C, a Project by its name with -p, or the user workspace with -g", ErrNoEntry, dir, why)
}

// entryIn returns the entry file in dir, if there is one. The home folder is an
// error, whatever leads to it.
func entryIn(dir string) (Entry, bool, error) {
	if isHome(dir) {
		return Entry{}, false, homeError(dir)
	}
	var found []string
	for _, name := range entryNames {
		if _, err := os.Lstat(filepath.Join(dir, name)); err == nil {
			found = append(found, name)
		} else if !errors.Is(err, fs.ErrNotExist) {
			return Entry{}, false, fmt.Errorf("find the workspace: %w", err)
		}
	}
	switch len(found) {
	case 0:
		return Entry{}, false, nil
	case 1:
		if err := checkEntry(filepath.Join(dir, found[0])); err != nil {
			return Entry{}, false, err
		}
		return Entry{Dir: dir, Name: found[0]}, true, nil
	}
	return Entry{}, false, fmt.Errorf("%s has both up1x.yaml and up1x.yml; keep one", dir)
}

// checkEntry returns an error unless p is a regular file that belongs to the
// user who runs up1x.
func checkEntry(p string) error {
	info, err := os.Stat(p) //nolint:gosec // the user names the entry file; this only checks it
	if err != nil {
		return fmt.Errorf("entry file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("entry file %s is not a regular file", p)
	}
	if uid, ok := ownerOf(p, info); !ok || uid != self() {
		return fmt.Errorf("entry file %s belongs to another user; up1x does not load it", p)
	}
	return nil
}
