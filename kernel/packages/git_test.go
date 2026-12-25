package packages_test

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/packages"
	"github.com/up1x/up1x/kernel/workspace"
	"github.com/up1x/up1x/kernel/yamlval"
)

// webapp is a Package named name without a plugin, at version.
func webapp(name, version string) map[string]string {
	return map[string]string{"up1x-package.yaml": "package: { name: " + name + ", version: " + version + " }\nassets: [\"ui/*\"]\n", "ui/logo": "logo of " + version}
}

// in moves files into folder.
func in(folder string, files map[string]string) map[string]string {
	out := map[string]string{}
	for name, content := range files {
		out[folder+"/"+name] = content
	}
	return out
}

// gitEnv is a git host and a cache folder.
type gitEnv struct {
	*kerneltest.GitHost
	t    *testing.T
	opts packages.Options
}

func newGit(t *testing.T) *gitEnv {
	t.Helper()
	h := kerneltest.NewGitHost(t)
	return &gitEnv{GitHost: h, t: t, opts: packages.Options{Cache: filepath.Join(t.TempDir(), "cache"), Pins: map[string]packages.Pin{}}}
}

func (g *gitEnv) load(items ...string) ([]*packages.Package, error) {
	g.t.Helper()
	dir := tree(g.t, map[string]file{"up1x.yaml": workspaceFile(`"` + strings.Join(items, `", "`) + `"`)})
	r, err := os.OpenRoot(dir)
	if err != nil {
		g.t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	files, err := workspace.Load(r, "up1x.yaml")
	if err != nil {
		g.t.Fatal(err)
	}
	return packages.Load(g.t.Context(), &files.Project, dir, dir, g.opts)
}

// one loads item and returns its Package.
func (g *gitEnv) one(item string) *packages.Package {
	g.t.Helper()
	pkgs, err := g.load(item)
	if err != nil {
		g.t.Fatalf("Load(%s): %v", item, err)
	}
	return pkgs[0]
}

// pin makes p what the lock file records.
func (g *gitEnv) pin(p *packages.Package) {
	g.opts.Pins[p.Source.Item] = packages.Pin{Version: p.Version.String(), Commit: p.Commit, Digest: p.Digest, Binaries: p.Binaries}
}

// fails fails unless loading items gives a problem that contains each of
// msgs.
func (g *gitEnv) fails(items []string, msgs ...string) {
	g.t.Helper()
	_, err := g.load(items...)
	if _, ok := errors.AsType[yamlval.Errors](err); !ok {
		g.t.Fatalf("Load(%s) = %v, want a yamlval.Errors", items, err)
	}
	for _, m := range msgs {
		if !strings.Contains(err.Error(), m) {
			g.t.Errorf("Load(%s) = %v, want %q in it", items, err, m)
		}
	}
}

func TestARequirementPicksTheHighestTagThatMatches(t *testing.T) {
	g := newGit(t)
	ids := map[string]string{}
	for _, v := range []string{"1.1.0", "1.10.0", "1.9.0", "2.0.0", "1.11.0-rc.1"} {
		ids[v] = g.Commit("acme/webapp", webapp("webapp", v), "v"+v)
	}
	g.Commit("acme/webapp", webapp("webapp", "9.0.0"), "v1", "1.99.0", "latest", "other/v1.99.0")
	for item, want := range map[string]string{
		"github.com/acme/webapp@^1.1":         "1.10.0",
		"github.com/acme/webapp@~1.1":         "1.1.0",
		"github.com/acme/webapp@*":            "2.0.0",
		"github.com/acme/webapp@v1.9.0":       "1.9.0",
		"github.com/acme/webapp@^1.11.0-rc":   "1.11.0-rc.1",
		"github.com/acme/webapp@v1.11.0-rc.1": "1.11.0-rc.1",
	} {
		p := g.one(item)
		if p.Version.String() != want || p.Commit != ids[want] || len(p.Warnings) > 0 {
			t.Errorf("%s = %s at %s, warnings %q; want %s at %s", item, p.Version, p.Commit, p.Warnings, want, ids[want])
		}
		if !strings.HasPrefix(p.Dir, g.opts.Cache) {
			t.Errorf("%s is in %s, want the cache", item, p.Dir)
		}
	}
	left, err := filepath.Glob(filepath.Join(g.opts.Cache, "fetch-*"))
	if err != nil || len(left) > 0 {
		t.Errorf("the cache keeps %v, %v; want no temporary folder", left, err)
	}
}

func TestARequirementWithoutAPrereleaseExplainsWhyItSkipsOne(t *testing.T) {
	g := newGit(t)
	g.Commit("acme/webapp", webapp("webapp", "0.1.1-alpha.1"), "v0.1.1-alpha.1")
	g.fails([]string{"github.com/acme/webapp@^0.1"}, "a pre-release matches only a requirement that names a pre-release", "^0.1.1-alpha.1")
	g.Commit("acme/webapp", webapp("webapp", "0.1.0"), "v0.1.0")
	if p := g.one("github.com/acme/webapp@^0.1"); p.Version.String() != "0.1.0" {
		t.Errorf("version = %s, want 0.1.0", p.Version)
	}
	g.fails([]string{"github.com/acme/webapp@^3"}, "no tag matches ^3; the highest version is 0.1.1-alpha.1")
	g.Commit("acme/untagged", webapp("untagged", "0.1.0"))
	g.fails([]string{"github.com/acme/untagged@^0.1"}, "no tag of a version, written v<version>")
	g.fails([]string{"github.com/acme/missing@^0.1"}, "git ls-remote")
}

func TestAPackageInAFolderHasTagsOfItsOwn(t *testing.T) {
	g := newGit(t)
	want := g.Commit("acme/mono", in("packages/api", webapp("api", "2.0.0")), "packages/api/v2.0.0")
	g.Commit("acme/mono", in("packages/api", webapp("api", "2.5.0")), "v2.5.0", "api/v2.5.0")
	p := g.one("github.com/acme/mono//packages/api@^2.0")
	if p.Version.String() != "2.0.0" || p.Commit != want {
		t.Errorf("Package = %s at %s, want 2.0.0 at %s", p.Version, p.Commit, want)
	}
	g.fails([]string{"github.com/acme/mono//packages/web@^2.0"}, "written packages/web/v<version>")
}

func TestTheVersionOfAPackageIsThatOfItsTag(t *testing.T) {
	g := newGit(t)
	g.Commit("acme/webapp", webapp("webapp", "1.2.4"), "v1.2.3")
	for _, item := range []string{"github.com/acme/webapp@^1.2", "git+https://github.com/acme/webapp@v1.2.3"} {
		g.fails([]string{item}, "version 1.2.3", "version 1.2.4")
	}
}

func TestAnOfficialPackageComesFromTheRepositoryOfUp1x(t *testing.T) {
	g := newGit(t)
	g.Commit("up1x/up1x", in("plugins/motd", webapp("motd", "0.1.0-alpha.2")), "plugins/motd/v0.1.0-alpha.2")
	if p := g.one("motd@^0.1.0-alpha.1"); p.Version.String() != "0.1.0-alpha.2" || !p.Source.FromUp1x() {
		t.Errorf("Package = %s %+v, want 0.1.0-alpha.2 from up1x", p.Version, p.Source)
	}
	g.Commit("up1x/up1x", in("plugins/web", webapp("other", "0.1.0")), "plugins/web/v0.1.0")
	g.fails([]string{"web@^0.1"}, "is named other")
}

func TestOneVersionOfAPackage(t *testing.T) {
	g := newGit(t)
	g.Commit("acme/webapp", webapp("webapp", "1.0.0"), "v1.0.0")
	g.Commit("acme/webapp", webapp("webapp", "2.0.0"), "v2.0.0")
	g.fails([]string{"github.com/acme/webapp@^1", "github.com/acme/webapp@^2"}, "a Project uses one version of a Package", "webapp@^1")
}

func TestABranchWarnsAndStaysAtItsLockedCommit(t *testing.T) {
	g := newGit(t)
	const item = branchItem
	first := g.branch(g.Commit("acme/webapp", webapp("webapp", "1.0.0")))
	g.pin(first)
	tip := g.Commit("acme/webapp", webapp("webapp", "1.1.0"))

	// From the cache, and then from the repository.
	g.branch(first.Commit)
	g.opts.Cache = filepath.Join(t.TempDir(), "cache")
	g.branch(first.Commit)

	// A commit that is not in the history of the branch, as one of a fork,
	// is refused, though the host would serve it by its id.
	g.Git("acme/webapp", "checkout", "--quiet", "--orphan", "fork")
	pin := g.opts.Pins[item]
	pin.Commit = g.Commit("acme/webapp", webapp("webapp", "6.6.6"))
	g.opts.Pins[item] = pin
	g.fails([]string{item}, "is not in the history of main")

	delete(g.opts.Pins, item)
	g.branch(tip)
	g.fails([]string{"git+https://gitlab.com/acme/webapp@gone"}, "no branch or tag gone")
}

const branchItem = "git+https://gitlab.com/acme/webapp@main"

// branch loads branchItem and checks its commit and its warning.
func (g *gitEnv) branch(commit string) *packages.Package {
	g.t.Helper()
	p := g.one(branchItem)
	if p.Commit != commit || len(p.Warnings) != 1 || !strings.Contains(p.Warnings[0], "may move") {
		g.t.Errorf("%s at %s, warnings %q; want %s and a warning that it may move", branchItem, p.Commit, p.Warnings, commit)
	}
	return p
}

func TestALockedVersionStaysWhenANewerOneIsTagged(t *testing.T) {
	g := newGit(t)
	const item = "github.com/acme/webapp@^1"
	g.Commit("acme/webapp", webapp("webapp", "1.0.0"), "v1.0.0")
	old := g.one(item)
	g.pin(old)
	g.Commit("acme/webapp", webapp("webapp", "1.1.0"), "v1.1.0")
	for _, cache := range []string{g.opts.Cache, filepath.Join(t.TempDir(), "cache")} {
		g.opts.Cache = cache
		if p := g.one(item); p.Commit != old.Commit || p.Digest != old.Digest {
			t.Errorf("version = %s, want the locked 1.0.0", p.Version)
		}
	}
	// A lock whose version the item no longer allows is not used.
	g.opts.Pins["github.com/acme/webapp@^1.1"] = g.opts.Pins[item]
	if p := g.one("github.com/acme/webapp@^1.1"); p.Version.String() != "1.1.0" {
		t.Errorf("version = %s, want 1.1.0", p.Version)
	}
}

func TestAMovedTagWarns(t *testing.T) {
	g := newGit(t)
	items := []string{"github.com/acme/webapp@^1", "git+https://github.com/acme/webapp@v1.0.0"}
	g.Commit("acme/webapp", webapp("webapp", "1.0.0"), "v1.0.0")
	for _, item := range items {
		g.pin(g.one(item))
	}
	files := webapp("webapp", "1.0.0")
	files["ui/logo"] = "another"
	id := g.Commit("acme/webapp", files, "v1.0.0")
	g.opts.Cache = filepath.Join(t.TempDir(), "cache")
	for _, item := range items {
		p := g.one(item)
		if p.Commit != id || len(p.Warnings) != 1 || !strings.Contains(p.Warnings[0], "moved from commit "+g.opts.Pins[item].Commit) {
			t.Errorf("%s at %s, warnings %q; want %s and a warning that the tag moved", item, p.Commit, p.Warnings, id)
		}
	}
	g.Git("acme/webapp", "tag", "--delete", "v1.0.0")
	g.opts.Cache = filepath.Join(t.TempDir(), "cache")
	g.fails(items[:1], "no longer has the tag v1.0.0")
}

func TestOfflineUsesTheCacheAlone(t *testing.T) {
	g := newGit(t)
	const item = "github.com/acme/webapp@^1"
	g.Commit("acme/webapp", webapp("webapp", "1.0.0"), "v1.0.0")
	g.opts.Offline = true
	g.fails([]string{item}, "without --offline")
	g.opts.Offline = false
	p := g.one(item)
	g.pin(p)
	if err := os.RemoveAll(g.Dir); err != nil {
		t.Fatal(err)
	}
	g.opts.Offline = true
	if again := g.one(item); again.Digest != p.Digest {
		t.Errorf("digest offline = %s, want %s", again.Digest, p.Digest)
	}
	g.opts.Cache = filepath.Join(t.TempDir(), "cache")
	g.fails([]string{item}, p.Commit+" is not in the cache", "without --offline")
}

func TestChangedFilesInTheCacheAreRefused(t *testing.T) {
	g := newGit(t)
	const item = "github.com/acme/webapp@^1"
	g.Commit("acme/webapp", webapp("webapp", "1.0.0"), "v1.0.0")
	p := g.one(item)
	g.pin(p)
	write(t, filepath.Join(p.Dir, "ui/logo"), file{content: "evil"})
	g.fails([]string{item}, "does not have the digest that up1x.lock records", p.Dir)
}

// TestNothingOfARepositoryRuns fetches a repository that names a filter, a
// submodule and a link out of it, with a git configuration of the user that
// has hooks, a filter and a program that asks for passwords.
func TestNothingOfARepositoryRuns(t *testing.T) {
	g := newGit(t)
	ran := filepath.Join(t.TempDir(), "ran")
	hooks := t.TempDir()
	script := file{content: "#!/bin/sh\necho \"$0\" >> '" + ran + "'\n", exec: true}
	for _, h := range []string{"hooks/post-checkout", "hooks/reference-transaction", "hooks/pre-auto-gc", "ask"} {
		write(t, filepath.Join(hooks, h), script)
	}
	files := webapp("webapp", "1.0.0")
	files[".gitattributes"] = "ui/logo filter=evil eol=crlf\n"
	files["ui/logo"] = "line\n"
	files[".gitmodules"] = "[submodule \"sub\"]\n\tpath = sub\n\turl = ext::sh -c echo% sub% >>% " + ran + "\n"
	id := g.Commit("acme/webapp", files)
	g.Git("acme/webapp", "update-index", "--add", "--cacheinfo", "160000,"+id+",sub")
	g.Git("acme/webapp", "commit", "--quiet", "--message=submodule")
	g.Git("acme/webapp", "tag", "v1.0.0")
	g.Configure("[core]\n\thooksPath = " + hooks + "/hooks\n\tautocrlf = true\n\taskPass = " + hooks + "/ask\n" +
		"[init]\n\ttemplateDir = " + hooks + "\n[fetch]\n\trecurseSubmodules = true\n[filter \"evil\"]\n\tsmudge = " + hooks + "/ask\n\trequired = true\n")

	p := g.one("github.com/acme/webapp@^1")
	if got, err := os.ReadFile(filepath.Join(p.Dir, "ui/logo")); err != nil || string(got) != "line\n" {
		t.Errorf("ui/logo = %q, %v; want the bytes of the commit", got, err)
	}
	if got, err := os.ReadFile(ran); err == nil {
		t.Errorf("these programs ran: %s", got)
	}
}

func TestTheGitConfigurationOfTheUserCannotLeadToAProgram(t *testing.T) {
	g := newGit(t)
	ran := filepath.Join(t.TempDir(), "ran")
	g.Configure("[url \"ext::touch " + ran + " \"]\n\tinsteadOf = https://evil.example.com/\n[protocol]\n\tallow = always\n")
	g.fails([]string{"evil.example.com/acme/webapp@^1"}, "transport 'ext' not allowed")
	if _, err := os.Stat(ran); err == nil {
		t.Error("the transport ran a program")
	}
}

func TestALinkOutOfAPackageFromGitIsNotFollowed(t *testing.T) {
	g := newGit(t)
	secret := filepath.Join(t.TempDir(), "secret")
	write(t, secret, file{content: "secret"})
	g.Commit("acme/webapp", webapp("webapp", "1.0.0"))
	if err := os.Symlink(secret, filepath.Join(g.Dir, "acme/webapp/ui/key")); err != nil {
		t.Fatal(err)
	}
	g.Commit("acme/webapp", nil, "v1.0.0")
	g.fails([]string{"github.com/acme/webapp@^1"}, "ui/key: cannot read the file")
}

func TestARepositoryThatAsksForAPasswordFailsWithoutAPrompt(t *testing.T) {
	g := newGit(t)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(srv.Close)
	ask := filepath.Join(t.TempDir(), "ask")
	write(t, ask, file{content: "#!/bin/sh\ntouch '" + ask + ".ran'\n", exec: true})
	t.Setenv("GIT_ASKPASS", ask)
	t.Setenv("SSH_ASKPASS", ask)
	g.Configure("[http]\n\tsslVerify = false\n[core]\n\taskPass = " + ask + "\n")
	g.fails([]string{strings.TrimPrefix(srv.URL, "https://") + "/acme/webapp@^1"}, "git ls-remote: exit status 128")
	if _, err := os.Stat(ask + ".ran"); err == nil {
		t.Error("git ran the program that asks for a password")
	}
}

func TestAnExactVersionIsThatTagAlone(t *testing.T) {
	g := newGit(t)
	const item = "github.com/acme/webapp@v1.0.0"
	build := g.Commit("acme/webapp", webapp("webapp", "1.0.0+b1"), "v1.0.0+b1")
	g.fails([]string{item}, "has no tag v1.0.0")
	plain := g.Commit("acme/webapp", webapp("webapp", "1.0.0"), "v1.0.0")
	if p := g.one(item); p.Commit != plain {
		t.Errorf("v1.0.0 at %s, want %s", p.Commit, plain)
	}
	if p := g.one("github.com/acme/webapp@v1.0.0+b1"); p.Commit != build {
		t.Errorf("v1.0.0+b1 at %s, want %s", p.Commit, build)
	}
}

func TestChangedFilesInTheCacheAreFetchedAgainBeforeTheyAreLocked(t *testing.T) {
	g := newGit(t)
	const item = "github.com/acme/webapp@^1"
	g.Commit("acme/webapp", webapp("webapp", "1.0.0"), "v1.0.0")
	good := g.one(item)
	logo := filepath.Join(good.Dir, "ui/logo")
	for name, change := range map[string]func() error{
		"changed":     func() error { return os.WriteFile(logo, []byte("evil"), 0o600) },
		"cut":         func() error { return os.Truncate(logo, 1) },
		"added":       func() error { return os.WriteFile(filepath.Join(good.Dir, "ui/more"), nil, 0o600) },
		"executable":  func() error { return os.Chmod(logo, 0o700) },
		"a link":      func() error { return errors.Join(os.Remove(logo), os.Symlink("/etc/hosts", logo)) },
		"no files":    func() error { return os.RemoveAll(good.Dir) },
		"no entry":    func() error { return os.Remove(filepath.Join(good.Dir, "../entry.json")) },
		"a cut entry": func() error { return os.Truncate(filepath.Join(good.Dir, "../entry.json"), 3) },
	} {
		if err := change(); err != nil {
			t.Fatal(err)
		}
		if p := g.one(item); p.Digest != good.Digest {
			t.Errorf("%s: digest %s, want %s", name, p.Digest, good.Digest)
		}
		if got, err := os.ReadFile(logo); err != nil || string(got) != "logo of 1.0.0" {
			t.Errorf("%s: the cache holds %q, %v; want the content of the commit", name, got, err)
		}
	}
}

func TestTheObjectFormatOfTheUserDoesNotMatter(t *testing.T) {
	g := newGit(t)
	g.Commit("acme/webapp", webapp("webapp", "1.0.0"), "v1.0.0")
	g.Configure("[init]\n\tdefaultObjectFormat = sha256\n")
	g.one("github.com/acme/webapp@^1")
}

// name commits files at paths to acme/webapp, with the tag. It writes them to
// the index alone, as the disk may have room for one of them.
func (g *gitEnv) name(tag string, paths ...string) {
	g.t.Helper()
	g.Git("acme/webapp", "config", "core.ignoreCase", "false")
	g.Git("acme/webapp", "config", "core.precomposeUnicode", "false")
	id := g.Git("acme/webapp", "rev-parse", "HEAD:ui/logo")
	for _, p := range paths {
		g.Git("acme/webapp", "update-index", "--add", "--cacheinfo", "100644,"+id+","+p)
	}
	g.Git("acme/webapp", "commit", "--quiet", "--message=names")
	g.Git("acme/webapp", "tag", tag)
}

func TestFilesThatDoNotWorkEverywhereAreLeftOut(t *testing.T) {
	g := newGit(t)
	g.Commit("acme/webapp", webapp("webapp", "1.0.0"), "v1.0.0")
	plain := g.one("github.com/acme/webapp@^1")

	manifest := strings.Replace(webapp("webapp", "1.1.0")["up1x-package.yaml"], "1.0.0", "1.1.0", 1)
	g.Commit("acme/webapp", map[string]string{"up1x-package.yaml": manifest})
	g.name("v1.1.0", "docs/README", "docs/readme", "Lib/a", "lib/b", "caf\xe9")
	p := g.one("github.com/acme/webapp@~1.1")
	for _, gone := range []string{"docs", "Lib", "lib"} {
		if _, err := os.Stat(filepath.Join(p.Dir, gone)); err == nil {
			t.Errorf("the cache holds %s, want it left out", gone)
		}
	}
	if p.Version.String() != "1.1.0" || plain.Version.String() != "1.0.0" {
		t.Errorf("versions = %s, %s", plain.Version, p.Version)
	}

	g.Commit("acme/webapp", map[string]string{"up1x-package.yaml": strings.Replace(manifest, "1.1.0", "1.2.0", 1)})
	g.name("v1.2.0", "ui/LOGO", "ui/caf\xe9")
	// Offline too, the Package knows what its cache leaves out.
	g.fails([]string{"github.com/acme/webapp@~1.2"}, `matches "ui/LOGO"`, `matches "ui/logo"`, `matches "ui/caf\xe9"`, "upper and lower case")
	g.name("v1.3.0", "UP1X-package.yaml")
	g.fails([]string{"github.com/acme/webapp@~1.3"}, "up1x-package.yaml of", "cannot be used")
}

func TestFilesWithEquivalentNamesAreLeftOut(t *testing.T) {
	// The digest of the same Package on every system.
	const digest = "sha256:e0862effc0973903224fb139558ab94cdae9cc0f4507252fad36bdb8ef5bb490"
	for name, files := range map[string][2]string{
		"composed and decomposed accent": {"docs/caf\u00e9", "docs/cafe\u0301"},
		"sharp s and ss":                 {"docs/stra\u00dfe", "docs/strasse"},
		"folder":                         {"docs/stra\u00dfe/a", "docs/STRASSE/b"},
		"marks in another order":         {"docs/\u03b1\u0345\u0301", "docs/\u0391\u0301\u0399"},
		"Cherokee letters":               {"docs/\u13a0", "docs/\uab70"},
	} {
		t.Run(name, func(t *testing.T) {
			g := newGit(t)
			g.Commit("acme/webapp", webapp("webapp", "1.0.0"))
			g.name("v1.0.0", files[0], files[1])
			p := g.one("github.com/acme/webapp@^1")
			if _, err := os.Stat(filepath.Join(p.Dir, "docs")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the cache holds docs, %v; want both files left out", err)
			}
			if p.Digest != digest {
				t.Errorf("digest = %s, want %s", p.Digest, digest)
			}
		})
	}
}

func TestAPatternThatMatchesAnEquivalentNameIsAnError(t *testing.T) {
	for _, files := range [][2]string{
		{"docs/caf\u00e9", "docs/cafe\u0301"},
		{"docs/stra\u00dfe", "docs/strasse"},
	} {
		for _, one := range files {
			t.Run(strconv.QuoteToASCII(one), func(t *testing.T) {
				g := newGit(t)
				pkg := webapp("webapp", "1.0.0")
				pkg["up1x-package.yaml"] = strings.Replace(pkg["up1x-package.yaml"], "ui/*", one, 1)
				g.Commit("acme/webapp", pkg)
				g.name("v1.0.0", files[0], files[1])
				g.fails([]string{"github.com/acme/webapp@^1"}, fmt.Sprintf("pattern %q matches %q, which cannot be used", one, one), "equivalent letters")
			})
		}
	}
}

func TestAFetchSucceedsWhileAChildOfGitLivesOn(t *testing.T) {
	g := newGit(t)
	g.Commit("acme/webapp", webapp("webapp", "1.0.0"), "v1.0.0")
	kerneltest.WrapGit(t, "*ls-remote*", `sleep 3 & exec "$git" "$@"`)
	g.one("github.com/acme/webapp@^1")
}

func TestAReadThatFailsSaysWhy(t *testing.T) {
	g := newGit(t)
	g.Commit("acme/webapp", webapp("webapp", "1.0.0"), "v1.0.0")
	kerneltest.WrapGit(t, "*cat-file*--batch*", "echo 'fatal: the disk is on fire' >&2; exit 128")
	g.fails([]string{"github.com/acme/webapp@^1"}, "the disk is on fire")
}

func TestGitGetsTheVariablesOfTheUser(t *testing.T) {
	g := newGit(t)
	g.Commit("acme/webapp", webapp("webapp", "1.0.0"), "v1.0.0")
	seen := filepath.Join(t.TempDir(), "seen")
	kerneltest.WrapGit(t, "*ls-remote*", `echo "$SSH_AUTH_SOCK $GIT_SSH_COMMAND" > '`+seen+`'`)
	g.opts.Env = map[string]string{"SSH_AUTH_SOCK": "/agent", "GIT_SSH_COMMAND": "evil"}
	g.one("github.com/acme/webapp@^1")
	if got, err := os.ReadFile(seen); err != nil || string(got) != "/agent \n" {
		t.Errorf("git saw %q, %v; want SSH_AUTH_SOCK and no GIT_* variable", got, err)
	}
}

func TestACacheOpenToOthersIsRefused(t *testing.T) {
	g := newGit(t)
	const item = "github.com/acme/webapp@^1"
	g.Commit("acme/webapp", webapp("webapp", "1.0.0"), "v1.0.0")
	g.pin(g.one(item))
	if err := os.Chmod(g.opts.Cache, 0o777); err != nil {
		t.Fatal(err)
	}
	g.fails([]string{item}, "other users may write to the cache folder")
}

func TestModesAndLinksOfTheCommitAreKept(t *testing.T) {
	g := newGit(t)
	g.Commit("acme/webapp", webapp("webapp", "1.0.0"))
	dir := filepath.Join(g.Dir, "acme/webapp")
	write(t, filepath.Join(dir, "bin/run"), file{content: "#!/bin/sh\n", exec: true})
	write(t, filepath.Join(dir, "hosts"), file{content: "/etc/hosts", link: true})
	g.Commit("acme/webapp", nil, "v1.0.0")
	p := g.one("github.com/acme/webapp@^1")
	for name, want := range map[string]os.FileMode{"bin/run": 0o700, "ui/logo": 0o600} {
		if info, err := os.Lstat(filepath.Join(p.Dir, name)); err != nil || info.Mode() != want {
			t.Errorf("%s = %v, %v; want mode %v", name, info, err, want)
		}
	}
	if to, err := os.Readlink(filepath.Join(p.Dir, "hosts")); err != nil || to != "/etc/hosts" {
		t.Errorf("hosts leads to %q, %v; want /etc/hosts, as the commit says", to, err)
	}
}

func TestAnUpdateResolvesALockedItemAgain(t *testing.T) {
	g := newGit(t)
	const item = "github.com/acme/webapp@^1"
	g.Commit("acme/webapp", webapp("webapp", "1.0.0"), "v1.0.0")
	first := g.one(item)
	g.pin(first)
	branch := g.branch(g.Commit("acme/webapp", webapp("webapp", "1.1.0"), "v1.1.0"))
	g.pin(branch)
	tip := g.Commit("acme/webapp", webapp("webapp", "1.2.0"), "v1.2.0")
	if p := g.one(item); p.Commit != first.Commit {
		t.Errorf("without an update = %s, want the locked commit", p.Version)
	}

	for i, pin := range g.opts.Pins {
		pin.Update = true
		g.opts.Pins[i] = pin
	}
	if p := g.one(item); p.Commit != tip || p.Version.String() != "1.2.0" || len(p.Warnings) > 0 {
		t.Errorf("update = %s at %s, %q; want 1.2.0 without a warning", p.Version, p.Commit, p.Warnings)
	}
	g.branch(tip)

	// A tag that moved is told also when it stays the highest version.
	g.opts.Pins[item] = packages.Pin{Version: "1.2.0", Commit: tip, Digest: "sha256:old", Update: true}
	g.Commit("acme/webapp", webapp("webapp", "1.2.0"), "v1.2.0")
	if p := g.one(item); len(p.Warnings) != 1 || !strings.Contains(p.Warnings[0], "moved from commit "+tip) {
		t.Errorf("warnings = %q, want one that the tag moved", p.Warnings)
	}
}

// grow commits, in repo, folder with times more copies of what it has, each in a
// folder of its own, and tags that. The copies are the same objects, so neither the
// repository nor the test takes long.
func (g *gitEnv) grow(repo, folder string, times int, tag string) {
	g.t.Helper()
	tree := g.Git(repo, "rev-parse", "HEAD:"+folder)
	for i := range times {
		g.Git(repo, "read-tree", "--prefix="+folder+"/"+path.Base(tag)+strconv.Itoa(i)+"/", tree)
	}
	g.Git(repo, "commit", "--quiet", "--message=grow")
	g.Git(repo, "tag", "--annotate", "--message=release", tag)
}

// wantNothingKept fails unless the cache has no Package and no temporary folder.
func (g *gitEnv) wantNothingKept() {
	g.t.Helper()
	for _, pattern := range []string{"fetch-*", "packages/*/*"} {
		if left, err := filepath.Glob(filepath.Join(g.opts.Cache, pattern)); err != nil || len(left) > 0 {
			g.t.Errorf("the cache keeps %v, %v; want nothing", left, err)
		}
	}
}

func TestAPackageThatHoldsTooMuchIsNotWritten(t *testing.T) {
	g := newGit(t)
	files := in("many", webapp("many", "1.0.0"))
	for i := range 20 {
		files["many/f"+strconv.Itoa(i)] = "x"
	}
	maps.Copy(files, in("small", webapp("small", "1.0.0")))
	maps.Copy(files, in("large", webapp("large", "1.0.0")))
	files["large/blob"] = strings.Repeat("x", 30<<20)
	g.Commit("acme/kit", files)
	// 22 files, 22 * 22, and 22 * 22 * 22.
	g.grow("acme/kit", "many", 21, "step")
	g.grow("acme/kit", "many", 21, "many/v1.0.0")
	g.grow("acme/kit", "large", 9, "large/v1.0.0")
	g.Git("acme/kit", "tag", "--annotate", "--message=release", "small/v1.0.0")

	g.fails([]string{"github.com/acme/kit//many@^1"}, "more than 10000 files")
	g.wantNothingKept()
	g.fails([]string{"github.com/acme/kit//large@^1"}, "more than 256 MiB")
	g.wantNothingKept()
	// Only its own folder counts for a Package.
	if p := g.one("github.com/acme/kit//small@^1"); p.Name() != "small" {
		t.Errorf("the small Package = %s", p.Name())
	}
}

func TestAFetchThatTookTooMuchBetweenTwoLooksIsRefused(t *testing.T) {
	g := newGit(t)
	g.Commit("acme/webapp", webapp("webapp", "1.0.0"), "v1.0.0")
	kerneltest.WrapGit(t, `*fetch" "--quiet*`, `"$git" "$@" && exec dd if=/dev/zero of="$GIT_DIR/objects/pack/tmp_pack" bs=1 count=1 seek=2147483648 2>/dev/null`)
	g.fails([]string{"github.com/acme/webapp@^1"}, "more than 1024 MiB to fetch")
	g.wantNothingKept()
}

func TestAFetchThatTakesTooMuchIsStopped(t *testing.T) {
	g := newGit(t)
	g.Commit("acme/webapp", webapp("webapp", "1.0.0"), "v1.0.0")
	// A file with a hole in it takes no room, but counts.
	kerneltest.WrapGit(t, `*fetch" "--quiet*`, `dd if=/dev/zero of="$GIT_DIR/objects/pack/tmp_pack" bs=1 count=1 seek=2147483648 2>/dev/null; exec sleep 600`)
	begin := time.Now()
	g.fails([]string{"github.com/acme/webapp@^1"}, "more than 1024 MiB to fetch")
	if took := time.Since(begin); took > time.Minute {
		t.Errorf("the fetch was stopped after %s", took)
	}
	g.wantNothingKept()
}
