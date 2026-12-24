package store_test

import (
	"bytes"
	"errors"
	"path/filepath"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/store"
)

// newRun stores a Run object with the given name and returns it.
func newRun(t *testing.T, s *store.Store, name string) store.Record {
	t.Helper()
	return create(t, s, store.Record{Object: object.Object{
		APIVersion: "up1x.dev/v1alpha1", Kind: "Run", Metadata: object.Meta{Name: name},
		Spec: map[string]any{"action": "deploy"},
	}}, nil)
}

// appendLog appends data to stream in the log of the Run with the UID run.
func appendLog(t *testing.T, s *store.Store, run, stream string, data []byte) int64 {
	t.Helper()
	var seq int64
	err := s.Tx(t.Context(), func(tx *store.Tx) error {
		var err error
		seq, err = tx.AppendLog(t.Context(), run, stream, data)
		return err
	})
	if err != nil {
		t.Fatalf("AppendLog: %v", err)
	}
	return seq
}

// logEntry is a log entry without its time, for comparing.
type logEntry struct {
	Seq    int64
	Stream string
	Data   []byte
}

// equalBytes compares byte slices as a whole, which is much quicker than
// one byte at a time for the large data in logs.
var equalBytes = cmp.Comparer(bytes.Equal)

func entries(es []store.LogEntry) []logEntry {
	out := make([]logEntry, len(es))
	for i, e := range es {
		out[i] = logEntry{e.Seq, e.Stream, e.Data}
	}
	return out
}

func TestLogPastInlineLimitMovesToBlobsAndReadsWhole(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "store.db")
	s, err := store.Open(t.Context(), path, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	run := newRun(t, s, "019b1d2e-0000-7000-8000-000000000001").Object.Metadata.UID

	big := bytes.Repeat([]byte("a"), store.LogInline-10)
	want := []logEntry{
		{1, "stdout", big},                              // inline
		{2, "stderr", []byte("warning\n")},              // inline: each stream counts alone
		{3, "stdout", []byte("0123456789")},             // inline: exactly at the limit
		{4, "stdout", []byte("!")},                      // past the limit: a blob
		{5, "stderr", []byte{}},                         // inline, and empty
		{6, "stdout", bytes.Repeat([]byte("b"), 3<<20)}, // a blob of several chunks
		{7, "stdout", []byte("small again")},            // still a blob
	}
	for _, e := range want {
		if seq := appendLog(t, s, run, e.Stream, e.Data); seq != e.Seq {
			t.Errorf("AppendLog = %d, want %d", seq, e.Seq)
		}
	}
	got, _, err := s.ReadLog(t.Context(), run, 0, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(want, entries(got), equalBytes); diff != "" {
		t.Errorf("ReadLog (-want +got):\n%s", diff)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, path, `SELECT COUNT(*) FROM logs WHERE blob IS NOT NULL`); n != 3 {
		t.Errorf("%d entries kept as blobs, want 3", n)
	}
}

func TestReadLogPagesAndFollows(t *testing.T) {
	t.Parallel()
	s := newStore(t, nil)
	run := newRun(t, s, "019b1d2e-0000-7000-8000-000000000001").Object.Metadata.UID
	other := newRun(t, s, "019b1d2e-0000-7000-8000-000000000002").Object.Metadata.UID
	for _, line := range []string{"one", "two", "three"} {
		appendLog(t, s, run, "stdout", []byte(line))
	}
	appendLog(t, s, other, "stdout", []byte("elsewhere"))

	page, _, err := s.ReadLog(t.Context(), run, 0, 2, 0)
	if err != nil {
		t.Fatal(err)
	}
	rest, _, err := s.ReadLog(t.Context(), run, page[len(page)-1].Seq, 2, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := []logEntry{{1, "stdout", []byte("one")}, {2, "stdout", []byte("two")}, {3, "stdout", []byte("three")}}
	if diff := cmp.Diff(want, entries(append(page, rest...))); diff != "" {
		t.Errorf("paged log (-want +got):\n%s", diff)
	}

	// Reading after the last entry gives what was appended since.
	appendLog(t, s, run, "stderr", []byte("four"))
	more, _, err := s.ReadLog(t.Context(), run, 3, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([]logEntry{{4, "stderr", []byte("four")}}, entries(more)); diff != "" {
		t.Errorf("log after entry 3 (-want +got):\n%s", diff)
	}
}

func TestReadLogEndsAPageByItsSize(t *testing.T) {
	t.Parallel()
	s := newStore(t, nil)
	run := newRun(t, s, "019b1d2e-0000-7000-8000-000000000001").Object.Metadata.UID
	small, blob := []byte("1234"), bytes.Repeat([]byte("b"), store.LogInline+1)
	for _, data := range [][]byte{small, small, small, blob, small} {
		appendLog(t, s, run, "stdout", data)
	}
	for _, tc := range []struct {
		after           int64
		limit, maxBytes int
		want            []logEntry
		more            bool
	}{
		{0, 0, 8, []logEntry{{1, "stdout", small}, {2, "stdout", small}}, true},
		{0, 1, 8, []logEntry{{1, "stdout", small}}, true},
		{0, 0, 7, []logEntry{{1, "stdout", small}}, true},
		{2, 0, 8, []logEntry{{3, "stdout", small}}, true}, // the size of a blob counts too
		{3, 0, 8, []logEntry{{4, "stdout", blob}}, true},  // alone, however large
		{4, 0, 4, []logEntry{{5, "stdout", small}}, false},
		{4, 1, 0, []logEntry{{5, "stdout", small}}, false},
		{5, 1, 1, []logEntry{}, false},
	} {
		got, more, err := s.ReadLog(t.Context(), run, tc.after, tc.limit, tc.maxBytes)
		if err != nil {
			t.Fatal(err)
		}
		if diff := cmp.Diff(tc.want, entries(got), equalBytes); diff != "" || more != tc.more {
			t.Errorf("after %d, at most %d entries and %d bytes: more %t, want %t (-want +got):\n%s", tc.after, tc.limit, tc.maxBytes, more, tc.more, diff)
		}
	}
}

func TestLogNeedsStoredRunAndStream(t *testing.T) {
	t.Parallel()
	s := newStore(t, nil)
	run := newRun(t, s, "019b1d2e-0000-7000-8000-000000000001").Object.Metadata.UID
	missing := "019b1d2e-0000-7000-8000-0000000000ff"
	appendTo := func(run, stream string) error {
		return s.Tx(t.Context(), func(tx *store.Tx) error {
			_, err := tx.AppendLog(t.Context(), run, stream, []byte("x"))
			return err
		})
	}
	if err := appendTo(missing, "stdout"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("AppendLog to an unknown run = %v, want ErrNotFound", err)
	}
	if err := appendTo(run, ""); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("AppendLog without a stream = %v, want ErrInvalid", err)
	}
	if _, _, err := s.ReadLog(t.Context(), missing, 0, 0, 0); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("ReadLog of an unknown run = %v, want ErrNotFound", err)
	}
	if _, _, err := s.ReadLog(t.Context(), run, 0, -1, 0); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("ReadLog with a negative limit = %v, want ErrInvalid", err)
	}
	if _, _, err := s.ReadLog(t.Context(), run, 0, 0, -1); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("ReadLog with a negative size = %v, want ErrInvalid", err)
	}
}

func TestDeletingRunRemovesItsLogAndBlobs(t *testing.T) {
	t.Parallel()
	c := newClock()
	path := filepath.Join(t.TempDir(), "store.db")
	s, err := store.Open(t.Context(), path, store.Options{Now: c.Now})
	if err != nil {
		t.Fatal(err)
	}
	rec := newRun(t, s, "019b1d2e-0000-7000-8000-000000000001")
	run := rec.Object.Metadata.UID
	appendLog(t, s, run, "stdout", bytes.Repeat([]byte("a"), store.LogInline+1))
	appendLog(t, s, run, "stdout", []byte("b"))
	deleteObject(t, s, rec)
	c.Advance(store.BlobGrace)
	prune(t, s)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"logs", "log_streams", "blob_refs", "blobs", "blob_chunks"} {
		if n := countRows(t, path, `SELECT COUNT(*) FROM `+table); n != 0 {
			t.Errorf("%d rows left in %s, want none", n, table)
		}
	}
}
