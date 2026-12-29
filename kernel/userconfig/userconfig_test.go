package userconfig_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/userconfig"
	"github.com/up1x/up1x/kernel/yamlval"
)

// folder returns a new configuration folder holding config.yaml with
// content, or no config.yaml when content is empty.
func folder(t *testing.T, content string) *userconfig.Folder {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "up1x")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if content != "" {
		if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	f, err := userconfig.Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return f
}

// configErrors reads config.yaml and returns its problems, which there
// must be.
func configErrors(t *testing.T, f *userconfig.Folder) yamlval.Errors {
	t.Helper()
	c, err := f.Config()
	if err == nil {
		t.Fatalf("Config = %+v, want an error", c)
	}
	list, ok := errors.AsType[yamlval.Errors](err)
	if !ok {
		t.Fatalf("Config error %T is not a yamlval.Errors: %v", err, err)
	}
	return list
}

func TestDirIsInTheHomeFolderUnlessUp1xHomeNamesAnother(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "/etc/xdg-test")
	for _, tc := range []struct {
		name, env, want string
	}{
		{"absolute", "/srv/up1x-test", "/srv/up1x-test"},
		{"unset", "", filepath.Join(home, ".up1x")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(userconfig.EnvHome, tc.env)
			got, err := userconfig.Dir()
			if err != nil || got != tc.want {
				t.Errorf("Dir() = %q, %v; want %q", got, err, tc.want)
			}
			global, err := userconfig.GlobalDir()
			if err != nil || global != filepath.Join(tc.want, "global") {
				t.Errorf("GlobalDir() = %q, %v; want it under %q", global, err, tc.want)
			}
		})
	}
	t.Setenv(userconfig.EnvHome, "relative/up1x")
	if got, err := userconfig.Dir(); err == nil || !strings.Contains(err.Error(), "not an absolute path") {
		t.Errorf("Dir() with a relative UP1X_HOME = %q, %v; want an error", got, err)
	}
}

func TestOpenKeepsWhatUp1xWritesOutOfGit(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "up1x")
	file := filepath.Join(dir, ".gitignore")
	ignores := func() string {
		if _, err := userconfig.Open(dir); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	const want = "/stores/\n/cache/\n/trust.yaml\n"
	if got := ignores(); got != want {
		t.Errorf(".gitignore = %q, want %q", got, want)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if got := ignores(); got != want {
		t.Errorf(".gitignore after it was removed = %q, want %q", got, want)
	}
	// What the user wrote there stays.
	if err := os.WriteFile(file, []byte("*\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := ignores(); got != "*\n" {
		t.Errorf(".gitignore = %q, want that of the user", got)
	}
}

func TestOpenCreatesPrivateFolder(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a", "up1x")
	if _, err := userconfig.Open(dir); err != nil {
		t.Fatalf("Open: %v", err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o700 {
		t.Errorf("mode = %04o, want 0700", perm)
	}
}

func TestOpenRejectsFolderOpenToOthersBeforeReading(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "up1x")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// A broken config.yaml shows that nothing is read once the mode is wrong.
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := userconfig.Open(dir)
	if err == nil || !strings.Contains(err.Error(), "open to other users") {
		t.Fatalf("Open = %v, want an error about the mode", err)
	}
}

func TestOpenRejectsTheFolderOfAnotherUser(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("the root folder is that of the user")
	}
	if _, err := userconfig.Open("/"); err == nil || !strings.Contains(err.Error(), "/ belongs to user 0") {
		t.Fatalf("Open of a folder of root = %v, want an error about its owner", err)
	}
}

func TestConfig(t *testing.T) {
	src := t.TempDir()
	f := folder(t, "env:\n  allow: [SSH_AUTH_SOCK, http_proxy]\ndev:\n  officialSources: ["+src+"]\n")
	c, err := f.Config()
	if err != nil {
		t.Fatalf("Config: %v", err)
	}
	resolved, _ := filepath.EvalSymlinks(src)
	want := &userconfig.Config{EnvAllow: []string{"SSH_AUTH_SOCK", "http_proxy"}, OfficialSources: []string{resolved}}
	if diff := cmp.Diff(want, c); diff != "" {
		t.Errorf("Config (-want +got):\n%s", diff)
	}
	if !c.DevMode() {
		t.Error("DevMode() = false with official sources")
	}
}

func TestSudoNopasswdListsPlacesOfThisMachine(t *testing.T) {
	c, err := folder(t, "sudo:\n  nopasswd: [local, host/local]\n").Config()
	if err != nil {
		t.Fatalf("Config: %v", err)
	}
	if !slices.Equal(c.SudoNopasswd, []string{"local", "host/local"}) || len(c.Warnings) != 0 {
		t.Errorf("Config = %+v, want both places and no warning", c)
	}
}

func TestSudoNopasswdWarnsOfAnotherPlace(t *testing.T) {
	c, err := folder(t, "sudo:\n  nopasswd: [host/server]\n").Config()
	if err != nil {
		t.Fatalf("Config: %v", err)
	}
	if !slices.Equal(c.SudoNopasswd, []string{"host/server"}) || len(c.Warnings) != 1 || !strings.Contains(c.Warnings[0], "host/server") {
		t.Errorf("Config = %+v, want the place kept with a warning about it", c)
	}
}

func TestRootSettings(t *testing.T) {
	c, err := folder(t, "allowRoot: true\nrunAs: up1x-plugins\n").Config()
	if err != nil {
		t.Fatalf("Config: %v", err)
	}
	if !c.AllowRoot || c.RunAsUser() != "up1x-plugins" {
		t.Errorf("Config = %+v, want allowRoot and runAs up1x-plugins", c)
	}
	c, err = folder(t, "").Config()
	if err != nil {
		t.Fatalf("Config: %v", err)
	}
	if c.AllowRoot || c.RunAsUser() != userconfig.DefaultRunAs {
		t.Errorf("Config = %+v, want no allowRoot and runAs %s", c, userconfig.DefaultRunAs)
	}
}

func TestConfigMissingIsEmpty(t *testing.T) {
	c, err := folder(t, "").Config()
	if err != nil {
		t.Fatalf("Config: %v", err)
	}
	if c.DevMode() || c.EnvAllow != nil {
		t.Errorf("Config = %+v, want an empty configuration", c)
	}
}

func TestConfigRejects(t *testing.T) {
	for _, tc := range []struct {
		name, content string
		line, column  int
		msg           string
	}{
		{"unknown field", "env:\n  allow: []\n  deny: [X]\n", 3, 3, "deny"},
		{"context without an address", "contexts:\n  dev: {}\n", 2, 3, "url"},
		{"context in the clear", "contexts:\n  dev:\n    url: http://example.com\n", 3, 5, "in the clear"},
		{"context with a password", "contexts:\n  dev:\n    url: https://me:x@example.com\n", 3, 5, "alone"},
		{"context with a relative caFile", "contexts:\n  dev:\n    url: https://example.com\n    caFile: ca.pem\n", 4, 5, "absolute path"},
		{"token in a context", "contexts:\n  dev:\n    url: https://example.com\n    token: x\n", 4, 5, "token"},
		{"workspace of no context", "workspaces:\n  /srv/shop: dev\n", 2, 3, "does not have"},
		{"relative certificate", "serve:\n  tlsCert: cert.pem\n", 2, 3, "absolute path"},
		{"bad env name", "env:\n  allow: [1BAD]\n", 2, 11, "1BAD"},
		{"relative official source", "dev:\n  officialSources: [src/up1x]\n", 2, 21, "must be an absolute path"},
		{"missing official source", "dev:\n  officialSources: [/nonexistent/up1x]\n", 2, 21, "cannot be used"},
		{"unknown sudo field", "sudo:\n  askpass: x\n", 2, 3, "askpass"},
		{"allowRoot not a boolean", "allowRoot: \"yes\"\n", 1, 1, "want boolean"},
		{"empty runAs", "runAs: \"\"\n", 1, 1, "minLength"},
		{"two documents", "env: {}\n---\nenv: {}\n", 3, 1, "one document"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			list := configErrors(t, folder(t, tc.content))
			for _, e := range list {
				if e.Pos.Line == tc.line && e.Pos.Column == tc.column && strings.Contains(e.Msg, tc.msg) {
					return
				}
			}
			t.Errorf("errors:\n%v\nwant one at %d:%d containing %q", list, tc.line, tc.column, tc.msg)
		})
	}
}

func TestOfficialSourcesComeOnlyFromConfigFile(t *testing.T) {
	src := t.TempDir()
	t.Setenv("UP1X_DEV_OFFICIAL_SOURCES", src)
	t.Setenv("UP1X_OFFICIAL_SOURCES", src)
	// A workspace may carry its own settings in .up1x/config; they never
	// reach the user configuration.
	ws := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ws, ".up1x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, ".up1x", "config"), []byte("dev:\n  officialSources: ["+src+"]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(ws)
	c, err := folder(t, "").Config()
	if err != nil {
		t.Fatalf("Config: %v", err)
	}
	if c.DevMode() || c.OfficialSource(src) {
		t.Errorf("Config = %+v, want no official source", c)
	}
}

func TestOfficialSource(t *testing.T) {
	base := t.TempDir()
	src := filepath.Join(base, "up1x")
	for _, d := range []string{"up1x/plugins/exec", "up1x-other"} {
		if err := os.MkdirAll(filepath.Join(base, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(filepath.Join(src, "plugins"), link); err != nil {
		t.Fatal(err)
	}
	c, err := folder(t, "dev:\n  officialSources: ["+src+"]\n").Config()
	if err != nil {
		t.Fatalf("Config: %v", err)
	}
	for _, tc := range []struct {
		dir  string
		want bool
	}{
		{src, true},
		{filepath.Join(src, "plugins", "exec"), true},
		{filepath.Join(link, "exec"), true},
		{filepath.Join(base, "up1x-other"), false},
		{base, false},
	} {
		if got := c.OfficialSource(tc.dir); got != tc.want {
			t.Errorf("OfficialSource(%q) = %v, want %v", tc.dir, got, tc.want)
		}
	}
}

func TestTrust(t *testing.T) {
	f := folder(t, "")
	ws := t.TempDir()
	r := userconfig.TrustRecord{Path: ws, Lock: "sha256:aa", Sources: "sha256:bb"}
	if ok, err := f.Trusted(r); err != nil || ok {
		t.Fatalf("Trusted before Record = %v, %v; want false", ok, err)
	}
	if err := f.Record(r, time.Date(2026, 12, 12, 9, 30, 0, 0, time.UTC)); err != nil {
		t.Fatalf("Record: %v", err)
	}
	if ok, err := f.Trusted(r); err != nil || !ok {
		t.Errorf("Trusted after Record = %v, %v; want true", ok, err)
	}
	changed := r
	changed.Lock = "sha256:cc"
	if ok, err := f.Trusted(changed); err != nil || ok {
		t.Errorf("Trusted with another lock = %v, %v; want false", ok, err)
	}
	// The same folder through a symbolic link is the same workspace.
	link := filepath.Join(t.TempDir(), "ws")
	if err := os.Symlink(ws, link); err != nil {
		t.Fatal(err)
	}
	viaLink := r
	viaLink.Path = link
	if ok, err := f.Trusted(viaLink); err != nil || !ok {
		t.Errorf("Trusted through a link = %v, %v; want true", ok, err)
	}
	if err := f.Record(changed, time.Now()); err != nil {
		t.Fatalf("Record: %v", err)
	}
	if ok, _ := f.Trusted(r); ok {
		t.Error("the old record still holds after a new Record of the workspace")
	}
	info, err := os.Stat(filepath.Join(f.Path(), "trust.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("trust.yaml mode = %04o, want 0600", perm)
	}
}

func TestTheTrustOfAgentsIsKeptByWorkspaceAndIsOffWithoutAWord(t *testing.T) {
	f := folder(t, "")
	on, off := t.TempDir(), t.TempDir()
	for path, agents := range map[string]bool{on: true, off: false} {
		if err := f.Record(userconfig.TrustRecord{Path: path, Lock: "sha256:aa", Agents: agents}, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	for path, want := range map[string]bool{on: true, off: false, t.TempDir(): false} {
		if rec, _, err := f.Lookup(path); err != nil || rec.Agents != want {
			t.Errorf("Lookup(%s) = %+v, %v; want agents %t", path, rec, err, want)
		}
	}
	data, err := os.ReadFile(filepath.Join(f.Path(), "trust.yaml"))
	if err != nil || strings.Count(string(data), "agents:") != 1 {
		t.Errorf("trust.yaml = %s, %v; want agents in the entry that says it alone", data, err)
	}
}

func TestRecordsOfSeveralKernelsAtOnceAreAllKept(t *testing.T) {
	t.Parallel()
	f := folder(t, "")
	paths := make([]string, 16)
	var wg sync.WaitGroup
	for i := range paths {
		paths[i] = t.TempDir()
		wg.Go(func() {
			// Each kernel has a Folder of its own.
			own, err := userconfig.Open(f.Path())
			if err != nil {
				t.Error(err)
				return
			}
			for _, agents := range []bool{true, false} {
				if err := own.Record(userconfig.TrustRecord{Path: paths[i], Lock: "sha256:aa", Agents: agents}, time.Now()); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	for _, p := range paths {
		if rec, ok, err := f.Lookup(p); err != nil || !ok || rec.Agents {
			t.Errorf("Lookup(%s) = %+v, %t, %v; want the last record of its kernel", p, rec, ok, err)
		}
	}
}

func TestSourcesDigestIgnoresOrder(t *testing.T) {
	a, err := userconfig.SourcesDigest([]string{"./plugins/exec", "../shared"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := userconfig.SourcesDigest([]string{"../shared", "./plugins/exec"})
	if err != nil {
		t.Fatal(err)
	}
	c, _ := userconfig.SourcesDigest([]string{"../shared"})
	if a != b || a == c {
		t.Errorf("digests %s, %s, %s: want the first two equal and the third different", a, b, c)
	}
}

func TestTrustFileWithTwoEntriesForAWorkspaceIsRejected(t *testing.T) {
	t.Parallel()
	f := folder(t, "")
	ws := t.TempDir()
	resolved, err := filepath.EvalSymlinks(ws)
	if err != nil {
		t.Fatal(err)
	}
	entry := "  - { path: " + resolved + ", lock: \"\", sources: \"sha256:a\", at: \"2026-12-12T00:00:00Z\" }\n"
	if err := os.WriteFile(filepath.Join(f.Path(), "trust.yaml"), []byte("workspaces:\n"+entry+entry), 0o600); err != nil {
		t.Fatal(err)
	}
	r := userconfig.TrustRecord{Path: ws, Sources: "sha256:a"}
	if ok, err := f.Trusted(r); ok || err == nil || !strings.Contains(err.Error(), "two entries for workspace") {
		t.Errorf("Trusted = %v, %v; want an error about the two entries", ok, err)
	}
	if err := f.Record(r, time.Now()); err == nil {
		t.Error("Record kept a file with two entries for a workspace")
	}
}

func TestNamedPipeIsNotReadAsConfiguration(t *testing.T) {
	t.Parallel()
	f := folder(t, "")
	if err := syscall.Mkfifo(filepath.Join(f.Path(), "config.yaml"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := f.Config()
	if err == nil || !strings.Contains(err.Error(), "is not a regular file") {
		t.Errorf("Config = %v, want an error about the named pipe", err)
	}
}
