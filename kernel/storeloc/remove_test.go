package storeloc_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/storeloc"
)

func TestOnlyAStoreFolderOfTheWorkspaceItselfIsRemoved(t *testing.T) {
	pointTo := func(ws, dir string) error {
		return os.WriteFile(filepath.Join(ws, storeloc.MetaFolder, storeloc.StorePathFile), []byte(dir+"\n"), 0o600)
	}
	for name, tc := range map[string]struct {
		change func(l, other *storeloc.Location) error
		want   string
	}{
		"the store of another workspace": {func(l, other *storeloc.Location) error { return pointTo(l.Workspace, other.Dir) }, "not a store folder of this workspace"},
		"a folder that is no store":      {func(l, _ *storeloc.Location) error { return pointTo(l.Workspace, filepath.Dir(l.Workspace)) }, "not a store folder"},
		"a store outside the up1x folder": {func(l, _ *storeloc.Location) error {
			dir := filepath.Join(filepath.Dir(l.Workspace), "stores", l.ID)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return err
			}
			return pointTo(l.Workspace, dir)
		}, "UP1X_HOME"},
		"a link to the store of another workspace": {func(l, other *storeloc.Location) error {
			if err := os.RemoveAll(l.Dir); err != nil {
				return err
			}
			return os.Symlink(other.Dir, l.Dir)
		}, "is not a folder"},
		"the .up1x of another workspace": {func(l, other *storeloc.Location) error {
			meta := filepath.Join(l.Workspace, storeloc.MetaFolder)
			if err := os.RemoveAll(meta); err != nil {
				return err
			}
			return os.Symlink(filepath.Join(other.Workspace, storeloc.MetaFolder), meta)
		}, "is not a folder"},
		"an id that is a path": {func(l, _ *storeloc.Location) error {
			return os.WriteFile(filepath.Join(l.Workspace, storeloc.MetaFolder, storeloc.IDFile), []byte("../shop\n"), 0o600)
		}, "not a version 7 UUID"},
	} {
		t.Run(name, func(t *testing.T) {
			ws, _ := setup(t)
			l, other := find(t, ws), find(t, t.TempDir())
			if got, err := storeloc.Stored(ws); err != nil || len(got) != 1 || *got[0] != *l {
				t.Fatalf("Stored = %v %v, want %v", got, err, l)
			}
			if err := tc.change(l, other); err != nil {
				t.Fatal(err)
			}
			if got, err := storeloc.Stored(ws); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Stored = %v %v, want an error with %q", got, err, tc.want)
			}
		})
	}
}

func TestStoredMakesNothing(t *testing.T) {
	ws, state := setup(t)
	for _, dir := range []string{ws, filepath.Join(ws, "gone")} {
		if got, err := storeloc.Stored(dir); err != nil || len(got) != 0 {
			t.Errorf("Stored(%s) = %v %v, want none", dir, got, err)
		}
	}
	for _, p := range []string{state, filepath.Join(ws, storeloc.MetaFolder)} {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Errorf("Stored made %s: %v", p, err)
		}
	}
}
