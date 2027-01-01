package files_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/files"
	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/store"
)

// workspace makes a workspace folder holding content by slash path, and a
// store for it.
func workspace(t *testing.T, content map[string]string) (string, *store.Store) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "ws")
	write(t, dir, content)
	return dir, kerneltest.Store(t, store.Options{Workspace: dir})
}

func write(t *testing.T, dir string, content map[string]string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for p, c := range content {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func read(t *testing.T, st *store.Store, format, p string) (map[string]any, error) {
	t.Helper()
	var out map[string]any
	var readErr error
	err := st.Tx(t.Context(), func(tx *store.Tx) error {
		r := &files.Reader{Dir: tx.Workspace(), Tx: tx}
		out, readErr = r.Read(t.Context(), format, p)
		if _, ok := errors.AsType[files.RefusedError](readErr); ok || readErr == nil {
			return nil
		}
		return readErr
	})
	if err != nil {
		t.Fatal(err)
	}
	return out, readErr
}

func wantRefusal(t *testing.T, what string, err error, text string) {
	t.Helper()
	rf, ok := errors.AsType[files.RefusedError](err)
	if !ok || !strings.Contains(rf.Error(), text) {
		t.Errorf("%s: %v, want a refusal with %q", what, err, text)
	}
}

// snapshot returns the files of the snapshot of the folder p by name.
func snapshot(t *testing.T, st *store.Store, p string) (map[string]string, map[string]any) {
	t.Helper()
	v, err := read(t, st, files.FormatDir, p)
	if err != nil {
		t.Fatal(err)
	}
	return extract(t, st, v["digest"].(string)), v
}

func extract(t *testing.T, st *store.Store, digest string) map[string]string {
	t.Helper()
	data, err := st.GetBlob(t.Context(), digest, 0, store.MaxBlobRead)
	if err != nil {
		t.Fatal(err)
	}
	dir := copyOf(t, data)
	out := map[string]string{}
	if err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		rel, _ := filepath.Rel(dir, p)
		out[filepath.ToSlash(rel)] = string(b)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

// copyOf extracts the snapshot data into a new copy and returns its path.
func copyOf(t *testing.T, data []byte) string {
	t.Helper()
	parentDir := t.TempDir()
	parent, err := os.OpenRoot(parentDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = parent.Close() })
	name, sub, err := files.MakeCopy(parent)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = files.RemoveCopy(parent, name) })
	if err := errors.Join(files.Extract(bytes.NewReader(data), sub), sub.Close()); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(parentDir, name)
}

func TestAFileIsKeptAsABlobOfItsContent(t *testing.T) {
	t.Parallel()
	_, st := workspace(t, map[string]string{"conf/app.ini": "port=80\n"})
	v, err := read(t, st, files.FormatFile, "conf/app.ini")
	if err != nil {
		t.Fatal(err)
	}
	if v["path"] != "conf/app.ini" || v["size"] != json.Number("8") {
		t.Errorf("value = %v", v)
	}
	data, err := st.GetBlob(t.Context(), v["digest"].(string), 0, 100)
	if err != nil || string(data) != "port=80\n" {
		t.Errorf("blob = %q, %v", data, err)
	}
}

func TestAPathOutOfTheWorkspaceIsRefused(t *testing.T) {
	t.Parallel()
	dir, st := workspace(t, map[string]string{"site/index.html": "hi"})
	outside := filepath.Join(filepath.Dir(dir), "luar")
	write(t, outside, map[string]string{"secret": "s"})
	for name, target := range map[string]string{
		"link":           filepath.Join(outside, "secret"),
		"linkdir":        outside,
		"site/leak":      filepath.Join(outside, "secret"),
		"site/../escape": "",
	} {
		if target != "" {
			if err := os.Symlink(target, filepath.Join(dir, filepath.FromSlash(name))); err != nil {
				t.Fatal(err)
			}
		}
	}
	_, err := read(t, st, files.FormatFile, "../luar/secret")
	wantRefusal(t, "../luar", err, "leads out of the workspace")
	_, err = read(t, st, files.FormatFile, "link")
	wantRefusal(t, "a link to a file outside", err, "leads out of the workspace through a symbolic link")
	_, err = read(t, st, files.FormatDir, "linkdir")
	wantRefusal(t, "a link to a folder outside", err, "leads out of the workspace through a symbolic link")
	_, err = read(t, st, files.FormatDir, "site")
	wantRefusal(t, "a link inside a folder to a file outside", err, "site/leak leads out of the workspace")
}

func TestAFileOrAFolderAboveItsBoundIsRefused(t *testing.T) {
	t.Parallel()
	dir, st := workspace(t, nil)
	f, err := os.Create(filepath.Join(dir, "big"))
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(f.Truncate(65<<20), f.Close()); err != nil {
		t.Fatal(err)
	}
	_, err = read(t, st, files.FormatFile, "big")
	wantRefusal(t, "a file of 65 MiB", err, "at most 67108864 (64 MiB)")

	many := map[string]string{}
	for i := range files.MaxDirFiles + 1 {
		many[fmt.Sprintf("many/f%05d", i)] = ""
	}
	write(t, dir, many)
	_, err = read(t, st, files.FormatDir, "many")
	wantRefusal(t, "a folder of 10001 files", err, "a folder may hold at most 10000")
	// Files that are ignored do not count; the ignore file itself does.
	write(t, dir, map[string]string{"many/.up1xignore": "f0000[01]\n"})
	if v, err := read(t, st, files.FormatDir, "many"); err != nil || v["files"] != json.Number(strconv.Itoa(files.MaxDirFiles)) {
		t.Errorf("with one file ignored: %v, %v", v, err)
	}
}

func TestIgnoredFilesAreLeftOutOfTheSnapshot(t *testing.T) {
	t.Parallel()
	_, st := workspace(t, map[string]string{
		".gitignore":            "*.log\n/site/drafts/\n",
		"site/.gitignore":       "tmp\n!keep.log\n",
		"site/.up1xignore":      "secret.txt\n",
		"site/index.html":       "home",
		"site/a.log":            "log",
		"site/keep.log":         "kept",
		"site/secret.txt":       "s",
		"site/tmp/x":            "x",
		"site/drafts/d.html":    "d",
		"site/sub/page.html":    "page",
		"site/sub/tmp":          "a file named tmp",
		"site/.git/HEAD":        "ref",
		"site/deep/x/y/z.html":  "z",
		"site/deep/.gitignore":  "x/**/z.html\n",
		"site/deep/x/y/kept.md": "md",
	})
	got, v := snapshot(t, st, "site")
	want := map[string]string{
		".gitignore":       "tmp\n!keep.log\n",
		".up1xignore":      "secret.txt\n",
		"index.html":       "home",
		"keep.log":         "kept",
		"sub/page.html":    "page",
		"deep/.gitignore":  "x/**/z.html\n",
		"deep/x/y/kept.md": "md",
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("snapshot (-want +got):\n%s", diff)
	}
	if v["files"] != json.Number(strconv.Itoa(len(want))) {
		t.Errorf("files = %v, want %d", v["files"], len(want))
	}
}

func TestAFolderThatIsNamedIsTakenThoughAFileAboveIgnoresIt(t *testing.T) {
	t.Parallel()
	built := map[string]string{"a.js": "a", "a.js.map": "map", "sub/b.js": "b", "sub/deep/c.js": "c"}
	noMaps := map[string]string{"a.js": "a", "sub/b.js": "b", "sub/deep/c.js": "c"}
	tests := map[string]struct {
		// ignore is the .gitignore at the root, and folder the one that is named.
		ignore, folder string
		content, want  map[string]string
	}{
		"dist/":                            {ignore: "dist/\n", want: built},
		"dist":                             {ignore: "dist\n", want: built},
		"dist/*":                           {ignore: "dist/*\n", want: built},
		"dist/**":                          {ignore: "dist/**\n", want: built},
		"dist/**/*":                        {ignore: "dist/**/*\n", want: built},
		"/dist/*":                          {ignore: "/dist/*\n", want: built},
		"**/dist/**":                       {ignore: "**/dist/**\n", want: built},
		"all but a few":                    {ignore: "*\n!*.md\n", want: map[string]string{}},
		"with a pattern for what is in it": {ignore: "dist/*\n*.map\n", want: noMaps},
		"with a pattern for a path in it":  {ignore: "dist/*\ndist/sub/\n", want: map[string]string{"a.js": "a", "a.js.map": "map"}},
		"one for the folders in it alone":  {ignore: "dist/*/\n", want: map[string]string{"a.js": "a", "a.js.map": "map"}},
		"a list of what is taken": {
			ignore: "*\n!*/\n!*.ts\n", content: map[string]string{"dist/a.ts": "a", "dist/.env": "TOKEN=x", "dist/db.sqlite": "db"},
			want: map[string]string{"a.ts": "a"},
		},
		"a pattern for many names": {
			ignore: "d*\n", content: map[string]string{"dist/a.js": "a", "dist/db.sqlite": "db"}, want: map[string]string{"a.js": "a"},
		},
		"one for all of many folders": {ignore: "dist*/**\n", want: map[string]string{}},
		"a folder in one that is ignored": {
			ignore: "build/**\n", folder: "build/dist",
			content: map[string]string{"build/dist/a.js": "a", "build/other.js": "o"}, want: map[string]string{"a.js": "a"},
		},
		"patterns that say nothing of the folder": {
			ignore: ".env\nnode_modules/\n", folder: "app",
			content: map[string]string{"app/main.js": "m", "app/.env": "TOKEN=x", "app/node_modules/x/i.js": "i"},
			want:    map[string]string{"main.js": "m"},
		},
		"a path within the folder": {
			ignore: "/site/drafts/\n", folder: "site",
			content: map[string]string{"site/index.html": "home", "site/drafts/d.html": "d"}, want: map[string]string{"index.html": "home"},
		},
		"an ignore file in the folder": {
			content: map[string]string{"dist/a.js": "a", "dist/.gitignore": "*\n"}, want: map[string]string{},
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			content, folder := map[string]string{}, "dist"
			if tt.folder != "" {
				folder = tt.folder
			}
			if tt.ignore != "" {
				content[".gitignore"] = tt.ignore
			}
			for p, c := range built {
				if tt.content == nil {
					content["dist/"+p] = c
				}
			}
			maps.Copy(content, tt.content)
			_, st := workspace(t, content)
			got, _ := snapshot(t, st, folder)
			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("snapshot (-want +got):\n%s", diff)
			}
		})
	}
}

func TestTheDigestOfASnapshotFollowsItsContentAlone(t *testing.T) {
	t.Parallel()
	dir, st := workspace(t, map[string]string{".up1xignore": "*.tmp\n", "site/a": "one", "site/b.tmp": "x"})
	digest := func() string {
		v, err := read(t, st, files.FormatDir, "site")
		if err != nil {
			t.Fatal(err)
		}
		return v["digest"].(string)
	}
	first := digest()
	write(t, dir, map[string]string{"site/b.tmp": "changed"})
	if d := digest(); d != first {
		t.Error("changing an ignored file changed the digest")
	}
	write(t, dir, map[string]string{"site/a": "onf"})
	if d := digest(); d == first {
		t.Error("changing one byte left the digest as it was")
	}
}

func TestACopyOfASnapshotCannotBeWrittenAndGoesWhenSwept(t *testing.T) {
	t.Parallel()
	dir, st := workspace(t, map[string]string{"site/a/b.txt": "b"})
	if err := os.Chmod(filepath.Join(dir, "site/a/b.txt"), 0o755); err != nil {
		t.Fatal(err)
	}
	v, err := read(t, st, files.FormatDir, "site")
	if err != nil {
		t.Fatal(err)
	}
	data, err := st.GetBlob(t.Context(), v["digest"].(string), 0, store.MaxBlobRead)
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	parent, err := os.OpenRoot(tmp)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = parent.Close() }()
	name, sub, err := files.MakeCopy(parent)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(files.Extract(bytes.NewReader(data), sub), sub.Close()); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(tmp, name)
	info, err := os.Stat(filepath.Join(out, "a/b.txt"))
	if err != nil || info.Mode().Perm() != 0o555 {
		t.Errorf("an executable file: %v, %v", info, err)
	}
	if err := os.WriteFile(filepath.Join(out, "a/b.txt"), []byte("x"), 0o600); err == nil {
		t.Error("a file of the copy was written")
	}
	for _, d := range []string{out, filepath.Join(out, "a")} {
		if err := os.WriteFile(filepath.Join(d, "new"), []byte("x"), 0o600); err == nil {
			t.Errorf("a new file was written in %s", d)
		}
	}
	if err := os.RemoveAll(out); err == nil {
		t.Error("the copy was removed as it is")
	}
	// A kernel that stops during an invoke leaves its copies; the next start
	// of the plugin sweeps them, and nothing else.
	if err := os.WriteFile(filepath.Join(tmp, "mine"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := files.Sweep(tmp); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(out); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the copy is still there: %v", err)
	}
	if _, err := os.Stat(filepath.Join(tmp, "mine")); err != nil {
		t.Errorf("the sweep removed a file of the plugin: %v", err)
	}
}

func TestGitAndTheUp1xFolderAreNeverRead(t *testing.T) {
	t.Parallel()
	dir, st := workspace(t, map[string]string{".up1x/workspace-id": "id", ".git/config": "c", "site/.git/HEAD": "h", "site/a": "a"})
	if err := os.Symlink("../.up1x/workspace-id", filepath.Join(dir, "site/id")); err != nil {
		t.Fatal(err)
	}
	for format, p := range map[string]string{
		files.FormatFile + " " + ".up1x/workspace-id": ".up1x/workspace-id",
		files.FormatFile + " " + ".git/config":        ".git/config",
		files.FormatFile + " " + "site/.git/HEAD":     "site/.git/HEAD",
		files.FormatDir + " " + ".git":                ".git",
		files.FormatDir + " " + "site":                "site",
	} {
		_, err := read(t, st, strings.Fields(format)[0], p)
		wantRefusal(t, format, err, "never read")
	}
}

func TestSymbolicLinksInAFolder(t *testing.T) {
	t.Parallel()
	dir, st := workspace(t, map[string]string{"shared/x.css": "x", "lib/m.js": "m", "site/index.html": "i"})
	link := func(target, name string) {
		t.Helper()
		if err := os.Symlink(target, filepath.Join(dir, filepath.FromSlash(name))); err != nil {
			t.Fatal(err)
		}
	}
	link("../shared/x.css", "site/x.css")
	got, _ := snapshot(t, st, "site")
	if diff := cmp.Diff(map[string]string{"index.html": "i", "x.css": "x"}, got); diff != "" {
		t.Errorf("a link to a file in the workspace (-want +got):\n%s", diff)
	}
	link("../lib", "site/node_modules")
	_, err := read(t, st, files.FormatDir, "site")
	wantRefusal(t, "a link to a folder", err, "site/node_modules is a symbolic link to a folder")
	write(t, dir, map[string]string{"site/.gitignore": "node_modules/\n"})
	if got, _ := snapshot(t, st, "site"); len(got) != 3 {
		t.Errorf("with the link to a folder ignored: %v", got)
	}
}

func TestAFIFOIsRefusedWithoutWaitingForIt(t *testing.T) {
	t.Parallel()
	dir, st := workspace(t, map[string]string{"site/a": "a"})
	for _, p := range []string{"page", "site/pipe"} {
		if err := syscall.Mkfifo(filepath.Join(dir, filepath.FromSlash(p)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_, err := read(t, st, files.FormatFile, "page")
	wantRefusal(t, "a FIFO as a file", err, "page is not a file")
	_, err = read(t, st, files.FormatDir, "site")
	wantRefusal(t, "a FIFO in a folder", err, "site/pipe is not a file or a folder")
}

func TestAnIgnoreFileThatCannotBeReadIsRefused(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		make func(p string) error
		want string
	}{
		"a FIFO":    {func(p string) error { return syscall.Mkfifo(p, 0o600) }, "is not a file"},
		"a folder":  {func(p string) error { return os.Mkdir(p, 0o700) }, "is not a file"},
		"too large": {func(p string) error { return os.WriteFile(p, make([]byte, 1<<20+1), 0o600) }, "holds more than 1048576 bytes"},
	} {
		for _, at := range []string{".gitignore", "site/.up1xignore"} {
			t.Run(name+" "+at, func(t *testing.T) {
				t.Parallel()
				dir, st := workspace(t, map[string]string{"site/a": "a"})
				if err := tc.make(filepath.Join(dir, filepath.FromSlash(at))); err != nil {
					t.Fatal(err)
				}
				_, err := read(t, st, files.FormatDir, "site")
				wantRefusal(t, name, err, at+" "+tc.want)
			})
		}
	}
}
