package store

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	// The pure Go SQLite driver registers itself as "sqlite".
	_ "modernc.org/sqlite"

	"github.com/up1x/up1x/kernel/ids"
	"github.com/up1x/up1x/kernel/object"
)

// readers is the most read-only connections a store keeps open.
const readers = 4

// The counters of a store.
const (
	// counterResourceVersion is the latest resource version. Every write
	// of an object takes the next one, whatever its kind.
	counterResourceVersion = "resourceVersion"
	// counterCompacted is the latest resource version whose change is no
	// longer in the change log.
	counterCompacted = "compactedThrough"
	// counterAudit is the number of the latest audit entry.
	counterAudit = "auditSeq"
)

// The meta entries that a store of any schema version has. Identify reads them of one that
// this up1x does not open, so they keep their names and their meaning.
const (
	metaID            = "id"
	metaWorkspace     = "workspace"
	metaSchemaVersion = "schemaVersion"
	// metaSecretKey records where the key that seals the values of Secrets was put when
	// it was made.
	metaSecretKey = "secretKey"
)

// ErrInvalid is wrapped by the error for a request that the store cannot
// carry out as asked, such as an object without a name or an update without
// a resource version.
var ErrInvalid = errors.New("invalid store request")

// SchemaVersionError reports a store or a backup that another up1x wrote, whose schema
// version is not SchemaVersion.
type SchemaVersionError struct {
	// Version is the schema version that it has.
	Version int
}

// Error implements the error interface.
func (e *SchemaVersionError) Error() string {
	return fmt.Sprintf("its schema version is %d, and this up1x opens only version %d", e.Version, SchemaVersion)
}

// Options configure Open.
type Options struct {
	// Workspace is the real path of the workspace. It is recorded when the
	// store is created; opening an existing store keeps the recorded path.
	Workspace string

	// Now returns the current time. Nil means time.Now.
	Now func() time.Time

	// MaxEventBytes is how many bytes the events of the event log take at
	// most. Zero means MaxEventBytes.
	MaxEventBytes int64
}

// Store is an open store. It is safe for concurrent use.
type Store struct {
	path      string
	w         *sql.DB // the single writing connection
	r         *sql.DB // read-only connections
	id        string
	workspace atomic.Pointer[string]
	now       func() time.Time
	closed    atomic.Bool

	maxEventBytes int64

	mu      sync.Mutex
	changed chan struct{} // closed and replaced after each change
}

// Open opens the store in the SQLite file at path, creating it with a new
// store id when it does not exist. A store of another schema version than
// SchemaVersion is not opened, and stays as it is; the error is a
// *SchemaVersionError.
func Open(ctx context.Context, path string, opts Options) (_ *Store, err error) {
	s := &Store{path: path, now: opts.Now, changed: make(chan struct{}), maxEventBytes: cmp.Or(opts.MaxEventBytes, MaxEventBytes)}
	if s.now == nil {
		s.now = time.Now
	}
	// SQLite gives the files it adds next to the database, such as the
	// write-ahead log, the mode of the database file, so creating it first
	// keeps all of them private to the user.
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600) //nolint:gosec // the kernel chooses the store path
	if err != nil {
		return nil, fmt.Errorf("open store %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		return nil, fmt.Errorf("open store %s: %w", path, err)
	}
	s.w, err = sql.Open("sqlite", dsn(path, url.Values{
		// A write transaction takes the write lock when it begins, not at
		// its first write, so it cannot fail halfway for want of the lock.
		"_txlock": {"immediate"},
		"_pragma": {"journal_mode(WAL)", "synchronous(FULL)", "foreign_keys(1)", "busy_timeout(10000)"},
	}))
	if err != nil {
		return nil, fmt.Errorf("open store %s: %w", path, err)
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, s.Close())
		}
	}()
	s.w.SetMaxOpenConns(1)
	s.w.SetConnMaxLifetime(0)
	s.w.SetConnMaxIdleTime(0)
	if err := s.prepare(ctx, opts.Workspace); err != nil {
		return nil, fmt.Errorf("open store %s: %w", path, err)
	}
	s.r, err = sql.Open("sqlite", dsn(path, url.Values{
		"_pragma": {"query_only(1)", "busy_timeout(10000)"},
	}))
	if err != nil {
		return nil, fmt.Errorf("open store %s: %w", path, err)
	}
	s.r.SetMaxOpenConns(readers)
	return s, nil
}

// dsn returns the data source name that opens the file at path with the
// connection parameters q, such as pragmas.
func dsn(path string, q url.Values) string {
	return "file:" + (&url.URL{Path: path}).EscapedPath() + "?" + q.Encode()
}

// Close closes the store. Watchers that are waiting for changes stop with an
// error.
func (s *Store) Close() error {
	s.closed.Store(true)
	var errs []error
	if s.r != nil {
		errs = append(errs, s.r.Close())
	}
	if s.w != nil {
		errs = append(errs, s.w.Close())
	}
	s.notify()
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("close store %s: %w", s.path, err)
	}
	return nil
}

// Closed reports whether Close was called.
func (s *Store) Closed() bool { return s.closed.Load() }

// ID returns the id of the store, a version 7 UUID chosen when the store was
// created. It is also the fencing scope: resources that up1x marks as
// managed by this store carry it.
func (s *Store) ID() string { return s.id }

// Workspace returns the real path of the workspace recorded when the store
// was created, or by the latest SetWorkspace.
func (s *Store) Workspace() string {
	if p := s.workspace.Load(); p != nil {
		return *p
	}
	return ""
}

// Workspace returns the real path of the workspace as the store had it when
// the transaction began.
func (t *Tx) Workspace() string { return t.workspace }

// InstalledContent returns the digest of what the latest apply of the workspace
// installed, and whether an apply has been stored.
func (t *Tx) InstalledContent(ctx context.Context) (digest string, applied bool, err error) {
	return t.meta(ctx, "installedContent")
}

// SetInstalledContent records digest as the digest of what an apply of the
// workspace installed.
func (t *Tx) SetInstalledContent(ctx context.Context, digest string) error {
	return t.setMeta(ctx, "installedContent", digest)
}

// Up1x is the up1x that installed what a store has installed.
type Up1x struct {
	// Version is its version, that of the build.
	Version string `json:"version"`
	// Bundled is the digest of the Packages that are part of it.
	Bundled string `json:"bundled"`
}

// InstalledUp1x returns the up1x whose Packages the store has installed, zero when
// none is recorded.
func (t *Tx) InstalledUp1x(ctx context.Context) (u Up1x, err error) {
	v, ok, err := t.meta(ctx, "installedUp1x")
	if err != nil || !ok {
		return Up1x{}, err
	}
	if err := json.Unmarshal([]byte(v), &u); err != nil {
		return Up1x{}, fmt.Errorf("read which up1x installed the workspace: %w", err)
	}
	return u, nil
}

// SetInstalledUp1x records u as the up1x whose Packages the store has installed.
func (t *Tx) SetInstalledUp1x(ctx context.Context, u Up1x) error {
	v, err := json.Marshal(u)
	if err != nil {
		return err
	}
	return t.setMeta(ctx, "installedUp1x", string(v))
}

// InstalledEntry returns the entry file that the latest apply of the
// workspace read, relative to the workspace, or "" when none is recorded.
func (t *Tx) InstalledEntry(ctx context.Context) (string, error) {
	v, _, err := t.meta(ctx, "installedEntry")
	return v, err
}

// SetInstalledEntry records entry as the entry file that an apply of the
// workspace read.
func (t *Tx) SetInstalledEntry(ctx context.Context, entry string) error {
	return t.setMeta(ctx, "installedEntry", entry)
}

// SetWorkspace records path as the real path of the workspace, after the
// workspace has moved.
func (s *Store) SetWorkspace(ctx context.Context, path string) error {
	err := s.Tx(ctx, func(t *Tx) error { return t.setMeta(ctx, metaWorkspace, path) })
	if err != nil {
		return fmt.Errorf("record the workspace path: %w", err)
	}
	s.workspace.Store(&path)
	return nil
}

// notify wakes everyone waiting for a change.
func (s *Store) notify() {
	s.mu.Lock()
	defer s.mu.Unlock()
	close(s.changed)
	s.changed = make(chan struct{})
}

// changes returns a channel that is closed at the next change.
func (s *Store) changes() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.changed
}

// view runs fn in a read-only transaction, so everything fn reads is from
// one point in time.
func (s *Store) view(ctx context.Context, fn func(*sql.Tx) error) (err error) {
	tx, err := s.r.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin store read: %w", err)
	}
	defer func() {
		if rbErr := tx.Rollback(); rbErr != nil && !errors.Is(rbErr, sql.ErrTxDone) {
			err = errors.Join(err, fmt.Errorf("end store read: %w", rbErr))
		}
	}()
	return fn(tx)
}

// Tx is a write transaction. Its methods may only be called from within the
// function given to Store.Tx.
type Tx struct {
	tx    *sql.Tx
	dir   string // the folder of the store
	now   time.Time
	scope string // the id of the store
	// workspace is the real path of the workspace as the store has it
	// when the transaction begins.
	workspace string
	// maxEventBytes is Options.MaxEventBytes.
	maxEventBytes int64
	changed       bool
	run           string // the Run the writes are made for, if any
	firstRV       int64  // the resource version of the first change of t
	written       []object.Key
	wrote         map[object.Key]struct{} // the keys of written
	committed     []func()                // what OnCommit was given
}

// ObjectsDir returns the folder for the files that the steps of objects keep: each object
// has the folder <plural>.<group>/<name> in it.
func (t *Tx) ObjectsDir() string { return ObjectsDir(t.dir) }

// OnCommit calls fn once t has committed, before another write transaction begins, for
// what is kept in memory of the store to change with it. fn must not use the store.
func (t *Tx) OnCommit(fn func()) { t.committed = append(t.committed, fn) }

// MadeBy records that the writes of t, before and after the call, are made
// for the Run named run, so that their changes name it. The first Run named
// stays.
func (t *Tx) MadeBy(run string) {
	if t.run == "" {
		t.run = run
	}
}

// Tx runs fn in a write transaction. The transaction commits when fn returns
// nil and rolls back otherwise. Write transactions run one at a time, so fn
// must not start another one. Reads through the Store from within fn do not
// see the writes of fn; read through the Tx instead.
func (s *Store) Tx(ctx context.Context, fn func(*Tx) error) (err error) {
	// The only connection is kept until what t.committed holds has run.
	conn, err := s.w.Conn(ctx)
	if err != nil {
		return fmt.Errorf("begin store transaction: %w", err)
	}
	defer func() { _ = conn.Close() }()
	sqlTx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin store transaction: %w", err)
	}
	t := &Tx{tx: sqlTx, dir: filepath.Dir(s.path), now: s.now(), scope: s.id, workspace: s.Workspace(), maxEventBytes: s.maxEventBytes}
	committed := false
	defer func() {
		if !committed {
			if rbErr := sqlTx.Rollback(); rbErr != nil && !errors.Is(rbErr, sql.ErrTxDone) {
				err = errors.Join(err, fmt.Errorf("roll back store transaction: %w", rbErr))
			}
		}
	}()
	if err := fn(t); err != nil {
		return err
	}
	if t.run != "" && t.firstRV > 0 {
		if _, err := sqlTx.ExecContext(ctx, `UPDATE changes SET run = ? WHERE resource_version >= ?`, t.run, t.firstRV); err != nil {
			return fmt.Errorf("name the run of the changes: %w", err)
		}
	}
	if err := sqlTx.Commit(); err != nil {
		return fmt.Errorf("commit store transaction: %w", err)
	}
	committed = true
	for _, fn := range t.committed {
		fn()
	}
	if t.changed {
		s.notify()
	}
	return nil
}

// eachRow runs query in tx and calls scan for each row it returns.
func eachRow(ctx context.Context, tx *sql.Tx, query string, args []any, scan func(*sql.Rows) error) (err error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		if err := scan(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

// next increments the counter name and returns its new value.
func (t *Tx) next(ctx context.Context, name string) (int64, error) {
	var v int64
	err := t.tx.QueryRowContext(ctx,
		`UPDATE counters SET value = value + 1 WHERE name = ? RETURNING value`, name).Scan(&v)
	if err != nil {
		return 0, fmt.Errorf("next %s: %w", name, err)
	}
	return v, nil
}

// prepare makes the tables of a new store, which gets a new id and records workspace, and
// reads the id of the store.
func (s *Store) prepare(ctx context.Context, workspace string) error {
	return s.Tx(ctx, func(t *Tx) error {
		if _, err := t.tx.ExecContext(ctx,
			`CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL) STRICT`); err != nil {
			return fmt.Errorf("create meta table: %w", err)
		}
		version, err := t.schemaVersion(ctx)
		if err != nil {
			return err
		}
		switch version {
		case SchemaVersion:
		case 0:
			if _, err := t.tx.ExecContext(ctx, schema); err != nil {
				return fmt.Errorf("create the tables: %w", err)
			}
			if err := errors.Join(t.setMeta(ctx, metaID, ids.New()), t.setMeta(ctx, metaWorkspace, workspace),
				t.setMeta(ctx, metaSchemaVersion, strconv.Itoa(SchemaVersion))); err != nil {
				return err
			}
		default:
			return &SchemaVersionError{Version: version}
		}
		if s.id, _, err = t.meta(ctx, metaID); err != nil {
			return err
		}
		if !ids.Valid(s.id) {
			return fmt.Errorf("store id %q is not a version 7 UUID", s.id)
		}
		ws, _, err := t.meta(ctx, metaWorkspace)
		s.workspace.Store(&ws)
		return err
	})
}

// schemaVersion returns the version of the schema of the store, or 0 for a new one.
func (t *Tx) schemaVersion(ctx context.Context) (int, error) {
	v, ok, err := t.meta(ctx, metaSchemaVersion)
	if err != nil || !ok {
		return 0, err
	}
	version, err := strconv.Atoi(v)
	if err != nil || version < 1 {
		return 0, fmt.Errorf("schema version %q is not a positive number", v)
	}
	return version, nil
}

func (t *Tx) meta(ctx context.Context, key string) (string, bool, error) {
	var v string
	err := t.tx.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read %s from store: %w", key, err)
	}
	return v, true, nil
}

func (t *Tx) setMeta(ctx context.Context, key, value string) error {
	if _, err := t.tx.ExecContext(ctx,
		`INSERT INTO meta (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`,
		key, value); err != nil {
		return fmt.Errorf("write %s to store: %w", key, err)
	}
	return nil
}
