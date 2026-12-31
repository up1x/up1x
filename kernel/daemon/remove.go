package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/up1x/up1x/kernel/files"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/storeloc"
	"github.com/up1x/up1x/kernel/value"
)

// ToRemove returns the stores that up1x workspace remove takes away: that of the workspace
// that o chooses, or those of the workspaces that were in the folder of the command when it
// holds none any more. It makes none.
func (o *CommandOptions) ToRemove() ([]*storeloc.Location, error) {
	e, _, err := o.find()
	left, lerr := o.left(e, err)
	if lerr != nil {
		return nil, lerr
	}
	if len(left) > 0 {
		// Its own folder is meant, not a workspace further up.
		return storeloc.Stored(left[0].Workspace)
	}
	if err != nil {
		return nil, err
	}
	return storeloc.Stored(e.Dir)
}

// Removal is a workspace that is about to be forgotten. It holds the store, so that no
// kernel starts on it, until Close.
type Removal struct {
	Location *storeloc.Location
	// Project is the name of its Project, empty before the first apply.
	Project string
	// Runs and Secrets count what the store has of them, and Values reports that it has
	// values of Secrets.
	Runs, Secrets int
	Values        bool
	// Left are the objects whose delete runs an action, as <Kind>/<name>: what they made
	// stays, and up1x can no longer delete it.
	Left []string
	// Folders are the folders of objects that hold what steps keep, which goes with the store.
	Folders []store.ObjectFolder
	// Missing reports that the store folder is not there, so that nothing above is known.
	Missing bool
	// Unread is why the store cannot be opened or read, as when another up1x wrote it, so that
	// Runs, Secrets, Values and Left say nothing.
	Unread error
	// KeyMayStay reports an Unread store that does not tell where its key is, so that Remove
	// leaves the one that the keyring may have.
	KeyMayStay bool
	// Unnamed reports that no pointer in the folder of the workspace names the store, which
	// was found by the path that it was last used from.
	Unnamed bool

	// Scope is the fencing scope of the store, empty when that is not known.
	Scope string

	// inKeyring reports that its key is in the keyring.
	inKeyring bool
	lock      *os.File
}

// PrepareRemoval stops the kernel of the workspace at loc, which storeloc.Stored returned,
// takes hold of its store, and tells what is in it. It refuses a workspace with a kernel
// service, one whose server runs, and one that is a copy, whose store is that of the
// original. It removes nothing. One that cannot be read is no error: see Unread.
func PrepareRemoval(ctx context.Context, loc *storeloc.Location) (_ *Removal, err error) {
	if svc := NewService(loc.ID, ServiceOptions{}); svc.Installed() {
		return nil, fmt.Errorf("the kernel service %s of workspace %s is installed; remove it first with up1x kernel install-service --uninstall", svc.Name, loc.Workspace)
	}
	if _, _, err := Stop(ctx, loc); err != nil {
		return nil, err
	}
	r := &Removal{Location: loc}
	cur, ok, err := storeloc.Current(loc.Workspace)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	r.Unnamed = !ok || cur.ID != loc.ID
	if _, err := os.Lstat(loc.Dir); errors.Is(err, fs.ErrNotExist) {
		r.Missing = true
		return r, nil
	}
	if r.lock, err = lockStore(loc.Dir); err != nil {
		if !errors.Is(err, ErrRunning) {
			return nil, err
		}
		return nil, fmt.Errorf("%w of workspace %s, as another command started it meanwhile; try again", err, loc.Workspace)
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, r.Close())
		}
	}()
	if sum, ok, _ := storeloc.ReadSummary(loc.Dir); ok {
		r.Project = sum.Project
	}
	r.Folders = store.ObjectFolders(loc.Dir)
	// Opening it would make one.
	if _, err := os.Lstat(loc.Database()); errors.Is(err, fs.ErrNotExist) {
		return r, nil
	}
	s, err := store.Open(ctx, loc.Database(), store.Options{Workspace: loc.Workspace})
	if err == nil {
		if err := loc.CheckCopied(s.Workspace()); err != nil {
			return nil, errors.Join(err, s.Close())
		}
		err = errors.Join(r.read(ctx, s), s.Close())
	}
	if err == nil {
		return r, nil
	}
	if ctx.Err() != nil {
		return nil, err
	}
	return r, r.identify(ctx, err)
}

// identify fills in r for a store that cannot be read for cause, by what a store of any
// version tells or else by its summary. It refuses the store of the original of a copy.
func (r *Removal) identify(ctx context.Context, cause error) error {
	r.Unread, r.Runs, r.Secrets, r.Values, r.Left = cause, 0, 0, false, nil
	is, err := store.Identify(ctx, r.Location.Database())
	if err != nil {
		sum, _, _ := storeloc.ReadSummary(r.Location.Dir)
		is = store.Identity{ID: sum.Scope, Workspace: sum.Workspace}
		_, inFile, _ := secret.StatKeyFile(r.Location.Dir)
		r.KeyMayStay = !inFile
	}
	r.Scope, r.inKeyring = is.ID, is.KeyPlace == secret.PlaceKeyring
	return r.Location.CheckCopied(is.Workspace)
}

// Close lets go of the store.
func (r *Removal) Close() error {
	if r.lock == nil {
		return nil
	}
	err := r.lock.Close()
	r.lock = nil
	return err
}

// KeyItem returns the name of the item of the keyring that has the key of the store.
func (r *Removal) KeyItem() string { return secret.KeyringService(cmp.Or(r.Scope, "<id>")) }

// read counts what s has, and finds its key and the objects whose delete runs an action. The
// kinds are those that s has installed, as the files of the workspace may be gone.
func (r *Removal) read(ctx context.Context, s *store.Store) error {
	place, err := s.SecretKeyPlace(ctx)
	if err != nil {
		return err
	}
	r.Scope, r.inKeyring = s.ID(), place == secret.PlaceKeyring
	if r.Values, err = s.HasSecretValues(ctx); err != nil {
		return err
	}
	defs, err := s.List(ctx, store.ListOptions{APIVersion: kinds.APIVersion, Kind: kinds.Definition})
	if err != nil {
		return err
	}
	forgets := map[string]bool{}
	for _, rec := range defs.Items {
		var spec kinds.DefinitionSpec
		if err := value.UnmarshalValue(rec.Object.Spec, &spec); err != nil {
			return fmt.Errorf("read Definition %s: %w", rec.Object.Metadata.Name, err)
		}
		// What a Composition made is that of its children, which are objects too.
		forgets[spec.Group+"/"+spec.Names.Kind] = spec.Lifecycle.Delete == ""
	}
	opts := store.ListOptions{Limit: 500}
	for {
		page, err := s.List(ctx, opts)
		if err != nil {
			return err
		}
		for _, rec := range page.Items {
			r.count(rec, forgets)
		}
		if opts.Continue = page.Continue; opts.Continue == "" {
			return nil
		}
	}
}

func (r *Removal) count(rec store.Record, forgets map[string]bool) {
	o := rec.Object
	if o.APIVersion == kinds.APIVersion {
		switch o.Kind {
		case kinds.Project:
			r.Project = o.Metadata.Name
		case kinds.Run:
			r.Runs++
		case kinds.Secret:
			r.Secrets++
		}
		return
	}
	group, _, _ := strings.Cut(o.APIVersion, "/")
	if !forgets[group+"/"+o.Kind] {
		r.Left = append(r.Left, o.Kind+"/"+o.Metadata.Name)
	}
}

// Remove forgets the workspace: what trust.yaml has of it, the key of its store in kr, the
// files of up1x in its folder and, last, the store, so that one that was cut off is still
// listed, and can be done again. It reports whether the key stays, as another store may use
// it too. It removes nothing when the workspace was linked to another store meanwhile.
func (r *Removal) Remove(kr secret.Keyring) (keyStays bool, err error) {
	if err := r.check(); err != nil {
		return false, err
	}
	for _, step := range r.steps(kr, &keyStays) {
		if err := step(); err != nil {
			return keyStays, err
		}
	}
	return keyStays, nil
}

func (r *Removal) check() error {
	locs, err := storeloc.Stored(r.Location.Workspace)
	if err != nil {
		return err
	}
	for _, l := range locs {
		if l.ID == r.Location.ID {
			return nil
		}
	}
	return fmt.Errorf("%w: %s", ErrStoreChanged, r.Location.Workspace)
}

// steps are what Remove does, in this order. Each may be done again.
func (r *Removal) steps(kr secret.Keyring, keyStays *bool) []func() error {
	return []func() error{
		r.nameInSummary,
		func() error {
			folder, _, err := openConfig()
			if err != nil {
				return err
			}
			return folder.Forget(r.Location.Workspace)
		},
		func() (err error) {
			if !r.inKeyring {
				return nil
			}
			if *keyStays, err = r.Location.ScopeElsewhere(r.Scope); err != nil || *keyStays {
				return err
			}
			if err := secret.ForgetKey(kr, r.Scope); err != nil {
				return fmt.Errorf("remove the key of the store, the item %s, from the keyring: %w", r.KeyItem(), err)
			}
			return nil
		},
		r.Location.RemoveFiles,
		r.removeStore,
	}
}

// nameInSummary writes the path of the workspace into the summary of the store, by which it
// is found again without the files in the workspace. That of a workspace that was moved, or
// whose kernel never ran, does not have it.
func (r *Removal) nameInSummary() error {
	if r.Missing {
		return nil
	}
	sum, ok, _ := storeloc.ReadSummary(r.Location.Dir)
	if ok && sum.Workspace == r.Location.Workspace {
		return nil
	}
	sum.Workspace = r.Location.Workspace
	return storeloc.WriteSummary(r.Location.Dir, sum)
}

// removeStore removes the store folder, its summary last. A kernel that was killed may have
// left folders in it that are read-only.
func (r *Removal) removeStore() error {
	if r.Missing {
		return nil
	}
	dir := r.Location.Dir
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("remove the store: %w", err)
	}
	defer func() { _ = root.Close() }()
	// In the order of their names, so the database goes before its write-ahead log.
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return fmt.Errorf("remove the store: %w", err)
	}
	for _, e := range entries {
		switch {
		case e.Name() == LockFile || e.Name() == storeloc.SummaryFile:
			continue
		case e.IsDir():
			err = files.RemoveCopy(root, e.Name())
		default:
			err = root.Remove(e.Name())
		}
		if err != nil {
			return fmt.Errorf("remove the store: %w", err)
		}
	}
	for _, p := range []string{filepath.Join(dir, LockFile), filepath.Join(dir, storeloc.SummaryFile), dir} {
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove the store: %w", err)
		}
	}
	return nil
}
