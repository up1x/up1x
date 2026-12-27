package workspace_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/userconfig"
	"github.com/up1x/up1x/kernel/workspace"
)

const project = "up1x: 1\nproject: { name: demo }\n"

// homeTree makes the files under a new home folder, with the given content, and
// returns the home folder, with symbolic links resolved.
func homeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv(userconfig.EnvHome, "")
	t.Setenv(workspace.EnvFile, "")
	for name, content := range files {
		p := filepath.Join(home, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return home
}

func TestFindSearchesUpward(t *testing.T) {
	home := homeTree(t, map[string]string{"repo/up1x.yml": project, "repo/a/b/x": ""})
	e, err := workspace.Find(workspace.Query{Dir: filepath.Join(home, "repo/a/b")})
	if err != nil {
		t.Fatal(err)
	}
	if want := (workspace.Entry{Dir: filepath.Join(home, "repo"), Name: "up1x.yml"}); e != want {
		t.Errorf("Find = %+v, want %+v", e, want)
	}
}

func TestFindWithoutEntrySuggestsGlobal(t *testing.T) {
	home := homeTree(t, map[string]string{"repo/a/x": ""})
	_, err := workspace.Find(workspace.Query{Dir: filepath.Join(home, "repo/a")})
	if !errors.Is(err, workspace.ErrNoEntry) {
		t.Fatalf("err = %v, want ErrNoEntry", err)
	}
	if !strings.Contains(err.Error(), "-g") || !strings.Contains(err.Error(), "home folder") {
		t.Errorf("err = %v, want a hint to -g and the reason the search stopped", err)
	}
}

func TestTheHomeFolderIsNeverAWorkspace(t *testing.T) {
	home := homeTree(t, map[string]string{"up1x.yaml": project, "a/b/x": "", "repo/up1x.yaml": project})
	link := filepath.Join(home, "link")
	if err := os.Symlink(home, link); err != nil {
		t.Fatal(err)
	}
	for _, q := range []workspace.Query{
		{Dir: home},
		{Dir: link},
		{Dir: filepath.Join(home, "a/b")},
		{Dir: filepath.Join(home, "a"), File: "../up1x.yaml"},
		{Dir: home, File: "up1x.yaml"},
	} {
		if e, err := workspace.Find(q); err == nil || !strings.Contains(err.Error(), "-g") {
			t.Errorf("Find(%+v) = %+v, %v; want a refusal that names -g", q, e, err)
		}
	}
	t.Setenv(workspace.EnvFile, filepath.Join(home, "up1x.yaml"))
	if e, err := workspace.Find(workspace.Query{Dir: filepath.Join(home, "a")}); err == nil || !strings.Contains(err.Error(), "-g") {
		t.Errorf("Find with UP1X_FILE = %+v, %v; want a refusal that names -g", e, err)
	}
	// A folder below the home folder may be named from there.
	if _, err := workspace.Find(workspace.Query{Dir: home, File: "repo/up1x.yaml"}); err != nil {
		t.Error(err)
	}
	if file, _, err := workspace.Create(home+"/.", []byte(project)); err == nil || !strings.Contains(err.Error(), "-g") {
		t.Errorf("Create = %q, %v; want a refusal that names -g", file, err)
	}
}

func TestTheHomeFolderIsNoWorkspaceBehindALinkEither(t *testing.T) {
	home := homeTree(t, map[string]string{"up1x.yaml": project, ".up1x/projects/x": ""})
	for link, q := range map[string]workspace.Query{
		".up1x/global":        {Dir: "/", Global: true},
		".up1x/projects/home": {Dir: "/", Project: "home"},
	} {
		if err := os.Symlink(home, filepath.Join(home, link)); err != nil {
			t.Fatal(err)
		}
		if e, err := workspace.Find(q); err == nil || !strings.Contains(err.Error(), "never a workspace") {
			t.Errorf("Find(%+v) = %+v, %v; want a refusal of the home folder", q, e, err)
		}
	}
}

func TestFindStopsAtHome(t *testing.T) {
	// An entry file above the home folder is never found.
	home := homeTree(t, map[string]string{"user/repo/x": ""})
	if err := os.WriteFile(filepath.Join(home, "up1x.yaml"), []byte(project), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", filepath.Join(home, "user"))
	_, err := workspace.Find(workspace.Query{Dir: filepath.Join(home, "user/repo")})
	if !errors.Is(err, workspace.ErrNoEntry) {
		t.Fatalf("err = %v, want ErrNoEntry", err)
	}
}

func TestFindStopsBeforeFolderOfAnotherUser(t *testing.T) {
	home := homeTree(t, map[string]string{"shared/up1x.yaml": project, "shared/mine/x": ""})
	other := filepath.Join(home, "shared")
	defer workspace.SetOwner(func(p string) int64 {
		if p == other {
			return int64(os.Getuid()) + 1
		}
		return int64(os.Getuid())
	})()
	_, err := workspace.Find(workspace.Query{Dir: filepath.Join(other, "mine")})
	if !errors.Is(err, workspace.ErrNoEntry) || !strings.Contains(err.Error(), "another user") {
		t.Fatalf("err = %v, want ErrNoEntry naming the folder of another user", err)
	}
}

func TestFindRejectsEntryOfAnotherUser(t *testing.T) {
	home := homeTree(t, map[string]string{"repo/up1x.yaml": project})
	entry := filepath.Join(home, "repo/up1x.yaml")
	defer workspace.SetOwner(func(p string) int64 {
		if p == entry {
			return int64(os.Getuid()) + 1
		}
		return int64(os.Getuid())
	})()
	for _, q := range []workspace.Query{
		{Dir: filepath.Join(home, "repo")},
		{Dir: home, File: "repo/up1x.yaml"},
	} {
		_, err := workspace.Find(q)
		if err == nil || !strings.Contains(err.Error(), "another user") {
			t.Errorf("Find(%+v) err = %v, want a refusal", q, err)
		}
	}
}

func TestFindOrder(t *testing.T) {
	home := homeTree(t, map[string]string{
		"repo/up1x.yaml":                 project,
		"repo/other.yaml":                project,
		"env/env.yaml":                   project,
		".up1x/global/up1x.yaml":         project,
		".up1x/projects/lamps/up1x.yaml": project,
	})
	repo := filepath.Join(home, "repo")
	global := filepath.Join(home, ".up1x/global")
	for _, tc := range []struct {
		name string
		env  string
		q    workspace.Query
		want workspace.Entry
	}{
		{"search", "", workspace.Query{Dir: repo}, workspace.Entry{Dir: repo, Name: "up1x.yaml"}},
		{"file", filepath.Join(home, "env/env.yaml"), workspace.Query{Dir: repo, File: "other.yaml"}, workspace.Entry{Dir: repo, Name: "other.yaml"}},
		{"env", filepath.Join(home, "env/env.yaml"), workspace.Query{Dir: repo}, workspace.Entry{Dir: filepath.Join(home, "env"), Name: "env.yaml"}},
		{"project", filepath.Join(home, "env/env.yaml"), workspace.Query{Dir: repo, Project: "lamps"}, workspace.Entry{Dir: filepath.Join(home, ".up1x/projects/lamps"), Name: "up1x.yaml"}},
		{"global", filepath.Join(home, "env/env.yaml"), workspace.Query{Dir: repo, Global: true}, workspace.Entry{Dir: global, Name: "up1x.yaml"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(workspace.EnvFile, tc.env)
			e, err := workspace.Find(tc.q)
			if err != nil {
				t.Fatal(err)
			}
			if e != tc.want {
				t.Errorf("Find = %+v, want %+v", e, tc.want)
			}
		})
	}
}

func TestFindRejectsTwoEntryFiles(t *testing.T) {
	home := homeTree(t, map[string]string{"repo/up1x.yaml": project, "repo/up1x.yml": project})
	_, err := workspace.Find(workspace.Query{Dir: filepath.Join(home, "repo")})
	if err == nil || errors.Is(err, workspace.ErrNoEntry) {
		t.Fatalf("err = %v, want a refusal of two entry files", err)
	}
}

func TestGlobalWorkspaceNeverReadsUserConfiguration(t *testing.T) {
	home := homeTree(t, map[string]string{
		"up1x/global/up1x.yaml": project + "include: [\"**/*.yaml\"]\n",
		"up1x/config.yaml":      "not: [a manifest\n",
		"up1x/trust.yaml":       "not: [a manifest\n",
		"up1x/global/app.yaml":  "apiVersion: up1x.dev/v1alpha1\nkind: Secret\nmetadata: { name: s }\n",
	})
	t.Setenv(userconfig.EnvHome, filepath.Join(home, "up1x"))
	e, err := workspace.Find(workspace.Query{Dir: home, Global: true})
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(e.Dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	f, err := workspace.Load(root, e.Name)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Manifests) != 1 || f.Manifests[0].Object.Metadata.Name != "s" {
		t.Errorf("manifests = %+v, want only the Secret of app.yaml", f.Manifests)
	}
	if err := os.WriteFile(filepath.Join(e.Dir, e.Name), []byte(project+"include: [\"../*.yaml\"]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if f, err := workspace.Load(root, e.Name); err == nil {
		t.Errorf("an include of ../*.yaml gives %+v, want an error", f)
	}
}
