package catalog_test

import (
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/manifest"
	"github.com/up1x/up1x/kernel/packages"
	"github.com/up1x/up1x/kernel/yamlval"
	"github.com/up1x/up1x/plugins"
)

// packageSchemaOf returns the schema for editors of the files of a Package in a workspace
// that installs pkgs as cat.
func packageSchemaOf(t *testing.T, cat *catalog.Catalog, pkgs []*packages.Package) map[string]any {
	t.Helper()
	var builtIn []manifest.Manifest
	for _, p := range pkgs {
		builtIn = append(builtIn, p.Objects(kinds.ProfileLocal)...)
	}
	doc, err := cat.PackageSchema(builtIn)
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

// packageSchema returns a general validator of packageSchemaOf.
func packageSchema(t *testing.T, cat *catalog.Catalog, pkgs []*packages.Package) *jsonschema.Schema {
	t.Helper()
	return general(t, packageSchemaOf(t, cat, pkgs))
}

// takes fails unless s takes each document of the file name in files.
func takes(t *testing.T, s *jsonschema.Schema, files fs.FS, name string) {
	t.Helper()
	data, err := fs.ReadFile(files, name)
	if err != nil {
		t.Fatal(err)
	}
	docs, err := yamlval.Parse(name, data)
	if err != nil {
		t.Fatal(err)
	}
	for i, d := range docs {
		if err := s.Validate(d.Value); err != nil {
			t.Errorf("the schema for editors refuses document %d of %s, which the kernel takes: %v\n%s", i, name, err, data)
		}
	}
}

func TestThePackageSchemaTakesThePackagesOfTheExamplesAndOfUp1x(t *testing.T) {
	t.Parallel()
	official := officialPackages(t)
	roots, err := filepath.Glob("../../examples/*/pkgs")
	if err != nil || len(roots) < 2 {
		t.Fatalf("the examples have the Packages %q, %v", roots, err)
	}
	for _, r := range roots {
		// It takes what the kernel installs.
		if r := installAt(t, filepath.Dir(r), official, nil); r.err != nil {
			t.Error(r.err)
		}
	}
	s := packageSchema(t, installOfficial(t).cat, official)
	for _, p := range plugins.All() {
		defs, err := fs.Glob(p.Files, "defs/*.yaml")
		if err != nil || len(defs) == 0 {
			t.Fatalf("%s has the Definitions %q, %v", p.Name, defs, err)
		}
		for _, name := range defs {
			takes(t, s, p.Files, name)
		}
	}
}

func TestThePackageSchemaComparesEachStepWithItsTarget(t *testing.T) {
	t.Parallel()
	files := stepFiles(backup)
	files["pkgs/tool/defs/host.yaml"] = strings.Replace(files["pkgs/tool/defs/host.yaml"], "          output:",
		"          password: { type: string, minLength: 6, x-up1x-sensitive: true, description: A password. }\n          output:", 1)
	r := mustInstall(t, files)
	s := packageSchema(t, r.cat, nil)
	valid := func(text string) bool {
		t.Helper()
		docs, err := yamlval.Parse("x.yaml", []byte(text))
		if err != nil {
			t.Fatalf("%v\n%s", err, text)
		}
		return s.Validate(docs[0].Value) == nil
	}
	step := func(step string) string {
		return "kind: Definition\nmetadata: { name: jobs.kit.example.com }\nspec: { names: { kind: Job, plural: jobs }, actions: [{ name: do, steps: [" + step + "] }] }\n"
	}
	const exec = "target: host/local, action: exec, with: "
	for text, want := range map[string]bool{
		"{ " + exec + "{ args: [ls] } }": true,
		"{ " + exec + "{ args: [\"${self.spec.a}\"], output: { type: array } }, when: true, timeout: 5m }": true,
		"{ " + exec + "{ args: \"${self.spec.args}\" } }":                                                  true,
		"{ " + exec + "{ args: [ls], password: { secret: s, key: value } } }":                              true,
		"{ " + exec + "{ args: [ls], password: \"${inputs.password}\" } }":                                 true,
		"{ " + exec + "{ arg: [ls] } }":                                                                    false,
		"{ " + exec + "{ args: [ls], outputs: integer } }":                                                 false,
		"{ " + exec + "{ args: ls } }":                                                                     false,
		"{ " + exec + "{ args: [5] } }":                                                                    false,
		"{ " + exec + "{ args: [ls], output: text } }":                                                     false,
		"{ " + exec + "{ output: string } }":                                                               false,
		"{ target: host/local, action: exec }":                                                             false,
		"{ target: host/local, action: exek }":                                                             false,
		"{ target: host/local, action: send }":                                                             false,
		"{ target: host.tool.example.com/local, action: send }":                                            false,
		"{ target: host.tool.example.com/local, action: look }":                                            true,
		"{ target: host/local, action: look, with: {} }":                                                   true,
		"{ target: host/local, action: look, with: { a: 1 } }":                                             false,
		"{ target: backup/a, action: make, with: { note: hi } }":                                           true,
		"{ target: backup/a, action: make, with: { nota: hi } }":                                           false,
		"{ target: compose/web, action: anything, with: { a: 1 } }":                                        true,
		"{ target: \"${self.spec.host}\", action: anything, with: { a: 1 } }":                              true,
		"{ target: later/a, action: anything, with: { a: 1 } }":                                            true,
		"{ target: host/local }":                                                                           false,
		"{ action: exec }":                                                                                 false,
		"{ target: host/local, action: look, if: self.spec.a }":                                            false,
		"{ target: host/local, action: look, inputs: {} }":                                                 false,
		"{ target: host/local, action: look, needs: [], continueOnError: true, retry: { max: 1 } }":        true,
		"{ parallel: [{ target: host/local, action: look }, { target: backup/a, action: make }] }":         true,
		"{ parallel: [{ target: host/local, action: exek }] }":                                             false,
		"{ parallel: [{ target: host/local }] }":                                                           false,
		"{ parallel: [{ target: host/local, action: look }], when: true }":                                 false,
	} {
		if got := valid(step(text)); got != want {
			t.Errorf("valid(%s) = %t, want %t", text, got, want)
		}
	}
	const head = "kind: Definition\nmetadata: { name: jobs.kit.example.com }\n"
	for text, want := range map[string]bool{
		"package: { name: kit, version: 1.0.0, license: MIT }\ntools: [git]\ndefinitions: [\"defs/*.yaml\"]\n": true,
		"apiVersion: up1x.dev/v1alpha1\nkind: Package\nmetadata: { name: kit }\nspec: { version: 1.0.0 }\n":    true,
		"package: { name: kit, version: 1.0.0 }\nlicense: MIT\n":                                               false,
		"package: { version: 1.0.0 }\n": false,
		"apiVersion: up1x.dev/v1alpha1\n" + head + "spec: { names: { kind: Job, plural: jobs } }\n":              true,
		head + "spec: { names: { kind: Job, plural: jobs }, schema: { properties: { a: { type: string } } } }\n": true,
		head + "spec: { names: { kind: Job, plural: jobs }, schema: {}, versions: [{ name: v1 }] }\n":            false,
		head + "spec: { group: kit.example.com }\n":                                                              false,
		"kind: Definition\nmetadata: { name: jobs }\nspec: { names: { kind: Job, plural: jobs } }\n":             false,
		head + "spec: { names: { kind: Job, plural: jobs }, actions: [{ name: do, calls: [] }] }\n":              false,
		"kind: Secret\nmetadata: { name: s }\nspec: {}\n":                                                        false,
	} {
		if got := valid(text); got != want {
			t.Errorf("valid(%s) = %t, want %t", text, got, want)
		}
	}
}

func TestThePackageSchemaOffersTheTargetsAndWhatTheirActionsGive(t *testing.T) {
	t.Parallel()
	official := officialPackages(t, "exec", "http")
	doc := packageSchemaOf(t, installOfficial(t, "exec", "http").cat, official)
	step := doc["$defs"].(map[string]any)["Definition"].(map[string]any)["$defs"].(map[string]any)["step"].(map[string]any)
	targets := step["properties"].(map[string]any)["target"].(map[string]any)["examples"].([]any)
	if want := []any{"host/local", "command/", "host/", "httpapi/", "compose/", "${self.spec."}; !cmp.Equal(want, targets) {
		t.Errorf("targets (-want +got):\n%s", cmp.Diff(want, targets))
	}
	// The actions that a target offers, by the pattern that the target matches.
	offered := map[string][]string{}
	for _, r := range step["allOf"].([]any) {
		rule := r.(map[string]any)
		action, ok := rule["then"].(map[string]any)["properties"].(map[string]any)["action"].(map[string]any)
		if !ok {
			continue
		}
		pattern, _ := rule["if"].(map[string]any)["properties"].(map[string]any)["target"].(map[string]any)["pattern"].(string)
		for _, a := range action["anyOf"].([]any) {
			if name, ok := a.(map[string]any)["const"].(string); ok {
				offered[pattern] = append(offered[pattern], name+": "+a.(map[string]any)["description"].(string))
			}
		}
	}
	host := offered[`^(host|host\.exec\.up1x\.dev)/`]
	if want := "exec: Run a program with arguments, without a shell. Gives exitCode (integer), value (of the type in output)."; !slices.Contains(host, want) {
		t.Errorf("the actions of a Host are\n%s\nwant one\n%s", strings.Join(host, "\n"), want)
	}
	// Only the kernel knows the kind of a child, so all actions are offered there.
	all := strings.Join(offered[""], "\n")
	for _, want := range []string{"exec: Host: Run a program", "get: HttpApi: "} {
		if !strings.Contains(all, want) {
			t.Errorf("the actions of a child are\n%s\nwant %s", all, want)
		}
	}
}
