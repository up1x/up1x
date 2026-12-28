package storeloc

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/up1x/up1x/kernel/ids"
	"github.com/up1x/up1x/kernel/internal/atomicfile"
	"github.com/up1x/up1x/kernel/internal/rootfile"
)

// SummaryFile is the file in the store folder where the kernel keeps a
// summary of its workspace, so that the stores of the user can be listed
// without opening any of them.
const SummaryFile = "summary.json"

// Summary is what the kernel last wrote of its workspace.
type Summary struct {
	// Workspace is the real path of the workspace.
	Workspace string `json:"workspace"`
	// Project is the name of the Project, empty before the first apply.
	Project string `json:"project,omitempty"`
	// Entry is the name of the entry file that it was installed from.
	Entry string `json:"entry,omitempty"`
	// NotLoaded says why the kernel has nothing installed, when it has not: no Run
	// goes on then.
	NotLoaded string `json:"notLoaded,omitempty"`
	// Scope is the fencing scope of the store.
	Scope string `json:"scope"`
	// LastActive is when the store last changed, or the kernel started.
	LastActive time.Time `json:"lastActive"`
	// PendingInputs counts the Inputs that are Pending.
	PendingInputs int `json:"pendingInputs"`
	// ActiveRuns counts the Runs that have not ended.
	ActiveRuns int `json:"activeRuns"`
}

// RemoveSummary removes the summary in the store folder dir, so that the
// store is no longer listed, as when its workspace was linked to another.
func RemoveSummary(dir string) error {
	err := os.Remove(filepath.Join(dir, SummaryFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// WriteSummary writes sum into the store folder dir.
func WriteSummary(dir string, sum Summary) error {
	data, err := json.Marshal(sum)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("open the store folder: %w", err)
	}
	defer func() { _ = root.Close() }()
	if err := atomicfile.Write(root, SummaryFile, append(data, '\n'), 0o600); err != nil {
		return fmt.Errorf("write %s: %w", filepath.Join(dir, SummaryFile), err)
	}
	return nil
}

// ReadSummary reads the summary in the store folder dir, and reports
// whether there is one.
func ReadSummary(dir string) (Summary, bool, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return Summary{}, false, fmt.Errorf("open the store folder: %w", err)
	}
	defer func() { _ = root.Close() }()
	data, err := rootfile.Read(root, SummaryFile)
	if errors.Is(err, fs.ErrNotExist) {
		return Summary{}, false, nil
	}
	if err != nil {
		return Summary{}, false, fmt.Errorf("read %s: %w", filepath.Join(dir, SummaryFile), err)
	}
	var sum Summary
	if err := json.Unmarshal(data, &sum); err != nil {
		return Summary{}, false, fmt.Errorf("read %s: %w", filepath.Join(dir, SummaryFile), err)
	}
	// A relative path would be read from the working folder.
	if !filepath.IsAbs(sum.Workspace) {
		return Summary{}, false, fmt.Errorf("read %s: the workspace %q is not an absolute path", filepath.Join(dir, SummaryFile), sum.Workspace)
	}
	return sum, true, nil
}

// Store is a store folder in the up1x folder, with its summary.
type Store struct {
	// ID is the id of the workspace the store belongs to.
	ID string
	// Dir is the store folder.
	Dir string
	Summary
}

// Orphaned reports whether the workspace the summary names no longer
// exists or no longer has the id of the store, as after git clean.
func (st *Store) Orphaned() (bool, error) {
	still, err := holds(st.Workspace, st.ID)
	if err != nil {
		return false, err
	}
	return !still, nil
}

// Stores returns the store folders in the up1x folder that hold a
// summary, ordered by id. It reads only the summaries, never a database,
// and a folder whose summary cannot be read is left out.
func Stores() ([]Store, error) {
	dir, err := DefaultDir("")
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("list the stores: %w", err)
	}
	var out []Store
	for _, e := range entries {
		if !e.IsDir() || !ids.Valid(e.Name()) {
			continue
		}
		p := filepath.Join(dir, e.Name())
		sum, ok, err := ReadSummary(p)
		if err != nil || !ok {
			continue
		}
		out = append(out, Store{ID: e.Name(), Dir: p, Summary: sum})
	}
	return out, nil
}

// At returns the locations of the stores whose summary says that their workspace is, or
// was, the folder dir, which need not exist.
func At(dir string) ([]*Location, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	dir = RealPath(dir)
	stores, err := Stores()
	if err != nil {
		return nil, err
	}
	var out []*Location
	for _, st := range stores {
		if st.Workspace == dir {
			out = append(out, &Location{Workspace: st.Workspace, ID: st.ID, Dir: st.Dir})
		}
	}
	return out, nil
}

// RealPath returns the absolute path p without symbolic links in the part of it that
// exists, as a summary has the path of a workspace.
func RealPath(p string) string {
	for dir, rest := p, ""; ; {
		if resolved, err := filepath.EvalSymlinks(dir); err == nil {
			return filepath.Join(resolved, rest)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return p
		}
		dir, rest = parent, filepath.Join(filepath.Base(dir), rest)
	}
}
