package packages_test

import (
	"archive/tar"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/packages"
)

const toolItem = "github.com/acme/tool@^1"

// withPlugin is the Package tool at version, whose plugin has the program
// bin/tool.
func withPlugin(version string) map[string]string {
	files := webapp("tool", version)
	files["up1x-package.yaml"] += "plugin: { type: exec, entry: bin/tool, protocol: \"1\" }\n"
	return files
}

func newReleases(t *testing.T) (*gitEnv, *kerneltest.ReleaseHost) {
	t.Helper()
	g, h := newGit(t), kerneltest.NewReleaseHost(t)
	g.opts.Releases = h
	return g, h
}

// archive holds the program bin/tool with content, and a license.
func archive(t *testing.T, content string) []byte {
	t.Helper()
	return kerneltest.Archive(t, kerneltest.Program("LICENSE", "free"), kerneltest.Program("./bin/tool", content))
}

// cachedPrograms returns the programs in the cache.
func (g *gitEnv) cachedPrograms() []string {
	g.t.Helper()
	found, err := filepath.Glob(filepath.Join(g.opts.Cache, "programs/*/files/*/*"))
	if err != nil {
		g.t.Fatal(err)
	}
	left, err := filepath.Glob(filepath.Join(g.opts.Cache, "fetch-*"))
	if err != nil || len(left) > 0 {
		g.t.Errorf("the cache keeps %v, %v; want no temporary folder", left, err)
	}
	return found
}

func TestThePluginOfAPackageFromGitComesFromTheReleaseOfItsTag(t *testing.T) {
	g, h := newReleases(t)
	g.Commit("acme/tool", withPlugin("1.0.0"), "v1.0.0")
	h.Release("acme/tool", "v1.0.0", "tool", "1.0.0", archive(t, "one"), kerneltest.System, "plan9_mips")

	p := g.one(toolItem)
	if data, err := os.ReadFile(p.Program); err != nil || string(data) != "one" {
		t.Errorf("program %s = %q, %v; want that of the archive", p.Program, data, err)
	}
	if found := g.cachedPrograms(); !slices.Equal(found, []string{p.Program}) {
		t.Errorf("cache = %v, want the program alone", found)
	}
	if len(p.Binaries) != 2 || !slices.ContainsFunc(p.Binaries, func(b packages.Binary) bool { return b.Name == "tool_1.0.0_plan9_mips.tar.gz" }) {
		t.Errorf("binaries = %+v, want those of both systems", p.Binaries)
	}
	// What is locked and cached needs no network.
	g.pin(p)
	n := h.Requests()
	g.opts.Offline = true
	if again := g.one(toolItem); again.Program != p.Program || again.Digest != p.Digest || h.Requests() != n {
		t.Errorf("offline = %s %s after %d requests, want the same Package without one", again.Program, again.Digest, h.Requests()-n)
	}
	// A program that changed in the cache is not used.
	if err := os.WriteFile(p.Program, []byte("evil"), 0o755); err != nil {
		t.Fatal(err)
	}
	g.fails([]string{toolItem}, "tool_1.0.0_"+kerneltest.System+".tar.gz is not in the cache", "without --offline")
	g.opts.Offline = false
	if data, err := os.ReadFile(g.one(toolItem).Program); err != nil || string(data) != "one" {
		t.Errorf("program = %q, %v; want it fetched again", data, err)
	}
	g.opts.Offline, g.opts.Pins = true, map[string]packages.Pin{toolItem: {Version: "1.0.0", Commit: p.Commit, Digest: p.Digest}}
	g.fails([]string{toolItem}, "does not record its checksums yet")
}

// TestOthersReachAProgramInTheCacheWhateverTheUmask checks the modes that the
// user that a kernel running as root runs plugins as needs.
func TestOthersReachAProgramInTheCacheWhateverTheUmask(t *testing.T) {
	defer syscall.Umask(syscall.Umask(0o077))
	for _, existed := range []bool{false, true} {
		g, h := newReleases(t)
		g.opts.Cache = filepath.Join(t.TempDir(), "xdg", "up1x")
		top := filepath.Dir(g.opts.Cache)
		if existed {
			top = g.opts.Cache
			if err := os.MkdirAll(filepath.Join(top, "programs"), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		g.Commit("acme/tool", withPlugin("1.0.0"), "v1.0.0")
		h.Release("acme/tool", "v1.0.0", "tool", "1.0.0", archive(t, "one"), kerneltest.System)
		p := g.one(toolItem)
		for at := p.Program; ; at = filepath.Dir(at) {
			info, err := os.Stat(at)
			if err != nil {
				t.Fatal(err)
			}
			want := os.FileMode(0o711)
			if at == p.Program {
				want = 0o755
			}
			if perm := info.Mode().Perm(); perm != want {
				t.Errorf("%s has mode %04o, want %04o", at, perm, want)
			}
			if at == top {
				break
			}
		}
		if info, err := os.Stat(p.Dir); err != nil || info.Mode().Perm() != 0o700 {
			t.Errorf("the files of the commit have %v, %v; want mode 0700", info, err)
		}
	}
}

func TestALockCannotNameAProgramOfAnotherPackageInTheCache(t *testing.T) {
	g, h := newReleases(t)
	for repo, content := range map[string]string{"acme/tool": "one", "evil/tool": "evil"} {
		g.Commit(repo, withPlugin("1.0.0"), "v1.0.0")
		h.Release(repo, "v1.0.0", "tool", "1.0.0", archive(t, content), kerneltest.System)
	}
	evil, p := g.one("github.com/evil/tool@^1"), g.one(toolItem)
	p.Binaries = evil.Binaries
	g.pin(p)
	g.fails([]string{toolItem}, "as up1x.lock says")
}

func TestAPluginMayWriteNextToItsProgram(t *testing.T) {
	g, h := newReleases(t)
	g.Commit("acme/tool", withPlugin("1.0.0"), "v1.0.0")
	h.Release("acme/tool", "v1.0.0", "tool", "1.0.0", archive(t, "one"), kerneltest.System)
	p := g.one(toolItem)
	g.pin(p)
	state := filepath.Join(filepath.Dir(p.Program), "state")
	if err := os.WriteFile(state, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	g.opts.Offline = true
	g.one(toolItem)
	g.opts.Offline = false
	n := h.Requests()
	g.one(toolItem)
	if data, err := os.ReadFile(state); err != nil || string(data) != "mine" || h.Requests() != n {
		t.Errorf("state = %q, %v after %d requests; want it kept without one", data, err, h.Requests()-n)
	}
}

func TestAReleaseIsFetchedThroughTheProxyThatGitGets(t *testing.T) {
	g := newGit(t)
	g.Commit("acme/tool", withPlugin("1.0.0"), "v1.0.0")
	asked := make(chan string, 1)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked <- r.Method + " " + r.Host
		w.WriteHeader(http.StatusForbidden)
	}))
	defer proxy.Close()
	g.opts.Env = map[string]string{"HTTPS_PROXY": proxy.URL}
	g.fails([]string{toolItem}, "Forbidden")
	select {
	case got := <-asked:
		if got != "CONNECT github.com:443" {
			t.Errorf("the proxy was asked %q", got)
		}
	default:
		t.Error("the proxy was not asked")
	}
}

func TestTheReleaseOfAPackageInAFolderHasItsTag(t *testing.T) {
	g, h := newReleases(t)
	g.Commit("up1x/up1x", in("plugins/tool", withPlugin("0.1.0")), "plugins/tool/v0.1.0")
	h.Release("up1x/up1x", "plugins/tool/v0.1.0", "tool", "0.1.0", archive(t, "official"), kerneltest.System)
	if data, err := os.ReadFile(g.one("tool@^0.1").Program); err != nil || string(data) != "official" {
		t.Errorf("program = %q, %v", data, err)
	}
	g.Commit("acme/tool", withPlugin("1.0.0"), "v1.0.0")
	h.Release("acme/tool", "v1.0.0", "tool", "1.0.0", archive(t, "one"), kerneltest.System)
	if err := os.Symlink("tool", filepath.Join(g.Dir, "acme/tool.git")); err != nil {
		t.Fatal(err)
	}
	g.one("git+https://github.com/acme/tool.git@v1.0.0")
	g.fails([]string{"git+https://github.com/acme/tool@main"}, "a release belongs to the tag of a version, which main is not")
}

func TestAnArchiveWithAnotherChecksumIsNotUsed(t *testing.T) {
	g, h := newReleases(t)
	g.Commit("acme/tool", withPlugin("1.0.0"), "v1.0.0")
	h.Release("acme/tool", "v1.0.0", "tool", "1.0.0", archive(t, "one"), kerneltest.System)
	h.Publish("acme/tool", "v1.0.0", "tool_1.0.0_"+kerneltest.System+".tar.gz", archive(t, "evil"))
	g.fails([]string{toolItem}, "has the checksum sha256:", "as the release says")
	if found := g.cachedPrograms(); len(found) > 0 {
		t.Errorf("the cache keeps %v", found)
	}
}

func TestAnArchiveReplacedSinceItWasLockedIsRefused(t *testing.T) {
	g, h := newReleases(t)
	g.Commit("acme/tool", withPlugin("1.0.0"), "v1.0.0")
	h.Release("acme/tool", "v1.0.0", "tool", "1.0.0", archive(t, "one"), kerneltest.System)
	g.pin(g.one(toolItem))
	// The checksum file is replaced too, so the release agrees with itself.
	h.Release("acme/tool", "v1.0.0", "tool", "1.0.0", archive(t, "two"), kerneltest.System)
	g.one(toolItem)
	g.opts.Cache = filepath.Join(t.TempDir(), "cache")
	g.fails([]string{toolItem}, "as up1x.lock says")
	if found := g.cachedPrograms(); len(found) > 0 {
		t.Errorf("the cache keeps %v", found)
	}
}

func TestAReleaseWithoutThisSystemNamesWhatItHas(t *testing.T) {
	g, h := newReleases(t)
	g.Commit("acme/tool", withPlugin("1.0.0"), "v1.0.0")
	g.fails([]string{toolItem}, "releases/download/v1.0.0/tool_1.0.0_checksums.txt does not exist")
	h.Release("acme/tool", "v1.0.0", "tool", "1.0.0", archive(t, "one"), "plan9_mips", "plan9_arm")
	g.fails([]string{toolItem}, "has no tool_1.0.0_"+kerneltest.System+".tar.gz", "it has tool_1.0.0_plan9_arm.tar.gz, tool_1.0.0_plan9_mips.tar.gz")
}

func TestAnArchiveWithoutAUsableProgramIsRefused(t *testing.T) {
	good := kerneltest.Program("bin/tool", "one")
	plain := good
	plain.Mode = 0o644
	link := func(name, to string) kerneltest.Archived {
		return kerneltest.Archived{Name: name, Typeflag: tar.TypeSymlink, Linkname: to, Mode: 0o777}
	}
	for name, c := range map[string]struct {
		files []kerneltest.Archived
		want  string
	}{
		"a path out of the folder": {[]kerneltest.Archived{good, kerneltest.Program("../x", "evil")}, `the path "../x" is not a clean path`},
		"an absolute path":         {[]kerneltest.Archived{kerneltest.Program("/bin/tool", "evil"), good}, `the path "/bin/tool" is not a clean path`},
		"a link":                   {[]kerneltest.Archived{link("bin/tool", "/bin/sh")}, "entry bin/tool is not a regular file"},
		"a plain file":             {[]kerneltest.Archived{plain}, "entry bin/tool is not executable"},
		"no program":               {[]kerneltest.Archived{kerneltest.Program("tool", "one")}, "it has no file bin/tool"},
		"two programs":             {[]kerneltest.Archived{good, good}, "it has the file bin/tool twice"},
		// The link leads nowhere, as only the program is written.
		"a link for its folder": {[]kerneltest.Archived{link("bin", "/tmp"), good}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			g, h := newReleases(t)
			g.Commit("acme/tool", withPlugin("1.0.0"), "v1.0.0")
			h.Release("acme/tool", "v1.0.0", "tool", "1.0.0", kerneltest.Archive(t, c.files...), kerneltest.System)
			if c.want == "" {
				if p := g.one(toolItem); !strings.HasPrefix(p.Program, g.opts.Cache) {
					t.Errorf("program = %s", p.Program)
				}
				return
			}
			g.fails([]string{toolItem}, c.want)
			if found := g.cachedPrograms(); len(found) > 0 {
				t.Errorf("the cache keeps %v", found)
			}
		})
	}
}

func TestAPluginComesOnlyFromAReleaseOfGitHubOverTLS(t *testing.T) {
	g, h := newReleases(t)
	files := withPlugin("1.0.0")
	g.Commit("acme/tool", files, "v1.0.0")
	for _, item := range []string{"git+https://gitlab.com/acme/tool@v1.0.0", "git+file://" + g.Dir + "/acme/tool@v1.0.0"} {
		g.fails([]string{item}, "only the releases of a repository of github.com are supported")
	}
	if h.Requests() > 0 {
		t.Error("a release of another host was asked for")
	}
	h.Release("acme/tool", "v1.0.0", "tool", "1.0.0", archive(t, "one"), kerneltest.System)
	h.Redirect = "http://release-assets.example.com/acme/tool/releases/download/v1.0.0/tool_1.0.0_checksums.txt"
	g.fails([]string{toolItem}, "it leads to a URL that is not https")
}

func TestAChecksumFileThatCannotBeTrustedIsRefused(t *testing.T) {
	g, h := newReleases(t)
	g.Commit("acme/tool", withPlugin("1.0.0"), "v1.0.0")
	asset := "tool_1.0.0_" + kerneltest.System + ".tar.gz"
	sum := strings.Repeat("a", 64)
	texts := map[string]string{
		"": "lists no archive named tool_1.0.0_<os>_<arch>.tar.gz",
		sum + "  other_1.0.0_linux_arm64.tar.gz\n":            "lists no archive",
		"abc  " + asset + "\n":                                "has no SHA-256 of " + asset,
		sum + "  " + asset + "\n" + sum + " *" + asset + "\n": "lists " + asset + " twice",
		strings.Repeat("x", 1<<20+1):                          "larger than 1 MiB",
	}
	for _, text := range slices.Sorted(maps.Keys(texts)) {
		h.Publish("acme/tool", "v1.0.0", "tool_1.0.0_checksums.txt", []byte(text))
		g.fails([]string{toolItem}, texts[text])
	}
}

func TestAnUpdateReadsTheChecksumFileAgain(t *testing.T) {
	g, h := newReleases(t)
	g.Commit("acme/tool", withPlugin("1.0.0"), "v1.0.0")
	h.Release("acme/tool", "v1.0.0", "tool", "1.0.0", archive(t, "one"), kerneltest.System)
	first := g.one(toolItem)
	g.pin(first)
	h.Release("acme/tool", "v1.0.0", "tool", "1.0.0", archive(t, "two"), kerneltest.System, "plan9_mips")
	if p := g.one(toolItem); p.Digest != first.Digest || p.Program != first.Program {
		t.Errorf("without an update = %+v, want what is locked", p)
	}
	pin := g.opts.Pins[toolItem]
	pin.Update = true
	g.opts.Pins[toolItem] = pin
	p := g.one(toolItem)
	if p.Commit != first.Commit || len(p.Binaries) != 2 || p.Digest == first.Digest || p.Program == first.Program {
		t.Errorf("update = %+v, want the archives of the release as it is", p)
	}
}
