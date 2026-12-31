package store_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/store"
)

func TestTheFoldersOfObjectsThatHoldSomething(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if got := store.ObjectFolders(dir); len(got) != 0 {
		t.Fatalf("ObjectFolders of a store without any = %v", got)
	}
	at := func(parts ...string) string {
		return filepath.Join(append([]string{store.ObjectsDir(dir)}, parts...)...)
	}
	for path, content := range map[string]string{at("jobs.example.com", "shop", "deep", "state"): "12345", at("jobs.example.com", "shop", "list"): "123", at("jobs.example.com", "stray"): "1"} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{at("jobs.example.com", "empty"), at("sites.example.com"), at("jobs.example.com", "folders", "alone")} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	want := []store.ObjectFolder{{Path: at("jobs.example.com", "folders")}, {Path: at("jobs.example.com", "shop"), Size: 8}, {Path: at("jobs.example.com", "stray"), Size: 1}}
	if diff := cmp.Diff(want, store.ObjectFolders(dir)); diff != "" {
		t.Errorf("ObjectFolders (-want +got):\n%s", diff)
	}
}
