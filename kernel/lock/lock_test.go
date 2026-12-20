package lock_test

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/lock"
	"github.com/up1x/up1x/kernel/packages"
	"github.com/up1x/up1x/kernel/userconfig"
	"github.com/up1x/up1x/kernel/workspace"
	"github.com/up1x/up1x/kernel/yamlval"
)

// workspaceFiles are a workspace that lists two local Packages: exec, with
// a plugin and a kind in a reserved group, and data, with a data kind.
func workspaceFiles(order string) map[string]string {
	return map[string]string{
		"up1x.yaml": "up1x: 1\nproject: { name: shop }\npackages: [" + order + "]\n",
		"pkgs/exec/up1x-package.yaml": "package: { name: exec, version: 0.1.0-alpha.1 }\n" +
			"plugin: { type: exec, entry: bin/plugin, protocol: \"1\", roles: { kinds: [Tool], actions: true }, permissions: [exec] }\n" +
			"definitions: [\"defs/*.yaml\"]\n",
		"pkgs/exec/bin/plugin": "#!/bin/sh\n",
		"pkgs/exec/defs/tool.yaml": "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: tools.exec.up1x.dev }\nspec:\n" +
			"  group: exec.up1x.dev\n  names: { kind: Tool, plural: tools }\n  owner: { plugin: exec }\n" +
			"  versions: [{ name: v1alpha1, schema: { spec: { type: object, properties: { path: { type: string } } } } }]\n" +
			"  actions: [{ name: run, traits: { effect: write, reversibility: reversible, privilege: user } }]\n",
		"pkgs/data/up1x-package.yaml": "package: { name: data, version: 1.0.0 }\ndefinitions: [\"defs/*.yaml\"]\n",
		"pkgs/data/defs/person.yaml": "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: people.data.example.com }\nspec:\n" +
			"  group: data.example.com\n  names: { kind: Person, plural: people }\n  owner: { data: true }\n  versions: [{ name: v1 }]\n",
	}
}

const defaultOrder = "./pkgs/exec, ./pkgs/data"

// writeTree writes files under top.
func writeTree(t *testing.T, top string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		p := filepath.Join(top, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		mode := os.FileMode(0o600)
		if strings.Contains(name, "/bin/") {
			mode = 0o700
		}
		if err := os.WriteFile(p, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
}

// newWorkspace writes the workspace files under a new folder and returns
// its path and a root on it.
func newWorkspace(t *testing.T) (string, *os.Root) {
	t.Helper()
	top, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	writeTree(t, top, workspaceFiles(defaultOrder))
	root, err := os.OpenRoot(top)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return top, root
}

// official is a user configuration whose official source is top.
func official(top string) *userconfig.Config {
	return &userconfig.Config{OfficialSources: []string{top}}
}

// compute loads and installs the workspace at top and returns its lock.
func compute(t *testing.T, top string, root *os.Root) *lock.Lock {
	t.Helper()
	files, err := workspace.Load(root, "up1x.yaml")
	if err != nil {
		t.Fatalf("load the workspace: %v", err)
	}
	pkgs, err := packages.Load(t.Context(), &files.Project, top, top, packages.Options{})
	if err != nil {
		t.Fatalf("load the Packages: %v", err)
	}
	cat, _, err := catalog.Install(&files.Project, pkgs, official(top))
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	return lock.Compute(cat, pkgs, nil)
}

func TestComputeRecordsPackagesAndDefinitions(t *testing.T) {
	t.Parallel()
	top, root := newWorkspace(t)
	l := compute(t, top, root)
	if l.SchemaVersion != lock.SchemaVersion || len(l.Packages) != 2 {
		t.Fatalf("lock = %+v", l)
	}
	data, exec := l.Packages[0], l.Packages[1]
	if data.Name != "data" || data.Source != "./pkgs/data" || data.Version != "1.0.0" || data.OfficialSource {
		t.Errorf("data = %+v", data)
	}
	if exec.Name != "exec" || exec.Version != "0.1.0-alpha.1" || !exec.OfficialSource {
		t.Errorf("exec = %+v", exec)
	}
	if len(exec.Definitions) != 1 || exec.Definitions[0].Name != "tools.exec.up1x.dev" || !strings.HasPrefix(exec.Definitions[0].Schema, "sha256:") {
		t.Errorf("Definitions of exec = %+v", exec.Definitions)
	}
	// The Interfaces of the kernel are locked too, by the digest of their
	// spec, without a Package.
	want := []string{"connections.connection.up1x.dev", "notifiers.notify.up1x.dev", "secretsources.secretsource.up1x.dev", "statestores.statestore.up1x.dev"}
	if len(l.Interfaces) != len(want) {
		t.Fatalf("Interfaces = %+v, want %v", l.Interfaces, want)
	}
	for i, d := range l.Interfaces {
		if d.Name != want[i] || !strings.HasPrefix(d.Schema, "sha256:") {
			t.Errorf("Interface %d = %+v, want %s with a digest", i, d, want[i])
		}
	}
}

func TestDiffListsChangedInterfacesOfTheKernel(t *testing.T) {
	t.Parallel()
	old := &lock.Lock{SchemaVersion: 1, Interfaces: []lock.Definition{{Name: "a.up1x.dev", Schema: "sha256:1"}, {Name: "gone.up1x.dev", Schema: "sha256:g"}}}
	updated := &lock.Lock{SchemaVersion: 1, Interfaces: []lock.Definition{{Name: "a.up1x.dev", Schema: "sha256:2"}, {Name: "new.up1x.dev", Schema: "sha256:n"}}}
	var got []string
	for _, c := range lock.Diff(old, updated) {
		got = append(got, c.String())
	}
	want := []string{
		`Interface a.up1x.dev of the kernel: schema changes from "sha256:1" to "sha256:2"`,
		"Interface gone.up1x.dev of the kernel is removed",
		"Interface new.up1x.dev of the kernel is added",
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("changes (-want +got):\n%s", diff)
	}
	data, err := lock.Encode(updated)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "interfaces:\n  - name: a.up1x.dev\n    schema: sha256:2\n") {
		t.Errorf("encoded lock lacks the Interfaces:\n%s", data)
	}
}

func TestWriteIsDeterministicAndReadsBack(t *testing.T) {
	t.Parallel()
	top, root := newWorkspace(t)
	l := compute(t, top, root)
	if err := lock.Write(root, l); err != nil {
		t.Fatalf("Write: %v", err)
	}
	first, err := os.ReadFile(filepath.Join(top, lock.File))
	if err != nil {
		t.Fatal(err)
	}
	if err := lock.Write(root, l); err != nil {
		t.Fatalf("Write: %v", err)
	}
	second, _ := os.ReadFile(filepath.Join(top, lock.File))
	if !bytes.Equal(first, second) {
		t.Errorf("two writes of the same lock differ:\n%s\n%s", first, second)
	}
	read, err := lock.Read(root)
	if err != nil {
		t.Fatalf("Read: %v\n%s", err, first)
	}
	if diff := cmp.Diff(l, read); diff != "" {
		t.Errorf("Read after Write (-written +read):\n%s", diff)
	}
	if err := lock.Write(root, read); err != nil {
		t.Fatal(err)
	}
	third, _ := os.ReadFile(filepath.Join(top, lock.File))
	if !bytes.Equal(first, third) {
		t.Errorf("Read then Write changed the file:\n%s\n%s", first, third)
	}
	if !strings.HasPrefix(string(first), "# up1x.lock is written by up1x.") {
		t.Errorf("lock file does not start with its comment:\n%s", first)
	}
}

func TestDiffIsEmptyWhenNothingChanges(t *testing.T) {
	t.Parallel()
	top, root := newWorkspace(t)
	a := compute(t, top, root)
	writeTree(t, top, map[string]string{"up1x.yaml": workspaceFiles("./pkgs/data, ./pkgs/exec")["up1x.yaml"]})
	b := compute(t, top, root)
	if changes := lock.Diff(a, b); changes != nil {
		t.Errorf("Diff after reordering packages = %v, want none", changes)
	}
}

func TestDiffNamesContentAndSchemaChanges(t *testing.T) {
	t.Parallel()
	top, root := newWorkspace(t)
	before := compute(t, top, root)
	def := workspaceFiles(defaultOrder)["pkgs/exec/defs/tool.yaml"]
	writeTree(t, top, map[string]string{"pkgs/exec/defs/tool.yaml": strings.Replace(def, "path: { type: string }", "path: { type: string }, args: { type: array }", 1)})
	after := compute(t, top, root)
	var got []string
	for _, c := range lock.Diff(before, after) {
		got = append(got, c.Package+" "+c.Definition+" "+c.Field)
	}
	want := []string{"exec  digest", "exec tools.exec.up1x.dev schema"}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("changes (-want +got):\n%s", diff)
	}
}

func TestDiffListsAddedRemovedAndChangedPackages(t *testing.T) {
	t.Parallel()
	old := &lock.Lock{SchemaVersion: 1, Packages: []lock.Package{
		{Name: "a", Source: "./a", Version: "1.0.0", Digest: "sha256:1"},
		{Name: "b", Source: "./b", Version: "1.0.0", Digest: "sha256:2", Definitions: []lock.Definition{{Name: "xs.b.example.com", Schema: "sha256:x"}, {Name: "ys.b.example.com", Schema: "sha256:y"}}},
	}}
	updated := &lock.Lock{SchemaVersion: 1, Packages: []lock.Package{
		{Name: "c", Source: "./c", Version: "1.0.0", Digest: "sha256:3"},
		{Name: "b", Source: "./b2", Version: "1.1.0", Digest: "sha256:2", OfficialSource: true, Definitions: []lock.Definition{{Name: "zs.b.example.com", Schema: "sha256:z"}, {Name: "ys.b.example.com", Schema: "sha256:y"}}},
	}}
	var got []string
	for _, c := range lock.Diff(old, updated) {
		got = append(got, c.String())
	}
	want := []string{
		"Package a is removed",
		`Package b: source changes from "./b" to "./b2"`,
		`Package b: version changes from "1.0.0" to "1.1.0"`,
		`Package b: officialSource changes from "false" to "true"`,
		"Definition xs.b.example.com of Package b is removed",
		"Definition zs.b.example.com of Package b is added",
		"Package c is added",
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("changes (-want +got):\n%s", diff)
	}
}

// zeroDigest is a digest of the right form.
const zeroDigest = "sha256:0000000000000000000000000000000000000000000000000000000000000000"

func TestReadRejects(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, content, msg string
	}{
		{"newer format", "schemaVersion: 2\npackages: [{ name: x, futureField: 1 }]\n", "format version 2, newer than version 1 that this up1x reads; update up1x"},
		{"no format", "packages: []\n", `missing required field "schemaVersion"`},
		{"unknown field", "schemaVersion: 1\nextra: 1\n", "extra"},
		{"bad digest", "schemaVersion: 1\npackages: [{ name: x, source: ./x, version: 1.0.0, digest: md5:1 }]\n", "pattern"},
		{"bad commit", "schemaVersion: 1\npackages: [{ name: x, source: y/x@^1, version: 1.0.0, commit: ../../x, digest: " + zeroDigest + " }]\n", "pattern"},
		{"two documents", "schemaVersion: 1\n---\nschemaVersion: 1\n", "one document"},
		{"package twice", "schemaVersion: 1\npackages:\n  - { name: x, source: ./x, version: 1.0.0, digest: " + zeroDigest + " }\n  - { name: x, source: ./y, version: 1.0.0, digest: " + zeroDigest + " }\n", "up1x.lock:4:7: Package x is listed twice"},
		{"definition twice", "schemaVersion: 1\npackages:\n  - name: x\n    source: ./x\n    version: 1.0.0\n    digest: " + zeroDigest + "\n    definitions: [{ name: as.x.dev, schema: " + zeroDigest + " }, { name: as.x.dev, schema: " + zeroDigest + " }]\n", "Definition as.x.dev of Package x is listed twice"},
		{"archive twice", "schemaVersion: 1\npackages:\n  - name: x\n    source: github.com/y/x@^1\n    version: 1.0.0\n    digest: " + zeroDigest + "\n    binaries: [{ name: a.tar.gz, digest: " + zeroDigest + " }, { name: a.tar.gz, digest: sha256:" + strings.Repeat("1", 64) + " }]\n", "archive a.tar.gz of Package x is listed twice"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, lock.File), []byte(tt.content), 0o600); err != nil {
				t.Fatal(err)
			}
			root, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = root.Close() }()
			_, err = lock.Read(root)
			list, ok := errors.AsType[yamlval.Errors](err)
			if !ok || !strings.Contains(list.Error(), tt.msg) {
				t.Errorf("Read error = %v, want problems containing %q", err, tt.msg)
			}
		})
	}
}

func TestMissingLockFile(t *testing.T) {
	t.Parallel()
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	if _, err := lock.Read(root); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Read error = %v, want one that wraps fs.ErrNotExist", err)
	}
	if d, err := lock.FileDigest(root); err != nil || d != "" {
		t.Errorf("FileDigest = %q, %v; want empty", d, err)
	}
}

func TestFileDigestFollowsTheBytes(t *testing.T) {
	t.Parallel()
	top, root := newWorkspace(t)
	if err := lock.Write(root, compute(t, top, root)); err != nil {
		t.Fatal(err)
	}
	a, err := lock.FileDigest(root)
	if err != nil || !strings.HasPrefix(a, "sha256:") {
		t.Fatalf("FileDigest = %q, %v", a, err)
	}
	data, _ := os.ReadFile(filepath.Join(top, lock.File))
	if err := os.WriteFile(filepath.Join(top, lock.File), append(data, "\n"...), 0o600); err != nil {
		t.Fatal(err)
	}
	if b, _ := lock.FileDigest(root); b == a {
		t.Error("FileDigest did not change with the bytes of the file")
	}
}

func TestLockedOfficialSourceNeedsTheSameConfiguration(t *testing.T) {
	t.Parallel()
	top, root := newWorkspace(t)
	l := compute(t, top, root)
	if err := l.CheckOfficialSources(top, official(top)); err != nil {
		t.Errorf("with the official source: %v", err)
	}
	for _, cfg := range []*userconfig.Config{nil, {}, official(t.TempDir())} {
		err := l.CheckOfficialSources(top, cfg)
		if err == nil || !strings.Contains(err.Error(), "dev.officialSources") || !strings.Contains(err.Error(), "Package exec") {
			t.Errorf("with %+v: error %v, want one naming dev.officialSources and Package exec", cfg, err)
		}
	}
}

func TestAddingASpecSchemaChangesTheSchemaDigest(t *testing.T) {
	t.Parallel()
	top, root := newWorkspace(t)
	// Person is a data kind whose Definition writes no schema.
	before := compute(t, top, root)
	def := workspaceFiles(defaultOrder)["pkgs/data/defs/person.yaml"]
	writeTree(t, top, map[string]string{"pkgs/data/defs/person.yaml": strings.Replace(def, "versions: [{ name: v1 }]",
		"versions: [{ name: v1, schema: { spec: { type: object, properties: { email: { type: string } } } } }]", 1)})
	after := compute(t, top, root)
	var got []string
	for _, c := range lock.Diff(before, after) {
		got = append(got, c.Package+" "+c.Definition+" "+c.Field)
	}
	want := []string{"data  digest", "data people.data.example.com schema"}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("changes (-want +got):\n%s", diff)
	}
}

func TestDiffListsPolicyAndProposalChanges(t *testing.T) {
	t.Parallel()
	old := &lock.Lock{SchemaVersion: 1, Policies: "sha256:p1", Packages: []lock.Package{
		{Name: "a", Source: "./a", Version: "1.0.0", Digest: "sha256:1", Proposals: []lock.Proposal{{Name: "no-root", Digest: "sha256:r1"}, {Name: "gone", Digest: "sha256:g"}}},
	}}
	updated := &lock.Lock{SchemaVersion: 1, Policies: "sha256:p2", Packages: []lock.Package{
		{Name: "a", Source: "./a", Version: "1.0.0", Digest: "sha256:1", Proposals: []lock.Proposal{{Name: "no-root", Digest: "sha256:r2"}, {Name: "new", Digest: "sha256:n"}}},
	}}
	var got []string
	for _, c := range lock.Diff(old, updated) {
		got = append(got, c.String())
	}
	want := []string{
		`the Policies of the workspace: policies changes from "sha256:p1" to "sha256:p2"`,
		"policy proposal gone of Package a is removed",
		"policy proposal new of Package a is added",
		`policy proposal no-root of Package a: digest changes from "sha256:r1" to "sha256:r2"`,
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("changes (-want +got):\n%s", diff)
	}
	data, err := lock.Encode(updated)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "policies: sha256:p2\n") || !strings.Contains(string(data), "proposals:\n") {
		t.Errorf("encoded lock lacks the Policies:\n%s", data)
	}
}

func TestDiffNamesTheArchivesOfOneVersion(t *testing.T) {
	t.Parallel()
	with := func(version string, binaries ...packages.Binary) *lock.Lock {
		return &lock.Lock{SchemaVersion: 1, Packages: []lock.Package{{Name: "a", Version: version, Binaries: binaries}}}
	}
	old := with("1.0.0", packages.Binary{Name: "x", Digest: "sha256:1"}, packages.Binary{Name: "y", Digest: "sha256:2"})
	var got []string
	for _, c := range lock.Diff(old, with("1.0.0", packages.Binary{Name: "x", Digest: "sha256:3"}, packages.Binary{Name: "z", Digest: "sha256:4"})) {
		got = append(got, c.String())
	}
	want := []string{
		`archive x of Package a: digest changes from "sha256:1" to "sha256:3"`,
		"archive y of Package a is removed",
		"archive z of Package a is added",
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("changes (-want +got):\n%s", diff)
	}
	if cs := lock.Diff(old, with("1.1.0", packages.Binary{Name: "z", Digest: "sha256:4"})); len(cs) != 1 || cs[0].Field != "version" {
		t.Errorf("changes to another version = %v, want the version alone", cs)
	}
}
