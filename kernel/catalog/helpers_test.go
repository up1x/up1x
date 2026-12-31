package catalog_test

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/packages"
	"github.com/up1x/up1x/kernel/userconfig"
	"github.com/up1x/up1x/kernel/workspace"
	"github.com/up1x/up1x/kernel/yamlval"
)

// result is what install returns.
type result struct {
	cat   *catalog.Catalog
	files *workspace.Files
	warns yamlval.Errors
	err   error
	top   string
}

// install writes files under a new folder, loads the workspace in its root
// and the local Packages it lists, and installs them with the user
// configuration that cfg returns for the folder. A file under a bin folder
// is executable.
func install(t *testing.T, files map[string]string, cfg func(top string) *userconfig.Config) result {
	t.Helper()
	return installAt(t, writeFiles(t, files), nil, cfg)
}

// installAt is install for the files that are in the folder top, with the Packages bundled
// too. The schema for editors has to take each Package file that installs.
func installAt(t *testing.T, top string, bundled []*packages.Package, cfg func(top string) *userconfig.Config) result {
	t.Helper()
	root, err := os.OpenRoot(top)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	ws, err := workspace.Load(root, "up1x.yaml")
	if err != nil {
		t.Fatalf("load the workspace: %v", err)
	}
	pkgs, err := packages.Load(t.Context(), &ws.Project, top, top, packages.Options{})
	if err != nil {
		t.Fatalf("load the Packages: %v", err)
	}
	var c *userconfig.Config
	if cfg != nil {
		c = cfg(top)
	}
	all := slices.Concat(bundled, pkgs)
	cat, warns, err := catalog.Install(&ws.Project, all, c)
	if err == nil {
		s := packageSchema(t, cat, all)
		for _, p := range pkgs {
			files := map[string]bool{p.Manifest.Position("").File: true}
			for _, d := range p.Definitions {
				files[d.Position("").File] = true
			}
			for name := range files {
				takes(t, s, os.DirFS(top), name)
			}
		}
	}
	return result{cat: cat, files: ws, warns: warns, err: err, top: top}
}

// writeFiles writes files under a new folder and returns it. A file under
// a bin folder is executable.
func writeFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	top, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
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
	return top
}

// mustInstall installs files and fails the test on a problem.
func mustInstall(t *testing.T, files map[string]string) result {
	t.Helper()
	r := install(t, files, nil)
	if r.err != nil {
		t.Fatalf("Install: %v", r.err)
	}
	return r
}

// wantProblem fails unless err lists a problem in the file whose message
// contains msg.
func wantProblem(t *testing.T, err error, file, msg string) {
	t.Helper()
	if err == nil {
		t.Errorf("no problem; want one in %s containing %q", file, msg)
		return
	}
	list, ok := errors.AsType[yamlval.Errors](err)
	if !ok {
		t.Fatalf("error %T is not a yamlval.Errors: %v", err, err)
	}
	if !has(list, file, msg) {
		t.Errorf("problems:\n%v\nwant one in %s containing %q", list, file, msg)
	}
}

// asErrors returns err as a yamlval.Errors, and fails the test when it is
// none.
func asErrors(t *testing.T, err error) yamlval.Errors {
	t.Helper()
	list, ok := errors.AsType[yamlval.Errors](err)
	if !ok {
		t.Fatalf("error %T is not a yamlval.Errors: %v", err, err)
	}
	return list
}

func has(list yamlval.Errors, file, msg string) bool {
	for _, e := range list {
		if e.Pos.File == file && strings.Contains(e.Msg, msg) {
			return true
		}
	}
	return false
}

// workspaceFile returns an up1x.yaml that lists the local Packages under
// pkgs/ named names, followed by more.
func workspaceFile(more string, names ...string) string {
	items := make([]string, len(names))
	for i, n := range names {
		items[i] = "./pkgs/" + n
	}
	return "up1x: 1\nproject: { name: shop }\npackages: [" + strings.Join(items, ", ") + "]\n" + more
}

// pluginPackage returns the Package file of a Package with a plugin whose
// roles are written roles, followed by more.
func pluginPackage(name, version, roles, more string) string {
	return "package: { name: " + name + ", version: " + version + " }\n" +
		"plugin: { type: exec, entry: bin/plugin, protocol: \"1\", roles: " + roles + ", permissions: [exec] }\n" +
		"definitions: [\"defs/*.yaml\"]\n" + more
}

// definition returns a Definition of the kind in group with the plural,
// one version v1 whose spec has an image, and body: more lines of its spec,
// each indented by two spaces. A body that writes names or versions
// replaces the default ones.
func definition(group, kind, plural, body string) string {
	s := "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: " + plural + "." + group + " }\nspec:\n  group: " + group + "\n"
	if !strings.Contains(body, "  names:") {
		s += "  names: { kind: " + kind + ", plural: " + plural + " }\n"
	}
	if !strings.Contains(body, "  versions:") {
		s += "  versions: [{ name: v1, served: true, storage: true, schema: { spec: { type: object, properties: { image: { type: string } } } } }]\n"
	}
	return s + body
}

// userTraits are the traits of an action that a user plugin runs safely.
const userTraits = "{ effect: write, reversibility: reversible, idempotent: true, dryRun: false, privilege: user, runsPrograms: false }"

// webPackage returns the files of the Package web, whose plugin owns
// web.example.com/WebApp, claimed under the shorthand key webapps, with
// the action deploy.
func webPackage() map[string]string {
	return map[string]string{
		"pkgs/web/up1x-package.yaml": pluginPackage("web", "1.2.0", "{ kinds: [WebApp], actions: true }", ""),
		"pkgs/web/bin/plugin":        "#!/bin/sh\n",
		"pkgs/web/defs/webapp.yaml": definition("web.example.com", "WebApp", "webapps",
			"  names: { kind: WebApp, plural: webapps, singular: webapp, shortNames: [wa] }\n"+
				"  owner: { plugin: web }\n  shorthand: webapps\n  lifecycle: { converge: deploy }\n"+
				"  actions:\n    - { name: deploy, traits: "+userTraits+" }\n"),
	}
}

// with returns the files of base with more added.
func with(base, more map[string]string) map[string]string {
	out := maps.Clone(base)
	maps.Copy(out, more)
	return out
}
