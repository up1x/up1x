package packages_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/packages"
)

// author writes files and the built program bin/tool under a new folder.
func author(t *testing.T, files map[string]string, program string) string {
	t.Helper()
	built := map[string]file{}
	for name, content := range files {
		built[name] = file{content: content}
	}
	built["bin/tool"] = file{content: program, exec: true}
	return tree(t, built)
}

func build(t *testing.T, dir, name, out, goos, goarch string) *packages.Release {
	t.Helper()
	p, err := packages.LoadFile(t.Context(), dir, name)
	if err != nil {
		t.Fatalf("LoadFile: %v", err)
	}
	rel, err := packages.WriteRelease(p, out, goos, goarch)
	if err != nil {
		t.Fatalf("WriteRelease: %v", err)
	}
	return rel
}

func read(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestAReleaseThatWasBuiltIsInstalled(t *testing.T) {
	g, h := newReleases(t)
	files := withPlugin("1.0.0")
	files["README.md"] = "not part of the content"
	g.Commit("acme/tool", files, "v1.0.0")
	dir, out := author(t, files, "another system"), filepath.Join(t.TempDir(), "new", "dist")
	build(t, dir, "", out, "plan9", "mips")
	// An archive of another version, and other files, are not of the release.
	for _, name := range []string{"tool_0.9.0_plan9_mips.tar.gz", "notes.txt"} {
		write(t, filepath.Join(out, name), file{content: "old"})
	}
	write(t, filepath.Join(dir, "bin/tool"), file{content: "one", exec: true})
	rel := build(t, dir, "", out, runtime.GOOS, runtime.GOARCH)
	h.PublishFolder("acme/tool", "v1.0.0", out)

	p := g.one(toolItem)
	if got := read(t, p.Program); string(got) != "one" {
		t.Errorf("program = %q, want the one that was built", got)
	}
	if len(p.Binaries) != 2 || p.Digest != rel.Digest {
		t.Errorf("installed %+v with the digest %s, want both archives and %s", p.Binaries, p.Digest, rel.Digest)
	}
}

func TestTheDigestOfAReleaseCountsWhatThePatternsMatch(t *testing.T) {
	for name, c := range map[string]struct{ assets, out string }{
		"the program is an asset too":                 {"bin/*", "dist"},
		"the release is among the assets":             {"**", "dist"},
		"the release is in the folder of the Package": {"*", "."},
	} {
		t.Run(name, func(t *testing.T) {
			g, h := newReleases(t)
			files := withPlugin("1.0.0")
			files["up1x-package.yaml"] = strings.Replace(files["up1x-package.yaml"], "ui/*", c.assets, 1)
			files["bin/tool"] = "#!/bin/sh\n"
			// Not a file that a build writes, wherever it is.
			files["tool_data.tar.gz"] = "mine"
			g.Commit("acme/tool", files, "v1.0.0")
			dir := author(t, files, files["bin/tool"])
			out := filepath.Join(dir, c.out)
			write(t, filepath.Join(out, "tool_0.9.0_plan9_mips.tar.gz"), file{content: "old"})
			first := build(t, dir, "", out, runtime.GOOS, runtime.GOARCH)
			again := build(t, dir, "", out, runtime.GOOS, runtime.GOARCH)
			for _, asset := range []string{first.Archive, first.Checksums} {
				h.Publish("acme/tool", "v1.0.0", filepath.Base(asset), read(t, asset))
			}
			if p := g.one(toolItem); first.Digest != p.Digest || again.Digest != p.Digest {
				t.Errorf("digests = %s, then %s; want that of the installed Package, %s", first.Digest, again.Digest, p.Digest)
			}
		})
	}
}

func TestAPackageFileThatNoInstallReadsIsWarnedOf(t *testing.T) {
	t.Parallel()
	files := withPlugin("1.0.0")
	files["tool.yaml"] = files["up1x-package.yaml"]
	dir := author(t, files, "one")
	for name, want := range map[string]int{"": 0, "up1x-package.yaml": 0, "tool.yaml": 1} {
		p, err := packages.LoadFile(t.Context(), dir, name)
		if err != nil || len(p.Warnings) != want {
			t.Errorf("LoadFile(%q) = %+v, %v; want %d warnings", name, p, err, want)
		}
	}
}

func TestTheSameProgramGivesTheSameRelease(t *testing.T) {
	t.Parallel()
	short := withPlugin("1.0.0")
	short["tool.yaml"] = "apiVersion: up1x.dev/v1alpha1\nkind: Package\nmetadata: { name: tool }\n" +
		"spec:\n  version: 1.0.0\n  assets: [\"ui/*\"]\n  plugin: { type: exec, entry: bin/tool, protocol: \"1\" }\n"
	var want [2][]byte
	for i, name := range []string{"", "tool.yaml"} {
		rel := build(t, author(t, short, "one"), name, t.TempDir(), "linux", "amd64")
		got := [2][]byte{read(t, rel.Archive), read(t, rel.Checksums)}
		if i == 0 {
			want = got
			continue
		}
		if !bytes.Equal(got[0], want[0]) || !bytes.Equal(got[1], want[1]) {
			t.Errorf("the manifest gives %s, want the release of the short form, %s", got[1], want[1])
		}
	}
}

func TestAPackageThatInstallRefusesIsNotLoadedForItsAuthor(t *testing.T) {
	t.Parallel()
	files := withPlugin("1.0.0")
	files["machine.yaml"] = thing("x")
	dir := author(t, files, "one")
	if err := os.Chmod(filepath.Join(dir, "bin/tool"), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"":             "entry bin/tool is not executable",
		"machine.yaml": "this manifest is of kind",
		"missing.yaml": "cannot read the file",
	} {
		if _, err := packages.LoadFile(t.Context(), dir, name); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("LoadFile(%q) = %v, want %q", name, err, want)
		}
	}
}

func TestAnArchiveIsNamedAfterASystemOnly(t *testing.T) {
	t.Parallel()
	p, err := packages.LoadFile(t.Context(), author(t, withPlugin("1.0.0"), "one"), "")
	if err != nil {
		t.Fatal(err)
	}
	for _, goos := range []string{"", "../x", "Linux"} {
		if _, err := packages.WriteRelease(p, t.TempDir(), goos, "amd64"); !errors.Is(err, packages.ErrSystem) {
			t.Errorf("os %q: %v, want ErrSystem", goos, err)
		}
	}
}
