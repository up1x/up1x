package storeloc

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/up1x/up1x/kernel/internal/rootfile"
)

// Stored returns the stores that up1x workspace remove takes away for the folder dir, which
// need not exist: the one that the pointers of the workspace in it name, or without an id
// there those whose summary says that their workspace is, or was, dir. It writes nothing.
//
// Pointers that do not name a folder of the up1x folder are an error, as is a store folder
// that is a symbolic link. A store folder that is missing is not.
func Stored(dir string) ([]*Location, error) {
	l, err := named(dir)
	if err != nil {
		return nil, err
	}
	locs := []*Location{l}
	if l == nil {
		if locs, err = At(dir); err != nil {
			return nil, err
		}
	}
	for _, l := range locs {
		if err := l.checkOwn(); err != nil {
			return nil, err
		}
	}
	return locs, nil
}

// named returns the location that the pointers of the workspace in dir name, or nil when it
// has no id.
func named(dir string) (*Location, error) {
	ws, err := realPath(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	meta, err := openOwnMeta(ws)
	if err != nil || meta == nil {
		return nil, err
	}
	defer func() { _ = meta.Close() }()
	id, ok, err := readLine(meta, IDFile)
	if err != nil || !ok {
		return nil, err
	}
	l, _, err := pointed(meta, ws, id)
	return l, err
}

// openOwnMeta opens the meta folder of the workspace at ws, or returns nil when there is
// none. One that is a symbolic link is an error.
func openOwnMeta(ws string) (*os.Root, error) {
	p := filepath.Join(ws, MetaFolder)
	err := checkPrivate(p, "folder")
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return os.OpenRoot(p)
}

// checkOwn returns an error unless the store folder of l, if it is there, is a folder of its
// own in the up1x folder that the environment gives now, by whose path l has it then.
func (l *Location) checkOwn() error {
	dir, err := DefaultDir(l.ID)
	if err != nil {
		return err
	}
	if stores := filepath.Dir(dir); filepath.Clean(l.Dir) != dir && !sameFolder(filepath.Dir(l.Dir), stores) {
		return fmt.Errorf("the store folder %s of workspace %s is not in %s, so up1x does not remove it; "+
			"if it is in another up1x folder of yours, name that in UP1X_HOME", l.Dir, l.Workspace, stores)
	}
	l.Dir = dir
	if err := checkPrivate(dir, "store folder"); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// RemoveFiles removes the files that up1x wrote in the meta folder of the workspace at l,
// and that folder when nothing else is in it. The id goes last, as it finds the others when
// this is done again. It leaves the files of a workspace that has another id by now.
func (l *Location) RemoveFiles() error {
	meta, err := openOwnMeta(l.Workspace)
	if err != nil || meta == nil {
		return err
	}
	defer func() { _ = meta.Close() }()
	if id, ok, err := readLine(meta, IDFile); err != nil || ok && id != l.ID {
		return err
	}
	for _, name := range []string{StorePathFile, SchemaFile, PackageSchemaFile, ".gitignore", IDFile} {
		info, err := meta.Lstat(name)
		if errors.Is(err, fs.ErrNotExist) || err == nil && !info.Mode().IsRegular() {
			continue
		}
		if err == nil && name == ".gitignore" {
			var data []byte
			if data, err = rootfile.Read(meta, name); err == nil && string(data) != ignoreAll {
				continue // Somebody changed it.
			}
		}
		if err == nil {
			err = meta.Remove(name)
		}
		if err != nil {
			return fmt.Errorf("remove %s: %w", metaPath(l.Workspace, name), err)
		}
	}
	err = os.Remove(filepath.Join(l.Workspace, MetaFolder))
	if errors.Is(err, fs.ErrExist) || errors.Is(err, fs.ErrNotExist) {
		return nil // It holds something else.
	}
	return err
}

// ScopeElsewhere reports whether another store in the up1x folder has the fencing scope
// scope too, as one restored from a backup of the store at l may, or has no summary to tell.
func (l *Location) ScopeElsewhere(scope string) (bool, error) {
	stores := filepath.Dir(l.Dir)
	entries, err := os.ReadDir(stores)
	if err != nil {
		return false, fmt.Errorf("list the stores: %w", err)
	}
	for _, e := range entries {
		if e.Name() == l.ID || !e.IsDir() {
			continue
		}
		dir := filepath.Join(stores, e.Name())
		sum, ok, err := ReadSummary(dir)
		if err == nil && ok {
			if sum.Scope == scope {
				return true, nil
			}
			continue
		}
		if _, err := os.Lstat(filepath.Join(dir, DatabaseFile)); !errors.Is(err, fs.ErrNotExist) {
			return true, nil
		}
	}
	return false, nil
}
