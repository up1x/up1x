package catalog_test

import (
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/packages"
	"github.com/up1x/up1x/kernel/workspace"
	"github.com/up1x/up1x/kernel/yamlval"
	"github.com/up1x/up1x/plugins"
)

// installOfficial installs the Packages of plugins/ that names gives, or all of
// them.
func installOfficial(t *testing.T, names ...string) result {
	t.Helper()
	pkgs := officialPackages(t, names...)
	cat, warns, err := catalog.Install(nil, pkgs, nil)
	if err != nil || len(warns) > 0 {
		t.Fatalf("Install: %v, %v", err, warns)
	}
	return result{cat: cat}
}

// officialPackages loads the Packages of plugins/ that names gives, or all of them.
func officialPackages(t *testing.T, names ...string) []*packages.Package {
	t.Helper()
	var bundles []packages.Bundle
	for _, p := range plugins.All() {
		if len(names) == 0 || slices.Contains(names, p.Name) {
			bundles = append(bundles, packages.Bundle{Name: p.Name, Files: p.Files})
		}
	}
	pkgs, err := packages.LoadBundled(t.Context(), bundles, "0.1.0", "")
	if err != nil {
		t.Fatal(err)
	}
	return pkgs
}

func TestEveryOfficialActionSaysWhetherItRunsPrograms(t *testing.T) {
	t.Parallel()
	n := 0
	for _, k := range installOfficial(t).cat.Kinds() {
		if k.Spec == nil || k.Package == nil {
			continue
		}
		for _, a := range k.Spec.Actions {
			if a.Orchestrates {
				continue // Its traits are those of what it calls.
			}
			if n++; a.Traits == nil || a.Traits.RunsPrograms == nil {
				t.Errorf("action %s of %s does not say runsPrograms", a.Name, k.Name())
			}
		}
	}
	if n == 0 {
		t.Error("the official Packages have no actions")
	}
}

func TestWhatRunsAProgramThatTheSpecOrTheInputsChooseSaysSo(t *testing.T) {
	t.Parallel()
	cat := installOfficial(t, "exec", "runtime").cat
	docker := func(volumes ...any) map[string]any {
		return map[string]any{"backend": "docker", "image": "web:1", "volumes": volumes}
	}
	backend := func(b string, more map[string]any) map[string]any {
		spec := map[string]any{"backend": b, "command": []any{"true"}}
		maps.Copy(spec, more)
		return spec
	}
	for name, tt := range map[string]struct {
		action string // <kind>.<action>
		spec   map[string]any
		want   bool
	}{
		"a command":                 {"Command.run", map[string]any{"argv": []any{"true"}}, true},
		"exec":                      {"Host.exec", map[string]any{}, true},
		"exec-root":                 {"Host.exec-root", map[string]any{}, true},
		"probe":                     {"Host.probe", map[string]any{}, false},
		"a process":                 {"Service.apply", backend("process", nil), true},
		"launchd":                   {"Service.apply", backend("launchd", nil), true},
		"systemd":                   {"Service.apply", backend("systemd", nil), true},
		"a process that is stopped": {"Service.apply", backend("process", map[string]any{"suspend": true}), false},
		"a container":               {"Service.apply", map[string]any{"backend": "docker", "image": "web:1"}, false},
		"with a volume":             {"Service.apply", docker(map[string]any{"volume": "volume/data", "path": "/data"}), false},
		"with a folder to read":     {"Service.apply", docker(map[string]any{"bind": "./src", "path": "/src", "readOnly": true}), false},
		"with a folder to write":    {"Service.apply", docker(map[string]any{"volume": "volume/data", "path": "/data"}, map[string]any{"bind": "./src", "path": "/src"}), true},
		"adopting a process":        {"Service.adopt", backend("process", nil), true},
		"adopting a unit":           {"Service.adopt", backend("systemd", nil), true},
		"adopting a container":      {"Service.adopt", map[string]any{"backend": "docker", "image": "web:1"}, false},
		"adopting one with a folder": {
			"Service.adopt", docker(map[string]any{"bind": "./src", "path": "/src", "readOnly": false}), true,
		},
		"removing a process": {"Service.remove", backend("process", nil), false},
		"a network":          {"Network.apply", map[string]any{}, false},
		"a volume":           {"Volume.apply", map[string]any{}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			kind, action, _ := strings.Cut(tt.action, ".")
			group := "runtime.up1x.dev/"
			if kind == "Command" || kind == "Host" {
				group = "exec.up1x.dev/"
			}
			k, err := cat.Kind(group + kind)
			if err != nil {
				t.Fatal(err)
			}
			got, err := k.Traits(action, k.Action(action).Traits.Complete(), map[string]any{
				"apiVersion": k.APIVersion(), "kind": kind, "metadata": map[string]any{"name": "x", "uid": "u"}, "spec": k.Schema.Normalize(tt.spec, nil),
			})
			if err != nil {
				t.Fatal(err)
			}
			if *got.RunsPrograms != tt.want {
				t.Errorf("runsPrograms = %t, want %t", *got.RunsPrograms, tt.want)
			}
			if most := k.MostTraits(action, *k.Action(action).Traits); tt.want && !*most.RunsPrograms {
				t.Error("the install table does not say that it may run programs")
			}
		})
	}
}

// installWithBundled installs files after the Packages of plugins/, as up1x of the
// version version has them.
func installWithBundled(t *testing.T, version string, files map[string]string) (*catalog.Catalog, *workspace.Files, yamlval.Errors, error) {
	t.Helper()
	var bundles []packages.Bundle
	for _, p := range plugins.All() {
		bundles = append(bundles, packages.Bundle{Name: p.Name, Files: p.Files})
	}
	own, err := packages.LoadBundled(t.Context(), bundles, version, "")
	if err != nil {
		t.Fatal(err)
	}
	top := writeFiles(t, files)
	root, err := os.OpenRoot(top)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	ws, err := workspace.Load(root, "up1x.yaml")
	if err != nil {
		t.Fatal(err)
	}
	pkgs, err := packages.Load(t.Context(), &ws.Project, top, top, packages.Options{})
	if err != nil {
		t.Fatal(err)
	}
	cat, warns, err := catalog.Install(&ws.Project, slices.Concat(own, pkgs), nil)
	return cat, ws, warns, err
}

func TestADependencyOnAPackageOfUp1xIsItsLowestVersion(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct{ version, deps, want string }{
		"met":                        {"0.2.0", "[http@>=0.1.0]", ""},
		"met by a later major":       {"1.0.0", "[http@>=0.1.0-alpha.1]", ""},
		"met by a pre-release":       {"0.2.0-alpha.1", "[http@>=0.1.0]", ""},
		"not written":                {"0.1.0", "[]", ""},
		"a later one":                {"0.1.0", "[http@>=0.2.0]", "dependency http@>=0.2.0 is not met by up1x 0.1.0; update up1x"},
		"a requirement with a caret": {"0.1.0", "[http@^0.1]", "write the lowest version of up1x that has what the Package uses, such as http@>=0.1.0"},
		"two requirements":           {"0.1.0", "[\"http@>=0.1.0, <0.2.0\"]", "write the lowest version"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// It uses a kind of up1x in a composition and as a built-in object.
			_, _, _, err := installWithBundled(t, tt.version, map[string]string{
				"up1x.yaml":                   workspaceFile("", "shop"),
				"pkgs/shop/up1x-package.yaml": "package: { name: shop, version: 1.0.0 }\ndependencies: " + tt.deps + "\ndefinitions: [\"defs/*.yaml\"]\nobjects: [{ path: objects/*.yaml }]\n",
				"pkgs/shop/defs/shop.yaml":    definition("shop.example.com", "Shop", "shops", "  owner: { compose: true }\n  compose: [{ id: api, template: { apiVersion: http.up1x.dev/v1alpha1, kind: HttpApi, spec: { baseURL: \"http://a\" } } }]\n"),
				"pkgs/shop/objects/a.yaml":    "apiVersion: http.up1x.dev/v1alpha1\nkind: HttpApi\nmetadata: { name: a }\nspec: { baseURL: \"http://a\" }\n",
			})
			if tt.want == "" {
				if err != nil {
					t.Errorf("Install: %v", err)
				}
				return
			}
			wantProblem(t, err, "pkgs/shop/up1x-package.yaml", tt.want)
		})
	}
}

func TestAKeyOfUp1xThatAPackageClaimsStandsForNeither(t *testing.T) {
	t.Parallel()
	cat, files, warns, err := installWithBundled(t, "0.1.0", map[string]string{
		"up1x.yaml":                  workspaceFile("services:\n  web: { backend: process, command: [run] }\n", "svc"),
		"pkgs/svc/up1x-package.yaml": "package: { name: svc, version: 1.0.0 }\ndefinitions: [\"defs/*.yaml\"]\n",
		"pkgs/svc/defs/svc.yaml":     definition("svc.example.com", "Unit", "units", "  shorthand: services\n  owner: { data: true }\n"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !has(warns, "pkgs/svc/defs/svc.yaml", `shorthand key "services" is claimed by`) {
		t.Errorf("warnings = %v, want the key", warns)
	}
	_, err = cat.Resolve(files)
	wantProblem(t, err, "up1x.yaml", "write these objects as manifests")
}
