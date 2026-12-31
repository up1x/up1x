package daemon_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/up1x/up1x/kernel/daemon"
	kernelfiles "github.com/up1x/up1x/kernel/files"
	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/storeloc"
	"github.com/up1x/up1x/kernel/userconfig"
	"github.com/up1x/up1x/kernel/workspace"
)

// keyring is a keyring in memory, by service.
type keyring map[string]string

func (k keyring) Get(service, _ string) (string, error) {
	if s, ok := k[service]; ok {
		return s, nil
	}
	return "", secret.ErrNotInKeyring
}
func (k keyring) Set(service, _, s string) error { k[service] = s; return nil }
func (k keyring) Delete(service, _ string) error { delete(k, service); return nil }

// used is a workspace whose store has all that up1x keeps, with no kernel.
type used struct {
	t   *testing.T
	loc *storeloc.Location
	// scope is the id of its store, and item that of its key in the keyring.
	scope, item string
}

// use makes the workspace dir one that was used: with a store whose key is in kr, a folder in
// it that a killed kernel left read-only, a schema for editors, and an entry in trust.yaml.
func use(t *testing.T, dir string, kr keyring) *used {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "up1x.yaml"), []byte("up1x: 1\nproject: { name: shop }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	loc, err := storeloc.Find(dir)
	if err != nil {
		t.Fatal(err)
	}
	u := &used{t: t, loc: loc}
	s, err := store.Open(t.Context(), loc.Database(), store.Options{Workspace: loc.Workspace})
	if err != nil {
		t.Fatal(err)
	}
	u.scope, u.item = s.ID(), secret.KeyringService(s.ID())
	kr[u.item] = "the key"
	if err := errors.Join(s.SetSecretKeyPlace(t.Context(), secret.PlaceKeyring), s.Close()); err != nil {
		t.Fatal(err)
	}
	u.summary(u.scope)
	for _, name := range []string{storeloc.SchemaFile, storeloc.PackageSchemaFile} {
		if _, err := loc.WriteSchema(name, []byte("{}")); err != nil {
			t.Fatal(err)
		}
	}
	copied := filepath.Join(loc.Dir, "plugins", "dev", "tmp", "up1x-dir-left")
	if err := os.MkdirAll(filepath.Join(copied, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(copied, "sub", "file"), nil, 0o400); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{filepath.Join(copied, "sub"), copied} {
		if err := os.Chmod(p, 0o500); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _ = os.Chmod(copied, 0o700); _ = os.Chmod(filepath.Join(copied, "sub"), 0o700) })
	if err := config(t).Record(userconfig.TrustRecord{Path: dir}, time.Now()); err != nil {
		t.Fatal(err)
	}
	return u
}

func config(t *testing.T) *userconfig.Folder {
	t.Helper()
	dir, err := userconfig.Dir()
	if err != nil {
		t.Fatal(err)
	}
	f, err := userconfig.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func (u *used) summary(scope string) {
	u.t.Helper()
	if err := storeloc.WriteSummary(u.loc.Dir, storeloc.Summary{Workspace: u.loc.Workspace, Project: "shop", Scope: scope}); err != nil {
		u.t.Fatal(err)
	}
}

// toRemove returns the one store that a removal with -C dir takes, prepared.
func toRemove(t *testing.T, dir string) *daemon.Removal {
	t.Helper()
	o := daemon.CommandOptions{Workspace: workspace.Query{Dir: dir}}
	locs, err := o.ToRemove()
	if err != nil || len(locs) != 1 {
		t.Fatalf("ToRemove(%s) = %v %v, want one store", dir, locs, err)
	}
	r, err := daemon.PrepareRemoval(t.Context(), locs[0])
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	return r
}

// gone checks that nothing of up1x is left of u, and that its own files are there.
func (u *used) gone(kr keyring) {
	u.t.Helper()
	for _, p := range []string{u.loc.Dir, filepath.Join(u.loc.Workspace, storeloc.MetaFolder)} {
		if _, err := os.Lstat(p); !errors.Is(err, fs.ErrNotExist) {
			u.t.Errorf("%s is left: %v", p, err)
		}
	}
	if _, ok := kr[u.item]; ok {
		u.t.Error("the key is left in the keyring")
	}
	data, err := os.ReadFile(filepath.Join(config(u.t).Path(), "trust.yaml"))
	if err != nil || strings.Contains(string(data), u.loc.Workspace+"\n") {
		u.t.Errorf("trust.yaml = %q %v, want no entry of %s", data, err, u.loc.Workspace)
	}
}

// tree returns every file and folder below the dirs, with its mode and what it holds.
func tree(t *testing.T, dirs ...string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, dir := range dirs {
		err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			var data []byte
			if info.Mode().IsRegular() {
				if data, err = os.ReadFile(p); err != nil {
					return err
				}
			}
			out[p] = fmt.Sprint(info.Mode(), string(data))
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func same(t *testing.T, what string, before, after map[string]string) {
	t.Helper()
	if maps.Equal(before, after) {
		return
	}
	for p := range before {
		if before[p] != after[p] {
			t.Errorf("%s: %s changed", what, p)
		}
	}
	for p := range after {
		if _, ok := before[p]; !ok {
			t.Errorf("%s: %s is new", what, p)
		}
	}
}

// home points the commands of the test at a home folder of its own, and returns it.
func home(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", dir)
	t.Setenv("UP1X_HOME", "")
	t.Setenv("UP1X_FILE", "")
	t.Setenv("XDG_RUNTIME_DIR", shortDir(t))
	return dir
}

func TestARemovalThatWasCutOffAtAnyStepIsDoneByTheNextOne(t *testing.T) {
	for _, folderGone := range []bool{false, true} {
		for n, all := 0, false; !all; n++ {
			t.Run(fmt.Sprintf("after %d steps, folder gone %v", n, folderGone), func(t *testing.T) {
				dir, kr := home(t), keyring{}
				other := use(t, filepath.Join(dir, "other"), kr)
				u := use(t, filepath.Join(dir, "shop"), kr)
				before := tree(t, other.loc.Dir, other.loc.Workspace)
				if folderGone {
					if err := os.RemoveAll(u.loc.Workspace); err != nil {
						t.Fatal(err)
					}
				}
				r := toRemove(t, u.loc.Workspace)
				var err error
				if all, err = r.CutOff(kr, n); err != nil {
					t.Fatal(err)
				}
				if err := r.Close(); err != nil {
					t.Fatal(err)
				}
				if !all {
					stores, err := storeloc.Stores()
					if err != nil || !slices.ContainsFunc(stores, func(s storeloc.Store) bool { return s.Workspace == u.loc.Workspace }) {
						t.Errorf("the workspace is no longer listed: %+v %v", stores, err)
					}
					if stays, err := toRemove(t, u.loc.Workspace).Remove(kr); err != nil || stays {
						t.Fatalf("Remove = %v %v", stays, err)
					}
				}
				u.gone(kr)
				same(t, "the other workspace", before, tree(t, other.loc.Dir, other.loc.Workspace))
				if _, ok := kr[other.item]; !ok {
					t.Error("the key of the other workspace is gone")
				}
				if _, ok, err := config(t).Lookup(other.loc.Workspace); err != nil || !ok {
					t.Errorf("the other workspace is no longer in trust.yaml: %v", err)
				}
			})
		}
	}
}

func TestARemovalThatWasCutOffWithinTheStoreIsDoneByTheNextOne(t *testing.T) {
	for name, left := range map[string][]string{
		"the log of the database": {storeloc.DatabaseFile + "-wal", daemon.LockFile, storeloc.SummaryFile},
		"the lock":                {daemon.LockFile, storeloc.SummaryFile},
		"the summary":             {storeloc.SummaryFile},
	} {
		t.Run(name, func(t *testing.T) {
			dir, kr := home(t), keyring{}
			u := use(t, filepath.Join(dir, "shop"), kr)
			r := toRemove(t, u.loc.Workspace)
			_, err := r.CutOff(kr, 4)
			if err := errors.Join(err, r.Close()); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(u.loc.Database()+"-wal", []byte("left"), 0o600); err != nil {
				t.Fatal(err)
			}
			root, err := os.OpenRoot(u.loc.Dir)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = root.Close() }()
			entries, err := os.ReadDir(u.loc.Dir)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range entries {
				if slices.Contains(left, e.Name()) {
					continue
				}
				if err := kernelfiles.RemoveCopy(root, e.Name()); err != nil && os.Remove(filepath.Join(u.loc.Dir, e.Name())) != nil {
					t.Fatal(err)
				}
			}
			if _, err := toRemove(t, u.loc.Workspace).Remove(kr); err != nil {
				t.Fatal(err)
			}
			u.gone(kr)
		})
	}
}

func TestARemovalOfAMovedWorkspaceThatWasCutOffIsDoneByTheNextOne(t *testing.T) {
	dir, kr := home(t), keyring{}
	u := use(t, filepath.Join(dir, "shop"), kr)
	moved := filepath.Join(dir, "moved")
	if err := os.Rename(u.loc.Workspace, moved); err != nil {
		t.Fatal(err)
	}
	u.loc.Workspace = moved
	r := toRemove(t, moved)
	_, err := r.CutOff(kr, 4)
	if err := errors.Join(err, r.Close()); err != nil {
		t.Fatal(err)
	}
	if _, err := toRemove(t, moved).Remove(kr); err != nil {
		t.Fatal(err)
	}
	u.gone(kr)
}

func TestARemovalLeavesWhatUp1xDidNotWrite(t *testing.T) {
	dir, kr := home(t), keyring{}
	u := use(t, filepath.Join(dir, "shop"), kr)
	meta := filepath.Join(u.loc.Workspace, storeloc.MetaFolder)
	for p, content := range map[string]string{filepath.Join(meta, "notes"): "mine", filepath.Join(meta, ".gitignore"): "*\n!notes\n"} {
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	outside := filepath.Join(dir, "outside")
	if err := os.WriteFile(outside, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.Remove(filepath.Join(meta, storeloc.SchemaFile)), os.Symlink(outside, filepath.Join(meta, storeloc.SchemaFile)),
		os.Symlink(dir, filepath.Join(u.loc.Dir, "link"))); err != nil {
		t.Fatal(err)
	}
	before := tree(t, u.loc.Workspace, outside)
	for _, name := range []string{storeloc.IDFile, storeloc.StorePathFile, storeloc.PackageSchemaFile} {
		delete(before, filepath.Join(meta, name))
	}
	if _, err := toRemove(t, u.loc.Workspace).Remove(kr); err != nil {
		t.Fatal(err)
	}
	same(t, "the files of the user", before, tree(t, u.loc.Workspace, outside))
	if _, err := os.Lstat(u.loc.Dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the store is left: %v", err)
	}
}

func TestTheKeyThatAnotherStoreMayUseTooStaysInTheKeyring(t *testing.T) {
	for name, change := range map[string]func(u, other *used) error{
		"a store restored with the same scope": func(u, other *used) error { other.summary(u.scope); return nil },
		"a store that does not tell its scope": func(_, other *used) error { return storeloc.RemoveSummary(other.loc.Dir) },
	} {
		t.Run(name, func(t *testing.T) {
			dir, kr := home(t), keyring{}
			other := use(t, filepath.Join(dir, "other"), kr)
			u := use(t, filepath.Join(dir, "shop"), kr)
			if err := change(u, other); err != nil {
				t.Fatal(err)
			}
			if stays, err := toRemove(t, u.loc.Workspace).Remove(kr); err != nil || !stays || kr[u.item] == "" {
				t.Errorf("Remove = %v %v with the keyring %v, want the key to stay", stays, err, kr)
			}
		})
	}
}

// failing is a keyring that is locked.
type failing struct{ keyring }

func (failing) Delete(string, string) error { return errors.New("the keyring is locked") }

func TestARemovalStopsWhereTheKeyringFailsAndCanBeDoneAgain(t *testing.T) {
	dir, kr := home(t), keyring{}
	u := use(t, filepath.Join(dir, "shop"), kr)
	r := toRemove(t, u.loc.Workspace)
	if _, err := r.Remove(failing{kr}); err == nil || !strings.Contains(err.Error(), u.item) {
		t.Errorf("Remove = %v, want the item that is left", err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(u.loc.Database()); err != nil {
		t.Errorf("the store went without its key: %v", err)
	}
	if _, err := toRemove(t, u.loc.Workspace).Remove(kr); err != nil {
		t.Fatal(err)
	}
	u.gone(kr)
}

func TestARemovalRemovesNothingOnceTheWorkspaceHasAnotherStore(t *testing.T) {
	dir, kr := home(t), keyring{}
	u := use(t, filepath.Join(dir, "shop"), kr)
	r := toRemove(t, u.loc.Workspace)
	// As when the folder .up1x goes while the question is open, and the next command makes it.
	if err := os.RemoveAll(filepath.Join(u.loc.Workspace, storeloc.MetaFolder)); err != nil {
		t.Fatal(err)
	}
	if _, err := storeloc.Find(u.loc.Workspace); err != nil {
		t.Fatal(err)
	}
	before := tree(t, dir)
	if _, err := r.Remove(kr); !errors.Is(err, daemon.ErrStoreChanged) {
		t.Errorf("Remove = %v, want ErrStoreChanged", err)
	}
	same(t, "the home folder", before, tree(t, dir))
}

func TestARemovalHoldsTheStoreUntilItIsClosed(t *testing.T) {
	w := newWS(t)
	// The kernel is in this process, and gone once it let go of the store.
	defer daemon.SetAlive(func(int) bool { held, err := daemon.Held(w.loc.Dir); return held || err != nil })()
	converges := w.apply()
	k := w.start(daemon.Options{Keyring: secret.NoKeyring{}})
	w.awaitSucceeded(converges...)
	r, err := daemon.PrepareRemoval(t.Context(), w.loc)
	if err != nil {
		t.Fatal(err)
	}
	if err := k.stopped(t); err != nil {
		t.Fatal(err)
	}
	if err := daemon.Run(context.WithoutCancel(t.Context()), daemon.Options{Dir: w.dir, Entry: "up1x.yaml", Version: "1.0.0", Keyring: secret.NoKeyring{}}); !errors.Is(err, daemon.ErrRunning) {
		t.Errorf("a kernel that starts meanwhile = %v, want ErrRunning", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := daemon.PrepareRemoval(ctx, w.loc); err == nil {
		t.Error("two removals hold the store")
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if held, err := daemon.Held(w.loc.Dir); err != nil || held {
		t.Errorf("the store is still held: %v %v", held, err)
	}
}

func TestARemovalRefusesTheStoreOfAServerThatRuns(t *testing.T) {
	w := newWS(t)
	w.serve()
	if _, err := daemon.PrepareRemoval(t.Context(), w.loc); err == nil || !strings.Contains(err.Error(), "up1x serve") {
		t.Errorf("PrepareRemoval = %v, want it refused", err)
	}
	if !daemon.Runs(t.Context(), w.loc.Dir) {
		t.Error("the server stopped")
	}
}

// ofVersion makes the store in the file path one of the schema version version.
func ofVersion(t *testing.T, path string, version int) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.ExecContext(t.Context(), `UPDATE meta SET value = ? WHERE key = 'schemaVersion'`, strconv.Itoa(version))
	if err := errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}
}

// withoutObjects drops the table of the objects in the store in the file path, which opens all
// the same.
func withoutObjects(t *testing.T, path string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.ExecContext(t.Context(), `DROP TABLE objects`)
	if err := errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}
}

func damage(t *testing.T, u *used) {
	t.Helper()
	if err := os.WriteFile(u.loc.Database(), []byte(strings.Repeat("no database", 1000)), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestAStoreThatCannotBeOpenedIsRemovedByWhatItStillTells(t *testing.T) {
	for name, tt := range map[string]struct {
		change func(t *testing.T, u *used)
		// unknown is a store whose scope nothing tells, and stays one whose key nobody looks for.
		unknown, stays, mayStay bool
	}{
		"an older one":                      {change: func(t *testing.T, u *used) { ofVersion(t, u.loc.Database(), 1) }},
		"a newer one":                       {change: func(t *testing.T, u *used) { ofVersion(t, u.loc.Database(), store.SchemaVersion+1) }},
		"one that opens and cannot be read": {change: func(t *testing.T, u *used) { withoutObjects(t, u.loc.Database()) }},
		"a damaged one":                     {change: damage, stays: true, mayStay: true},
		"a damaged one with a key file": {change: func(t *testing.T, u *used) {
			damage(t, u)
			if err := os.WriteFile(filepath.Join(u.loc.Dir, secret.KeyFile), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}, stays: true},
		"a damaged one without a summary": {change: func(t *testing.T, u *used) {
			damage(t, u)
			if err := storeloc.RemoveSummary(u.loc.Dir); err != nil {
				t.Fatal(err)
			}
		}, unknown: true, stays: true, mayStay: true},
	} {
		t.Run(name, func(t *testing.T) {
			dir, kr := home(t), keyring{}
			other, u := use(t, filepath.Join(dir, "other"), kr), use(t, filepath.Join(dir, "shop"), kr)
			others := tree(t, other.loc.Dir, other.loc.Workspace)
			tt.change(t, u)
			before := tree(t, dir)
			r := toRemove(t, u.loc.Workspace)
			scope := u.scope
			if tt.unknown {
				scope = ""
			}
			if r.Unread == nil || r.Scope != scope || r.KeyMayStay != tt.mayStay || r.Runs+r.Secrets+len(r.Left) > 0 || r.Values {
				t.Errorf("PrepareRemoval = %+v, want it unread with the scope %q", r, scope)
			}
			after := tree(t, dir)
			for _, name := range []string{daemon.LockFile, storeloc.DatabaseFile + "-wal", storeloc.DatabaseFile + "-shm"} {
				delete(after, filepath.Join(u.loc.Dir, name)) // Whoever looks makes them.
			}
			same(t, "before the removal", before, after)

			if _, err := r.Remove(kr); err != nil {
				t.Fatal(err)
			}
			if _, ok := kr[u.item]; ok != tt.stays {
				t.Errorf("the key is in the keyring: %t, want %t", ok, tt.stays)
			}
			delete(kr, u.item)
			u.gone(kr)
			same(t, "the other workspace", others, tree(t, other.loc.Dir, other.loc.Workspace))
			if _, ok := kr[other.item]; !ok {
				t.Error("the key of the other workspace is gone")
			}
		})
	}
}

func TestACopyDoesNotRemoveTheStoreOfTheOriginalThatCannotBeOpened(t *testing.T) {
	for name, change := range map[string]func(t *testing.T, u *used){
		"another version": func(t *testing.T, u *used) {
			ofVersion(t, u.loc.Database(), 1)
			if err := storeloc.RemoveSummary(u.loc.Dir); err != nil {
				t.Fatal(err)
			}
		},
		"one that opens and cannot be read": func(t *testing.T, u *used) { withoutObjects(t, u.loc.Database()) },
		"a damaged one":                     damage,
	} {
		t.Run(name, func(t *testing.T) {
			dir := home(t)
			u := use(t, filepath.Join(dir, "shop"), keyring{})
			change(t, u)
			copied := filepath.Join(dir, "copy")
			if err := os.CopyFS(copied, os.DirFS(u.loc.Workspace)); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(filepath.Join(copied, storeloc.MetaFolder), 0o700); err != nil {
				t.Fatal(err)
			}
			o := daemon.CommandOptions{Workspace: workspace.Query{Dir: copied}}
			locs, err := o.ToRemove()
			if err != nil || len(locs) != 1 || locs[0].Dir != u.loc.Dir {
				t.Fatalf("ToRemove = %v %v, want the store of the original", locs, err)
			}
			_, err = daemon.PrepareRemoval(t.Context(), locs[0])
			if _, ok := errors.AsType[*storeloc.CopiedError](err); !ok {
				t.Errorf("PrepareRemoval = %v, want a *CopiedError", err)
			}
			if held, err := daemon.Held(u.loc.Dir); err != nil || held {
				t.Errorf("the refused removal holds the store: %v %v", held, err)
			}
		})
	}
}

func TestARemovalOfAStoreThatCannotBeOpenedWaitsForTheKernelOnIt(t *testing.T) {
	w := newWS(t)
	defer daemon.SetAlive(func(int) bool { held, err := daemon.Held(w.loc.Dir); return held || err != nil })()
	converges := w.apply()
	k := w.start(daemon.Options{Keyring: secret.NoKeyring{}})
	w.awaitSucceeded(converges...)
	ofVersion(t, w.loc.Database(), 1)
	r, err := daemon.PrepareRemoval(t.Context(), w.loc)
	if err != nil {
		t.Fatal(err)
	}
	if err := k.stopped(t); err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil || r.Unread == nil {
		t.Errorf("PrepareRemoval = %+v, want the store unread (%v)", r, err)
	}

	// One that holds the store and does not answer keeps it.
	release, err := daemon.Lock(w.loc.Dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = release() }()
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := daemon.PrepareRemoval(ctx, w.loc); err == nil {
		t.Error("PrepareRemoval took a store that a kernel holds")
	}
}
