package workspace_test

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/workspace"
	"github.com/up1x/up1x/kernel/yamlval"
)

// tree writes files, paths mapped to contents, into a new folder and returns
// the folder.
func tree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for p, content := range files {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func load(t *testing.T, dir string) (*workspace.Files, error) {
	t.Helper()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return workspace.Load(root, "up1x.yaml")
}

func mustLoad(t *testing.T, dir string) *workspace.Files {
	t.Helper()
	files, err := load(t, dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return files
}

// loadErrors loads dir and returns its problems, which there must be.
func loadErrors(t *testing.T, dir string) yamlval.Errors {
	t.Helper()
	files, err := load(t, dir)
	if err == nil {
		t.Fatalf("Load = %+v, want an error", files)
	}
	list, ok := errors.AsType[yamlval.Errors](err)
	if !ok {
		t.Fatalf("Load error %T is not a yamlval.Errors: %v", err, err)
	}
	return list
}

// wantError checks that list has a problem at file:line:column whose message
// contains msg. A zero line matches any position in the file.
func wantError(t *testing.T, list yamlval.Errors, file string, line, column int, msg string) {
	t.Helper()
	for _, e := range list {
		if e.Pos.File == file && (line == 0 || e.Pos.Line == line && e.Pos.Column == column) && strings.Contains(e.Msg, msg) {
			return
		}
	}
	t.Errorf("errors:\n%v\nwant one at %s:%d:%d containing %q", list, file, line, column, msg)
}

const shortForm = `up1x: 1
project:
  name: shop
  description: Online shop
  repository: https://github.com/example/shop
  homepage: https://shop.example
  license: Apache-2.0
  authors: [ { name: Alex, email: alex@example.com, url: https://alex.example } ]
  timezone: Asia/Makassar
  profile: local
groups:
  finance: [user:alex]
packages: [runtime@^0.1.0-alpha.1, github.com/example/webapp@^1.2]
include: ["app/**/*.yaml"]
policies:
  - { name: prod-needs-approval, kind: Service, approve: owner }
traits:
  - { kind: Tool, action: purge, set: { effect: write, reversibility: irreversible } }
webapps:
  shop-web:
    image: ghcr.io/example/shop:2.0
    metadata: { labels: { env: prod } }
---
apiVersion: up1x.dev/v1alpha1
kind: Secret
metadata: { name: tg-token }
spec: { source: store, keys: [token] }
`

// manifestForm is the short form written as a Project manifest.
const manifestForm = `apiVersion: up1x.dev/v1alpha1
kind: Project
metadata: { name: shop }
spec:
  description: Online shop
  repository: https://github.com/example/shop
  homepage: https://shop.example
  license: Apache-2.0
  authors: [ { name: Alex, email: alex@example.com, url: https://alex.example } ]
  timezone: Asia/Makassar
  profile: local
  groups:
    finance: [user:alex]
  packages: [runtime@^0.1.0-alpha.1, github.com/example/webapp@^1.2]
  include: ["app/**/*.yaml"]
  policies:
    - { name: prod-needs-approval, kind: Service, approve: owner }
  traits:
    - { kind: Tool, action: purge, set: { effect: write, reversibility: irreversible } }
  webapps:
    shop-web:
      image: ghcr.io/example/shop:2.0
      metadata: { labels: { env: prod } }
---
apiVersion: up1x.dev/v1alpha1
kind: Secret
metadata: { name: tg-token }
spec: { source: store, keys: [token] }
`

func TestShortFormBecomesTheProjectManifest(t *testing.T) {
	t.Parallel()
	files := mustLoad(t, tree(t, map[string]string{"up1x.yaml": shortForm}))
	wantSpec := map[string]any{
		"description": "Online shop",
		"repository":  "https://github.com/example/shop",
		"homepage":    "https://shop.example",
		"license":     "Apache-2.0",
		"authors":     []any{map[string]any{"name": "Alex", "email": "alex@example.com", "url": "https://alex.example"}},
		"timezone":    "Asia/Makassar",
		"profile":     "local",
		"groups":      map[string]any{"finance": []any{"user:alex"}},
		"packages":    []any{"runtime@^0.1.0-alpha.1", "github.com/example/webapp@^1.2"},
		"include":     []any{"app/**/*.yaml"},
		"policies":    []any{map[string]any{"name": "prod-needs-approval", "kind": "Service", "approve": "owner"}},
		"traits": []any{map[string]any{
			"kind": "Tool", "action": "purge",
			"set": map[string]any{"effect": "write", "reversibility": "irreversible"},
		}},
		"webapps": map[string]any{"shop-web": map[string]any{
			"image":    "ghcr.io/example/shop:2.0",
			"metadata": map[string]any{"labels": map[string]any{"env": "prod"}},
		}},
	}
	want := object.Object{
		APIVersion: "up1x.dev/v1alpha1",
		Kind:       "Project",
		Metadata:   object.Meta{Name: "shop"},
		Spec:       wantSpec,
	}
	if diff := cmp.Diff(want, files.Project.Object); diff != "" {
		t.Errorf("Project (-want +got):\n%s", diff)
	}
	if len(files.Manifests) != 1 || files.Manifests[0].Object.Kind != "Secret" || files.Manifests[0].Object.Metadata.Name != "tg-token" {
		t.Errorf("Manifests = %+v, want the Secret tg-token", files.Manifests)
	}
	if len(files.Shorthands) != 1 {
		t.Fatalf("Shorthands = %+v, want one", files.Shorthands)
	}
	s := files.Shorthands[0]
	wantMeta := object.Meta{Name: "shop-web", Labels: map[string]string{"env": "prod"}}
	if s.Key != "webapps" || !cmp.Equal(wantMeta, s.Metadata) || !cmp.Equal(map[string]any{"image": "ghcr.io/example/shop:2.0"}, s.Spec) {
		t.Errorf("shorthand = %+v", s)
	}
	if diff := cmp.Diff([]string{"up1x.yaml"}, files.Paths); diff != "" {
		t.Errorf("Paths (-want +got):\n%s", diff)
	}
}

func TestManifestFormGivesTheSameObjects(t *testing.T) {
	t.Parallel()
	short := mustLoad(t, tree(t, map[string]string{"up1x.yaml": shortForm}))
	full := mustLoad(t, tree(t, map[string]string{"up1x.yaml": manifestForm}))
	if diff := cmp.Diff(short.Project.Object, full.Project.Object); diff != "" {
		t.Errorf("Project (-short +manifest):\n%s", diff)
	}
	if diff := cmp.Diff(short.Shorthands[0].Metadata, full.Shorthands[0].Metadata); diff != "" {
		t.Errorf("shorthand metadata (-short +manifest):\n%s", diff)
	}
}

func TestPositionsPointIntoTheFileAsWritten(t *testing.T) {
	t.Parallel()
	short := mustLoad(t, tree(t, map[string]string{"up1x.yaml": shortForm}))
	full := mustLoad(t, tree(t, map[string]string{"up1x.yaml": manifestForm}))
	tests := []struct {
		files        *workspace.Files
		ptr          string
		line, column int
	}{
		{files: short, ptr: "/metadata/name", line: 3, column: 3},
		{files: short, ptr: "/spec/timezone", line: 9, column: 3},
		{files: short, ptr: "/spec/include/0", line: 14, column: 11},
		{files: short, ptr: "/spec/webapps/shop-web/image", line: 21, column: 5},
		{files: full, ptr: "/metadata/name", line: 3, column: 13},
		{files: full, ptr: "/spec/timezone", line: 10, column: 3},
		{files: full, ptr: "/spec/webapps/shop-web/image", line: 22, column: 7},
	}
	for _, tt := range tests {
		got := tt.files.Project.Position(tt.ptr)
		if got.Line != tt.line || got.Column != tt.column {
			t.Errorf("Project.Position(%q) = %v, want line %d, column %d", tt.ptr, got, tt.line, tt.column)
		}
	}
	for _, f := range []struct {
		files                   *workspace.Files
		name, image, label, sec int
	}{{short, 20, 21, 22, 26}, {full, 21, 22, 23, 27}} {
		s := f.files.Shorthands[0]
		if got := s.Position("/metadata/name"); got.Line != f.name {
			t.Errorf("shorthand name at %v, want line %d", got, f.name)
		}
		if got := s.Position("/spec/image"); got.Line != f.image {
			t.Errorf("shorthand image at %v, want line %d", got, f.image)
		}
		if got := s.Position("/metadata/labels/env"); got.Line != f.label {
			t.Errorf("shorthand label at %v, want line %d", got, f.label)
		}
		if got := f.files.Manifests[0].Position("/metadata/name"); got.Line != f.sec {
			t.Errorf("Secret name at %v, want line %d", got, f.sec)
		}
	}
}

func TestShortFormNeedsItsVersionAndProjectName(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, in     string
		line, column int
		msg          string
	}{
		{"no version", "project: { name: shop }\n", 1, 1, "must have up1x: 1"},
		{"version 2", "up1x: 2\nproject: { name: shop }\n", 1, 1, "version 2 of the short form is not supported"},
		{"version as a string", "up1x: \"1\"\nproject: { name: shop }\n", 1, 1, "must be the number 1"},
		{"no project", "up1x: 1\n", 1, 1, "must have project.name"},
		{"no project name", "up1x: 1\nproject: { description: x }\n", 2, 1, `missing required field "name"`},
		{"bad project name", "up1x: 1\nproject: { name: Shop }\n", 2, 12, "lowercase letters"},
		{"unknown project field", "up1x: 1\nproject: { name: shop, groups: {} }\n", 2, 24, `unknown field "groups" of project`},
		{"project field at the root", "up1x: 1\nproject: { name: shop }\ndescription: x\n", 3, 1, "write it under project"},
		{"kind without apiVersion", "up1x: 1\nproject: { name: shop }\nkind: Secret\n", 3, 1, "needs both apiVersion and kind"},
		{"reserved key", "up1x: 1\nproject: { name: shop }\nspec: {}\n", 3, 1, "reserved key"},
		{"typo in a field", "up1x: 1\nproject: { name: shop, timezone: 5 }\n", 2, 24, "got number, want string"},
		{"bad shorthand item name", "up1x: 1\nproject: { name: shop }\nwebapps: { Web: {} }\n", 3, 12, `field name "Web" is not valid`},
		{"bad shorthand metadata", "up1x: 1\nproject: { name: shop }\nwebapps: { web: { metadata: { owner: x } } }\n", 3, 31, `unknown field "owner"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			list := loadErrors(t, tree(t, map[string]string{"up1x.yaml": tt.in}))
			wantError(t, list, "up1x.yaml", tt.line, tt.column, tt.msg)
		})
	}
}

func TestShortFormIsOnlyTheFirstDocumentOfTheEntryFile(t *testing.T) {
	t.Parallel()
	secret := "apiVersion: up1x.dev/v1alpha1\nkind: Secret\nmetadata: { name: s }\n"
	short := "up1x: 1\nproject: { name: shop }\n"
	list := loadErrors(t, tree(t, map[string]string{"up1x.yaml": secret + "---\n" + short}))
	wantError(t, list, "up1x.yaml", 5, 1, "only the first document of the entry file")
	list = loadErrors(t, tree(t, map[string]string{"up1x.yaml": short + "---\n" + short}))
	wantError(t, list, "up1x.yaml", 4, 1, "only the first document of the entry file")
}

func TestExactlyOneProjectInTheEntryFile(t *testing.T) {
	t.Parallel()
	project := "apiVersion: up1x.dev/v1alpha1\nkind: Project\nmetadata: { name: shop }\n"
	list := loadErrors(t, tree(t, map[string]string{"up1x.yaml": "up1x: 1\nproject: { name: shop }\n---\n" + project}))
	wantError(t, list, "up1x.yaml", 6, 13, "exactly one Project; the first is declared at up1x.yaml:2:12")
	list = loadErrors(t, tree(t, map[string]string{"up1x.yaml": "apiVersion: up1x.dev/v1alpha1\nkind: Secret\nmetadata: { name: s }\n"}))
	wantError(t, list, "up1x.yaml", 0, 0, "declares no Project")
	list = loadErrors(t, tree(t, map[string]string{"up1x.yaml": "apiVersion: up1x.dev/v1alpha1\nkind: Project\nmetadata: { name: shop }\nspec: { name: shop }\n"}))
	wantError(t, list, "up1x.yaml", 4, 9, `field name "name" is not allowed here`)
}

func TestIncludeMatchesFilesInsideTheWorkspaceOnly(t *testing.T) {
	t.Parallel()
	secret := func(name string) string {
		return "apiVersion: up1x.dev/v1alpha1\nkind: Secret\nmetadata: { name: " + name + " }\n"
	}
	dir := tree(t, map[string]string{
		"up1x.yaml":         "up1x: 1\nproject: { name: shop }\ninclude: [\"**/*.yaml\"]\n",
		"up1x.prod.yaml":    "not: a manifest\n",
		".up1x/x.yaml":      "not: a manifest\n",
		"app/a.yaml":        secret("a"),
		"app/b/c.yaml":      secret("c"),
		"app.yaml":          secret("top"),
		"sub/up1x.yaml":     "up1x: 1\nproject: { name: sub }\n",
		"sub/inner/x.yaml":  "not: a manifest\n",
		"app/up1x.dev.yaml": secret("dev"),
		"app/notes.txt":     "not yaml",
	})
	files := mustLoad(t, dir)
	want := []string{"up1x.yaml", "app.yaml", "app/a.yaml", "app/b/c.yaml", "app/up1x.dev.yaml"}
	if diff := cmp.Diff(want, files.Paths); diff != "" {
		t.Errorf("Paths (-want +got):\n%s", diff)
	}
	var names []string
	for _, m := range files.Manifests {
		names = append(names, m.Object.Metadata.Name)
	}
	if diff := cmp.Diff([]string{"top", "a", "c", "dev"}, names); diff != "" {
		t.Errorf("manifests (-want +got):\n%s", diff)
	}
}

func TestIncludePatternsAreScopedToTheirFolder(t *testing.T) {
	t.Parallel()
	secret := "apiVersion: up1x.dev/v1alpha1\nkind: Secret\nmetadata: { name: a }\n"
	dir := tree(t, map[string]string{
		"up1x.yaml":           "up1x: 1\nproject: { name: shop }\ninclude: [\"app/**/*.yaml\"]\n",
		"app/x/a.yaml":        secret,
		"other/b.yaml":        "not: a manifest\n",
		"apps/c.yaml":         "not: a manifest\n",
		"app.yaml":            "not: a manifest\n",
		"app/x/README.md":     "text",
		"app/x/y/z/deep.yaml": strings.Replace(secret, "name: a", "name: deep", 1),
	})
	files := mustLoad(t, dir)
	if diff := cmp.Diff([]string{"up1x.yaml", "app/x/a.yaml", "app/x/y/z/deep.yaml"}, files.Paths); diff != "" {
		t.Errorf("Paths (-want +got):\n%s", diff)
	}
}

func TestBadIncludePatternsAreRejected(t *testing.T) {
	t.Parallel()
	list := loadErrors(t, tree(t, map[string]string{
		"up1x.yaml": "up1x: 1\nproject: { name: shop }\ninclude:\n  - ../x/*.yaml\n  - /etc/*.yaml\n  - ./app/*.yaml\n  - a//b.yaml\n  - a/[\n  - \"\"\n",
	}))
	wantError(t, list, "up1x.yaml", 4, 5, "must stay inside the workspace")
	wantError(t, list, "up1x.yaml", 5, 5, "must be relative to the workspace")
	wantError(t, list, "up1x.yaml", 6, 5, "must be a clean path")
	wantError(t, list, "up1x.yaml", 7, 5, "must be a clean path")
	wantError(t, list, "up1x.yaml", 8, 5, "is not a valid glob")
	wantError(t, list, "up1x.yaml", 9, 5, "cannot be empty")
}

func TestSymbolicLinksCannotLeaveTheWorkspace(t *testing.T) {
	t.Parallel()
	outside := tree(t, map[string]string{"secret.yaml": "apiVersion: up1x.dev/v1alpha1\nkind: Secret\nmetadata: { name: out }\n"})
	dir := tree(t, map[string]string{
		"up1x.yaml":    "up1x: 1\nproject: { name: shop }\ninclude: [\"app/**/*.yaml\"]\n",
		"other/o.yaml": "apiVersion: up1x.dev/v1alpha1\nkind: Secret\nmetadata: { name: o }\n",
	})
	if err := os.MkdirAll(filepath.Join(dir, "app"), 0o755); err != nil {
		t.Fatal(err)
	}
	links := map[string]string{
		"app/link.yaml":   filepath.Join(outside, "secret.yaml"),
		"app/inside.yaml": filepath.Join("..", "other", "o.yaml"),
		"app/dir.yaml":    filepath.Join("..", "other"),
	}
	for link, target := range links {
		if err := os.Symlink(target, filepath.Join(dir, filepath.FromSlash(link))); err != nil {
			t.Fatal(err)
		}
	}
	list := loadErrors(t, dir)
	wantError(t, list, "app/link.yaml", 0, 0, "cannot read the file")
	if len(list) != 1 {
		t.Errorf("errors:\n%v\nwant only the link that leaves the workspace", list)
	}

	if err := os.Remove(filepath.Join(dir, "app", "link.yaml")); err != nil {
		t.Fatal(err)
	}
	files := mustLoad(t, dir)
	if diff := cmp.Diff([]string{"up1x.yaml", "app/inside.yaml"}, files.Paths); diff != "" {
		t.Errorf("Paths (-want +got):\n%s", diff)
	}
}

func TestKindsThatFilesCannotDeclare(t *testing.T) {
	t.Parallel()
	doc := func(apiVersion, kind string) string {
		return "apiVersion: " + apiVersion + "\nkind: " + kind + "\nmetadata: { name: x }\n"
	}
	entry := "up1x: 1\nproject: { name: shop }\ninclude: [\"app/*.yaml\"]\n"
	tests := []struct {
		name, file, content, msg string
		line, column             int
	}{
		{"short form in an included file", "app/a.yaml", "up1x: 1\nproject: { name: other }\n", "holds manifests only", 1, 1},
		{"Project in an included file", "app/a.yaml", doc("up1x.dev/v1alpha1", "Project"), "only in the entry file", 2, 1},
		{"Definition in an included file", "app/a.yaml", doc("up1x.dev/v1alpha1", "Definition"), `after the lines "package: { name: <name>, version: 0.1.0 }" and "---"`, 2, 1},
		{"Definition without apiVersion in an included file", "app/a.yaml", "kind: Definition\nmetadata: { name: x }\n", `after the lines "package: { name: <name>, version: 0.1.0 }" and "---"`, 1, 1},
		{"Run in an included file", "app/a.yaml", doc("up1x.dev/v1alpha1", "Run"), "written by the kernel", 2, 1},
		{"Package in an included file", "app/a.yaml", doc("up1x.dev/v1alpha1", "Package"), "up1x-package.yaml", 2, 1},
		{"Definition in the entry file", "up1x.yaml", entry + "---\n" + doc("up1x.dev/v1alpha1", "Definition"), `after the lines "package: { name: <name>, version: 0.1.0 }" and "---"`, 6, 1},
		{"Definition without apiVersion in the entry file", "up1x.yaml", entry + "---\nkind: Definition\nmetadata: { name: x }\n", `after the lines "package: { name: <name>, version: 0.1.0 }" and "---"`, 5, 1},
		{"Definition alone in the entry file", "up1x.yaml", "kind: Definition\nmetadata: { name: x }\n", `after the lines "package: { name: <name>, version: 0.1.0 }" and "---"`, 1, 1},
		{"Run in the entry file", "up1x.yaml", entry + "---\n" + doc("up1x.dev/v1alpha1", "Run"), "written by the kernel", 6, 1},
		{"Input in the entry file", "up1x.yaml", entry + "---\n" + doc("up1x.dev/v1alpha1", "Input"), "written by the kernel", 6, 1},
		{"Plugin in the entry file", "up1x.yaml", entry + "---\n" + doc("up1x.dev/v1alpha1", "Plugin"), "written by the kernel", 6, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			files := map[string]string{"up1x.yaml": entry}
			files[tt.file] = tt.content
			list := loadErrors(t, tree(t, files))
			wantError(t, list, tt.file, tt.line, tt.column, tt.msg)
		})
	}
}

func TestAnObjectDeclaredTwiceIsRejectedWithBothPositions(t *testing.T) {
	t.Parallel()
	secret := "apiVersion: up1x.dev/v1alpha1\nkind: Secret\nmetadata: { name: tg-token }\n"
	list := loadErrors(t, tree(t, map[string]string{
		"up1x.yaml":  "up1x: 1\nproject: { name: shop }\ninclude: [\"app/*.yaml\"]\n---\n" + secret,
		"app/a.yaml": "# again\n" + secret,
	}))
	wantError(t, list, "app/a.yaml", 4, 13, "Secret tg-token is declared twice; it is first declared at up1x.yaml:7:13")

	// A plugin kind, twice in one file, and the same name in another kind.
	svc := "apiVersion: runtime.example.dev/v1\nkind: Service\nmetadata: { name: web }\n"
	list = loadErrors(t, tree(t, map[string]string{
		"up1x.yaml": "up1x: 1\nproject: { name: shop }\n---\n" + svc + "---\n" + svc + "---\n" + strings.Replace(svc, "Service", "Job", 1),
	}))
	if len(list) != 1 {
		t.Errorf("errors:\n%v\nwant one", list)
	}
	wantError(t, list, "up1x.yaml", 10, 13, "Service web is declared twice; it is first declared at up1x.yaml:6:13")
}

func TestValidationErrorsNameTheFieldInTheFile(t *testing.T) {
	t.Parallel()
	list := loadErrors(t, tree(t, map[string]string{
		"up1x.yaml":  "up1x: 1\nproject: { name: shop }\ninclude: [\"app/*.yaml\"]\n",
		"app/s.yaml": "apiVersion: up1x.dev/v1alpha1\nkind: Secret\nmetadata:\n  name: s\nspec:\n  keys: token\n  sourse: store\n",
	}))
	wantError(t, list, "app/s.yaml", 6, 3, "got string, want array")
	wantError(t, list, "app/s.yaml", 7, 3, `unknown field "sourse"`)
}

func TestPluginKindManifestsAreCheckedForTheirIdentity(t *testing.T) {
	t.Parallel()
	list := loadErrors(t, tree(t, map[string]string{
		"up1x.yaml": "up1x: 1\nproject: { name: shop }\n---\napiVersion: example.dev\nkind: service\nmetadata: { name: Web, namespace: prod }\n",
	}))
	wantError(t, list, "up1x.yaml", 4, 1, "must be <group>/<version>")
	wantError(t, list, "up1x.yaml", 5, 1, "must start with an uppercase letter")
	wantError(t, list, "up1x.yaml", 6, 13, "lowercase letters")
	wantError(t, list, "up1x.yaml", 6, 24, `namespace "prod" is not supported`)

	list = loadErrors(t, tree(t, map[string]string{
		"up1x.yaml": "up1x: 1\nproject: { name: shop }\n---\napiVersion: example.dev/v1\nkind: Service\nmetadata: { name: web, labelz: {} }\nspecc: {}\n",
	}))
	wantError(t, list, "up1x.yaml", 6, 24, `unknown field "labelz"`)
}

func TestErrorsAreSortedAndCollectedAcrossFiles(t *testing.T) {
	t.Parallel()
	list := loadErrors(t, tree(t, map[string]string{
		"up1x.yaml":  "up1x: 1\nproject: { name: shop, timezone: 5 }\ninclude: [\"app/*.yaml\"]\n",
		"app/b.yaml": "x: 0x1\n",
		"app/a.yaml": "not: a manifest\n",
	}))
	var got []string
	for _, e := range list {
		got = append(got, e.Pos.String())
	}
	want := []string{"app/a.yaml:1:1", "app/b.yaml:1:4", "up1x.yaml:2:24"}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("(-want +got):\n%s", diff)
	}
}

func TestEntryFileThatCannotBeRead(t *testing.T) {
	t.Parallel()
	_, err := load(t, t.TempDir())
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Load without an entry file = %v, want fs.ErrNotExist", err)
	}
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	for _, entry := range []string{"../up1x.yaml", "/up1x.yaml", "."} {
		if _, err := workspace.Load(root, entry); err == nil {
			t.Errorf("Load(%q) succeeded", entry)
		}
	}
}

func TestShorthandAnnotations(t *testing.T) {
	t.Parallel()
	files := mustLoad(t, tree(t, map[string]string{
		"up1x.yaml": "up1x: 1\nproject: { name: shop }\ndatabases:\n  main:\n    size: 10\n    metadata: { annotations: { note: x, up1x.dev/ownership: observed } }\n  b: {}\n",
	}))
	if len(files.Shorthands) != 2 {
		t.Fatalf("Shorthands = %+v", files.Shorthands)
	}
	b, main := files.Shorthands[0], files.Shorthands[1]
	if b.Metadata.Name != "b" || len(b.Spec) != 0 {
		t.Errorf("first shorthand = %+v, want b", b)
	}
	wantMeta := object.Meta{Name: "main", Annotations: map[string]string{"note": "x", object.AnnotationOwnership: "observed"}}
	if diff := cmp.Diff(wantMeta, main.Metadata); diff != "" {
		t.Errorf("metadata (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff(map[string]any{"size": json.Number("10")}, main.Spec); diff != "" {
		t.Errorf("spec (-want +got):\n%s", diff)
	}
}
