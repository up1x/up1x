package daemon_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/up1x/up1x/kernel/daemon"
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
