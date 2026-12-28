package events

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"time"

	"github.com/up1x/up1x/sdk"
)

// The types of the events of the sources.
const (
	typeCron = "dev.up1x.events.cron"
	typeFile = "dev.up1x.events.file"
	typePoll = "dev.up1x.events.poll"
	typeHook = "dev.up1x.events.webhook"
)

// source is a Source that runs: where it emits, and its cursor.
type source struct {
	k   kernel
	ref sdk.ObjectRef
	// uid is the uid of the Source: a Source deleted and made again under
	// the same name gives other ids.
	uid    string
	cursor string
	// of is the digest of the fields of the spec that say what the source
	// watches, kept beside the cursor.
	of string
}

// cursorOf returns the digest of the fields of spec that say what a source
// watches: its type, path and url.
func cursorOf(spec map[string]any) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%v\x00%v\x00%v", spec["type"], spec["path"], spec["url"]))
	return hex.EncodeToString(sum[:16])
}

// id returns the id of the event of the happening named key.
func (s *source) id(key string) string { return s.uid + "/" + key }

// emit adds the event of type typ with id and data to the event log, and
// then keeps cursor as the cursor of the source. An event emitted again
// after the cursor was lost has the same id, so the kernel keeps it once.
func (s *source) emit(ctx context.Context, typ, id string, at time.Time, data map[string]any, cursor string) error {
	ev := map[string]any{
		"specversion": "1.0", "source": s.ref.Name, "id": id, "type": typ,
		"time": at.UTC().Format(time.RFC3339Nano), "datacontenttype": "application/json", "data": data,
	}
	if err := s.k.EmitEvent(ctx, ev); err != nil {
		return fmt.Errorf("emit %s: %w", id, err)
	}
	return s.keep(ctx, cursor)
}

// keep writes cursor as the cursor of the source.
func (s *source) keep(ctx context.Context, cursor string) error {
	if _, err := s.k.SetStatus(ctx, s.ref, map[string]any{"cursor": cursor, "cursorOf": s.of}); err != nil {
		return fmt.Errorf("keep the cursor: %w", err)
	}
	s.cursor = cursor
	return nil
}

// warn tells the log of the plugin about a step of the source that failed
// and is tried again.
func (s *source) warn(err error) {
	fmt.Fprintf(os.Stderr, "source %s: %v\n", s.ref.Name, err)
}

// sleep waits d, and reports false once ctx is done.
func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// interval returns the interval of spec, or def.
func interval(spec map[string]any, def time.Duration) time.Duration {
	s, _ := spec["interval"].(string)
	if d, err := time.ParseDuration(s); err == nil {
		return d
	}
	return def
}
