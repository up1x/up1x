package storeloc_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/storeloc"
)

// setup returns a new workspace folder and points XDG_STATE_HOME at a new
// state folder.
func setup(t *testing.T) (ws, state string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ws = filepath.Join(base, "work", "shop")
	if err := os.MkdirAll(ws, 0o700); err != nil {
		t.Fatal(err)
	}
	state = filepath.Join(base, "state")
	t.Setenv("XDG_STATE_HOME", state)
	return ws, state
}

func find(t *testing.T, dir string) *storeloc.Location {
	t.Helper()
	l, err := storeloc.Find(dir)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// bind opens the store at l and binds it to its workspace.
func bind(t *testing.T, l *storeloc.Location) (*store.Store, error) {
	t.Helper()
	s, err := store.Open(t.Context(), l.Database(), store.Options{Workspace: l.Workspace})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, l.Bind(t.Context(), s)
}

func mode(t *testing.T, p string) os.FileMode {
	t.Helper()
	info, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}

func TestFindCreatesPrivatePointers(t *testing.T) {
	ws, state := setup(t)
	l := find(t, ws)
	if want := filepath.Join(state, "up1x", "stores", l.ID); l.Dir != want {
		t.Errorf("Dir = %s, want %s", l.Dir, want)
	}
	meta := filepath.Join(ws, ".up1x")
	if m := mode(t, meta); m != 0o700 {
		t.Errorf(".up1x mode = %04o, want 0700", m)
	}
	if m := mode(t, l.Dir); m != 0o700 {
		t.Errorf("store folder mode = %04o, want 0700", m)
	}
	for name, want := range map[string]string{
		".gitignore":   "*\n",
		"workspace-id": l.ID + "\n",
		"store-path":   l.Dir + "\n",
	} {
		data, err := os.ReadFile(filepath.Join(meta, name))
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != want {
			t.Errorf("%s = %q, want %q", name, data, want)
		}
	}
	// Nothing of the store is in the workspace.
	entries, err := os.ReadDir(meta)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 3 {
		t.Errorf(".up1x holds %d files, want only the three pointers", len(entries))
	}
}

func TestFindKeepsStoreWhenStateHomeChanges(t *testing.T) {
	ws, _ := setup(t)
	first := find(t, ws)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	if again := find(t, ws); *again != *first {
		t.Errorf("Find after XDG_STATE_HOME changed = %+v, want %+v", again, first)
	}
}

func TestMovedWorkspaceKeepsItsStore(t *testing.T) {
	ws, _ := setup(t)
	first := find(t, ws)
	s, err := bind(t, first)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(filepath.Dir(ws), "renamed")
	if err := os.Rename(ws, moved); err != nil {
		t.Fatal(err)
	}
	l := find(t, moved)
	if l.ID != first.ID || l.Dir != first.Dir {
		t.Errorf("Find after mv = %+v, want the store of %+v", l, first)
	}
	s, err = bind(t, l)
	if err != nil {
		t.Fatalf("Bind after mv: %v", err)
	}
	if s.Workspace() != moved {
		t.Errorf("recorded workspace = %s, want %s", s.Workspace(), moved)
	}
}

func TestCopiedWorkspaceIsRefused(t *testing.T) {
	ws, _ := setup(t)
	l := find(t, ws)
	if _, err := bind(t, l); err != nil {
		t.Fatal(err)
	}
	copied := filepath.Join(filepath.Dir(ws), "copy")
	if err := os.CopyFS(copied, os.DirFS(ws)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(copied, ".up1x"), 0o700); err != nil {
		t.Fatal(err)
	}
	c := find(t, copied)
	if c.ID != l.ID {
		t.Fatalf("copy id = %s, want %s", c.ID, l.ID)
	}
	s, err := store.Open(t.Context(), c.Database(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	err = c.Bind(t.Context(), s)
	if _, ok := errors.AsType[*storeloc.CopiedError](err); !ok {
		t.Fatalf("Bind of the copy = %v, want *CopiedError", err)
	}
	for _, want := range []string{"up1x store relink", "up1x store fork"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %s", err, want)
		}
	}
	if s.Workspace() != ws {
		t.Errorf("recorded workspace = %s, want it kept at %s", s.Workspace(), ws)
	}
}

func TestMissingGitignoreIsWrittenAgain(t *testing.T) {
	ws, _ := setup(t)
	find(t, ws)
	ignore := filepath.Join(ws, ".up1x", ".gitignore")
	if err := os.Remove(ignore); err != nil {
		t.Fatal(err)
	}
	find(t, ws)
	if data, err := os.ReadFile(ignore); err != nil || string(data) != "*\n" {
		t.Errorf(".gitignore = %q, %v; want it written again", data, err)
	}
}

func TestSameFolderUnderAnotherPathIsAMove(t *testing.T) {
	ws, _ := setup(t)
	l := find(t, ws)
	if _, err := bind(t, l); err != nil {
		t.Fatal(err)
	}
	// A link stands for another spelling of the same folder.
	link := filepath.Join(filepath.Dir(ws), "link")
	if err := os.Symlink(ws, link); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(t.Context(), l.Database(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	other := *l
	other.Workspace = link
	if err := other.Bind(t.Context(), s); err != nil {
		t.Errorf("Bind of the same folder = %v, want it treated as a move", err)
	}
}

func TestFreshCloneGetsNewStore(t *testing.T) {
	ws, _ := setup(t)
	first := find(t, ws)
	// git clean -fdx, or a fresh clone, removes the meta folder.
	if err := os.RemoveAll(filepath.Join(ws, ".up1x")); err != nil {
		t.Fatal(err)
	}
	again := find(t, ws)
	if again.ID == first.ID || again.Dir == first.Dir {
		t.Errorf("Find after the meta folder went = %+v, want a new store apart from %+v", again, first)
	}
	if _, err := os.Stat(first.Dir); err != nil {
		t.Errorf("the old store folder is gone: %v", err)
	}
}

func TestFindRejects(t *testing.T) {
	t.Run("meta folder open to others", func(t *testing.T) {
		ws, _ := setup(t)
		if err := os.Mkdir(filepath.Join(ws, ".up1x"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(ws, ".up1x"), 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := storeloc.Find(ws); err == nil || !strings.Contains(err.Error(), "chmod 700") {
			t.Errorf("err = %v, want a hint to chmod 700", err)
		}
	})
	t.Run("missing store folder", func(t *testing.T) {
		ws, _ := setup(t)
		l := find(t, ws)
		if err := os.Remove(l.Dir); err != nil {
			t.Fatal(err)
		}
		if _, err := storeloc.Find(ws); err == nil || !strings.Contains(err.Error(), "missing") {
			t.Errorf("err = %v, want the store folder named missing", err)
		}
	})
	for name, path := range map[string]func(l *storeloc.Location) string{
		"store path of another folder": func(l *storeloc.Location) string { return filepath.Dir(l.Dir) },
		"store path of another store": func(l *storeloc.Location) string {
			return filepath.Join(filepath.Dir(l.Dir), "0190a5b2-7c3e-7d4f-8a1b-2c3d4e5f6a7b")
		},
	} {
		t.Run(name, func(t *testing.T) {
			ws, _ := setup(t)
			l := find(t, ws)
			if err := os.WriteFile(filepath.Join(ws, ".up1x", "store-path"), []byte(path(l)+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := storeloc.Find(ws); err == nil || !strings.Contains(err.Error(), "not a store folder") {
				t.Errorf("err = %v, want a refusal of a folder that is not the store of this workspace", err)
			}
		})
	}
	t.Run("relative store path", func(t *testing.T) {
		ws, _ := setup(t)
		find(t, ws)
		if err := os.WriteFile(filepath.Join(ws, ".up1x", "store-path"), []byte("stores/x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := storeloc.Find(ws); err == nil || !strings.Contains(err.Error(), "absolute") {
			t.Errorf("err = %v, want a refusal of a relative path", err)
		}
	})
}

func TestTheFirstCommandsOfAWorkspaceThatRunAtOnceShareOneStore(t *testing.T) {
	ws, state := setup(t)
	const n = 16
	var found [n]*storeloc.Location
	var errs [n]error
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() { found[i], errs[i] = storeloc.Find(ws) })
	}
	wg.Wait()
	for i := range n {
		if errs[i] != nil {
			t.Fatal(errs[i])
		}
		if *found[i] != *found[0] {
			t.Errorf("one command found %+v, another %+v", found[i], found[0])
		}
	}
	stores, err := os.ReadDir(filepath.Join(state, "up1x", "stores"))
	if err != nil || len(stores) != 1 {
		t.Errorf("the state folder holds the stores %v, %v; want one", stores, err)
	}
}
