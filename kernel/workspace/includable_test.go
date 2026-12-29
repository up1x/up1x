package workspace_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/up1x/up1x/kernel/workspace"
)

func TestTheIncludePatternOfAFileMatchesItAlone(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	const policy = "apiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: p }\nspec: { decision: deny }\n"
	const role = "---\napiVersion: up1x.dev/v1alpha1\nkind: Role\nmetadata: { name: r }\nspec: { rules: [] }\n"
	for name, content := range map[string]string{"a[1]{b}*.yaml": policy + role, "a1b.yaml": "x: 1\n", "b.yml": policy} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "folder.yaml"), 0o700); err != nil {
		t.Fatal(err)
	}
	patterns, groups, err := workspace.Includable(dir, func(group string) bool { return group == "up1x.dev" })
	if want := []string{`a\[1\]\{b\}\*.yaml`, "b.yml"}; err != nil || !slices.Equal(patterns, want) || len(groups) > 0 {
		t.Fatalf("Includable = %q, %q, %v; want %q", patterns, groups, err, want)
	}
	entry := "up1x: 1\nproject: { name: shop }\ninclude: ['" + patterns[0] + "']\n"
	if err := os.WriteFile(filepath.Join(dir, "up1x.yaml"), []byte(entry), 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	files, err := workspace.Load(root, "up1x.yaml")
	if err != nil || !slices.Equal(files.Paths, []string{"up1x.yaml", "a[1]{b}*.yaml"}) || len(files.Manifests) != 2 {
		t.Errorf("Load = %+v, %v; want the one file that the pattern is of", files, err)
	}
}
