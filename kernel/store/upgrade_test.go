package store_test

import (
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/up1x/up1x/kernel/store"
)

func TestAnOlderStoreIsCopiedBeforeItsSchemaIsUpgraded(t *testing.T) {
	t.Parallel()
	path := firstAlphaStore(t)
	first := schemaVersion(t, path)
	kept := filepath.Join(filepath.Dir(path), store.BeforeUpgrade)
	// An earlier upgrade left a copy, and one that was cut off left a part of one.
	for _, p := range []string{kept, kept + ".tmp"} {
		if err := os.WriteFile(p, []byte("of an earlier upgrade"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// What is only in the write-ahead log, as after a crash, is part of the store.
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.ExecContext(t.Context(), `INSERT INTO meta (key, value) VALUES ('marker', 'in the log')`); err != nil {
		t.Fatal(err)
	}

	s := open(t, path, store.Options{})
	if v := schemaVersion(t, kept); v != first {
		t.Errorf("the copy has schema version %d, want %d as before the upgrade", v, first)
	}
	if fi, err := os.Stat(kept); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("the copy: %v, %v; want mode 0600", fi, err)
	}
	if _, err := os.Lstat(kept + ".tmp"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the unfinished copy: %v, want it gone", err)
	}
	old, err := sql.Open("sqlite", kept)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = old.Close() }()
	var id, marker string
	if err := old.QueryRowContext(t.Context(), `SELECT (SELECT value FROM meta WHERE key = 'id'), (SELECT value FROM meta WHERE key = 'marker')`).Scan(&id, &marker); err != nil {
		t.Fatal(err)
	}
	if id != s.ID() || marker != "in the log" {
		t.Errorf("the copy has id %q and marker %q, want %q and all that was written", id, marker, s.ID())
	}
	const objects = `SELECT COUNT(*) FROM objects`
	var before, after int
	if err := errors.Join(old.QueryRowContext(t.Context(), objects).Scan(&before), db.QueryRowContext(t.Context(), objects).Scan(&after)); err != nil {
		t.Fatal(err)
	}
	if before == 0 || before != after {
		t.Errorf("the copy has %d objects, want the %d of the store", before, after)
	}
}

func TestAStoreThatNeedsNoUpgradeIsNotCopied(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "store.db")
	for _, when := range []string{"new", "of the same version"} {
		s, err := store.Open(t.Context(), path, store.Options{})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Lstat(filepath.Join(filepath.Dir(path), store.BeforeUpgrade)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the copy of a store that is %s: %v, want none", when, err)
		}
	}
}

func TestAStoreIsNotUpgradedWithoutItsCopy(t *testing.T) {
	t.Parallel()
	for name, block := range map[string]func(t *testing.T, dir string){
		"the folder is read-only": func(t *testing.T, dir string) {
			if os.Geteuid() == 0 {
				t.Skip("root writes to any folder")
			}
			if err := os.Chmod(dir, 0o500); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
		},
		"the copy cannot be written": func(t *testing.T, dir string) {
			if err := os.MkdirAll(filepath.Join(dir, store.BeforeUpgrade+".tmp", "x"), 0o700); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			path := firstAlphaStore(t)
			dir, first := filepath.Dir(path), schemaVersion(t, path)
			kept := filepath.Join(dir, store.BeforeUpgrade)
			if err := os.WriteFile(kept, []byte("of an earlier upgrade"), 0o600); err != nil {
				t.Fatal(err)
			}
			block(t, dir)
			s, err := store.Open(t.Context(), path, store.Options{})
			if err == nil {
				_ = s.Close()
				t.Error("Open upgraded the store without a copy")
			}
			_ = os.Chmod(dir, 0o700)
			if v := schemaVersion(t, path); v != first {
				t.Errorf("the schema version is %d, want still %d", v, first)
			}
			if data, err := os.ReadFile(kept); err != nil || string(data) != "of an earlier upgrade" {
				t.Errorf("the earlier copy = %q, %v; want it as it was", data, err)
			}
		})
	}
}

func TestTheCopyIsOfTheOlderStoreWhenSeveralOpenItAtOnce(t *testing.T) {
	t.Parallel()
	path := firstAlphaStore(t)
	first := schemaVersion(t, path)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			s, err := store.Open(t.Context(), path, store.Options{})
			if err != nil {
				t.Error(err)
				return
			}
			if err := s.Close(); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if v := schemaVersion(t, filepath.Join(filepath.Dir(path), store.BeforeUpgrade)); v != first {
		t.Errorf("the copy has schema version %d, want %d as before the upgrade", v, first)
	}
}
