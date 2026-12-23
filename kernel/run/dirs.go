package run

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/up1x/up1x/kernel/files"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/store"
)

// copyDirs writes a read-only copy of the snapshot of each folder that the
// target rec holds into the TMPDIR of the program of inst, and returns
// their paths by the path of the folder, and a function that removes them.
// It works through a Root of the TMPDIR, which the plugin may change, so
// that a kernel that runs as root writes nowhere else.
//
// shortcut: every invoke and plan of the target gets the copies, those of
// actions that never read them included; make them on demand once that
// costs too much.
func (iv *Invoker) copyDirs(ctx context.Context, rec store.Record, inst *plugin.Instance) (map[string]string, func(), error) {
	prefix := files.FormatDir + ":"
	var keys []string
	for _, key := range slices.Sorted(maps.Keys(rec.Files)) {
		if strings.HasPrefix(key, prefix) && rec.Files[key] != nil {
			keys = append(keys, key)
		}
	}
	if len(keys) == 0 {
		return nil, func() {}, nil
	}
	tmp := ""
	if p := inst.Process(); p != nil {
		tmp = p.Tmp
	}
	return iv.copyDirsTo(ctx, rec, keys, tmp)
}

// copyDirsTo is copyDirs for the folders of rec under keys, into tmp.
func (iv *Invoker) copyDirsTo(ctx context.Context, rec store.Record, keys []string, tmp string) (map[string]string, func(), error) {
	prefix := files.FormatDir + ":"
	if tmp == "" {
		return nil, func() {}, errors.New("copy folders: the plugin has no TMPDIR")
	}
	parent, err := os.OpenRoot(tmp)
	if err != nil {
		return nil, func() {}, fmt.Errorf("copy folders: %w", err)
	}
	var made []string
	cleanup := func() {
		for _, name := range made {
			_ = files.RemoveCopy(parent, name)
		}
		_ = parent.Close()
	}
	dirs := map[string]string{}
	for _, key := range keys {
		v, _ := rec.Files[key].(map[string]any)
		digest, _ := v["digest"].(string)
		name, sub, err := files.MakeCopy(parent)
		if err != nil {
			cleanup()
			return nil, func() {}, err
		}
		made = append(made, name)
		err = files.Extract(bufio.NewReaderSize(&blobReader{ctx: ctx, s: iv.opts.Store, digest: digest}, 1<<20), sub)
		if err = errors.Join(err, sub.Close()); err != nil {
			cleanup()
			return nil, func() {}, fmt.Errorf("copy folder %s: %w", strings.TrimPrefix(key, prefix), err)
		}
		dirs[strings.TrimPrefix(key, prefix)] = filepath.Join(tmp, name)
	}
	return dirs, cleanup, nil
}

// blobReader reads the blob with digest from the store, in parts.
type blobReader struct {
	ctx    context.Context //nolint:containedctx // bounds the reads of one Extract
	s      *store.Store
	digest string
	offset int64
}

func (r *blobReader) Read(p []byte) (int, error) {
	data, err := r.s.GetBlob(r.ctx, r.digest, r.offset, int64(min(len(p), store.MaxBlobRead)))
	if err != nil {
		return 0, err
	}
	if len(data) == 0 && len(p) > 0 {
		return 0, io.EOF
	}
	r.offset += int64(len(data))
	return copy(p, data), nil
}
