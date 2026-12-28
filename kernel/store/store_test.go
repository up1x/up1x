package store_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/up1x/up1x/kernel/ids"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/store"
)

// clock is a settable time source for a store.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func newClock() *clock {
	return &clock{now: time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)}
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// open opens the store at path and closes it when the test ends.
func open(t *testing.T, path string, opts store.Options) *store.Store {
	t.Helper()
	s, err := store.Open(t.Context(), path, opts)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return s
}

// newStore opens a new store in a temporary folder.
func newStore(t *testing.T, c *clock) *store.Store {
	t.Helper()
	opts := store.Options{Workspace: "/work/shop"}
	if c != nil {
		opts.Now = c.Now
	}
	return open(t, filepath.Join(t.TempDir(), "store.db"), opts)
}

func service(name string, spec map[string]any) store.Record {
	return store.Record{Object: object.Object{
		APIVersion: "runtime.up1x.dev/v1",
		Kind:       "Service",
		Metadata:   object.Meta{Name: name},
		Spec:       spec,
	}}
}

func key(name string) object.Key {
	return object.Key{APIVersion: "runtime.up1x.dev/v1", Kind: "Service", Namespace: "default", Name: name}
}

var alice = &store.Author{Principal: "user:alice", FieldManager: "up1x.yaml"}

// create stores rec in a transaction of its own.
func create(t *testing.T, s *store.Store, rec store.Record, by *store.Author) store.Record {
	t.Helper()
	var out store.Record
	err := s.Tx(t.Context(), func(tx *store.Tx) error {
		var err error
		out, err = tx.Create(t.Context(), rec, by)
		return err
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	return out
}

// update writes rec in a transaction of its own.
func update(ctx context.Context, s *store.Store, rec store.Record, by *store.Author) (store.Record, error) {
	var out store.Record
	err := s.Tx(ctx, func(tx *store.Tx) error {
		var err error
		out, err = tx.Update(ctx, rec, by)
		return err
	})
	return out, err
}

func TestOpenAssignsIDAndKeepsItAcrossReopen(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "store.db")
	s, err := store.Open(t.Context(), path, store.Options{Workspace: "/work/shop"})
	if err != nil {
		t.Fatal(err)
	}
	id := s.ID()
	if !ids.Valid(id) {
		t.Errorf("ID() = %q, want a version 7 UUID", id)
	}
	created := create(t, s, service("web", map[string]any{"image": "nginx"}), alice)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	// The recorded workspace stays even when the store is opened from
	// elsewhere.
	s = open(t, path, store.Options{Workspace: "/somewhere/else"})
	if s.ID() != id {
		t.Errorf("ID() after reopen = %q, want %q", s.ID(), id)
	}
	if s.Workspace() != "/work/shop" {
		t.Errorf("Workspace() = %q, want /work/shop", s.Workspace())
	}
	got, err := s.Get(t.Context(), key("web"))
	if err != nil {
		t.Fatal(err)
	}
	if got.Object.Metadata.UID != created.Object.Metadata.UID || got.Object.Spec["image"] != "nginx" {
		t.Errorf("Get after reopen = %+v, want %+v", got, created)
	}
	// The resource version counter goes on where it was.
	next := create(t, s, service("db", nil), alice)
	if next.Object.Metadata.ResourceVersion != "2" {
		t.Errorf("resource version after reopen = %s, want 2", next.Object.Metadata.ResourceVersion)
	}

	// A moved workspace is recorded for the next opens.
	if err := s.SetWorkspace(t.Context(), "/work/moved"); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = open(t, path, store.Options{Workspace: "/somewhere/else"})
	if s.Workspace() != "/work/moved" {
		t.Errorf("Workspace() after SetWorkspace = %q, want /work/moved", s.Workspace())
	}
}

func TestWhatFollowsACommitRunsBeforeTheNextWrite(t *testing.T) {
	t.Parallel()
	s := open(t, filepath.Join(t.TempDir(), "store.db"), store.Options{Workspace: "/work/shop"})
	refused := errors.New("refused")
	memory := 0
	if err := s.Tx(t.Context(), func(tx *store.Tx) error {
		tx.OnCommit(func() { memory = -1 })
		return refused
	}); !errors.Is(err, refused) || memory != 0 {
		t.Fatalf("Tx = %v, and OnCommit left %d; want it not called", err, memory)
	}

	var others sync.WaitGroup
	for range 20 {
		others.Go(func() {
			if err := s.Tx(t.Context(), func(tx *store.Tx) error {
				rec, err := tx.Get(t.Context(), key("web"))
				if errors.Is(err, store.ErrNotFound) {
					if memory != 0 {
						t.Errorf("memory = %d before the commit", memory)
					}
					return nil
				}
				if err == nil && memory != 1 {
					t.Errorf("memory = %d once %s is stored, want 1", memory, rec.Object.Metadata.Name)
				}
				return err
			}); err != nil {
				t.Error(err)
			}
		})
	}
	if err := s.Tx(t.Context(), func(tx *store.Tx) error {
		tx.OnCommit(func() {
			// Whoever waits to write gets the chance.
			time.Sleep(20 * time.Millisecond)
			memory = 1
		})
		_, err := tx.Create(t.Context(), service("web", nil), alice)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	others.Wait()
}

func TestOpenRefusesNewerSchemaVersion(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "store.db")
	s, err := store.Open(t.Context(), path, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), `UPDATE meta SET value = '999' WHERE key = 'schemaVersion'`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	_, err = store.Open(t.Context(), path, store.Options{})
	var sv *store.SchemaVersionError
	if !errors.As(err, &sv) {
		t.Fatalf("Open = %v, want a *SchemaVersionError", err)
	}
	if sv.Version != 999 {
		t.Errorf("Version = %d, want 999", sv.Version)
	}
	if !strings.Contains(err.Error(), "upgrade up1x") {
		t.Errorf("Open = %v, want what to do", err)
	}
}

// firstAlphaStore returns the path of a copy of the store that up1x 0.1.0-alpha.1 left,
// in a folder of its own.
func firstAlphaStore(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "cmd", "up1x", "testdata", "alpha1", "store", "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "store.db")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// schemaVersion returns the schema version of the store at path, which is what an up1x
// compares with the newest one that it knows.
func schemaVersion(t *testing.T, path string) (v int) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := db.QueryRowContext(t.Context(), `SELECT value FROM meta WHERE key = 'schemaVersion'`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestAStoreOfTheFirstAlphaIsNoLongerOneThatItOpens(t *testing.T) {
	t.Parallel()
	path := firstAlphaStore(t)
	first := schemaVersion(t, path)
	s := open(t, path, store.Options{})
	if now := schemaVersion(t, path); now <= first {
		t.Errorf("the schema version is %d, want one that the first alpha, which knows %d, refuses", now, first)
	}
	if s.Workspace() != "/home/dev/shop" {
		t.Errorf("Workspace() = %q", s.Workspace())
	}
}

func TestOpenKeepsFilesPrivate(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := open(t, filepath.Join(dir, "store.db"), store.Options{})
	create(t, s, service("web", nil), alice)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) == 0 {
		t.Fatal("no files in the store folder")
	}
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			t.Fatal(err)
		}
		if perm := info.Mode().Perm(); perm&0o077 != 0 {
			t.Errorf("%s has mode %v, want no access for others", e.Name(), perm)
		}
	}
}

func TestOpenHandlesPathsThatNeedEscaping(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "my work #1?%20")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "store.db")
	s := open(t, path, store.Options{})
	create(t, s, service("web", nil), alice)
	if _, err := os.Stat(path); err != nil {
		t.Errorf("store file not at %s: %v", path, err)
	}
}
