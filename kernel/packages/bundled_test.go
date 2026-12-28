package packages_test

import (
	"strings"
	"testing"
	"testing/fstest"

	"github.com/up1x/up1x/kernel/packages"
)

// bundle is a Package of up1x with a plugin, whose file has more.
func bundle(more string) []packages.Bundle {
	return []packages.Bundle{{Name: "tool", Args: []string{"run", "tool"}, Files: fstest.MapFS{
		"up1x-package.yaml": {Data: []byte("package: { name: tool }\nplugin: { type: exec, protocol: \"1\"" + more + " }\n")},
		"README.md":         {Data: []byte("not of the Package")},
	}}}
}

func TestAPackageOfUp1xHasItsVersionAndADigestOfTheBuild(t *testing.T) {
	t.Parallel()
	load := func(version, build string) *packages.Package {
		t.Helper()
		pkgs, err := packages.LoadBundled(t.Context(), bundle(""), version, build)
		if err != nil {
			t.Fatal(err)
		}
		return pkgs[0]
	}
	p := load("0.1.0", "0.1.0")
	if p.Name() != "tool" || p.Version.String() != "0.1.0" || p.Manifest.Object.Spec["version"] != "0.1.0" || p.Source.Item != "built-in" || len(p.Args) != 2 {
		t.Errorf("the Package is %+v", p)
	}
	if again := load("0.1.0", "0.1.0"); again.Digest != p.Digest {
		t.Error("the same up1x gives another digest")
	}
	for name, q := range map[string]*packages.Package{"version": load("0.2.0", "0.2.0"), "build": load("0.1.0", "0.1.0+abc")} {
		if q.Digest == p.Digest {
			t.Errorf("another %s gives the same digest", name)
		}
	}
}

func TestAPackageOfUp1xNamesNoProgram(t *testing.T) {
	t.Parallel()
	if _, err := packages.LoadBundled(t.Context(), bundle(", entry: bin/tool"), "0.1.0", ""); err == nil || !strings.Contains(err.Error(), "built-in/tool/up1x-package.yaml:2:") || !strings.Contains(err.Error(), "has no entry") {
		t.Errorf("LoadBundled = %v, want the entry refused with its line", err)
	}
}
