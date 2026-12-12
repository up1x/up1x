package atomicfile_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/up1x/up1x/kernel/internal/atomicfile"
)

func TestWriteReplacesFileAndLeavesNoTemporaryFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "target")
	if err := os.WriteFile(outside, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "f.yaml"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "link.yaml")); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	for _, name := range []string{"f.yaml", "link.yaml"} {
		if err := atomicfile.Write(root, name, []byte("new"), 0o644); err != nil {
			t.Fatalf("Write(%s): %v", name, err)
		}
		info, err := os.Lstat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if !info.Mode().IsRegular() || info.Mode().Perm() != 0o644 {
			t.Errorf("%s: mode %v, want a regular file with mode 0644", name, info.Mode())
		}
		if data, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(data) != "new" {
			t.Errorf("%s: content %q, %v; want new", name, data, err)
		}
	}
	if data, err := os.ReadFile(outside); err != nil || string(data) != "outside" {
		t.Errorf("the file a replaced link led to holds %q, %v; want it untouched", data, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 2 {
		t.Errorf("folder holds %v, %v; want only the two files", entries, err)
	}
}
