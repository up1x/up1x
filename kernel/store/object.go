package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/up1x/up1x/kernel/ids"
	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/value"
)

// The errors of object operations. They are wrapped with the operation and
// the object it was about.
var (
	// ErrNotFound reports that what was asked for is not in the store: an
	// object, or a blob.
	ErrNotFound = errors.New("not found")
	// ErrExists reports a create of an object whose key is taken.
	ErrExists = errors.New("object already exists")
	// ErrConflict reports a write based on a resource version that is no
	// longer current: someone else wrote the object in between. Read the
	// object again and redo the change.
	ErrConflict = errors.New("object was changed by another write")
)

// Record is an object as the store keeps it: the object with its declared
// spec, and what the kernel records about it besides.
type Record struct {
	// Object is the object with the spec as it was declared.
	Object object.Object `json:"object"`

	// Effective is the effective spec: the declared spec after render. The
	// generation of the object counts the changes of its value. It is nil
	// until the object is rendered.
	Effective map[string]any `json:"effective,omitzero"`

	// Revision is the number of the latest revision of the declared spec,
	// or zero when no write with an author has set the spec.
	Revision int64 `json:"revision,omitzero"`

	// Rendered is what the kernel derives when it renders the object,
	// besides the effective spec, in the value model. The store keeps it as
	// it is given. It is nil until the object is rendered.
	Rendered map[string]any `json:"rendered,omitzero"`

	// DependsOn are the keys of the objects that the rendering of the object
	// depends on: those whose outputs its effective spec reads, and those it
	// refers to. Dependents finds the objects that depend on one.
	DependsOn []object.Key `json:"dependsOn,omitzero"`

	// Calls are the keys of the other objects that an orchestrator inside the
	// Composition, or a step of an action, may call: the object renders again after
	// them, but it waits only for those that the steps of its converge run on, and they
	// may refer to it.
	Calls []object.Key `json:"calls,omitzero"`

	// Composed holds, for an object whose kind is a Composition, the digest
	// of the effective spec of each object the Composition renders for it,
	// by the id of the child. Its effective spec includes those of its
	// children, so the generation counts changes of Composed as well.
	Composed map[string]string `json:"composed,omitzero"`

	// Owners are the field managers that own the parts of the declared
	// object. Writes through apply keep them.
	Owners Owners `json:"owners,omitzero"`

	// Writers holds, by field manager, who last changed what each one owns of the
	// declared spec. An apply sets it. It is nil for an object that no apply wrote.
	Writers map[string]Writer `json:"writers,omitzero"`

	// OverlayWriters holds, by the name of each Overlay that patched the object as its
	// effective spec was rendered, the Writers of that Overlay then. It is empty when none
	// did, and nil for an object that was not rendered.
	OverlayWriters map[string]map[string]Writer `json:"overlayWriters,omitzero"`

	// Files holds the files and folders of the workspace that the effective
	// spec holds, as render read them, by "<format>:<path>". Each value is
	// an object with the digest of the blob of its content, or null for one that
	// the spec names and that could not be read while it did not render. The object
	// refers to those blobs, and to no other blob of an earlier rendering,
	// so that its blobs are kept as long as it holds them.
	Files map[string]any `json:"files,omitzero"`

	// DeleteWith is the UID of the object whose deletion deletes this one
	// too, or empty. Delete removes such objects with the one they go with,
	// whatever deletes it.
	DeleteWith string `json:"deleteWith,omitzero"`

	// Granted holds, on a server, for each Secret that the object may use
	// whether someone who may use that Secret applied it so: true, or false for
	// one refused. The Secrets that the object and the children it renders refer
	// to are under "", and those that an object it refers to refers to are under
	// that object, as <apiVersion>/<Kind>/<name>. It is nil until an apply on a
	// server sent the object, and on a local kernel. Only SetGranted sets it.
	Granted map[string]map[string]bool `json:"granted,omitzero"`

	// HeldReady is the condition Ready that the plugin of the object wrote last,
	// while the kernel has its own in the status in its place.
	HeldReady map[string]any `json:"heldReady,omitzero"`

	// Invoked reports that a Run on the object that was deleted since, other
	// than a dry run, was invoked. Only MarkInvoked sets it.
	Invoked bool `json:"invoked,omitzero"`
}

// Owners says which field manager owns each part of a declared object:
// the object itself, each top-level field of its spec, and each key of its
// labels and annotations. A part without an owner counts as written through
// the API.
type Owners struct {
	// Object is the field manager that declared the object: the root files,
	// a Package for its built-in objects, or one that writes through the
	// API.
	Object      string            `json:"object,omitzero"`
	Spec        map[string]string `json:"spec,omitzero"`
	Labels      map[string]string `json:"labels,omitzero"`
	Annotations map[string]string `json:"annotations,omitzero"`
}

// Writer is the principal on whose behalf a part of a declared spec was written, and
// the surface that it was written through.
type Writer struct {
	Principal string `json:"principal"`
	Surface   string `json:"surface,omitzero"`
}

// Author is who sets the declared spec of an object in a write: the
// principal on whose behalf the write is made and the field manager that
// makes it. Each revision records its author.
type Author struct {
	Principal    string
	FieldManager string
}

// Revision is the declared spec of an object as one write set it.
type Revision struct {
	// Number counts the revisions of the object, from 1.
	Number int64
	Spec   map[string]any
	Author Author
	At     time.Time
}

// ListOptions select the objects that List returns.
type ListOptions struct {
	// APIVersion and Kind select the objects of one kind. Both empty select
	// every object.
	APIVersion, Kind string

	// Labels select the objects that have each of these labels with the
	// given value.
	Labels map[string]string

	// Without leaves out the objects that have one of these labels, whatever its value.
	Without []string

	// Reverse gives the objects in the reverse order of their keys, and Continue then goes
	// on before the last one of the previous page. The newest Run comes first, as the name
	// of a Run is an id that rises with the time.
	Reverse bool

	// Limit is the most objects to return. Zero means no limit.
	Limit int

	// Continue is the Continue token of the previous page. The list then
	// goes on after the last object of that page.
	Continue string
}

// Page is a list of objects in the order of their keys, or in the reverse of it.
type Page struct {
	Items []Record

	// ResourceVersion is the resource version of the store when the page
	// was read. Each page is read at its own point in time, so to follow
	// the changes after a list of several pages, watch from the resource
	// version of the first one.
	ResourceVersion string

	// Continue is the token for the next page, or empty when this page is
	// the last one.
	Continue string
}

// Get returns the object with key.
func (s *Store) Get(ctx context.Context, key object.Key) (rec Record, err error) {
	err = s.view(ctx, func(tx *sql.Tx) error {
		rec, err = get(ctx, tx, key)
		return err
	})
	return rec, err
}

// List returns the objects that opts select.
func (s *Store) List(ctx context.Context, opts ListOptions) (page Page, err error) {
	err = s.view(ctx, func(tx *sql.Tx) error {
		page, err = list(ctx, tx, opts)
		return err
	})
	return page, err
}

// ListEach returns a page of what each of opts selects, all as the store is at one
// moment.
func (s *Store) ListEach(ctx context.Context, opts ...ListOptions) (pages []Page, err error) {
	err = s.view(ctx, func(tx *sql.Tx) error {
		for _, o := range opts {
			page, err := list(ctx, tx, o)
			if err != nil {
				return err
			}
			pages = append(pages, page)
		}
		return nil
	})
	return pages, err
}

// Revisions returns the revisions of the declared spec of the object with
// key that the store still keeps, oldest first.
func (s *Store) Revisions(ctx context.Context, key object.Key) (revs []Revision, err error) {
	err = s.view(ctx, func(tx *sql.Tx) error {
		revs, err = revisions(ctx, tx, key)
		return err
	})
	return revs, err
}

// Get returns the object with key as this transaction sees it.
func (t *Tx) Get(ctx context.Context, key object.Key) (Record, error) {
	return get(ctx, t.tx, key)
}

// List returns the objects that opts select as this transaction sees them.
func (t *Tx) List(ctx context.Context, opts ListOptions) (Page, error) {
	return list(ctx, t.tx, opts)
}

// Dependents returns the objects whose DependsOn or Calls holds key, in the order
// of their keys, as this transaction sees them.
func (t *Tx) Dependents(ctx context.Context, key object.Key) ([]Record, error) {
	if key.Namespace == "" {
		key.Namespace = object.DefaultNamespace
	}
	var out []Record
	err := eachRow(ctx, t.tx, `SELECT record FROM objects WHERE EXISTS (
		SELECT 1 FROM (SELECT value FROM json_each(record, '$.dependsOn') UNION ALL SELECT value FROM json_each(record, '$.calls'))
		WHERE json_extract(value, '$.apiVersion') = ? AND json_extract(value, '$.kind') = ?
		AND json_extract(value, '$.namespace') = ? AND json_extract(value, '$.name') = ?)
		ORDER BY api_version, kind, namespace, name`,
		[]any{key.APIVersion, key.Kind, key.Namespace, key.Name}, func(rows *sql.Rows) error {
			var data []byte
			if err := rows.Scan(&data); err != nil {
				return err
			}
			rec, err := decode(data)
			if err != nil {
				return err
			}
			out = append(out, rec)
			return nil
		})
	if err != nil {
		return nil, fmt.Errorf("dependents of %s: %w", describe(key), err)
	}
	return out, nil
}

// MarkedForDeletion returns the objects whose status.deletionRequested is run,
// sorted by key.
func (t *Tx) MarkedForDeletion(ctx context.Context, run string) ([]Record, error) {
	var out []Record
	err := eachRow(ctx, t.tx, `SELECT record FROM objects WHERE json_extract(record, '$.object.status.deletionRequested') = ?
		ORDER BY api_version, kind, namespace, name`, []any{run}, func(rows *sql.Rows) error {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			return err
		}
		rec, err := decode(data)
		out = append(out, rec)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("find the objects to delete with run %s: %w", run, err)
	}
	return out, nil
}

// Revisions returns the revisions of the object with key as this
// transaction sees them, oldest first.
func (t *Tx) Revisions(ctx context.Context, key object.Key) ([]Revision, error) {
	return revisions(ctx, t.tx, key)
}

// Create stores rec as a new object and returns it as stored. The store
// assigns the UID, generation 1 and the resource version, replacing what
// rec holds, and writes an empty namespace as the default one. When by is
// not nil, the declared spec becomes revision 1 with by as its author.
func (t *Tx) Create(ctx context.Context, rec Record, by *Author) (Record, error) {
	key := rec.Object.Key()
	rec.Object.Metadata.Namespace = key.Namespace
	if err := checkKey(key); err != nil {
		return Record{}, fmt.Errorf("create object: %w", err)
	}
	if err := checkAuthor(by); err != nil {
		return Record{}, fmt.Errorf("create %s: %w", describe(key), err)
	}
	var taken bool
	err := t.tx.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM objects WHERE api_version = ? AND kind = ? AND namespace = ? AND name = ?)`,
		key.APIVersion, key.Kind, key.Namespace, key.Name).Scan(&taken)
	if err != nil {
		return Record{}, fmt.Errorf("create %s: %w", describe(key), err)
	}
	if taken {
		return Record{}, fmt.Errorf("create %s: %w", describe(key), ErrExists)
	}
	rv, err := t.next(ctx, counterResourceVersion)
	if err != nil {
		return Record{}, fmt.Errorf("create %s: %w", describe(key), err)
	}
	meta := &rec.Object.Metadata
	if meta.UID = uidOf(ctx, key); meta.UID == "" {
		meta.UID = ids.New()
	}
	meta.Generation = 1
	meta.ResourceVersion = formatRV(rv)
	rec.Revision = 0
	rec.Invoked, rec.Granted = false, nil
	if by != nil {
		rec.Revision = 1
	}
	data, err := encode(&rec)
	if err != nil {
		return Record{}, fmt.Errorf("create %s: %w", describe(key), err)
	}
	if _, err := t.tx.ExecContext(ctx,
		`INSERT INTO objects (uid, api_version, kind, namespace, name, resource_version, record) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		meta.UID, key.APIVersion, key.Kind, key.Namespace, key.Name, rv, data); err != nil {
		return Record{}, fmt.Errorf("create %s: %w", describe(key), err)
	}
	if err := t.referFiles(ctx, meta.UID, nil, rec.Files); err != nil {
		return Record{}, fmt.Errorf("create %s: %w", describe(key), err)
	}
	if by != nil {
		if err := t.addRevision(ctx, meta.UID, rec.Revision, rec.Object.Spec, by); err != nil {
			return Record{}, fmt.Errorf("create %s: %w", describe(key), err)
		}
	}
	if err := t.logChange(ctx, Added, rv, meta.UID, key); err != nil {
		return Record{}, fmt.Errorf("create %s: %w", describe(key), err)
	}
	return rec, nil
}

// Update replaces the object with the key of rec and returns it as stored.
// The resource version of rec must be the current one; otherwise Update
// fails with ErrConflict and changes nothing.
//
// The store keeps the UID, Invoked and Granted, raises the generation when the value of the
// effective spec or Composed changes, and assigns a new resource version. A change of
// the declared spec needs an author and becomes a new revision. An update
// that changes nothing writes nothing and returns the object as it is.
func (t *Tx) Update(ctx context.Context, rec Record, by *Author) (Record, error) {
	key := rec.Object.Key()
	rec.Object.Metadata.Namespace = key.Namespace
	if err := checkKey(key); err != nil {
		return Record{}, fmt.Errorf("update object: %w", err)
	}
	if err := checkAuthor(by); err != nil {
		return Record{}, fmt.Errorf("update %s: %w", describe(key), err)
	}
	cur, err := get(ctx, t.tx, key)
	if err != nil {
		return Record{}, fmt.Errorf("update object: %w", err)
	}
	meta := &rec.Object.Metadata
	if meta.ResourceVersion == "" {
		return Record{}, fmt.Errorf("update %s: no resource version to compare: %w", describe(key), ErrInvalid)
	}
	if meta.ResourceVersion != cur.Object.Metadata.ResourceVersion {
		return Record{}, fmt.Errorf("update %s at resource version %s: %w", describe(key), meta.ResourceVersion, ErrConflict)
	}
	meta.UID = cur.Object.Metadata.UID
	meta.Generation = cur.Object.Metadata.Generation
	rec.Revision = cur.Revision
	rec.Invoked, rec.Granted = cur.Invoked, cur.Granted

	same, err := sameValue(cur.Effective, rec.Effective)
	if err != nil {
		return Record{}, fmt.Errorf("update %s: effective spec: %w", describe(key), err)
	}
	if !same || !maps.Equal(cur.Composed, rec.Composed) {
		meta.Generation++
	}
	specChanged, err := changedText(cur.Object.Spec, rec.Object.Spec)
	if err != nil {
		return Record{}, fmt.Errorf("update %s: spec: %w", describe(key), err)
	}
	if specChanged {
		if by == nil {
			return Record{}, fmt.Errorf("update %s: a change of the declared spec needs an author: %w", describe(key), ErrInvalid)
		}
		rec.Revision++
	}

	before, err := encode(&cur)
	if err != nil {
		return Record{}, fmt.Errorf("update %s: %w", describe(key), err)
	}
	if after, err := encode(&rec); err != nil {
		return Record{}, fmt.Errorf("update %s: %w", describe(key), err)
	} else if before == after {
		return cur, nil
	}

	rv, err := t.next(ctx, counterResourceVersion)
	if err != nil {
		return Record{}, fmt.Errorf("update %s: %w", describe(key), err)
	}
	meta.ResourceVersion = formatRV(rv)
	data, err := encode(&rec)
	if err != nil {
		return Record{}, fmt.Errorf("update %s: %w", describe(key), err)
	}
	if _, err := t.tx.ExecContext(ctx,
		`UPDATE objects SET resource_version = ?, record = ? WHERE uid = ?`, rv, data, meta.UID); err != nil {
		return Record{}, fmt.Errorf("update %s: %w", describe(key), err)
	}
	if err := t.referFiles(ctx, meta.UID, cur.Files, rec.Files); err != nil {
		return Record{}, fmt.Errorf("update %s: %w", describe(key), err)
	}
	if specChanged {
		if err := t.addRevision(ctx, meta.UID, rec.Revision, rec.Object.Spec, by); err != nil {
			return Record{}, fmt.Errorf("update %s: %w", describe(key), err)
		}
	}
	if err := t.logChange(ctx, Modified, rv, meta.UID, key); err != nil {
		return Record{}, fmt.Errorf("update %s: %w", describe(key), err)
	}
	return rec, nil
}

// MarkInvoked sets Invoked on the object with the UID uid, if it exists. The
// object itself does not change: it keeps its resource version, and nobody
// who watches it is told.
func (t *Tx) MarkInvoked(ctx context.Context, uid string) error {
	if _, err := t.tx.ExecContext(ctx, `UPDATE objects SET record = json_set(record, '$.invoked', json('true'))
		WHERE uid = ? AND json_extract(record, '$.invoked') IS NULL`, uid); err != nil {
		return fmt.Errorf("mark %s as invoked: %w", uid, err)
	}
	return nil
}

// SetGranted sets Granted of the object with the UID uid. As with MarkInvoked,
// the object itself does not change.
func (t *Tx) SetGranted(ctx context.Context, uid string, granted map[string]map[string]bool) error {
	data, err := encodeJSON(granted)
	if err != nil {
		return fmt.Errorf("keep the Secrets granted to %s: %w", uid, err)
	}
	if _, err := t.tx.ExecContext(ctx, `UPDATE objects SET record = json_set(record, '$.granted', json(?)) WHERE uid = ?`, data, uid); err != nil {
		return fmt.Errorf("keep the Secrets granted to %s: %w", uid, err)
	}
	return nil
}

// Delete removes the object with key, its revisions, and its log if it is a
// Run, and lets go of the blobs it refers to. The objects that go with it
// (Record.DeleteWith) are deleted too. The resource version must be
// the current one; otherwise Delete fails with ErrConflict and changes
// nothing.
func (t *Tx) Delete(ctx context.Context, key object.Key, resourceVersion string) error {
	key = normalize(key)
	if resourceVersion == "" {
		return fmt.Errorf("delete %s: no resource version to compare: %w", describe(key), ErrInvalid)
	}
	cur, err := get(ctx, t.tx, key)
	if err != nil {
		return fmt.Errorf("delete object: %w", err)
	}
	if resourceVersion != cur.Object.Metadata.ResourceVersion {
		return fmt.Errorf("delete %s at resource version %s: %w", describe(key), resourceVersion, ErrConflict)
	}
	rv, err := t.next(ctx, counterResourceVersion)
	if err != nil {
		return fmt.Errorf("delete %s: %w", describe(key), err)
	}
	uid := cur.Object.Metadata.UID
	if err := t.releaseBlobs(ctx, uid); err != nil {
		return fmt.Errorf("delete %s: %w", describe(key), err)
	}
	if _, err := t.tx.ExecContext(ctx, `DELETE FROM objects WHERE uid = ?`, uid); err != nil {
		return fmt.Errorf("delete %s: %w", describe(key), err)
	}
	if err := t.logChange(ctx, Deleted, rv, uid, key); err != nil {
		return fmt.Errorf("delete %s: %w", describe(key), err)
	}
	return t.deleteWith(ctx, uid)
}

// deleteWith deletes the objects whose DeleteWith is uid.
func (t *Tx) deleteWith(ctx context.Context, uid string) error {
	var with []Record
	err := eachRow(ctx, t.tx, `SELECT record FROM objects WHERE json_extract(record, '$.deleteWith') = ?
		ORDER BY api_version, kind, namespace, name`, []any{uid}, func(rows *sql.Rows) error {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			return err
		}
		rec, err := decode(data)
		if err != nil {
			return err
		}
		with = append(with, rec)
		return nil
	})
	if err != nil {
		return fmt.Errorf("find the objects that go with %s: %w", uid, err)
	}
	for _, rec := range with {
		if err := t.Delete(ctx, rec.Object.Key(), rec.Object.Metadata.ResourceVersion); err != nil {
			return err
		}
	}
	return nil
}

func get(ctx context.Context, tx *sql.Tx, key object.Key) (Record, error) {
	key = normalize(key)
	var data []byte
	err := tx.QueryRowContext(ctx,
		`SELECT record FROM objects WHERE api_version = ? AND kind = ? AND namespace = ? AND name = ?`,
		key.APIVersion, key.Kind, key.Namespace, key.Name).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return Record{}, fmt.Errorf("get %s: %w", describe(key), ErrNotFound)
	}
	if err != nil {
		return Record{}, fmt.Errorf("get %s: %w", describe(key), err)
	}
	rec, err := decode(data)
	if err != nil {
		return Record{}, fmt.Errorf("get %s: %w", describe(key), err)
	}
	return rec, nil
}

func list(ctx context.Context, tx *sql.Tx, opts ListOptions) (Page, error) {
	var page Page
	q, args, err := listQuery(opts)
	if err != nil {
		return page, fmt.Errorf("list objects: %w", err)
	}
	var rv int64
	if err := tx.QueryRowContext(ctx,
		`SELECT value FROM counters WHERE name = ?`, counterResourceVersion).Scan(&rv); err != nil {
		return page, fmt.Errorf("list objects: %w", err)
	}
	page.ResourceVersion = formatRV(rv)

	err = eachRow(ctx, tx, q, args, func(rows *sql.Rows) error {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			return err
		}
		rec, err := decode(data)
		if err != nil {
			return err
		}
		page.Items = append(page.Items, rec)
		return nil
	})
	if err != nil {
		return page, fmt.Errorf("list objects: %w", err)
	}
	if opts.Limit > 0 && len(page.Items) > opts.Limit {
		page.Items = page.Items[:opts.Limit]
		page.Continue = formatContinue(page.Items[opts.Limit-1].Object.Key())
	}
	return page, nil
}

// indexedLabels are the labels that the schema has an index on, which SQLite uses only for
// the expression that the index was made with.
var indexedLabels = []string{"up1x.dev/caused-by", "up1x.dev/child-of", "up1x.dev/target"}

// listQuery returns the query that gives the records that opts selects, and one more than its
// limit, with its arguments.
func listQuery(opts ListOptions) (string, []any, error) {
	if (opts.APIVersion == "") != (opts.Kind == "") || opts.Limit < 0 {
		return "", nil, fmt.Errorf("give both apiVersion and kind or neither, and a limit of at least zero: %w", ErrInvalid)
	}
	var q strings.Builder
	var args []any
	q.WriteString(`SELECT record FROM objects WHERE true`)
	if opts.Kind != "" {
		q.WriteString(` AND api_version = ? AND kind = ?`)
		args = append(args, opts.APIVersion, opts.Kind)
	}
	for _, k := range slices.Sorted(maps.Keys(opts.Labels)) {
		if slices.Contains(indexedLabels, k) {
			q.WriteString(` AND json_extract(record, '$.object.metadata.labels."` + k + `"') = ?`)
			args = append(args, opts.Labels[k])
			continue
		}
		q.WriteString(` AND EXISTS (SELECT 1 FROM json_each(record, '$.object.metadata.labels') WHERE key = ? AND type = 'text' AND value = ?)`)
		args = append(args, k, opts.Labels[k])
	}
	for _, k := range opts.Without {
		q.WriteString(` AND NOT EXISTS (SELECT 1 FROM json_each(record, '$.object.metadata.labels') WHERE key = ?)`)
		args = append(args, k)
	}
	after, order := ">", ""
	if opts.Reverse {
		after, order = "<", " DESC"
	}
	if opts.Continue != "" {
		last, err := parseContinue(opts.Continue)
		if err != nil {
			return "", nil, err
		}
		q.WriteString(` AND (api_version, kind, namespace, name) ` + after + ` (?, ?, ?, ?)`)
		args = append(args, last.APIVersion, last.Kind, last.Namespace, last.Name)
	}
	q.WriteString(` ORDER BY api_version` + order + `, kind` + order + `, namespace` + order + `, name` + order)
	if opts.Limit > 0 {
		q.WriteString(` LIMIT ?`)
		args = append(args, opts.Limit+1)
	}
	return q.String(), args, nil
}

func revisions(ctx context.Context, tx *sql.Tx, key object.Key) ([]Revision, error) {
	rec, err := get(ctx, tx, key)
	if err != nil {
		return nil, fmt.Errorf("read revisions: %w", err)
	}
	var revs []Revision
	err = eachRow(ctx, tx,
		`SELECT number, spec, principal, field_manager, at FROM revisions WHERE uid = ? ORDER BY number`,
		[]any{rec.Object.Metadata.UID}, func(rows *sql.Rows) error {
			var r Revision
			var spec []byte
			var at int64
			if err := rows.Scan(&r.Number, &spec, &r.Author.Principal, &r.Author.FieldManager, &at); err != nil {
				return err
			}
			if err := value.Unmarshal(spec, &r.Spec); err != nil {
				return fmt.Errorf("revision %d: %w", r.Number, err)
			}
			r.At = time.Unix(0, at).UTC()
			revs = append(revs, r)
			return nil
		})
	if err != nil {
		return nil, fmt.Errorf("read revisions of %s: %w", describe(key), err)
	}
	return revs, nil
}

func (t *Tx) addRevision(ctx context.Context, uid string, number int64, spec map[string]any, by *Author) error {
	data, err := encodeJSON(spec)
	if err != nil {
		return fmt.Errorf("encode revision %d: %w", number, err)
	}
	if _, err := t.tx.ExecContext(ctx,
		`INSERT INTO revisions (uid, number, spec, principal, field_manager, at) VALUES (?, ?, ?, ?, ?, ?)`,
		uid, number, data, by.Principal, by.FieldManager, t.now.UnixNano()); err != nil {
		return fmt.Errorf("write revision %d: %w", number, err)
	}
	return nil
}

func (t *Tx) logChange(ctx context.Context, typ ChangeType, rv int64, uid string, key object.Key) error {
	if _, err := t.tx.ExecContext(ctx,
		`INSERT INTO changes (resource_version, type, uid, api_version, kind, namespace, name, at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		rv, string(typ), uid, key.APIVersion, key.Kind, key.Namespace, key.Name, t.now.UnixNano()); err != nil {
		return fmt.Errorf("log change: %w", err)
	}
	if t.firstRV == 0 {
		t.firstRV = rv
	}
	t.changed = true
	if _, ok := t.wrote[key]; !ok {
		if t.wrote == nil {
			t.wrote = map[object.Key]struct{}{}
		}
		t.wrote[key] = struct{}{}
		t.written = append(t.written, key)
	}
	return nil
}

// Written returns the keys of the objects that t created, updated or
// deleted so far, in the order of their first change.
func (t *Tx) Written() []object.Key {
	return slices.Clone(t.written)
}

// checkKey returns an error wrapping ErrInvalid unless key names an object
// the store can hold. Names are checked as DNS-1123 subdomains, the wider
// of the two forms object names take.
func checkKey(key object.Key) error {
	if _, _, err := object.ParseAPIVersion(key.APIVersion); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if err := object.CheckKind(key.Kind); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if err := object.CheckNamespace(key.Namespace); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if err := object.CheckSubdomain(key.Name); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return nil
}

func checkAuthor(by *Author) error {
	if by != nil && (by.Principal == "" || by.FieldManager == "") {
		return fmt.Errorf("an author needs a principal and a field manager: %w", ErrInvalid)
	}
	return nil
}

// normalize returns key with an empty namespace read as the default one.
func normalize(key object.Key) object.Key {
	if key.Namespace == "" {
		key.Namespace = object.DefaultNamespace
	}
	return key
}

func describe(key object.Key) string {
	return fmt.Sprintf("%s %s (%s)", key.Kind, key.Name, key.APIVersion)
}

func encode(rec *Record) (string, error) {
	data, err := encodeJSON(rec)
	if err != nil {
		return "", fmt.Errorf("encode object: %w", err)
	}
	return data, nil
}

// encodeJSON returns v as JSON text with sorted object members. It is a
// string because the driver would store bytes as a blob, and the columns
// hold JSON text that queries can look into.
func encodeJSON(v any) (string, error) {
	data, err := jsonv2.Marshal(v, jsonv2.Deterministic(true))
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func decode(data []byte) (Record, error) {
	var rec Record
	if err := value.Unmarshal(data, &rec); err != nil {
		return Record{}, fmt.Errorf("decode object: %w", err)
	}
	return rec, nil
}

// sameValue reports whether a and b have the same value, comparing their
// canonical forms, so 0.10 and 0.1 are the same value.
func sameValue(a, b map[string]any) (bool, error) {
	ca, err := jcs.Marshal(a)
	if err != nil {
		return false, err
	}
	cb, err := jcs.Marshal(b)
	if err != nil {
		return false, err
	}
	return bytes.Equal(ca, cb), nil
}

// changedText reports whether a and b differ as written, number text
// included.
func changedText(a, b map[string]any) (bool, error) {
	ta, err := encodeJSON(a)
	if err != nil {
		return false, err
	}
	tb, err := encodeJSON(b)
	if err != nil {
		return false, err
	}
	return ta != tb, nil
}

func formatRV(rv int64) string { return strconv.FormatInt(rv, 10) }

// ContinueAfter returns the token that continues a list after key, whether an
// object has it or not.
func ContinueAfter(key object.Key) string { return formatContinue(normalize(key)) }

// formatContinue returns the token that continues a list after key.
func formatContinue(key object.Key) string {
	data, err := jsonv2.Marshal([]string{key.APIVersion, key.Kind, key.Namespace, key.Name})
	if err != nil {
		// A slice of strings that came out of the store always encodes.
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(data)
}

func parseContinue(token string) (object.Key, error) {
	data, err := base64.RawURLEncoding.DecodeString(token)
	var parts []string
	if err == nil {
		err = jsonv2.Unmarshal(data, &parts)
	}
	if err != nil || len(parts) != 4 {
		return object.Key{}, fmt.Errorf("continue token %q is not one that List returned: %w", token, ErrInvalid)
	}
	return object.Key{APIVersion: parts[0], Kind: parts[1], Namespace: parts[2], Name: parts[3]}, nil
}

// CountPhases returns how many objects of a kind there are for each value
// of their status.phase, "" for those without one. It reads the phase in
// SQLite, without decoding the objects.
func (s *Store) CountPhases(ctx context.Context, apiVersion, kind string) (map[string]int, error) {
	out := map[string]int{}
	err := s.view(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT coalesce(json_extract(record, '$.object.status.phase'), ''), count(*)
			FROM objects WHERE api_version = ? AND kind = ? GROUP BY 1`, apiVersion, kind)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var phase string
			var n int
			if err := rows.Scan(&phase, &n); err != nil {
				return err
			}
			out[phase] = n
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("count %s: %w", kind, err)
	}
	return out, nil
}

type uidsKey struct{}

// WithUIDs returns ctx with the UIDs, by key, that Create gives new objects. They are those
// that a transaction which was rolled back gave, so that what is computed from them is the
// same in the one that stores the objects.
func WithUIDs(ctx context.Context, uids map[object.Key]string) context.Context {
	return context.WithValue(ctx, uidsKey{}, uids)
}

func uidOf(ctx context.Context, key object.Key) string {
	uids, _ := ctx.Value(uidsKey{}).(map[object.Key]string)
	return uids[key]
}
