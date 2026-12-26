// Package storeloc finds the store of a workspace.
//
// A workspace keeps only pointers to its store, in the folder .up1x at its
// root: workspace-id, the id of the workspace, and store-path, the absolute
// path of the store folder. Beside them is at most a cache, the schema that
// editors read. The store folder itself lives under the state
// folder of the user, $XDG_STATE_HOME/up1x/stores/<id>, so cleaning or
// syncing the workspace never touches it. store-path is written when the
// store is created and always read first, so a command run from cron, an
// IDE or a non-login shell, whose environment differs, finds the same store.
package storeloc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/up1x/up1x/kernel/ids"
	"github.com/up1x/up1x/kernel/internal/atomicfile"
	"github.com/up1x/up1x/kernel/internal/fileowner"
	"github.com/up1x/up1x/kernel/internal/rootfile"
	"github.com/up1x/up1x/kernel/store"
)

// Names in the workspace and in the store folder.
const (
	// MetaFolder is the folder of up1x at the root of a workspace.
	MetaFolder = ".up1x"
	// IDFile holds the id of the workspace.
	IDFile = "workspace-id"
	// StorePathFile holds the absolute path of the store folder.
	StorePathFile = "store-path"
	// SchemaFile is the JSON Schema of the files of the workspace, a cache
	// for editors.
	SchemaFile = "schema.json"
	// DatabaseFile is the SQLite database in the store folder.
	DatabaseFile = "store.db"
)

// ignoreAll is the .gitignore that keeps the meta folder out of git.
const ignoreAll = "*\n"

// StateDir returns the state folder of up1x: up1x under XDG_STATE_HOME, or
// ~/.local/state/up1x when XDG_STATE_HOME is not set or is not an absolute
// path, which the XDG Base Directory Specification says to ignore. macOS
// uses the same folder.
func StateDir() (string, error) {
	if x := os.Getenv("XDG_STATE_HOME"); filepath.IsAbs(x) {
		return filepath.Join(x, "up1x"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("find the state folder: %w", err)
	}
	if !filepath.IsAbs(home) {
		return "", fmt.Errorf("find the state folder: home folder %q is not an absolute path", home)
	}
	return filepath.Join(home, ".local", "state", "up1x"), nil
}

// Location is where the store of a workspace is.
type Location struct {
	// Workspace is the real path of the workspace root.
	Workspace string
	// ID is the id of the workspace.
	ID string
	// Dir is the absolute path of the store folder.
	Dir string
}

// Database returns the path of the SQLite database of the store.
func (l *Location) Database() string {
	return filepath.Join(l.Dir, DatabaseFile)
}

// WriteSchema writes data as the schema file in the meta folder of the
// workspace, and returns its path.
func (l *Location) WriteSchema(data []byte) (string, error) {
	meta, err := openMeta(l.Workspace)
	if err != nil {
		return "", err
	}
	defer func() { _ = meta.Close() }()
	p := metaPath(l.Workspace, SchemaFile)
	if err := atomicfile.Write(meta, SchemaFile, data, 0o600); err != nil {
		return "", fmt.Errorf("write %s: %w", p, err)
	}
	return p, nil
}

// Find returns the location of the store of the workspace whose root is
// dir. A workspace without an id, such as a fresh clone, gets a new id and a
// new, empty store folder. The meta folder and the store folder must belong
// to the user who runs up1x and be closed to other users.
func Find(dir string) (*Location, error) {
	ws, err := realPath(dir)
	if err != nil {
		return nil, err
	}
	meta, err := openMeta(ws)
	if err != nil {
		return nil, err
	}
	defer func() { _ = meta.Close() }()
	id, ok, err := readLine(meta, IDFile)
	if err != nil {
		return nil, err
	}
	if !ok {
		return createFirst(meta, ws)
	}
	l, written, err := pointed(meta, ws, id)
	if err != nil {
		return nil, err
	}
	if !written {
		if err := atomicfile.Write(meta, StorePathFile, []byte(l.Dir+"\n"), 0o600); err != nil {
			return nil, fmt.Errorf("write %s: %w", metaPath(ws, StorePathFile), err)
		}
	}
	if err := checkPrivate(l.Dir, "store folder"); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("the store folder %s of this workspace is missing; put it back, restore a backup with "+
				"up1x store restore <file>, or remove %s to start a new, empty store", l.Dir, metaPath(ws, IDFile))
		}
		return nil, err
	}
	return l, nil
}

// pointed returns the location that the pointers in meta name for the workspace
// at ws, whose id is id, and whether store-path is written: without it the store
// is where the environment of this command says.
func pointed(meta *os.Root, ws, id string) (*Location, bool, error) {
	if !ids.Valid(id) {
		return nil, false, fmt.Errorf("%s: %q is not a version 7 UUID", metaPath(ws, IDFile), id)
	}
	storeDir, written, err := readLine(meta, StorePathFile)
	if err == nil && !written {
		storeDir, err = defaultDir(id)
	}
	if err != nil {
		return nil, false, err
	}
	if err := checkStorePath(storeDir, id); err != nil {
		return nil, false, fmt.Errorf("%s: %w", metaPath(ws, StorePathFile), err)
	}
	return &Location{Workspace: ws, ID: id, Dir: storeDir}, written, nil
}

// Missing returns the location of the store of the workspace whose root is dir
// when its store folder is missing, though the workspace has an id, and false
// otherwise. It writes nothing.
func Missing(dir string) (*Location, bool, error) {
	ws, err := realPath(dir)
	if err != nil {
		return nil, false, err
	}
	meta, err := os.OpenRoot(filepath.Join(ws, MetaFolder))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = meta.Close() }()
	if err := checkPrivate(filepath.Join(ws, MetaFolder), "folder"); err != nil {
		return nil, false, err
	}
	id, ok, err := readLine(meta, IDFile)
	if err != nil || !ok {
		return nil, false, err
	}
	l, _, err := pointed(meta, ws, id)
	if err != nil {
		return nil, false, err
	}
	_, err = os.Lstat(l.Dir)
	if errors.Is(err, fs.ErrNotExist) {
		return l, true, nil
	}
	return nil, false, err
}

// createFirst is create for a workspace without an id. Another command that finds none
// at the same time waits for it, and then takes the store that it made.
func createFirst(meta *os.Root, ws string) (*Location, error) {
	dir, err := meta.Open(".")
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", meta.Name(), err)
	}
	defer func() { _ = dir.Close() }()
	if err := unix.Flock(int(dir.Fd()), unix.LOCK_EX); err != nil {
		return nil, fmt.Errorf("lock %s: %w", meta.Name(), err)
	}
	if id, ok, err := readLine(meta, IDFile); err != nil {
		return nil, err
	} else if ok {
		l, _, err := pointed(meta, ws, id)
		return l, err
	}
	return create(meta, ws)
}

// create gives the workspace at ws a new id and a new store folder.
func create(meta *os.Root, ws string) (*Location, error) {
	id := ids.New()
	storeDir, err := defaultDir(id)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(storeDir), 0o700); err != nil {
		return nil, fmt.Errorf("create the store folder: %w", err)
	}
	if err := os.Mkdir(storeDir, 0o700); err != nil {
		return nil, fmt.Errorf("create the store folder: %w", err)
	}
	l := &Location{Workspace: ws, ID: id, Dir: storeDir}
	if err := writePointers(meta, l); err != nil {
		return nil, err
	}
	return l, nil
}

// checkStorePath returns an error unless p is the absolute path of a store
// folder for the id id: <state folder>/stores/<id>, where the state folder
// is named up1x. The state folder may be another than the environment gives
// now, but store-path can never point at a folder that is not a store
// folder, or at the store of another workspace.
func checkStorePath(p, id string) error {
	if !filepath.IsAbs(p) {
		return fmt.Errorf("%q is not an absolute path", p)
	}
	p = filepath.Clean(p)
	stores := filepath.Dir(p)
	if filepath.Base(p) != id || filepath.Base(stores) != "stores" || filepath.Base(filepath.Dir(stores)) != "up1x" {
		return fmt.Errorf("%q is not a store folder of this workspace, which ends in up1x/stores/%s", p, id)
	}
	return nil
}

func defaultDir(id string) (string, error) {
	state, err := StateDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(state, "stores", id), nil
}

// openMeta opens the meta folder of the workspace at ws, creating it when it
// does not exist, with a .gitignore that keeps it out of git.
func openMeta(ws string) (*os.Root, error) {
	p := filepath.Join(ws, MetaFolder)
	if err := os.Mkdir(p, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, fmt.Errorf("create %s: %w", p, err)
	}
	if err := checkPrivate(p, "folder"); err != nil {
		return nil, err
	}
	meta, err := os.OpenRoot(p)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", p, err)
	}
	// The file is written when the folder is created, and again whenever it
	// is missing, so the pointers never reach git.
	if _, err := meta.Lstat(".gitignore"); errors.Is(err, fs.ErrNotExist) {
		if err := atomicfile.Write(meta, ".gitignore", []byte(ignoreAll), 0o600); err != nil {
			_ = meta.Close()
			return nil, fmt.Errorf("write %s: %w", filepath.Join(p, ".gitignore"), err)
		}
	}
	return meta, nil
}

// checkPrivate returns an error unless p is a folder, not a symbolic link,
// that belongs to the user who runs up1x and is closed to other users.
func checkPrivate(p, what string) error {
	info, err := os.Lstat(p)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s %s is not a folder", what, p)
	}
	if err := fileowner.Check(p, info); err != nil {
		return err
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return fmt.Errorf("%s %s is open to other users (mode %04o); run chmod 700 %s", what, p, perm, p)
	}
	return nil
}

// readLine returns the one line in the file name of the meta folder, and
// whether the file exists.
func readLine(meta *os.Root, name string) (string, bool, error) {
	data, err := rootfile.Read(meta, name)
	if errors.Is(err, fs.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read %s: %w", filepath.Join(meta.Name(), name), err)
	}
	line, _, _ := bytes.Cut(data, []byte("\n"))
	return strings.TrimSpace(string(line)), true, nil
}

func metaPath(ws, name string) string {
	return filepath.Join(ws, MetaFolder, name)
}

// CopiedError is returned by Bind when the workspace was copied: its id is
// that of a workspace that still exists at the path the store records.
type CopiedError struct {
	// ID is the id the two workspaces share.
	ID string
	// Recorded is the path the store records.
	Recorded string
	// Workspace is the path of the copy.
	Workspace string
}

// Error implements the error interface.
func (e *CopiedError) Error() string {
	return fmt.Sprintf("workspace %s has the id of workspace %s, which still exists, so one is a copy of the other; "+
		"run up1x store relink %s if the store belongs here, or up1x store fork to give this workspace a new store",
		e.Workspace, e.Recorded, e.ID)
}

// Bind checks that s, the store at l, belongs to the workspace at l, and
// records the new path when the workspace has moved: when the path the store
// records leads to the same folder, or no longer holds a workspace with this
// id. When it still does, the
// workspace was copied and the error is a *CopiedError.
func (l *Location) Bind(ctx context.Context, s *store.Store) error {
	recorded := s.Workspace()
	if recorded == l.Workspace {
		return nil
	}
	// The same folder under another spelling, such as after a rename that
	// changes only case on a file system that ignores it, has moved.
	if recorded != "" && !sameFolder(recorded, l.Workspace) {
		still, err := holds(recorded, l.ID)
		if err != nil {
			return err
		}
		if still {
			return &CopiedError{ID: l.ID, Recorded: recorded, Workspace: l.Workspace}
		}
	}
	return s.SetWorkspace(ctx, l.Workspace)
}

// sameFolder reports whether the paths a and b lead to the same folder.
func sameFolder(a, b string) bool {
	ia, err := os.Stat(a)
	if err != nil {
		return false
	}
	ib, err := os.Stat(b)
	return err == nil && os.SameFile(ia, ib)
}

// holds reports whether the folder at dir is a workspace with the id id.
func holds(dir, id string) (bool, error) {
	meta, err := os.OpenRoot(filepath.Join(dir, MetaFolder))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check the workspace at %s: %w", dir, err)
	}
	defer func() { _ = meta.Close() }()
	other, ok, err := readLine(meta, IDFile)
	if err != nil {
		return false, fmt.Errorf("check the workspace at %s: %w", dir, err)
	}
	return ok && other == id, nil
}
