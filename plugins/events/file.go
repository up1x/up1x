package events

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"time"
)

// absent is the state of a file that is not there.
const absent = "absent"

// fileState returns the state of the file at path: <modification
// time>/<size>, or absent when there is none.
func fileState(path string) (state string, info fs.FileInfo, err error) {
	info, err = os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return absent, nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	return info.ModTime().UTC().Format(time.RFC3339Nano) + "/" + strconv.FormatInt(info.Size(), 10), info, nil
}

// runFile emits an event each time the file of spec changes, as seen every
// interval: it is created, modified or deleted. The cursor is <number of
// changes>/<state>; the id of an event is the uid of the Source and the
// cursor after the change, so the same change gets the same id after a
// restart and no two changes share one. The first start only notes the
// file.
func runFile(ctx context.Context, s *source, spec map[string]any) error {
	path, _ := spec["path"].(string)
	every := interval(spec, time.Second)
	for {
		if err := fileStep(ctx, s, path); err != nil {
			s.warn(err)
		}
		if !sleep(ctx, every) {
			return nil
		}
	}
}

// fileStep emits the change of the file since the cursor, if any. Without
// a cursor it only notes the file.
func fileStep(ctx context.Context, s *source, path string) error {
	state, info, err := fileState(path)
	if err != nil {
		return err
	}
	if s.cursor == "" {
		return s.keep(ctx, "0/"+state)
	}
	n, prev, _ := strings.Cut(s.cursor, "/")
	if state == prev {
		return nil
	}
	count, _ := strconv.Atoi(n)
	cur := strconv.Itoa(count+1) + "/" + state
	data := map[string]any{"path": path}
	at := time.Now()
	switch {
	case info == nil:
		data["op"] = "deleted"
	case prev == absent:
		data["op"] = "created"
	default:
		data["op"] = "modified"
	}
	if info != nil {
		at = info.ModTime()
		data["size"] = info.Size()
		data["modTime"] = at.UTC().Format(time.RFC3339Nano)
	}
	return s.emit(ctx, typeFile, s.id(cur), at, data, cur)
}
