package packages_test

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/packages"
	"github.com/up1x/up1x/kernel/workspace"
	"github.com/up1x/up1x/kernel/yamlval"
)

// file is a file of a test tree.
type file struct {
	content string
	// exec makes the file executable.
	exec bool
	// link makes the file a symbolic link to content.
	link bool
}

// tree writes files under a new folder and returns its path, with symbolic
// links resolved.
func tree(t *testing.T, files map[string]file) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, f := range files {
		write(t, filepath.Join(dir, name), f)
	}
	return dir
}

func write(t *testing.T, p string, f file) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(p)
	if f.link {
		if err := os.Symlink(f.content, p); err != nil {
			t.Fatal(err)
		}
		return
	}
	mode := os.FileMode(0o600)
	if f.exec {
		mode = 0o700
	}
	if err := os.WriteFile(p, []byte(f.content), mode); err != nil {
		t.Fatal(err)
	}
}

// load loads the Packages of the workspace in dir, whose local Packages must
// be inside root.
func load(t *testing.T, dir, root string) ([]*packages.Package, error) {
	t.Helper()
	r, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	files, err := workspace.Load(r, "up1x.yaml")
	if err != nil {
		t.Fatalf("load the workspace: %v", err)
	}
	return packages.Load(t.Context(), &files.Project, dir, root, packages.Options{})
}

func mustLoad(t *testing.T, dir, root string) []*packages.Package {
	t.Helper()
	pkgs, err := load(t, dir, root)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return pkgs
}

// wantError fails unless err lists a problem in the file whose message
// contains msg.
func wantError(t *testing.T, err error, file, msg string) {
	t.Helper()
	list, ok := errors.AsType[yamlval.Errors](err)
	if !ok {
		t.Fatalf("error %T is not a yamlval.Errors: %v", err, err)
	}
	for _, e := range list {
		if e.Pos.File == file && strings.Contains(e.Msg, msg) {
			return
		}
	}
	t.Errorf("problems:\n%v\nwant one in %s containing %q", list, file, msg)
}

// workspaceFile returns an up1x.yaml that lists items under packages.
func workspaceFile(items ...string) file {
	return file{content: "up1x: 1\nproject: { name: shop }\npackages: [" + strings.Join(items, ", ") + "]\n"}
}

const packageFile = `package: { name: exec, version: 0.1.0-alpha.1, description: Runs programs }
plugin:
  type: exec
  entry: bin/up1x-exec
  protocol: "1"
  roles: { kinds: [Thing], actions: true }
  permissions: [exec]
definitions: ["defs/*.yaml"]
policies: ["policies/*.yaml"]
assets: ["ui/**"]
objects:
  - { path: "objects/local.yaml", profiles: [local] }
  - { path: "objects/all.yaml" }
`

const packageManifest = `apiVersion: up1x.dev/v1alpha1
kind: Package
metadata: { name: exec }
spec:
  version: 0.1.0-alpha.1
  description: Runs programs
  plugin:
    type: exec
    entry: bin/up1x-exec
    protocol: "1"
    roles: { kinds: [Thing], actions: true }
    permissions: [exec]
  definitions: ["defs/*.yaml"]
  policies: ["policies/*.yaml"]
  assets: ["ui/**"]
  objects:
    - { path: "objects/local.yaml", profiles: [local] }
    - { path: "objects/all.yaml" }
`

const definition = `apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: things.example.dev }
spec:
  group: example.dev
  names: { kind: Thing, plural: things }
  versions: [{ name: v1 }]
  owner: { plugin: exec }
`

const policy = `apiVersion: up1x.dev/v1alpha1
kind: Policy
metadata: { name: no-delete }
spec:
  decision: deny
  match: { actions: [delete] }
`

func thing(name string) string {
	return "apiVersion: example.dev/v1\nkind: Thing\nmetadata: { name: " + name + " }\nspec: {}\n"
}

// repo returns the files of a repository with a workspace in ws and the
// Package exec in pkgs/exec.
func repo() map[string]file {
	return map[string]file{
		"ws/up1x.yaml":                         workspaceFile("../pkgs/exec"),
		"pkgs/exec/up1x-package.yaml":          {content: packageFile},
		"pkgs/exec/bin/up1x-exec":              {content: "#!/bin/sh\n", exec: true},
		"pkgs/exec/defs/thing.yaml":            {content: definition},
		"pkgs/exec/policies/no-delete.yaml":    {content: policy},
		"pkgs/exec/objects/local.yaml":         {content: thing("local-thing")},
		"pkgs/exec/objects/all.yaml":           {content: thing("all-thing")},
		"pkgs/exec/ui/index.html":              {content: "<p>hi</p>"},
		"pkgs/exec/README.md":                  {content: "# exec"},
		"pkgs/exec/src/main.go":                {content: "package main"},
		"pkgs/exec/ui/assets/logo.svg":         {content: "<svg/>"},
		"pkgs/exec/defs/notes/not-a-match.txt": {content: "x"},
	}
}

func TestLoadLocalPackage(t *testing.T) {
	t.Parallel()
	top := tree(t, repo())
	pkgs := mustLoad(t, filepath.Join(top, "ws"), top)
	if len(pkgs) != 1 {
		t.Fatalf("got %d Packages, want 1", len(pkgs))
	}
	p := pkgs[0]
	if p.Name() != "exec" || p.Version.String() != "0.1.0-alpha.1" || p.Dir != filepath.Join(top, "pkgs", "exec") {
		t.Errorf("Package %s %s in %s, want exec 0.1.0-alpha.1 in pkgs/exec", p.Name(), p.Version, p.Dir)
	}
	if p.Source.Kind != packages.Local || p.Source.Item != "../pkgs/exec" {
		t.Errorf("Source = %+v", p.Source)
	}
	if len(p.Definitions) != 1 || p.Definitions[0].Object.Metadata.Name != "things.example.dev" {
		t.Errorf("Definitions = %v", p.Definitions)
	}
	if len(p.Policies) != 1 || p.Policies[0].Object.Metadata.Name != "no-delete" {
		t.Errorf("Policies = %v", p.Policies)
	}
	if got := p.Definitions[0].Position("/spec/group"); got.File != "../pkgs/exec/defs/thing.yaml" || got.Line != 5 {
		t.Errorf("position of the group of the Definition = %v", got)
	}
	if !strings.HasPrefix(p.Digest, "sha256:") {
		t.Errorf("Digest = %q", p.Digest)
	}
}

func TestBuiltInObjectsFollowTheirProfiles(t *testing.T) {
	t.Parallel()
	top := tree(t, repo())
	p := mustLoad(t, filepath.Join(top, "ws"), top)[0]
	names := func(profile kinds.Profile) []string {
		var out []string
		for _, m := range p.Objects(profile) {
			out = append(out, m.Object.Metadata.Name)
		}
		return out
	}
	if diff := cmp.Diff([]string{"local-thing", "all-thing"}, names(kinds.ProfileLocal)); diff != "" {
		t.Errorf("Objects(local) (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff([]string{"all-thing"}, names(kinds.ProfileServe)); diff != "" {
		t.Errorf("Objects(serve) (-want +got):\n%s", diff)
	}
}

func TestShortFormAndManifestGiveTheSamePackage(t *testing.T) {
	t.Parallel()
	short := tree(t, repo())
	files := repo()
	files["pkgs/exec/up1x-package.yaml"] = file{content: packageManifest}
	full := tree(t, files)
	a := mustLoad(t, filepath.Join(short, "ws"), short)[0]
	b := mustLoad(t, filepath.Join(full, "ws"), full)[0]
	if diff := cmp.Diff(a.Manifest.Object, b.Manifest.Object); diff != "" {
		t.Errorf("short form and manifest differ (-short +manifest):\n%s", diff)
	}
	if diff := cmp.Diff(a.Spec, b.Spec); diff != "" {
		t.Errorf("specs differ (-short +manifest):\n%s", diff)
	}
	if a.Digest == b.Digest {
		t.Error("the digests are equal although the Package files differ")
	}
}

func TestDigestCoversOnlyTheContentOfThePackage(t *testing.T) {
	t.Parallel()
	top := tree(t, repo())
	ws := filepath.Join(top, "ws")
	digest := func() string {
		t.Helper()
		return mustLoad(t, ws, top)[0].Digest
	}
	first := digest()
	for _, change := range []struct {
		name    string
		changes bool
	}{
		{"pkgs/exec/README.md", false},
		{"pkgs/exec/src/main.go", false},
		{"pkgs/exec/defs/notes/not-a-match.txt", false},
		{"pkgs/exec/defs/thing.yaml", true},
		{"pkgs/exec/bin/up1x-exec", true},
		{"pkgs/exec/ui/assets/logo.svg", true},
		{"pkgs/exec/objects/all.yaml", true},
		{"pkgs/exec/up1x-package.yaml", true},
	} {
		p := filepath.Join(top, change.name)
		old, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, append(old, "\n# changed\n"...), info.Mode()); err != nil {
			t.Fatal(err)
		}
		if got := digest(); (got != first) != change.changes {
			t.Errorf("after changing %s the digest changed = %v, want %v", change.name, got != first, change.changes)
		}
		if err := os.WriteFile(p, old, info.Mode()); err != nil {
			t.Fatal(err)
		}
	}
	if got := digest(); got != first {
		t.Errorf("digest = %s after the changes were undone, want %s", got, first)
	}
}

func TestPackageFile(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		files map[string]file
		file  string
		msg   string
	}{
		{"both names", map[string]file{"pkgs/exec/up1x-package.yml": {content: packageFile}}, "ws/up1x.yaml", "both up1x-package.yaml and up1x-package.yml"},
		{"no version", map[string]file{"pkgs/exec/up1x-package.yaml": {content: strings.Replace(packageFile, "version: 0.1.0-alpha.1, ", "", 1)}}, "../pkgs/exec/up1x-package.yaml", `missing required field "version"`},
		{"version not semver", map[string]file{"pkgs/exec/up1x-package.yaml": {content: strings.Replace(packageFile, "0.1.0-alpha.1", "v1", 1)}}, "../pkgs/exec/up1x-package.yaml", "v1"},
		{"manifest nested under package", map[string]file{"pkgs/exec/up1x-package.yaml": {content: strings.Replace(packageManifest, "  version: 0.1.0-alpha.1\n", "  version: 0.1.0-alpha.1\n  package: { license: MIT }\n", 1)}}, "../pkgs/exec/up1x-package.yaml", `unknown field "package"`},
		{"manifest of another kind", map[string]file{"pkgs/exec/up1x-package.yaml": {content: "apiVersion: up1x.dev/v1alpha1\nkind: Project\nmetadata: { name: exec }\n"}}, "../pkgs/exec/up1x-package.yaml", "of kind Project"},
		{"name at the root", map[string]file{"pkgs/exec/up1x-package.yaml": {content: packageFile + "license: MIT\n"}}, "../pkgs/exec/up1x-package.yaml", `"license" is a field of package`},
		{"values", map[string]file{"pkgs/exec/up1x-package.yaml": {content: packageFile + "values: { port: 80 }\n"}}, "../pkgs/exec/up1x-package.yaml", "not supported yet"},
		{"two documents", map[string]file{"pkgs/exec/up1x-package.yaml": {content: packageFile + "---\n" + packageFile}}, "../pkgs/exec/up1x-package.yaml", "each Package is in a folder of its own"},
		{"a Package after another as a manifest", map[string]file{"pkgs/exec/up1x-package.yaml": {content: packageFile + "---\n" + packageManifest}}, "../pkgs/exec/up1x-package.yaml", "kind Package, which is in a folder of its own"},
		{"a Policy after the Package", map[string]file{"pkgs/exec/up1x-package.yaml": {content: packageFile + "---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: p }\n"}}, "../pkgs/exec/up1x-package.yaml", "kind Policy, which goes in a file that policies matches"},
		{"an object after the Package", map[string]file{"pkgs/exec/up1x-package.yaml": {content: packageFile + "---\napiVersion: exec.up1x.dev/v1alpha1\nkind: Command\nmetadata: { name: c }\n"}}, "../pkgs/exec/up1x-package.yaml", "kind Command, which goes in a file that the path of an item of objects matches"},
		{"a Definition without apiVersion first", map[string]file{"pkgs/exec/up1x-package.yaml": {content: strings.Replace(lampDefinition("Lamp"), "apiVersion: up1x.dev/v1alpha1\n", "", 1) + "---\n" + packageFile}}, "../pkgs/exec/up1x-package.yaml", "the first document of up1x-package.yaml is the Package; this manifest is of kind Definition"},
		{"a Definition first", map[string]file{"pkgs/exec/up1x-package.yaml": {content: lampDefinition("Lamp") + "---\n" + packageFile}}, "../pkgs/exec/up1x-package.yaml", "the first document of up1x-package.yaml is the Package; this manifest is of kind Definition"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			files := repo()
			maps.Copy(files, tt.files)
			top := tree(t, files)
			_, err := load(t, filepath.Join(top, "ws"), top)
			if tt.file == "ws/up1x.yaml" {
				tt.file = "up1x.yaml"
			}
			wantError(t, err, tt.file, tt.msg)
		})
	}
}

func TestFolderWithoutPackageFileIsRejected(t *testing.T) {
	t.Parallel()
	files := repo()
	delete(files, "pkgs/exec/up1x-package.yaml")
	top := tree(t, files)
	_, err := load(t, filepath.Join(top, "ws"), top)
	wantError(t, err, "up1x.yaml", `local Package "../pkgs/exec" has no up1x-package.yaml`)
}

func TestPluginEntryIsAProgramInThePackage(t *testing.T) {
	t.Parallel()
	outside := tree(t, map[string]file{"prog": {content: "#!/bin/sh\n", exec: true}})
	tests := []struct {
		name string
		f    file
		msg  string
	}{
		{"missing", file{}, "no such file"},
		{"not executable", file{content: "#!/bin/sh\n"}, "not executable"},
		{"link out of the Package", file{content: filepath.Join(outside, "prog"), link: true}, "cannot be used"},
		{"folder", file{}, "is a folder"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			files := repo()
			delete(files, "pkgs/exec/bin/up1x-exec")
			switch tt.name {
			case "missing":
			case "folder":
				files["pkgs/exec/bin/up1x-exec/main"] = file{content: "x"}
			default:
				files["pkgs/exec/bin/up1x-exec"] = tt.f
			}
			top := tree(t, files)
			_, err := load(t, filepath.Join(top, "ws"), top)
			wantError(t, err, "../pkgs/exec/up1x-package.yaml", tt.msg)
		})
	}
	files := repo()
	files["pkgs/exec/up1x-package.yaml"] = file{content: strings.Replace(packageFile, "entry: bin/up1x-exec", "entry: ../bin/up1x-exec", 1)}
	top := tree(t, files)
	_, err := load(t, filepath.Join(top, "ws"), top)
	wantError(t, err, "../pkgs/exec/up1x-package.yaml", "clean path inside the Package folder")
}

func TestLocalPackageStaysInsideTheRepositoryOrWorkspace(t *testing.T) {
	t.Parallel()
	outside := tree(t, map[string]file{"exec/up1x-package.yaml": {content: "package: { name: exec, version: 1.0.0 }\n"}})
	files := repo()
	files["ws/link"] = file{content: outside, link: true}
	top := tree(t, files)
	ws := filepath.Join(top, "ws")
	rel, err := filepath.Rel(ws, filepath.Join(outside, "exec"))
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name, item, root, msg string
	}{
		{"out of the repository", filepath.ToSlash(rel), top, "leads out of the git repository"},
		{"out of the workspace without git", "../pkgs/exec", ws, "leads out of the workspace;"},
		{"through a symbolic link", "./link/exec", top, "through a symbolic link"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			write(t, filepath.Join(ws, "up1x.yaml"), workspaceFile(`"`+tt.item+`"`))
			_, err := load(t, ws, tt.root)
			wantError(t, err, "up1x.yaml", tt.msg)
		})
	}
}

func TestListingAPackageTwiceIsRejected(t *testing.T) {
	t.Parallel()
	files := repo()
	files["ws/up1x.yaml"] = workspaceFile("../pkgs/exec", "../pkgs/exec")
	top := tree(t, files)
	_, err := load(t, filepath.Join(top, "ws"), top)
	wantError(t, err, "up1x.yaml", "listed twice")

	files = repo()
	files["ws/up1x.yaml"] = workspaceFile("../pkgs/exec", "./exec")
	files["ws/exec"] = file{content: "../pkgs/exec", link: true}
	top = tree(t, files)
	_, err = load(t, filepath.Join(top, "ws"), top)
	wantError(t, err, "up1x.yaml", `the same folder as "../pkgs/exec"`)
}

func TestPolicyProposalsOnlyDenyOrRequire(t *testing.T) {
	t.Parallel()
	files := repo()
	files["pkgs/exec/policies/allow.yaml"] = file{content: strings.Replace(strings.Replace(policy, "deny", "allow", 1), "no-delete", "allow-all", 1)}
	top := tree(t, files)
	_, err := load(t, filepath.Join(top, "ws"), top)
	wantError(t, err, "../pkgs/exec/policies/allow.yaml", "only policies that deny or require")
}

func TestFilesOfAPackageHoldTheirKindOnly(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, file, content, msg string
	}{
		{"policy among definitions", "defs/policy.yaml", policy, "holds Definitions only"},
		{"definition among policies", "policies/def.yaml", definition, "holds Policies only"},
		{"short form among objects", "objects/all.yaml", "name: x\n", "holds manifests only"},
		{"invalid definition", "defs/thing.yaml", definition + "  colour: red\n", `unknown field "colour"`},
		{"object declared twice", "objects/all.yaml", thing("local-thing") + "---\n" + thing("local-thing"), "declared twice"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			files := repo()
			files["pkgs/exec/"+tt.file] = file{content: tt.content}
			top := tree(t, files)
			_, err := load(t, filepath.Join(top, "ws"), top)
			wantError(t, err, "../pkgs/exec/"+tt.file, tt.msg)
		})
	}
}

func TestPatternsMustMatchAFileInsideThePackage(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, from, to, msg string
	}{
		{"definitions", `definitions: ["defs/*.yaml"]`, `definitions: ["defs/*.yml"]`, `pattern "defs/*.yml" matches no file`},
		{"assets", `assets: ["ui/**"]`, `assets: ["web/**"]`, `pattern "web/**" matches no file`},
		{"objects", `objects/all.yaml`, `objects/none.yaml`, `pattern "objects/none.yaml" matches no file`},
		{"leading out", `assets: ["ui/**"]`, `assets: ["../ws/**"]`, ".. is not allowed"},
		{"absolute", `assets: ["ui/**"]`, `assets: ["/etc/**"]`, "relative to the Package folder"},
		{"two objects items", `objects/all.yaml`, `objects/*.yaml`, "belongs to one item"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			files := repo()
			files["pkgs/exec/up1x-package.yaml"] = file{content: strings.Replace(packageFile, tt.from, tt.to, 1)}
			top := tree(t, files)
			_, err := load(t, filepath.Join(top, "ws"), top)
			wantError(t, err, "../pkgs/exec/up1x-package.yaml", tt.msg)
		})
	}
}

func TestSymbolicLinksStayInsideThePackage(t *testing.T) {
	t.Parallel()
	digest := func(t *testing.T, extra map[string]file) (string, error) {
		t.Helper()
		files := repo()
		maps.Copy(files, extra)
		top := tree(t, files)
		pkgs, err := load(t, filepath.Join(top, "ws"), top)
		if err != nil {
			return "", err
		}
		return pkgs[0].Digest, nil
	}
	plain, err := digest(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	// A link to a folder is not entered, so the files under it are not
	// counted twice.
	if got, err := digest(t, map[string]file{"pkgs/exec/ui/again": {content: "assets", link: true}}); err != nil || got != plain {
		t.Errorf("with a link to a folder: digest %s, %v; want %s", got, err, plain)
	}
	// A link to a file is a file of the Package with the content it leads
	// to.
	if got, err := digest(t, map[string]file{"pkgs/exec/ui/logo.svg": {content: "assets/logo.svg", link: true}}); err != nil || got == plain {
		t.Errorf("with a link to a file: digest %s, %v; want another digest", got, err)
	}
	outside := tree(t, map[string]file{"thing.yaml": {content: strings.Replace(definition, "things", "others", 2)}})
	_, err = digest(t, map[string]file{"pkgs/exec/defs/other.yaml": {content: filepath.Join(outside, "thing.yaml"), link: true}})
	wantError(t, err, "../pkgs/exec/defs/other.yaml", "cannot read the file")
}

func TestParseSource(t *testing.T) {
	t.Parallel()
	tests := []struct {
		item string
		kind packages.SourceKind
		msg  string
	}{
		{"./plugins/exec", packages.Local, ""},
		{"../plugins/exec", packages.Local, ""},
		{"../../x", packages.Local, ""},
		{".", packages.Local, ""},
		{"runtime@^0.1.0-alpha.1", packages.Official, ""},
		{"github.com/acme/webapp@^1.2", packages.Git, ""},
		{"github.com/acme/monorepo//packages/api@v2.0.0", packages.Git, ""},
		{"git+https://gitlab.com/x/y.git@main", packages.Git, ""},
		{"", 0, "cannot be empty"},
		{"./plugins/exec@1.0.0", 0, "without @"},
		{"./plugins//exec", 0, `as "./plugins/exec"`},
		{"./plugins/exec/", 0, `as "./plugins/exec"`},
		{"plugins/exec", 0, "<source>@<version>"},
		{"/abs/exec", 0, "relative to the workspace"},
		{"runtime", 0, "<source>@<version>"},
		{"runtime@", 0, "<source>@<version>"},
		{"Runtime@^1", 0, "lowercase"},
		{"runtime@^^1", 0, "runtime@^^1"},
		{"git+ssh://git@example.com/x/y.git@main", packages.Git, ""},
		{"git+file:///srv/y@feature/x", packages.Git, ""},
		{"github.com/acme/webapp@main", 0, "git+https://<host>/<path>@<branch>"},
		{"github.com/acme/webapp@v1.2", 0, "such as v1.2.3"},
		{"github.com/up1x/../evil@^1", 0, "not a clean path"},
		{"github.com/up1x/%2e%2e/evil@^1", 0, "not a clean path"},
		{"github.com/acme/webapp//../x@^1", 0, "not a clean path"},
		{"github.com/acme/webapp//a//b@^1", 0, "not a clean path"},
		{"-oProxyCommand=x/y@^1", 0, "not the name of a host"},
		{"--upload-pack=x/y@^1", 0, "not the name of a host"},
		{"git+ssh://-oProxyCommand=x/y@main", 0, "not the name of a host"},
		{"git+ssh://-oProxyCommand=x@host/y@main", 0, "not valid"},
		{"git+ext::sh -c touch% /tmp/x@main", 0, "https, ssh or file"},
		{"git+http://example.com/y@main", 0, "https, ssh or file"},
		{"git+--upload-pack=x@main", 0, "https, ssh or file"},
		{"git+https://me:s3cret@example.com/y@main", 0, "holds no password"},
		{"git+https://me:s3cret@example.com/y", 0, "holds no password"},
		{"git+ssh://:s3cret@example.com/y@main", 0, "holds no password"},
		{"git+http://me:s3cr et@example.com/y@main", 0, "holds no password"},
		{"me:s3cret@github.com/acme/y@^1", 0, "holds no password"},
		{"me:s3cret/more@github.com", 0, "holds no password"},
		{"git+https://example.com:8443/y@main", packages.Git, ""},
		{"example.com:8443/y@^1", packages.Git, ""},
		{"git+https://example.com/y//sub@main", 0, "only named in the form"},
		{"git+https://example.com/y?x=1@main", 0, "no ? and no #"},
		{"git+https://example.com/y@^1.2", 0, "not the name of a branch or tag"},
	}
	for _, tt := range tests {
		src, err := packages.ParseSource(tt.item)
		if err != nil && strings.Contains(err.Error(), "s3cr") {
			t.Errorf("ParseSource(%q) error = %v, which repeats the password", tt.item, err)
		}
		switch {
		case tt.msg == "" && (err != nil || src.Kind != tt.kind || src.Item != tt.item):
			t.Errorf("ParseSource(%q) = %+v, %v; want kind %d", tt.item, src, err, tt.kind)
		case tt.msg != "" && (err == nil || !strings.Contains(err.Error(), tt.msg)):
			t.Errorf("ParseSource(%q) error = %v, want one containing %q", tt.item, err, tt.msg)
		}
	}
}

// lampDefinition returns the Definition of the kind.
func lampDefinition(kind string) string {
	plural := strings.ToLower(kind) + "s"
	return "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: " + plural + ".lamp.example.com }\nspec:\n  group: lamp.example.com\n" +
		"  names: { kind: " + kind + ", plural: " + plural + " }\n  owner: { compose: true }\n  versions: [{ name: v1, schema: { spec: { type: object } } }]\n"
}

// shortLamp returns the Definition of the kind in the short form.
func shortLamp(kind string) string {
	plural := strings.ToLower(kind) + "s"
	return "kind: Definition\nmetadata: { name: " + plural + ".lamp.example.com }\nspec:\n  names: { kind: " + kind + ", plural: " + plural + " }\n  owner: { compose: true }\n  schema: {}\n"
}

// lampPackage is a Package with two Definitions in its file, and one in a file that
// definitions matches, as it does its own file. Two of them are in the short form.
func lampPackage() map[string]string {
	return map[string]string{
		"up1x-package.yaml": "package: { name: lamp, version: 1.0.0 }\ndefinitions: [\"*.yaml\"]\n---\n" + lampDefinition("Lamp") + "---\n" + shortLamp("Desk"),
		"more.yaml":         shortLamp("Room"),
	}
}

func TestThePackageFileHoldsDefinitionsFromEverySource(t *testing.T) {
	g := newGit(t)
	files := map[string]file{"up1x.yaml": workspaceFile("./lamp")}
	for name, content := range lampPackage() {
		files["lamp/"+name] = file{content: content}
	}
	dir := tree(t, files)
	local := mustLoad(t, dir, dir)[0]
	g.Commit("acme/lamp", lampPackage(), "v1.0.0")
	const item = "github.com/acme/lamp@^1"
	remote := g.one(item)
	built, err := packages.LoadFile(t.Context(), filepath.Join(dir, "lamp"), "up1x-package.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for from, p := range map[string]*packages.Package{"a folder": local, "git": remote, "up1x package build": built} {
		var names []string
		for _, d := range p.Definitions {
			names = append(names, d.Object.Metadata.Name)
		}
		if diff := cmp.Diff([]string{"lamps.lamp.example.com", "desks.lamp.example.com", "rooms.lamp.example.com"}, names); diff != "" {
			t.Errorf("Definitions from %s (-want +got):\n%s", from, diff)
		}
		if p.Digest != local.Digest {
			t.Errorf("digest from %s = %s, want %s", from, p.Digest, local.Digest)
		}
	}

	// The digest that the lock file has covers the Definitions too.
	g.pin(remote)
	name := filepath.Join(remote.Dir, "up1x-package.yaml")
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	write(t, name, file{content: strings.Replace(string(data), "kind: Desk", "kind: Sofa", 1)})
	g.fails([]string{item}, "does not have the digest that up1x.lock records")
}

func TestAProblemAfterThePackageIsAtItsDocument(t *testing.T) {
	t.Parallel()
	dir := tree(t, map[string]file{
		"up1x.yaml":              workspaceFile("./lamp"),
		"lamp/up1x-package.yaml": {content: "package: { name: lamp, version: 1.0.0 }\n---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: p }\n---\npackage: { name: other, version: 1.0.0 }\n"},
	})
	_, err := load(t, dir, dir)
	list, _ := errors.AsType[yamlval.Errors](err)
	if len(list) != 2 || list[0].Pos.Line != 4 || list[1].Pos.Line != 7 {
		t.Errorf("Load = %v, want a problem on line 4 and one on line 7", err)
	}
}
