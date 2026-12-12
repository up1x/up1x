//go:build unix

package rootfile_test

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/up1x/up1x/kernel/internal/rootfile"
)

func TestReadOnlyRegularFilesInsideRoot(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	outside := t.TempDir()
	for name, content := range map[string]string{"a.yaml": "a", "sub/b.yaml": "b"} {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(outside, "secret"), []byte("s"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"link": "sub/b.yaml", "escape": filepath.Join(outside, "secret")} {
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	for _, tc := range []struct {
		name, want string
		err        error
	}{
		{"a.yaml", "a", nil},
		{"link", "b", nil},
		{"sub", "", rootfile.ErrFolder},
		{"pipe", "", rootfile.ErrNotRegular},
	} {
		data, err := rootfile.Read(root, tc.name)
		if string(data) != tc.want || !errors.Is(err, tc.err) {
			t.Errorf("Read(%s) = %q, %v; want %q, %v", tc.name, data, err, tc.want, tc.err)
		}
	}
	if _, err := rootfile.Read(root, "escape"); err == nil {
		t.Error("Read followed a symbolic link out of the root")
	}
	if _, err := rootfile.Read(root, "missing"); rootfile.Cause(err) != "no such file or directory" {
		t.Errorf("Cause = %q, want the cause without the path", rootfile.Cause(err))
	}
}
