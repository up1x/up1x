package main

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
)

const installScript = "../../install.sh"

// installer runs install.sh against a server of the files of releases, with a folder
// of its own as home.
type installer struct {
	t    *testing.T
	home string
	dir  string // where the program goes
	path string // PATH
}

// newInstaller serves files under the version where, in place of GitHub.
func newInstaller(t *testing.T, where string, files map[string][]byte) *installer {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, ok := files[strings.TrimPrefix(r.URL.Path, "/up1x/up1x/releases/download/v"+where+"/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(data)
	}))
	t.Cleanup(s.Close)
	curl, err := exec.LookPath("curl")
	if err != nil {
		t.Fatal(err)
	}
	mktemp, err := exec.LookPath("mktemp")
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	in := &installer{t: t, home: home, dir: filepath.Join(home, ".local", "bin")}
	// The curl of the test leads what is for GitHub to the server.
	in.tool("curl", "for a; do shift; case $a in https://github.com/*) a="+s.URL+"/${a#https://github.com/} ;; esac; set -- \"$@\" \"$a\"; done\nexec "+curl+" \"$@\"\n")
	// That of macOS does not look at TMPDIR, and left has to see what stays.
	in.tool("mktemp", "[ \"$*\" != -d ] || set -- -d \"$TMPDIR/tmp.XXXXXX\"\nexec "+mktemp+" \"$@\"\n")
	in.path = filepath.Join(home, "tools") + ":/usr/bin:/bin"
	return in
}

// tool puts a program before those of the system.
func (in *installer) tool(name, script string) {
	in.t.Helper()
	if err := os.MkdirAll(filepath.Join(in.home, "tools"), 0o700); err != nil {
		in.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(in.home, "tools", name), []byte("#!/bin/sh\n"+script), 0o700); err != nil {
		in.t.Fatal(err)
	}
}

// run gives script to sh, as curl does, and returns what it prints and whether it
// succeeds.
func (in *installer) run(script []byte, env ...string) (string, bool) {
	in.t.Helper()
	cmd := exec.CommandContext(in.t.Context(), "/bin/sh")
	cmd.Dir = in.home
	cmd.Stdin = bytes.NewReader(script)
	cmd.Env = append([]string{"HOME=" + in.home, "TMPDIR=" + in.home, "PATH=" + in.path}, env...)
	out, err := cmd.CombinedOutput()
	if _, ok := errors.AsType[*exec.ExitError](err); err != nil && !ok {
		in.t.Fatal(err)
	}
	return string(out), err == nil
}

// left returns the files and the empty folders that a run left in the home folder,
// besides the tools.
func (in *installer) left() []string {
	in.t.Helper()
	var files []string
	err := filepath.WalkDir(in.home, func(name string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() && d.Name() == "tools" {
			return fs.SkipDir
		}
		if err != nil {
			return err
		}
		if d.IsDir() {
			if inside, err := os.ReadDir(name); err != nil || len(inside) != 0 {
				return err
			}
		}
		name, err = filepath.Rel(in.home, name)
		files = append(files, name)
		return err
	})
	if err != nil {
		in.t.Fatal(err)
	}
	return files
}

// says returns what the installed program prints as its version.
func (in *installer) says() string {
	in.t.Helper()
	out, err := exec.CommandContext(in.t.Context(), filepath.Join(in.dir, "up1x"), "version").CombinedOutput()
	if err != nil {
		in.t.Fatalf("up1x version: %v: %s", err, out)
	}
	return string(out)
}

func archiveOf(version string) string {
	return "up1x_" + version + "_" + runtime.GOOS + "_" + runtime.GOARCH + ".tar.gz"
}

// releaseFiles makes the archive of this system and the checksums of a release, whose
// program only tells its version.
func releaseFiles(t *testing.T, version string) map[string][]byte {
	t.Helper()
	dir := t.TempDir()
	program, archive := filepath.Join(dir, "up1x"), filepath.Join(dir, archiveOf(version))
	if err := os.WriteFile(program, []byte("#!/bin/sh\necho up1x "+version+" test\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeArchive(archive, []string{"../../LICENSE", program}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	return map[string][]byte{
		archiveOf(version):                   data,
		"up1x_" + version + "_checksums.txt": fmt.Appendf(nil, "%064d  up1x_%s_plan9_mips.tar.gz\n%x  %s\n", 0, version, sha256.Sum256(data), archiveOf(version)),
	}
}

func script(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile(installScript)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestTheInstallScriptInstallsTheVersionAskedForAndReplacesAnother(t *testing.T) {
	t.Parallel()
	in := newInstaller(t, "0.1.0-alpha.2", releaseFiles(t, "0.1.0-alpha.2"))
	if err := os.MkdirAll(in.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(in.dir, "up1x"), []byte("the old one"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, ok := in.run(script(t), "UP1X_VERSION=0.1.0-alpha.2")
	if !ok || !strings.Contains(out, in.dir+" is not in your PATH") {
		t.Errorf("install.sh = %v %q, want it done, and a word on the PATH", ok, out)
	}
	if got := in.says(); got != "up1x 0.1.0-alpha.2 test\n" {
		t.Errorf("up1x version = %q", got)
	}
	if got := in.left(); !slices.Equal(got, []string{".local/bin/up1x"}) {
		t.Errorf("install.sh left %q, want the program alone", got)
	}
	if info, err := os.Stat(filepath.Join(in.dir, "up1x")); err != nil || info.Mode().Perm() != 0o755 {
		t.Errorf("mode of up1x = %v %v, want 0755", info.Mode(), err)
	}

	// Into another folder, which is in the PATH; the version may be written as the tag.
	in.dir = filepath.Join(in.home, "my programs")
	in.path += ":" + in.dir
	if out, ok := in.run(script(t), "UP1X_VERSION=v0.1.0-alpha.2", "UP1X_INSTALL_DIR="+in.dir); !ok || strings.Contains(out, "PATH") {
		t.Errorf("install.sh into %s = %v %q, want it done without a word on the PATH", in.dir, ok, out)
	}
	if got := in.says(); got != "up1x 0.1.0-alpha.2 test\n" {
		t.Errorf("up1x version = %q", got)
	}
}

func TestTheInstallScriptInstallsNothingThatIsNotRight(t *testing.T) {
	t.Parallel()
	const version = "0.1.0-alpha.1"
	good := releaseFiles(t, version)
	for _, c := range []struct {
		name, uname, version string
		change               func(map[string][]byte)
		want                 string
	}{
		{name: "another archive than the checksum is of", version: version, want: "the checksum of " + archiveOf(version), change: func(f map[string][]byte) {
			f[archiveOf(version)] = append(slices.Clone(f[archiveOf(version)]), 0)
		}},
		{name: "no checksum of the archive", version: version, want: "the checksum of " + archiveOf(version), change: func(f map[string][]byte) { f["up1x_"+version+"_checksums.txt"] = nil }},
		{name: "no archive", version: version, want: "cannot download " + archiveOf(version), change: func(f map[string][]byte) { delete(f, archiveOf(version)) }},
		{name: "a version that does not exist", version: "9.9.9", want: "cannot download up1x_9.9.9_checksums.txt"},
		{name: "a version that is a path", version: "../v" + version, want: "is not a version"},
		{name: "no version", want: "| UP1X_VERSION=" + version + " sh"},
		{name: "Windows", version: version, uname: "MINGW64_NT-10.0", want: "WSL"},
		{name: "another system", version: version, uname: "FreeBSD", want: "only on Linux and macOS"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			files := maps.Clone(good)
			if c.change != nil {
				c.change(files)
			}
			in := newInstaller(t, version, files)
			if c.uname != "" {
				in.tool("uname", "echo "+c.uname+"\n")
			}
			out, ok := in.run(script(t), "UP1X_VERSION="+c.version)
			if left := in.left(); ok || !strings.Contains(out, c.want) || len(left) != 0 {
				t.Errorf("install.sh = %v %q and left %q, want it to fail with %q and leave nothing", ok, out, left, c.want)
			}
		})
	}
}

func TestAWrongChecksumLeavesTheInstalledProgramAsItWas(t *testing.T) {
	t.Parallel()
	const version = "0.1.0-alpha.1"
	files := releaseFiles(t, version)
	files[archiveOf(version)] = append(files[archiveOf(version)], 0)
	in := newInstaller(t, version, files)
	if err := os.MkdirAll(in.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(in.dir, "up1x"), []byte("the old one"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, ok := in.run(script(t), "UP1X_VERSION="+version)
	if ok || !strings.Contains(out, "nothing was installed") {
		t.Errorf("install.sh = %v %q, want it to refuse the archive", ok, out)
	}
	if data, err := os.ReadFile(filepath.Join(in.dir, "up1x")); err != nil || string(data) != "the old one" {
		t.Errorf("the program is %q, %v; want the old one", data, err)
	}
	if got := in.left(); !slices.Equal(got, []string{".local/bin/up1x"}) {
		t.Errorf("install.sh left %q, want the old program alone", got)
	}
}

// TestAnInstallScriptThatWasCutOffRunsNothing cuts it after each line, and within the
// last one.
func TestAnInstallScriptThatWasCutOffRunsNothing(t *testing.T) {
	t.Parallel()
	const version = "0.1.0-alpha.1"
	in := newInstaller(t, version, releaseFiles(t, version))
	// On standard error, as the script takes what mktemp prints for itself.
	in.tool("curl", "echo it ran >&2\n")
	in.tool("mktemp", "echo it ran >&2\n")
	whole := script(t)
	end := bytes.LastIndex(whole, []byte("\nmain\n"))
	if end < 0 || end+len("\nmain\n") != len(whole) {
		t.Fatal("the last line of install.sh does not call main")
	}
	for i, b := range whole {
		if b != '\n' && i < end {
			continue
		}
		if i > end+len("mai") {
			break // main without its line end is whole
		}
		for _, cut := range [][]byte{whole[:i], whole[:i+1]} {
			if out, _ := in.run(cut, "UP1X_VERSION="+version); strings.Contains(out, "it ran") {
				t.Errorf("cut off at %q it ran something: %s", cut[max(0, len(cut)-30):], out)
			}
		}
	}
	if left := in.left(); len(left) != 0 {
		t.Errorf("it left %q", left)
	}
}

// versions matches each version of up1x that a page names.
var versions = regexp.MustCompile(`[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9a-z.]*[0-9a-z])?`)

// TestTheInstallScriptNamesTheLatestVersion keeps the commands that install up1x, and all
// of the page about that, at the version that is released next.
func TestTheInstallScriptNamesTheLatestVersion(t *testing.T) {
	t.Parallel()
	changelog, err := os.ReadFile("../../CHANGELOG.md")
	if err != nil {
		t.Fatal(err)
	}
	var version string
	for line := range strings.Lines(string(changelog)) {
		if v, ok := strings.CutPrefix(line, "## "); ok && v != "Unreleased\n" {
			version = strings.TrimSpace(v)
			break
		}
	}
	command := "curl -fsSL https://raw.githubusercontent.com/up1x/up1x/main/install.sh | UP1X_VERSION="
	for _, name := range []string{installScript, "../../README.md", "../../docs/install.md"} {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if n := strings.Count(string(data), command); n == 0 || n != strings.Count(string(data), command+version+" sh") {
			t.Errorf("%s has the command that installs up1x %d times, not always with %s", name, n, version)
		}
	}
	page, err := os.ReadFile("../../docs/install.md")
	if err != nil {
		t.Fatal(err)
	}
	found := versions.FindAllString(string(page), -1)
	if other := slices.DeleteFunc(slices.Clone(found), func(v string) bool { return v == version }); len(found) < 5 || len(other) != 0 {
		t.Errorf("docs/install.md names a version %d times, and %q among them; want only %s", len(found), other, version)
	}
}

// TestTheInstallScriptInstallsWhatMakeDistMade installs from the archives in the folder
// UP1X_TEST_DIST, as make dist wrote them.
func TestTheInstallScriptInstallsWhatMakeDistMade(t *testing.T) {
	t.Parallel()
	dist := os.Getenv("UP1X_TEST_DIST")
	if dist == "" {
		t.Skip("UP1X_TEST_DIST does not name the folder that make dist wrote to")
	}
	sums, err := filepath.Glob(filepath.Join(dist, "up1x_*_checksums.txt"))
	if err != nil || len(sums) != 1 {
		t.Fatalf("checksums of up1x in %s = %q, %v; want one", dist, sums, err)
	}
	version := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(sums[0]), "up1x_"), "_checksums.txt")
	files := map[string][]byte{}
	for _, name := range []string{filepath.Base(sums[0]), archiveOf(version)} {
		if files[name], err = os.ReadFile(filepath.Join(dist, name)); err != nil {
			t.Fatal(err)
		}
	}
	in := newInstaller(t, version, files)
	if out, ok := in.run(script(t), "UP1X_VERSION="+version); !ok {
		t.Fatalf("install.sh = %q", out)
	}
	if got := in.says(); !strings.HasPrefix(got, "up1x "+version+" "+runtime.GOOS+"/"+runtime.GOARCH) {
		t.Errorf("up1x version = %q, want %s", got, version)
	}
}
