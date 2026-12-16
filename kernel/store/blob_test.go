package store_test

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"path/filepath"
	"testing"
	"testing/iotest"
	"time"

	"github.com/up1x/up1x/kernel/store"
)

// putBlob stores data as a blob in a transaction of its own.
func putBlob(t *testing.T, s *store.Store, data []byte) store.Blob {
	t.Helper()
	var b store.Blob
	err := s.Tx(t.Context(), func(tx *store.Tx) error {
		var err error
		b, err = tx.PutBlob(t.Context(), bytes.NewReader(data))
		return err
	})
	if err != nil {
		t.Fatalf("PutBlob: %v", err)
	}
	return b
}

// addBlobRef makes the object with the UID owner refer to the blob.
func addBlobRef(t *testing.T, s *store.Store, owner, digest string) {
	t.Helper()
	if err := s.Tx(t.Context(), func(tx *store.Tx) error {
		return tx.AddBlobRef(t.Context(), owner, digest)
	}); err != nil {
		t.Fatalf("AddBlobRef: %v", err)
	}
}

// deleteObject deletes the object at its current resource version.
func deleteObject(t *testing.T, s *store.Store, rec store.Record) {
	t.Helper()
	if err := s.Tx(t.Context(), func(tx *store.Tx) error {
		return tx.Delete(t.Context(), rec.Object.Key(), rec.Object.Metadata.ResourceVersion)
	}); err != nil {
		t.Fatalf("Delete: %v", err)
	}
}

// countRows returns the count that query reads from the store at path,
// through a connection of its own.
func countRows(t *testing.T, path, query string) int {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	var n int
	if err := db.QueryRowContext(t.Context(), query).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// pattern returns n bytes that differ from one position to the next, so a
// range read from the wrong place shows.
func pattern(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i % 251)
	}
	return b
}

func TestPutBlobKeepsSameContentOnce(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "store.db")
	s, err := store.Open(t.Context(), path, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	data := pattern(3<<20 + 5)
	first := putBlob(t, s, data)
	second := putBlob(t, s, data)
	sum := sha256.Sum256(data)
	want := store.Blob{Digest: "sha256:" + hex.EncodeToString(sum[:]), Size: int64(len(data))}
	if first != want || second != want {
		t.Errorf("PutBlob = %+v and %+v, want %+v twice", first, second, want)
	}
	putBlob(t, s, nil)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, path, `SELECT COUNT(*) FROM blobs`); n != 2 {
		t.Errorf("%d blobs stored, want 2", n)
	}
	if n := countRows(t, path, `SELECT COUNT(*) FROM blob_chunks`); n != 4 {
		t.Errorf("%d chunks stored, want 4", n)
	}
}

func TestGetBlobReturnsTheRangeAsked(t *testing.T) {
	t.Parallel()
	s := newStore(t, nil)
	data := pattern(5<<20 + 300)
	b := putBlob(t, s, data)
	tests := []struct {
		offset, length int64
	}{
		{0, 10},
		{1<<20 - 3, 7},         // across a chunk boundary
		{1 << 20, 1 << 20},     // exactly one chunk
		{7, store.MaxBlobRead}, // the most at once, across several chunks
		{5<<20 + 290, 100},     // past the end gives the rest
		{int64(len(data)), 10}, // at the end gives nothing
		{12345, 0},             // nothing asked
	}
	for _, tt := range tests {
		got, err := s.GetBlob(t.Context(), b.Digest, tt.offset, tt.length)
		if err != nil {
			t.Errorf("GetBlob(%d, %d) = %v", tt.offset, tt.length, err)
			continue
		}
		end := min(tt.offset+tt.length, int64(len(data)))
		if !bytes.Equal(got, data[tt.offset:end]) {
			t.Errorf("GetBlob(%d, %d) returned %d bytes, not bytes %d to %d", tt.offset, tt.length, len(got), tt.offset, end)
		}
	}

	for name, tt := range map[string]struct {
		offset, length int64
	}{
		"too long":        {0, store.MaxBlobRead + 1},
		"negative offset": {-1, 10},
		"negative length": {0, -1},
		"past the end":    {int64(len(data)) + 1, 10},
	} {
		if _, err := s.GetBlob(t.Context(), b.Digest, tt.offset, tt.length); !errors.Is(err, store.ErrInvalid) {
			t.Errorf("%s: GetBlob = %v, want ErrInvalid", name, err)
		}
	}
	if _, err := s.GetBlob(t.Context(), "sha256:"+hex.EncodeToString(make([]byte, 32)), 0, 1); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("GetBlob of unknown digest = %v, want ErrNotFound", err)
	}
}

func TestBlobStaysWhileReferredToAndGoesAfterGrace(t *testing.T) {
	t.Parallel()
	c := newClock()
	path := filepath.Join(t.TempDir(), "store.db")
	s, err := store.Open(t.Context(), path, store.Options{Now: c.Now})
	if err != nil {
		t.Fatal(err)
	}
	web := create(t, s, service("web", nil), alice)
	db := create(t, s, service("db", nil), alice)
	shared := putBlob(t, s, []byte("shared"))
	unused := putBlob(t, s, []byte("unused"))
	addBlobRef(t, s, web.Object.Metadata.UID, shared.Digest)
	addBlobRef(t, s, db.Object.Metadata.UID, shared.Digest)
	addBlobRef(t, s, db.Object.Metadata.UID, shared.Digest) // once is enough

	c.Advance(store.BlobGrace)
	prune(t, s)
	exists := func(name string, b store.Blob, want bool) {
		t.Helper()
		_, err := s.GetBlob(t.Context(), b.Digest, 0, 1)
		switch {
		case want && err != nil:
			t.Errorf("%s: GetBlob = %v, want the blob kept", name, err)
		case !want && !errors.Is(err, store.ErrNotFound):
			t.Errorf("%s: GetBlob = %v, want ErrNotFound", name, err)
		}
	}
	exists("unused blob after grace", unused, false)
	exists("referred blob", shared, true)

	// The blob and its references survive a reopen.
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = open(t, path, store.Options{Now: c.Now})
	exists("referred blob after reopen", shared, true)

	// The blob stays while one object still refers to it, and for the
	// grace period once none does.
	deleteObject(t, s, web)
	c.Advance(2 * store.BlobGrace)
	prune(t, s)
	exists("blob with one reference left", shared, true)
	db, err = s.Get(t.Context(), key("db"))
	if err != nil {
		t.Fatal(err)
	}
	deleteObject(t, s, db)
	c.Advance(store.BlobGrace - time.Second)
	prune(t, s)
	exists("blob within grace", shared, true)
	c.Advance(time.Second)
	prune(t, s)
	exists("blob after grace", shared, false)
}

func TestPutBlobAgainRestartsGrace(t *testing.T) {
	t.Parallel()
	c := newClock()
	s := newStore(t, c)
	b := putBlob(t, s, []byte("soon referred"))
	c.Advance(store.BlobGrace - time.Minute)
	putBlob(t, s, []byte("soon referred"))
	c.Advance(2 * time.Minute)
	prune(t, s)
	if _, err := s.GetBlob(t.Context(), b.Digest, 0, 1); err != nil {
		t.Errorf("GetBlob = %v, want the blob put again kept", err)
	}
}

func TestAddBlobRefNeedsBlobAndOwner(t *testing.T) {
	t.Parallel()
	s := newStore(t, nil)
	web := create(t, s, service("web", nil), alice)
	b := putBlob(t, s, []byte("data"))
	tests := map[string]struct{ owner, digest string }{
		"unknown blob":  {web.Object.Metadata.UID, "sha256:" + hex.EncodeToString(make([]byte, 32))},
		"unknown owner": {"019b1d2e-0000-7000-8000-000000000001", b.Digest},
	}
	for name, tt := range tests {
		err := s.Tx(t.Context(), func(tx *store.Tx) error {
			return tx.AddBlobRef(t.Context(), tt.owner, tt.digest)
		})
		if !errors.Is(err, store.ErrNotFound) {
			t.Errorf("%s: AddBlobRef = %v, want ErrNotFound", name, err)
		}
	}
}

// prune prunes the store and fails the test on an error.
func prune(t *testing.T, s *store.Store) {
	t.Helper()
	if err := s.Prune(t.Context()); err != nil {
		t.Fatalf("Prune: %v", err)
	}
}

func TestFailedPutBlobLeavesNothingAfterGrace(t *testing.T) {
	t.Parallel()
	c := newClock()
	path := filepath.Join(t.TempDir(), "store.db")
	s := open(t, path, store.Options{Now: c.Now})
	// A caller that ignores the error of a put still commits what the put
	// wrote before it failed.
	broken := io.MultiReader(bytes.NewReader(pattern(10)), iotest.ErrReader(errors.New("disk gone")))
	err := s.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.PutBlob(t.Context(), broken); err == nil {
			t.Error("PutBlob of a failing reader succeeded")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, path, `SELECT COUNT(*) FROM blobs`); n != 1 {
		t.Fatalf("%d blob rows after the failed put, want the 1 it left", n)
	}
	c.Advance(store.BlobGrace)
	prune(t, s)
	if n := countRows(t, path, `SELECT COUNT(*) FROM blobs`); n != 0 {
		t.Errorf("%d blob rows after the grace period, want 0", n)
	}
	if n := countRows(t, path, `SELECT COUNT(*) FROM blob_chunks`); n != 0 {
		t.Errorf("%d chunks after the grace period, want 0", n)
	}
}

// hasRef reports whether the object with the UID owner refers to the blob.
func hasRef(t *testing.T, s *store.Store, owner, digest string) bool {
	t.Helper()
	_, ok, err := s.HasBlobRef(t.Context(), owner, digest)
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

func fileValue(b store.Blob) map[string]any {
	return map[string]any{"page": map[string]any{"path": "p", "digest": b.Digest, "size": b.Size}}
}

func TestAnObjectRefersToTheBlobsOfItsFilesAlone(t *testing.T) {
	t.Parallel()
	c := newClock()
	s := newStore(t, c)
	a, b := putBlob(t, s, []byte("a")), putBlob(t, s, []byte("b"))
	var one, two store.Record
	if err := s.Tx(t.Context(), func(tx *store.Tx) error {
		var err error
		rec := service("one", nil)
		rec.Files = fileValue(a)
		if one, err = tx.Create(t.Context(), rec, nil); err != nil {
			return err
		}
		rec = service("two", nil)
		rec.Files = fileValue(b)
		two, err = tx.Create(t.Context(), rec, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	uid := one.Object.Metadata.UID
	if !hasRef(t, s, uid, a.Digest) {
		t.Fatal("a new object does not refer to the blob of its file")
	}
	update := func(edit func(*store.Record)) {
		t.Helper()
		if err := s.Tx(t.Context(), func(tx *store.Tx) error {
			rec, err := tx.Get(t.Context(), one.Object.Key())
			if err != nil {
				return err
			}
			edit(&rec)
			_, err = tx.Update(t.Context(), rec, nil)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	// A write that leaves the files as they were keeps the references.
	update(func(rec *store.Record) { rec.Object.Status = map[string]any{"x": "y"} })
	if !hasRef(t, s, uid, a.Digest) {
		t.Error("a write of the status dropped the reference")
	}
	update(func(rec *store.Record) { rec.Files = fileValue(b) })
	if hasRef(t, s, uid, a.Digest) || !hasRef(t, s, uid, b.Digest) {
		t.Error("the references did not follow the files")
	}
	// The blob of the file that went is pruned after its grace period, and
	// the one two objects share stays when one of them goes.
	one, err := s.Get(t.Context(), one.Object.Key())
	if err != nil {
		t.Fatal(err)
	}
	deleteObject(t, s, one)
	c.Advance(store.BlobGrace + time.Second)
	if err := s.Prune(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetBlob(t.Context(), a.Digest, 0, 1); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("the blob no file holds: %v, want it pruned", err)
	}
	if !hasRef(t, s, two.Object.Metadata.UID, b.Digest) {
		t.Error("the other object lost its reference")
	}
	if _, err := s.GetBlob(t.Context(), b.Digest, 0, 1); err != nil {
		t.Errorf("the shared blob: %v", err)
	}
}
