package cli

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"
)

// recordingReader reads from r and keeps each buffer it was given.
type recordingReader struct {
	r    *strings.Reader
	bufs [][]byte
	err  error
}

func (rr *recordingReader) Read(p []byte) (int, error) {
	rr.bufs = append(rr.bufs, p)
	if rr.r.Len() == 0 && rr.err != nil {
		return 0, rr.err
	}
	// A little at a time, so that the buffer must grow.
	return rr.r.Read(p[:min(len(p), 100)])
}

func zeros(b []byte) bool { return !slices.ContainsFunc(b, func(c byte) bool { return c != 0 }) }

func TestReadingASecretLeavesNoCopyBehind(t *testing.T) {
	value := strings.Repeat("s3cret-", 1000)
	rr := &recordingReader{r: strings.NewReader(value)}
	b, err := readAllClearing(rr)
	if err != nil || string(b) != value {
		t.Fatalf("readAllClearing = %d bytes, %v; want the value", len(b), err)
	}
	// Once the caller clears what it got, nothing of the value is left.
	clear(b[:cap(b)])
	for i, p := range rr.bufs {
		if !zeros(p[:cap(p)]) {
			t.Fatalf("buffer %d of %d still holds part of the value", i, len(rr.bufs))
		}
	}
	failing := &recordingReader{r: strings.NewReader(value), err: errors.New("broken")}
	if _, err := readAllClearing(failing); err == nil {
		t.Fatal("readAllClearing of a failing reader gave no error")
	}
	for _, p := range failing.bufs {
		if !zeros(p[:cap(p)]) || bytes.Contains(p, []byte("s3cret")) {
			t.Fatal("a failed read left part of the value behind")
		}
	}
}
