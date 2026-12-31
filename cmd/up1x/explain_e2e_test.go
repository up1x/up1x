package main

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/up1x/up1x/kernel/yamlval"
)

func TestAPIResourcesListsTheKernelKindsAndThoseOfAPackage(t *testing.T) {
	t.Parallel()
	w := started(t)
	out := w.must("api-resources").stdout
	for _, want := range []string{
		`(?m)^projects +up1x\.dev +v1alpha1 +Project +kernel$`,
		`(?m)^runs .*Run +kernel$`,
		`(?m)^commands +cmd +exec\.up1x\.dev +v1alpha1 +Command +commands +exec +plugin$`,
		`(?m)^hosts .*Host .*exec +plugin$`,
		`(?m) interface$`,
	} {
		if !regexp.MustCompile(want).MatchString(out) {
			t.Errorf("api-resources printed\n%s\nwant a line like %s", out, want)
		}
	}
	var d struct{ Kinds []any }
	if err := json.Unmarshal([]byte(w.must("api-resources", "-o", "json").stdout), &d); err != nil || len(d.Kinds) < 13 {
		t.Errorf("api-resources -o json gives %d kinds, %v", len(d.Kinds), err)
	}
}

func TestExplainShowsAFieldAndAKind(t *testing.T) {
	t.Parallel()
	w := started(t)
	for arg, wants := range map[string][]string{
		"command.spec.host":               {"KIND:        Command", "FIELD: spec.host <string>", "The Host to run on.", "x-up1x-privilege-scope: true", `default: "host/local"`},
		"commands.exec.up1x.dev.spec.env": {"FIELD: spec.env <map[string]string>"},
		"command":                         {"PACKAGE:     exec", "  argv <[]string>", "The program and its arguments", "  run (default): write, irreversible, not idempotent, no dry run, root", "Run the command.", "spec.inputs"},
		"host":                            {"LIFECYCLE:   converge runs", "  exec (default): ", "    input args <[]string> -required-"},
		"definition.spec.actions.traits":  {"FIELD: spec.actions.traits <object>", "  effect <string>", `one of: "none","read","write"`},
		"run.spec.target":                 {"TYPE:        kernel", "  name <string>"},
		"project":                         {"  packages <[]string>"},
		"project.spec.traits":             {"  action <string> -required-", "  kind <string> -required-", "  set <object> -required-"},
		"run.status.contexts":             {"FIELD: status.contexts <map[string]object>", "  digest <string>"},
	} {
		out := w.must("explain", arg).stdout
		for _, want := range wants {
			if !strings.Contains(out, want) {
				t.Errorf("explain %s printed\n%s\nwant %q", arg, out, want)
			}
		}
	}
	var e struct{ FieldSchema map[string]any }
	if err := json.Unmarshal([]byte(w.must("explain", "command.spec.host", "-o", "json").stdout), &e); err != nil || e.FieldSchema["x-up1x-privilege-scope"] != true {
		t.Errorf("explain -o json gives %v, %v", e.FieldSchema, err)
	}
	for _, args := range [][]string{{"explain", "nope"}, {"explain", "webapp.spec.image"}, {"explain", "command.spec.nope"}, {"explain"}, {"schema"}} {
		if r := w.up1x(nil, args...); r.code != 2 {
			t.Errorf("up1x %s = %d %q, want 2", strings.Join(args, " "), r.code, r.stderr)
		}
	}
}

// checks is a local Package whose kind is hard to explain: its group has a
// label that is also the name of a part of an object, its shorthand key would
// control a terminal, and its schema has an anchor and patterns.
var checks = map[string]string{
	"pkgs/checks/up1x-package.yaml": "package: { name: checks, version: 1.0.0 }\ndefinitions: [\"defs/*.yaml\"]\n",
	"pkgs/checks/defs/check.yaml": "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: checks.status.example.com }\nspec:\n" +
		"  group: status.example.com\n  names: { kind: Check, plural: checks }\n  owner: { data: true }\n  shorthand: \"che\\e[31mcks\"\n" +
		"  versions:\n    - name: v1\n      served: true\n      storage: true\n      schema:\n        spec:\n" +
		"          type: object\n          patternProperties: { \".*\": { x-up1x-sensitive: false } }\n" +
		"          properties:\n            box: { type: object, properties: { in: { $anchor: inner, type: integer } } }\n" +
		"            same: { $ref: \"#inner\" }\n",
}

func TestExplainAKindWhoseNamesAndSchemaAreUnusual(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	for name, content := range checks {
		w.write(name, content)
	}
	w.write("up1x.yaml", strings.Replace(w.entry(), "commands:", "packages: [./pkgs/checks]\ncommands:", 1))
	w.must("apply")
	if out := w.must("api-resources").stdout; strings.Contains(out, "\x1b") || !strings.Contains(out, "che\uFFFD[31mcks") {
		t.Errorf("api-resources printed %q, want no escape sequence", out)
	}
	for arg, want := range map[string]string{
		"checks.status.example.com":             "KIND:        Check",
		"checks.status.example.com.spec.box":    "  in <integer>",
		"check.spec.same":                       "FIELD: spec.same <integer>",
		"checks.status.example.com.spec.box.in": "FIELD: spec.box.in <integer>",
	} {
		if out := w.must("explain", arg).stdout; !strings.Contains(out, want) {
			t.Errorf("explain %s printed\n%s\nwant %q", arg, out, want)
		}
	}
}

// tree returns the content of each file under dir but those under a folder
// .up1x.
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			if err == nil && d.Name() == ".up1x" {
				return filepath.SkipDir
			}
			return err
		}
		data, err := os.ReadFile(p)
		out[p] = string(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestSchemaSyncWritesASchemaThatAGeneralValidatorReads(t *testing.T) {
	t.Parallel()
	w := started(t)
	// A link that something left there is replaced, never followed.
	outside := filepath.Join(w.repo, "outside.json")
	if err := os.WriteFile(outside, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(w.ws, ".up1x", "schema.json")
	if err := os.Symlink(outside, file); err != nil {
		t.Fatal(err)
	}
	before := tree(t, w.repo)
	r := w.must("schema", "sync")
	if diff := cmp.Diff(before, tree(t, w.repo)); diff != "" {
		t.Errorf("schema sync changed files outside .up1x (-before +after):\n%s", diff)
	}
	if want := "\n# yaml-language-server: $schema=.up1x/schema.json\n"; !strings.HasSuffix(r.stdout, want) {
		t.Errorf("schema sync printed %q, want it to end with %q", r.stdout, want)
	}
	s, err := jsonschema.NewCompiler().Compile(file)
	if err != nil {
		t.Fatal(err)
	}
	valid := func(text string) error {
		t.Helper()
		docs, err := yamlval.Parse("up1x.yaml", []byte(text))
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range docs {
			if err := s.Validate(d.Value); err != nil {
				return err
			}
		}
		return nil
	}
	entry := w.entry()
	if err := valid(entry); err != nil {
		t.Errorf("the schema refuses the example: %v", err)
	}
	const manifest = "---\napiVersion: exec.up1x.dev/v1alpha1\nkind: Command\nmetadata: { name: m }\nspec: { argv: [ls] }\n"
	if err := valid(entry + manifest); err != nil {
		t.Errorf("the schema refuses a manifest: %v", err)
	}
	for _, text := range []string{
		strings.Replace(entry, "    argv:", "    nope: 1\n    argv:", 1),
		entry + "nope: 1\n",
		entry + strings.Replace(manifest, "argv: [ls]", "argv: [ls], nope: 1", 1),
		entry + strings.Replace(manifest, "name: m", "name: m, nope: 1", 1),
	} {
		if valid(text) == nil {
			t.Errorf("the schema takes an unknown field:\n%s", text)
		}
	}
}

func TestSchemaSyncChecksTheStepsOfAPackageWithTheKindsInstalledNow(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", toolsRoot)
	w.write("pkgs/tools/up1x-package.yaml", toolsPackage)
	w.must("apply")
	const name = "pkgs/tools/up1x-package.yaml"
	// valid reports whether the schema that the printed line names takes each document of text.
	valid := func(text string) bool {
		t.Helper()
		lines := strings.Split(strings.TrimSpace(w.must("schema", "sync").stdout), "\n")
		schema, ok := strings.CutPrefix(lines[len(lines)-1], "# yaml-language-server: $schema=")
		if !ok || !strings.Contains(lines[len(lines)-2], "Package file in ./pkgs/tools ") {
			t.Fatalf("schema sync printed %q, want the line of the Package last", lines)
		}
		s, err := jsonschema.NewCompiler().Compile(filepath.Join(w.ws, filepath.Dir(name), schema))
		if err != nil {
			t.Fatal(err)
		}
		docs, err := yamlval.Parse(name, []byte(text))
		if err != nil {
			t.Fatal(err)
		}
		return !slices.ContainsFunc(docs, func(d yamlval.Document) bool { return s.Validate(d.Value) != nil })
	}
	const plant = `---
kind: Definition
metadata: { name: plants.tools.example.com }
spec:
  names: { kind: Plant, plural: plants }
  actions: [{ name: water, steps: [{ target: host/local, action: exec, with: { args: [echo, wet] } }] }]
`
	const garden = `---
kind: Definition
metadata: { name: gardens.tools.example.com }
spec: { names: { kind: Garden, plural: gardens }, actions: [{ name: tend, steps: [{ target: plant/rose, action: %s }] }] }
`
	if !valid(toolsPackage + plant) {
		t.Error("the schema refuses a Package that the kernel takes")
	}
	if valid(strings.Replace(toolsPackage, "action: exec", "action: exek", 1)) {
		t.Error("the schema takes an action that a Host does not have")
	}
	wrong := toolsPackage + plant + fmt.Sprintf(garden, "cut")
	if !valid(wrong) {
		t.Error("the schema refuses an action of a kind that is not installed yet")
	}
	w.write(name, toolsPackage+plant)
	w.must("apply")
	if valid(wrong) {
		t.Error("the schema takes an action that the new kind does not have")
	}
	if !valid(toolsPackage + plant + fmt.Sprintf(garden, "water")) {
		t.Error("the schema refuses the action of the new kind")
	}
}

func TestExplainShowsWhatTheActionsOfACompositionMayDo(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", "up1x: 1\nproject: { name: home }\npackages: [./pkgs/lamps]\n")
	w.write("pkgs/lamps/up1x-package.yaml", "package: { name: lamps, version: 1.0.0 }\ndefinitions: [\"defs/*.yaml\"]\n")
	w.write("pkgs/lamps/defs/lamp.yaml", `apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: lamps.lamps.example.com }
spec:
  group: lamps.example.com
  names: { kind: Lamp, plural: lamps, singular: lamp }
  owner: { compose: true }
  versions:
    - name: v1
      served: true
      storage: true
      schema: { spec: { type: object, properties: { tell: { type: string, x-up1x-ref: { interface: notify.up1x.dev/v1 } } } } }
  compose:
    - id: api
      template: { apiVersion: http.up1x.dev/v1alpha1, kind: HttpApi, spec: { baseURL: "http://127.0.0.1:1" } }
  actions:
    - { name: show, steps: [{ name: state, target: compose/api, action: get, with: { path: /state } }] }
    - name: turn-on
      steps:
        - { name: state, target: compose/api, action: get, with: { path: /state } }
        - { name: set, target: compose/api, action: post, with: { path: /on } }
    - { name: tell, steps: [{ name: state, target: compose/api, action: get }, { name: send, target: "${self.spec.tell}", action: send, with: { text: hi } }] }
`)
	w.must("apply")
	explained := w.must("explain", "lamp").stdout
	for _, want := range []string{
		"show: read, reversible, idempotent, no dry run, user\n",
		"turn-on: write, irreversible, not idempotent, no dry run, user\n",
		"tell: write, irreversible, not idempotent, no dry run, root, runs programs\n",
	} {
		if !strings.Contains(explained, want) {
			t.Errorf("explain printed\n%s\nwant %q", explained, want)
		}
	}
	hints := map[string]string{}
	for _, tool := range w.agent("--action-tools").request("tools/list", "").Result.Tools {
		hints[tool.Name] = fmt.Sprintf("read only %t, destructive %t", tool.Annotations.ReadOnlyHint, tool.Annotations.DestructiveHint)
	}
	for name, want := range map[string]string{
		"lamp_show": "read only true, destructive false", "lamp_turn-on": "read only false, destructive true", "lamp_tell": "read only false, destructive true",
	} {
		if hints[name] != want {
			t.Errorf("the tool %s is %q, want %q, of %v", name, hints[name], want, hints)
		}
	}
}
