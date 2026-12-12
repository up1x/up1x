//go:build unix

package workspace_test

import (
	"path/filepath"
	"syscall"
	"testing"
)

func TestNamedPipesAreNotOpened(t *testing.T) {
	t.Parallel()
	dir := tree(t, map[string]string{"up1x.yaml": "up1x: 1\nproject: { name: shop }\ninclude: [\"app/*.yaml\"]\n", "app/keep.txt": ""})
	if err := syscall.Mkfifo(filepath.Join(dir, "app", "pipe.yaml"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Reading a named pipe would block until something writes to it.
	list := loadErrors(t, dir)
	wantError(t, list, "app/pipe.yaml", 0, 0, "is not a regular file")
}
