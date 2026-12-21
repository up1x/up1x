package store_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/store"
)

func TestABackupIsAPrivateCopyThatCarriesTheSealedKey(t *testing.T) {
	s := newStore(t, newClock())
	if err := s.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.PutBlob(t.Context(), strings.NewReader("marker-in-the-blob"))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "backup.db")
	if err := s.Backup(t.Context(), path, "sealed-key"); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("backup mode %04o, want 0600", fi.Mode().Perm())
	}
	if ok, err := s.KeyBackedUp(t.Context()); err != nil || !ok {
		t.Errorf("KeyBackedUp = %v, %v; want true", ok, err)
	}
	if err := store.CheckBackup(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	if err := s.Backup(t.Context(), path, ""); err == nil {
		t.Error("a backup over an existing file was written")
	}
	b := open(t, path, store.Options{})
	if b.ID() != s.ID() {
		t.Errorf("backup id %s, want %s", b.ID(), s.ID())
	}
	if k, err := b.BackupKey(t.Context()); err != nil || k != "sealed-key" {
		t.Errorf("BackupKey = %q, %v", k, err)
	}
	if err := b.Restored(t.Context(), store.RestoreOptions{Fork: true, Audit: store.AuditEntry{Principal: "user:me", Surface: "cli"}}); err != nil {
		t.Fatal(err)
	}
	if b.ID() == s.ID() {
		t.Error("a forked store kept the id of the store backed up")
	}
	if k, _ := b.BackupKey(t.Context()); k != "" {
		t.Errorf("a restored store kept the sealed key %q", k)
	}
	var buf strings.Builder
	if err := b.ExportAudit(t.Context(), &buf, store.AuditFilter{}); err != nil || !strings.Contains(buf.String(), `"restore"`) {
		t.Errorf("audit = %q, %v; want the restore", buf.String(), err)
	}
}

func TestAFileThatIsNoStoreIsNoBackup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x")
	if err := os.WriteFile(path, []byte("not sqlite"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.CheckBackup(t.Context(), path); !errors.Is(err, store.ErrNotABackup) {
		t.Errorf("CheckBackup = %v, want ErrNotABackup", err)
	}
}

func TestARestoreThatKeepsTheScopeNeverGrantsATokenTheOriginGave(t *testing.T) {
	s := newStore(t, newClock())
	acquire := func(st *store.Store, holder string) int64 {
		t.Helper()
		var token int64
		if err := st.Tx(t.Context(), func(tx *store.Tx) error {
			l, err := tx.Acquire(t.Context(), store.ObjectKey("u1"), holder, time.Minute)
			token = l.Token
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return token
	}
	path := filepath.Join(t.TempDir(), "backup.db")
	if err := s.Backup(t.Context(), path, ""); err != nil {
		t.Fatal(err)
	}
	// The origin goes on granting after the backup.
	var origin int64
	for range 3 {
		origin = acquire(s, "origin")
	}
	for _, fork := range []bool{false, true} {
		copyPath := filepath.Join(t.TempDir(), "restored.db")
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(copyPath, data, 0o600); err != nil {
			t.Fatal(err)
		}
		r := open(t, copyPath, store.Options{Now: newClock().Now})
		if err := r.Restored(t.Context(), store.RestoreOptions{Fork: fork, Audit: store.AuditEntry{Principal: "user:me", Surface: "cli"}}); err != nil {
			t.Fatal(err)
		}
		got := acquire(r, "restored")
		if !fork && got <= origin {
			t.Errorf("the restored store with the same scope granted token %d, not above %d of the origin", got, origin)
		}
		if fork && r.ID() == s.ID() {
			t.Error("a fork kept the scope")
		}
	}
}
