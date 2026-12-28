package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strconv"

	"github.com/up1x/up1x/kernel/ids"
)

// Meta entries about backups.
const (
	// metaBackupKey holds, in a backup only, the key of the store sealed
	// with a passphrase.
	metaBackupKey = "backupKey"
	// metaKeyBackedUp records that the key of the store was put in a
	// backup at least once.
	metaKeyBackedUp = "keyBackedUp"
)

// BeforeUpgrade is the file, in the folder of a store, that holds the store as it was
// before the latest upgrade of its schema.
const BeforeUpgrade = "before-upgrade.db"

// ErrNotABackup is wrapped by the error of a file that is not a backup of a
// store.
var ErrNotABackup = errors.New("not a backup of an up1x store")

// Backup writes a copy of the store, as it stands at one point in time, to
// a new file at path that only the user can read and write. Writes to the
// store go on while it copies. sealedKey, when not empty, is the key of
// the store sealed with a passphrase; it goes in the copy, and the store
// records that its key was backed up.
func (s *Store) Backup(ctx context.Context, path, sealedKey string) (err error) {
	// The empty file is made first, so the copy never has a wider mode;
	// SQLite copies into a file that exists only when it is empty.
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // the owner names the file
	if err != nil {
		return fmt.Errorf("back up the store: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("back up the store: %w", err)
	}
	defer func() {
		if err != nil {
			_ = os.Remove(path)
		}
	}()
	// The read connections refuse VACUUM INTO, which writes; a connection
	// of its own reads the store in WAL mode without holding up writers.
	db, err := sql.Open("sqlite", dsn(s.path, url.Values{"_pragma": {"busy_timeout(10000)"}}))
	if err != nil {
		return fmt.Errorf("back up the store: %w", err)
	}
	_, err = db.ExecContext(ctx, `VACUUM INTO ?`, path)
	if err = errors.Join(err, db.Close()); err != nil {
		return fmt.Errorf("back up the store to %s: %w", path, err)
	}
	if sealedKey == "" {
		return nil
	}
	if err := setFileMeta(ctx, path, sealedKey); err != nil {
		return fmt.Errorf("back up the store to %s: %w", path, err)
	}
	return s.Tx(ctx, func(t *Tx) error { return t.setMeta(ctx, metaKeyBackedUp, "true") })
}

// keepOld copies the store to BeforeUpgrade, in the place of the copy that an earlier
// upgrade left, which stays when this one fails. The caller holds the write lock of the
// store and has written nothing, so the copy is what it is about to upgrade.
func (s *Store) keepOld(ctx context.Context) (err error) {
	dir := filepath.Dir(s.path)
	path := filepath.Join(dir, BeforeUpgrade)
	tmp := path + ".tmp"
	// An upgrade that was cut off leaves one; the write lock says that nobody writes it.
	if err := os.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := s.Backup(ctx, tmp, ""); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = os.Remove(tmp)
		}
	}()
	// The copy is on disk before the upgrade is.
	if err := syncPath(tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	return syncPath(dir)
}

// syncPath writes what the system still holds of the file or folder at path to disk.
func syncPath(path string) error {
	f, err := os.Open(path) //nolint:gosec // in the folder of the store
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}

// setFileMeta records sealedKey, and that the key was backed up, in the
// backup at path, which no Store has open.
func setFileMeta(ctx context.Context, path, sealedKey string) (err error) {
	db, err := sql.Open("sqlite", dsn(path, nil))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	_, err = db.ExecContext(ctx,
		`INSERT INTO meta (key, value) VALUES (?, ?), (?, 'true') ON CONFLICT (key) DO UPDATE SET value = excluded.value`,
		metaBackupKey, sealedKey, metaKeyBackedUp)
	return err
}

// KeyBackedUp reports whether the key of the store was put in a backup.
func (s *Store) KeyBackedUp(ctx context.Context) (bool, error) {
	v, err := s.readMeta(ctx, metaKeyBackedUp)
	return v != "", err
}

// CheckBackup returns an error wrapping ErrNotABackup unless the SQLite
// file at path is a store that this up1x can open.
func CheckBackup(ctx context.Context, path string) (err error) {
	if _, err := os.Stat(path); err != nil {
		return fmt.Errorf("read backup: %w", err)
	}
	db, err := sql.Open("sqlite", dsn(path, url.Values{"mode": {"ro"}}))
	if err != nil {
		return fmt.Errorf("read backup %s: %w", path, err)
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	var id, version string
	err = db.QueryRowContext(ctx, `SELECT
		(SELECT value FROM meta WHERE key = 'id'), (SELECT value FROM meta WHERE key = 'schemaVersion')`).Scan(&id, &version)
	if err != nil || !ids.Valid(id) {
		return fmt.Errorf("%s: %w", path, ErrNotABackup)
	}
	if v, err := strconv.Atoi(version); err != nil || v < 1 {
		return fmt.Errorf("%s: %w", path, ErrNotABackup)
	} else if v > len(migrations) {
		return &SchemaVersionError{Path: path, Version: v, Supported: len(migrations)}
	}
	return nil
}

// RestoreOptions say how a store restored from a backup differs from the
// one backed up.
type RestoreOptions struct {
	// Fork gives the store a new id, and so a new fencing scope. Otherwise
	// it keeps the id of the store backed up.
	Fork bool
	// KeepSecrets keeps the sealed values of Secrets and the sensitive
	// blobs, for a key that comes with the backup. Otherwise they go: no
	// key can open them.
	KeepSecrets bool
	// Audit is recorded in the audit log, with its Restore filled in.
	Audit AuditEntry
}

// Restored makes s, just opened from a copy of a backup, a store of its
// own before anything else uses it. It forgets the plugin processes of the
// store backed up, which are not this store's to stop, the tokens of its server,
// one of which may have been revoked since, and the sealed key
// the backup holds; without KeepSecrets it drops what only the key of the
// store backed up can open, and where that key was.
//
// A store that keeps the fencing scope of the store backed up must never
// grant a token that one gave after the backup, so its next tokens start
// above the current time in Unix nanoseconds: no store grants a token per
// nanosecond, so the store backed up cannot have reached it.
func (s *Store) Restored(ctx context.Context, opts RestoreOptions) error {
	from := s.id
	id := s.id
	if opts.Fork {
		id = ids.New()
	}
	err := s.Tx(ctx, func(t *Tx) error {
		stmts := []string{`DELETE FROM processes`, `DELETE FROM tokens`, `DELETE FROM meta WHERE key = 'backupKey'`}
		if !opts.KeepSecrets {
			stmts = append(stmts, `DELETE FROM secret_values`, `DELETE FROM sensitive_blobs`,
				`DELETE FROM meta WHERE key IN ('secretKey', 'keyBackedUp')`)
		}
		for _, q := range stmts {
			if _, err := t.tx.ExecContext(ctx, q); err != nil {
				return err
			}
		}
		if !opts.Fork {
			if _, err := t.tx.ExecContext(ctx, `UPDATE counters SET value = max(value, ?) WHERE name = ?`,
				t.now.UnixNano(), counterFencingToken); err != nil {
				return err
			}
		}
		if err := t.setMeta(ctx, "id", id); err != nil {
			return err
		}
		e := opts.Audit
		e.Restore = &AuditRestore{From: from, Scope: id, Fork: opts.Fork}
		_, err := t.AppendAudit(ctx, e)
		return err
	})
	if err != nil {
		return fmt.Errorf("restore the store: %w", err)
	}
	s.id = id
	return nil
}

// BackupKey returns the sealed key that a store opened from a backup
// holds, or "" when the backup was made without the key.
func (s *Store) BackupKey(ctx context.Context) (string, error) {
	return s.readMeta(ctx, metaBackupKey)
}

// readMeta returns the meta entry key, or "" when there is none.
func (s *Store) readMeta(ctx context.Context, key string) (string, error) {
	var v string
	err := s.view(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, key).Scan(&v)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	})
	if err != nil {
		return "", fmt.Errorf("read %s from store: %w", key, err)
	}
	return v, nil
}
