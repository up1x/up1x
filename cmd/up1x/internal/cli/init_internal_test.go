package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"

	"github.com/up1x/up1x/kernel/object"
)

func TestTheNameOfAProjectComesFromItsFolder(t *testing.T) {
	t.Parallel()
	for folder, want := range map[string]string{
		"shop": "shop", "Toko Kopi": "toko-kopi", "my.app_v2": "my-app-v2", "--x--": "x", "Café": "caf", "...": "workspace", "日本": "workspace", "/": "workspace", "2026": "2026",
		strings.Repeat("a", 62) + "-bc": strings.Repeat("a", 62),
	} {
		got := projectName(folder)
		if err := object.CheckName(got); got != want || err != nil {
			t.Errorf("projectName(%q) = %q (%v), want %q", folder, got, err, want)
		}
	}
}

func TestANewWorkspaceAsksForTheVersionsOfTheOfficialPackages(t *testing.T) {
	t.Parallel()
	for name, version := range map[string]string{"exec": initExec, "runtime": initRuntime} {
		data, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "plugins", name, "up1x-package.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Package struct{ Version string }
		}
		if err := yaml.Unmarshal(data, &doc); err != nil {
			t.Fatal(err)
		}
		if doc.Package.Version != version {
			t.Errorf("up1x init asks for %s %s, and the Package is at %s", name, version, doc.Package.Version)
		}
	}
}
