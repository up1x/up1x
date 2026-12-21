package daemon

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/storeloc"
)

// Relink makes the store of the id id the store of the workspace whose
// root is dir, as after git clean removed its id, or to move a store to a
// copy of its workspace. The store records the new path, and the pointers
// of the workspace are written last. A store the workspace pointed at
// until then is no longer listed. It returns ErrRunning, having changed
// nothing, when a kernel holds either store.
func Relink(ctx context.Context, dir, id string) (_ *storeloc.Location, err error) {
	loc, err := storeloc.Locate(dir, id)
	if err != nil {
		return nil, err
	}
	lock, err := lockStore(loc.Dir)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, lock.Close()) }()
	// The store the workspace leaves, such as one a command made after git
	// clean, must not run a kernel for this workspace any more.
	prev, ok, err := storeloc.Current(dir)
	if err != nil {
		return nil, err
	}
	if ok && prev.ID != id {
		unlock, lerr := lockIfThere(prev.Dir)
		if lerr != nil {
			return nil, lerr
		}
		defer func() { err = errors.Join(err, unlock()) }()
	}
	s, err := store.Open(ctx, loc.Database(), store.Options{Workspace: loc.Workspace})
	if err != nil {
		return nil, err
	}
	err = s.SetWorkspace(ctx, loc.Workspace)
	if err = errors.Join(err, s.Close()); err != nil {
		return nil, err
	}
	// The summary names the new path at once, before a kernel runs here.
	if sum, ok, _ := storeloc.ReadSummary(loc.Dir); ok {
		sum.Workspace = loc.Workspace
		if err := storeloc.WriteSummary(loc.Dir, sum); err != nil {
			return nil, err
		}
	}
	if err := loc.Link(); err != nil {
		return nil, err
	}
	// Removed once the pointers are written, so a failed link leaves the
	// store the workspace still points at listed.
	if ok && prev.ID != id {
		if err := storeloc.RemoveSummary(prev.Dir); err != nil {
			return nil, err
		}
	}
	return loc, nil
}

// Fork gives the workspace whose root is dir a new id and a new, empty
// store, and returns the fencing scope of the store it had, as its
// summary says, or "" when that is not known. It returns ErrRunning when
// a kernel runs on that store for this workspace; a kernel that runs on
// it for the workspace this one was copied from does not stop a fork.
func Fork(dir string) (_ *storeloc.Location, scope string, err error) {
	prev, ok, err := storeloc.Current(dir)
	if err != nil {
		return nil, "", err
	}
	if ok {
		sum, found, _ := storeloc.ReadSummary(prev.Dir)
		if found {
			scope = sum.Scope
		}
		unlock, lerr := lockIfThere(prev.Dir)
		switch {
		case errors.Is(lerr, ErrRunning) && found && sum.Workspace != prev.Workspace:
			// The kernel of the original holds the store of a copy.
		case lerr != nil:
			return nil, "", lerr
		default:
			defer func() { err = errors.Join(err, unlock()) }()
		}
	}
	// The store to leave was chosen before the lock; a relink meanwhile
	// would make this fork leave another store, unchecked.
	var want *storeloc.Location
	if ok {
		want = prev
	}
	if err := checkLinked(dir, want); err != nil {
		return nil, "", err
	}
	loc, err := storeloc.Fork(dir)
	return loc, scope, err
}

// ErrStoreChanged reports that the workspace was linked to another store
// meanwhile, as by a relink or a fork at the same time.
var ErrStoreChanged = errors.New("the workspace was linked to another store meanwhile; try again")

// checkLinked fails with ErrStoreChanged unless the pointers of the
// workspace whose root is dir still name the store want, or name none
// when want is nil.
func checkLinked(dir string, want *storeloc.Location) error {
	cur, ok, err := storeloc.Current(dir)
	if err != nil {
		return err
	}
	if ok != (want != nil) || ok && (cur.ID != want.ID || cur.Dir != filepath.Clean(want.Dir)) {
		return fmt.Errorf("%w: %s", ErrStoreChanged, dir)
	}
	return nil
}

// lockIfThere takes the lock of the store folder dir as lockStore does,
// and does nothing when the folder is missing. It returns the release.
func lockIfThere(dir string) (func() error, error) {
	if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		return func() error { return nil }, nil
	}
	lock, err := lockStore(dir)
	if err != nil {
		return nil, err
	}
	return lock.Close, nil
}
