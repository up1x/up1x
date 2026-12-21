package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/storeloc"
)

// ErrHasStore refuses to restore a backup into a workspace that has a
// store already.
var ErrHasStore = errors.New("the workspace has a store already; restore a backup only into a workspace without one")

// RestoreOptions configure Restore.
type RestoreOptions struct {
	// Fork gives the restored store a new fencing scope. Otherwise it keeps
	// that of the store backed up, which must no longer be used.
	Fork bool
	// Passphrase returns the passphrase of the key in the backup. It is
	// called only for a backup made with the key.
	Passphrase func() ([]byte, error)
	// Keyring is where the restored key goes; nil means the keyring of
	// the system.
	Keyring secret.Keyring
	// Principal and Surface restore, for the audit log.
	Principal, Surface string
	// Now returns the current time. Nil means time.Now.
	Now func() time.Time
}

// Restored is what Restore did.
type Restored struct {
	// Scope is the fencing scope of the restored store, and From that of
	// the store backed up.
	Scope, From string
	// Secrets reports that the values of Secrets came with the backup.
	Secrets bool
	// Stale and Unknown count the Runs that became Stale and Unknown.
	Stale, Unknown int
}

// Restore makes the backup in file the store of the workspace at loc,
// which has none. No kernel may start on the store until it is done, and
// nothing is left in the store folder when it fails, as when the
// passphrase is wrong. The Runs are readied with run.Restore.
func Restore(ctx context.Context, loc *storeloc.Location, file string, opts RestoreOptions) (_ Restored, err error) {
	if err := store.CheckBackup(ctx, file); err != nil {
		return Restored{}, err
	}
	lock, err := lockStore(loc.Dir)
	if err != nil {
		return Restored{}, err
	}
	defer func() { err = errors.Join(err, lock.Close()) }()
	// loc was read before the lock; a relink or fork since may have left
	// this store, and a restore must not fill a store no workspace uses.
	if err := checkLinked(loc.Workspace, loc); err != nil {
		return Restored{}, err
	}
	// Checked under the lock, so no kernel makes a store meanwhile. What a
	// store left, such as its write-ahead log, would be read into the one
	// restored, so the folder must hold none of it.
	for _, name := range []string{storeloc.DatabaseFile, storeloc.DatabaseFile + "-wal", storeloc.DatabaseFile + "-shm", secret.KeyFile} {
		p := filepath.Join(loc.Dir, name)
		if _, err := os.Lstat(p); err == nil {
			return Restored{}, fmt.Errorf("%w: %s is there", ErrHasStore, p)
		} else if !errors.Is(err, fs.ErrNotExist) {
			return Restored{}, err
		}
	}
	tmp, err := copyToTemp(file, loc.Dir)
	if err != nil {
		return Restored{}, err
	}
	defer func() {
		if err != nil {
			removeDatabase(tmp)
		}
	}()
	out, key, err := restoreInto(ctx, loc, tmp, opts)
	defer clear(key)
	if err != nil {
		return Restored{}, err
	}
	if err := os.Rename(tmp, loc.Database()); err != nil {
		return Restored{}, fmt.Errorf("restore the store: %w", err)
	}
	if key != nil {
		if err := installKey(ctx, loc, key, opts.Keyring); err != nil {
			removeDatabase(loc.Database())
			_ = os.Remove(filepath.Join(loc.Dir, secret.KeyFile))
			return Restored{}, err
		}
	}
	return out, nil
}

// installKey puts key where the store at loc keeps its key, once the
// store is in place, so a restore that fails before leaves no key behind.
func installKey(ctx context.Context, loc *storeloc.Location, key []byte, kr secret.Keyring) (err error) {
	s, err := store.Open(ctx, loc.Database(), store.Options{Workspace: loc.Workspace})
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, s.Close()) }()
	return secret.InstallKey(ctx, secret.Options{Store: s, Dir: loc.Dir, Keyring: kr}, key)
}

// removeDatabase removes the SQLite database at p with the files SQLite
// keeps beside it.
func removeDatabase(p string) {
	for _, f := range []string{p, p + "-wal", p + "-shm"} {
		_ = os.Remove(f)
	}
}

// restoreInto readies the copy of the backup at tmp, and closes it. It
// returns the key of the store, when the backup holds it.
func restoreInto(ctx context.Context, loc *storeloc.Location, tmp string, opts RestoreOptions) (_ Restored, key []byte, err error) {
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	s, err := store.Open(ctx, tmp, store.Options{Workspace: loc.Workspace, Now: now})
	if err != nil {
		return Restored{}, nil, err
	}
	defer func() { err = errors.Join(err, s.Close()) }()
	out := Restored{From: s.ID()}
	sealed, err := s.BackupKey(ctx)
	if err != nil {
		return Restored{}, nil, err
	}
	if sealed != "" {
		pass, err := opts.Passphrase()
		if err != nil {
			return Restored{}, nil, err
		}
		key, err = secret.OpenKey(sealed, s.ID(), pass)
		clear(pass)
		if err != nil {
			return Restored{}, nil, err
		}
		defer func() {
			if err != nil {
				clear(key)
			}
		}()
		out.Secrets = true
	}
	if err := s.Restored(ctx, store.RestoreOptions{
		Fork: opts.Fork, KeepSecrets: out.Secrets,
		Audit: store.AuditEntry{Principal: opts.Principal, Surface: opts.Surface},
	}); err != nil {
		return Restored{}, nil, err
	}
	out.Scope = s.ID()
	if err := s.SetWorkspace(ctx, loc.Workspace); err != nil {
		return Restored{}, nil, err
	}
	err = s.Tx(ctx, func(tx *store.Tx) error {
		var err error
		out.Stale, out.Unknown, err = run.Restore(ctx, tx, now())
		return err
	})
	if err != nil {
		return Restored{}, nil, fmt.Errorf("restore the store: %w", err)
	}
	return out, key, nil
}

// copyToTemp copies the file src to a new file in dir that only the user
// can read and write, and returns its path.
func copyToTemp(src, dir string) (_ string, err error) {
	in, err := os.Open(src) //nolint:gosec // the owner names the backup
	if err != nil {
		return "", fmt.Errorf("read backup: %w", err)
	}
	defer func() { _ = in.Close() }()
	out, err := os.CreateTemp(dir, "restore-*.db")
	if err != nil {
		return "", fmt.Errorf("restore the store: %w", err)
	}
	defer func() {
		err = errors.Join(err, out.Close())
		if err != nil {
			_ = os.Remove(out.Name())
		}
	}()
	if _, err := io.Copy(out, in); err != nil {
		return "", fmt.Errorf("restore the store: %w", err)
	}
	return out.Name(), out.Sync()
}
