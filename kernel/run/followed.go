package run

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/store"
)

const (
	// MaxFollowed is how much of what a Run with ephemeral logs writes is held
	// for those who follow it. The oldest goes first.
	MaxFollowed = 1 << 20
	// FollowedFor is how long it is held once the Run has ended, for a client
	// that asks a moment later.
	FollowedFor = 30 * time.Second

	// followedPiece is the most that one entry holds, so that what goes is
	// little more than has to.
	followedPiece = 64 << 10
	// followedCost is about what an entry takes beside its data.
	followedCost = 128
)

// followedLost stands in the log for what is no longer held.
const followedLost = "up1x: the logs of this Run are ephemeral; what it wrote before this, if anything, is no longer held\n"

// Followed holds what Runs with ephemeral logs write, in memory only, so that
// a client that follows a Run by asking again gets it. It never reaches the
// Store.
type Followed struct {
	now   func() time.Time
	began time.Time

	mu   sync.Mutex
	runs map[string]*followedLog
}

// followedLog is what is held of the log of a Run: last is the number of its
// last entry, and lost that of the last one that is no longer held.
type followedLog struct {
	entries    []store.LogEntry
	size       int
	last, lost int64
}

// NewFollowed returns a Followed that holds nothing. A nil now is time.Now.
func NewFollowed(now func() time.Time) *Followed {
	if now == nil {
		now = time.Now
	}
	return &Followed{now: now, began: now(), runs: map[string]*followedLog{}}
}

// Add holds data, which the Run named run wrote to stream; it is a Follower.
// Progress is not held: it is no part of a log.
func (f *Followed) Add(run, stream, data string) {
	if stream == "progress" {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	l := f.runs[run]
	if l == nil {
		l = &followedLog{last: f.began.UnixMicro()}
		f.runs[run] = l
	}
	now := f.now().UTC()
	for data != "" {
		n := characterAt(data, followedPiece)
		// An entry has the time as its number: one that a reader has from a
		// previous kernel comes before those of this one.
		l.last = max(l.last+1, now.UnixMicro())
		l.entries = append(l.entries, store.LogEntry{Seq: l.last, Stream: stream, At: now, Data: []byte(data[:n])})
		l.size += n + followedCost
		data = data[n:]
	}
	drop := 0
	for ; l.size > MaxFollowed; drop++ {
		l.size -= len(l.entries[drop].Data) + followedCost
		l.lost = l.entries[drop].Seq
	}
	clear(l.entries[:drop])
	l.entries = l.entries[drop:]
}

// wroteFrom returns since when the Run c may have written to its log, or false
// when it cannot have yet: since it was made when its plugin may have planned it
// for an approval, and otherwise since it began.
func wroteFrom(c Created) (time.Time, bool) {
	if dry := c.Status.Traits.DryRun; dry != nil && *dry {
		// The name of a Run, a version 7 UUID, begins with when it was made.
		digits := strings.ReplaceAll(c.Record.Object.Metadata.Name, "-", "")
		ms, err := strconv.ParseInt(digits[:min(len(digits), 12)], 16, 64)
		return time.UnixMilli(ms), err == nil
	}
	at, err := time.Parse(time.RFC3339Nano, c.Status.StartedAt)
	return at, err == nil
}

// Read returns the entries held of the log of the Run c that come after the
// one numbered after, as Store.ReadLog does. When some that came after it are
// no longer held, the first entry says so.
func (f *Followed) Read(c Created, after int64, limit, maxBytes int) (entries []store.LogEntry, more bool) {
	from, wrote := wroteFrom(c)
	now := f.now()
	f.mu.Lock()
	defer f.mu.Unlock()
	l, lost := f.runs[c.Record.Object.Metadata.Name], int64(0)
	if l != nil {
		lost = l.lost
	}
	if wrote && from.Before(f.began) {
		// A previous kernel held what it wrote until then.
		lost = max(lost, f.began.UnixMicro())
	}
	if ended := finishedAt(c, now); wrote && l == nil && c.Status.Phase.Final() && !now.Before(ended.Add(FollowedFor)) {
		lost = max(lost, ended.UnixMicro())
	}
	if lost > after {
		entries = append(entries, store.LogEntry{Seq: lost, Stream: "stderr", At: now.UTC(), Data: []byte(followedLost)})
		after = lost
	}
	if l == nil {
		return entries, false
	}
	size := 0
	for _, e := range l.entries {
		if e.Seq <= after {
			continue
		}
		if size += len(e.Data); len(entries) >= limit || (size > maxBytes && len(entries) > 0) {
			return entries, true
		}
		entries = append(entries, e)
	}
	return entries, false
}

// sweep lets go of what it holds of each Run that ended FollowedFor ago, or
// that is gone.
func (f *Followed) sweep(ctx context.Context, s *store.Store) error {
	f.mu.Lock()
	names := make([]string, 0, len(f.runs))
	for name := range f.runs {
		names = append(names, name)
	}
	f.mu.Unlock()
	now := f.now()
	for _, name := range names {
		var c Created
		rec, err := s.Get(ctx, object.Key{APIVersion: kinds.APIVersion, Kind: kinds.Run, Namespace: object.DefaultNamespace, Name: name})
		if err == nil {
			c, err = Decode(rec)
		}
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("sweep followed logs: %w", err)
		}
		if err == nil && (!c.Status.Phase.Final() || now.Before(finishedAt(c, now).Add(FollowedFor))) {
			continue
		}
		f.mu.Lock()
		delete(f.runs, name)
		f.mu.Unlock()
	}
	return nil
}
