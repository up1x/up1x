package daemon_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/storeloc"
)

func TestARestoreRefusesAStoreTheWorkspaceLeftMeanwhile(t *testing.T) {
	t.Setenv("UP1X_HOME", filepath.Join(t.TempDir(), "up1x"))
	backup := filepath.Join(t.TempDir(), "store.backup")
	s, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "store.db"), store.Options{Workspace: "/work/shop"})
	if err != nil {
		t.Fatal(err)
	}
	err = s.Backup(t.Context(), backup, "")
	if err = errors.Join(err, s.Close()); err != nil {
		t.Fatal(err)
	}
	ws := t.TempDir()
	loc, err := storeloc.Find(ws)
	if err != nil {
		t.Fatal(err)
	}
	// A fork at the same time links the workspace to another store.
	if _, err := storeloc.Fork(ws); err != nil {
		t.Fatal(err)
	}
	_, err = daemon.Restore(t.Context(), loc, backup, daemon.RestoreOptions{Fork: true})
	if !errors.Is(err, daemon.ErrStoreChanged) {
		t.Fatalf("Restore into the store left = %v, want ErrStoreChanged", err)
	}
	if _, err := os.Lstat(loc.Database()); err == nil {
		t.Error("the refused restore wrote the store the workspace left")
	}
}

func TestARelinkKeepsTheOlderStoreAndARestoreLeavesNoCopyOfItsBackup(t *testing.T) {
	t.Setenv("UP1X_HOME", filepath.Join(t.TempDir(), "up1x"))
	old, err := os.ReadFile(filepath.Join("..", "..", "cmd", "up1x", "testdata", "alpha1", "store", "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(t.TempDir(), "store.backup")
	if err := os.WriteFile(backup, old, 0o600); err != nil {
		t.Fatal(err)
	}
	find := func() (loc *storeloc.Location, kept string) {
		t.Helper()
		loc, err := storeloc.Find(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		return loc, filepath.Join(loc.Dir, store.BeforeUpgrade)
	}

	loc, kept := find()
	if err := os.WriteFile(loc.Database(), old, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := daemon.Relink(t.Context(), t.TempDir(), loc.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.CheckBackup(t.Context(), kept); err != nil {
		t.Errorf("the store before the relink upgraded it: %v", err)
	}

	loc, kept = find()
	if _, err := daemon.Restore(t.Context(), loc, backup, daemon.RestoreOptions{Principal: "user:siti", Surface: "cli", Keyring: secret.NoKeyring{}}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(kept); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the copy beside the store restored: %v, want none", err)
	}
}
