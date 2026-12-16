package files

import (
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/store"
)

func TestContentThatIsNotWhatWasHashedIsRefused(t *testing.T) {
	t.Parallel()
	st, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "store.db"), store.Options{Workspace: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	var keepErr error
	if err := st.Tx(t.Context(), func(tx *store.Tx) error {
		r := &Reader{Tx: tx}
		keepErr = r.keep(t.Context(), "sha256:"+strings.Repeat("0", 64), "page", func(w io.Writer) error {
			_, err := io.WriteString(w, "changed since it was hashed")
			return err
		})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if rf, ok := errors.AsType[RefusedError](keepErr); !ok || !strings.Contains(rf.Error(), "page changed while it was read") {
		t.Errorf("keep = %v, want a refusal", keepErr)
	}
}
