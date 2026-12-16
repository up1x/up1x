package run

import (
	"bytes"
	"os"
	"testing"

	"github.com/up1x/up1x/kernel/files"
	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/store"
)

func TestFailedCopiesOfFoldersLeaveNothingBehind(t *testing.T) {
	t.Parallel()
	st := kerneltest.Store(t, store.Options{})
	iv := NewInvoker(InvokerOptions{Store: st})
	var notTar store.Blob
	if err := st.Tx(t.Context(), func(tx *store.Tx) error {
		var err error
		notTar, err = tx.PutBlob(t.Context(), bytes.NewReader(bytes.Repeat([]byte("not a tar archive "), 100)))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	key := files.Key(files.FormatDir, "site")
	rec := store.Record{Files: map[string]any{key: map[string]any{"digest": notTar.Digest}}}
	if _, _, err := iv.copyDirsTo(t.Context(), rec, []string{key}, ""); err == nil {
		t.Error("a plugin without a TMPDIR got copies")
	}
	tmp := t.TempDir()
	if _, _, err := iv.copyDirsTo(t.Context(), rec, []string{key}, tmp); err == nil {
		t.Fatal("a snapshot that is no tar archive was copied")
	}
	if left, _ := os.ReadDir(tmp); len(left) != 0 {
		t.Errorf("a failed copy left %v", left)
	}
}
