package storeloc

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/up1x/up1x/kernel/ids"
	"github.com/up1x/up1x/kernel/internal/atomicfile"
)

// ErrNoStore is returned by Locate when the state folder holds no store
// with the id asked for.
var ErrNoStore = errors.New("no store has that id")

// Locate returns the location the workspace whose root is dir would have
// with the store of the id id in the state folder, without writing
// anything. The store must exist.
func Locate(dir, id string) (*Location, error) {
	ws, err := realPath(dir)
	if err != nil {
		return nil, err
	}
	if !ids.Valid(id) {
		return nil, fmt.Errorf("%q is not a version 7 UUID", id)
	}
	storeDir, err := defaultDir(id)
	if err != nil {
		return nil, err
	}
	if err := checkPrivate(storeDir, "store folder"); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%w: %s is not there", ErrNoStore, storeDir)
		}
		return nil, err
	}
	l := &Location{Workspace: ws, ID: id, Dir: storeDir}
	if _, err := os.Lstat(l.Database()); errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w: %s holds no database", ErrNoStore, storeDir)
	} else if err != nil {
		return nil, err
	}
	return l, nil
}

// Link writes the pointers of the workspace at l to its store, replacing
// those it had, unless they name it already.
func (l *Location) Link() error {
	if cur, ok, err := Current(l.Workspace); err == nil && ok && cur.ID == l.ID && cur.Dir == filepath.Clean(l.Dir) {
		return nil
	}
	meta, err := openMeta(l.Workspace)
	if err != nil {
		return err
	}
	defer func() { _ = meta.Close() }()
	return writePointers(meta, l)
}

// Current returns the store the pointers of the workspace whose root is
// dir name, without creating anything, and reports whether there are
// pointers that name a store folder for its id. The folder may be missing.
func Current(dir string) (*Location, bool, error) {
	ws, err := realPath(dir)
	if err != nil {
		return nil, false, err
	}
	meta, err := os.OpenRoot(filepath.Join(ws, MetaFolder))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("open %s: %w", filepath.Join(ws, MetaFolder), err)
	}
	defer func() { _ = meta.Close() }()
	id, ok, err := readLine(meta, IDFile)
	if err != nil || !ok || !ids.Valid(id) {
		return nil, false, err
	}
	storeDir, ok, err := readLine(meta, StorePathFile)
	if err != nil || !ok || checkStorePath(storeDir, id) != nil {
		return nil, false, err
	}
	return &Location{Workspace: ws, ID: id, Dir: filepath.Clean(storeDir)}, true, nil
}

// Fork gives the workspace whose root is dir a new id and a new, empty
// store folder, leaving the store it had where it is.
func Fork(dir string) (*Location, error) {
	ws, err := realPath(dir)
	if err != nil {
		return nil, err
	}
	meta, err := openMeta(ws)
	if err != nil {
		return nil, err
	}
	defer func() { _ = meta.Close() }()
	return create(meta, ws)
}

func realPath(dir string) (string, error) {
	ws, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", fmt.Errorf("find the store: %w", err)
	}
	ws, err = filepath.Abs(ws)
	if err != nil {
		return "", fmt.Errorf("find the store: %w", err)
	}
	return ws, nil
}

// writePointers writes store-path, then workspace-id: an id without a path
// would be completed from the environment of the next command.
func writePointers(meta *os.Root, l *Location) error {
	if err := atomicfile.Write(meta, StorePathFile, []byte(l.Dir+"\n"), 0o600); err != nil {
		return fmt.Errorf("write %s: %w", metaPath(l.Workspace, StorePathFile), err)
	}
	if err := atomicfile.Write(meta, IDFile, []byte(l.ID+"\n"), 0o600); err != nil {
		return fmt.Errorf("write %s: %w", metaPath(l.Workspace, IDFile), err)
	}
	return nil
}
