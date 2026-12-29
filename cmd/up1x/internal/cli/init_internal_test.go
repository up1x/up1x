package cli

import (
	"strings"
	"testing"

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

func TestTheNameOfAFileIsReadBackFromTheListThatInitWrites(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"job.yaml", "my job.yaml", "a #b.yaml", "a: b.yaml", "- a.yaml", "? a.yaml", "? a: b.yaml", "&a.yaml", "*a.yaml", "!a.yaml", "'a.yaml", `\[a\].yaml`, "a\nb.yaml", " a.yaml", "@a.yaml", "%a.yaml", "|a.yaml", "é.yaml", "---a.yaml", "a\u0085b.yaml"} {
		list, _ := parseLine("include:\n  - " + quoted(name) + "\n")["include"].([]any)
		if len(list) != 1 || list[0] != any(name) {
			t.Errorf("%q is written %s and read as %q", name, quoted(name), list)
		}
	}
}
