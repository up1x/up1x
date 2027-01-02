package packages_test

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/yamlval"
)

// writtenAs are Definitions of the Package exec, each in the short form and in full.
var writtenAs = map[string]struct{ short, full string }{
	"steps": {
		`kind: Definition
metadata: { name: backups.example.dev }
spec:
  names: { kind: Backup, plural: backups }
  shorthand: backups
  schema:
    required: [folder]
    properties:
      folder: { type: string }
  actions:
    - name: make
      steps:
        - { target: host/local, action: exec, with: { argv: [tar, -czf, "${self.dir}/all.tgz", "${self.spec.folder}"] } }
        - { name: size, target: host/local, action: exec, with: { argv: [sh, -c, "wc -c < all.tgz"], output: integer } }
      outputs: { size: "${steps.size.outputs.value}" }
`,
		`apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: backups.example.dev }
spec:
  group: example.dev
  names: { kind: Backup, plural: backups }
  shorthand: backups
  owner: { compose: true }
  defaultAction: make
  versions:
    - name: v1
      schema:
        spec:
          type: object
          required: [folder]
          properties:
            folder: { type: string }
  actions:
    - name: make
      steps:
        - { target: host/local, action: exec, with: { argv: [tar, -czf, "${self.dir}/all.tgz", "${self.spec.folder}"] } }
        - { name: size, target: host/local, action: exec, with: { argv: [sh, -c, "wc -c < all.tgz"], output: integer } }
      outputs: { size: "${steps.size.outputs.value}" }
`,
	},
	"compose, and no field": {
		`kind: Definition
metadata: { name: sites.web.example.dev }
spec:
  names: { kind: Site, plural: sites }
  compose: [{ id: web, template: { apiVersion: example.dev/v1, kind: Thing } }]
`,
		`apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: sites.web.example.dev }
spec:
  group: web.example.dev
  names: { kind: Site, plural: sites }
  owner: { compose: true }
  versions: [{ name: v1 }]
  compose: [{ id: web, template: { apiVersion: example.dev/v1, kind: Thing } }]
`,
	},
	"data": {
		`kind: Definition
metadata: { name: teams.example.dev }
spec:
  names: { kind: Team, plural: teams }
  owner: { data: true }
  schema: { type: object, properties: { lead: { type: string } } }
`,
		`apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: teams.example.dev }
spec:
  group: example.dev
  names: { kind: Team, plural: teams }
  owner: { data: true }
  versions: [{ name: v1, schema: { spec: { type: object, properties: { lead: { type: string } } } } }]
`,
	},
	"a kind of a plugin": {
		`kind: Definition
metadata: { name: tools.example.dev }
spec:
  names: { kind: Tool, plural: tools }
  owner: { plugin: exec }
  schema: {}
  actions: [{ name: use, traits: { privilege: user } }]
`,
		`apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: tools.example.dev }
spec:
  group: example.dev
  names: { kind: Tool, plural: tools }
  owner: { plugin: exec }
  defaultAction: use
  versions: [{ name: v1, schema: { spec: { type: object } } }]
  actions: [{ name: use, traits: { privilege: user } }]
`,
	},
	"an only action that is the converge": {
		`kind: Definition
metadata: { name: links.example.dev }
spec:
  names: { kind: Link, plural: links }
  lifecycle: { converge: make }
  actions: [{ name: make, steps: [{ target: host/local, action: exec }] }]
`,
		`apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: links.example.dev }
spec:
  group: example.dev
  names: { kind: Link, plural: links }
  owner: { compose: true }
  lifecycle: { converge: make }
  versions: [{ name: v1 }]
  actions: [{ name: make, steps: [{ target: host/local, action: exec }] }]
`,
	},
	"two actions": {
		`kind: Definition
metadata: { name: locks.example.dev }
spec:
  names: { kind: Lock, plural: locks }
  actions: [{ name: open, steps: [{ target: host/local, action: exec }] }, { name: close, steps: [{ target: host/local, action: exec }] }]
`,
		`apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: locks.example.dev }
spec:
  group: example.dev
  names: { kind: Lock, plural: locks }
  owner: { compose: true }
  versions: [{ name: v1 }]
  actions: [{ name: open, steps: [{ target: host/local, action: exec }] }, { name: close, steps: [{ target: host/local, action: exec }] }]
`,
	},
	"an Interface": {
		`kind: Definition
metadata: { name: senders.send.example.dev }
spec:
  names: { kind: Sender, plural: senders }
  abstract: true
  actions: [{ name: send }]
`,
		`apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: senders.send.example.dev }
spec:
  group: send.example.dev
  names: { kind: Sender, plural: senders }
  abstract: true
  versions: [{ name: v1 }]
  actions: [{ name: send }]
`,
	},
}

func TestTheShortFormOfADefinitionIsTheLongForm(t *testing.T) {
	t.Parallel()
	for name, tt := range writtenAs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			files := repo()
			// One is in the file of the Package, and the other in one of its definitions.
			files["pkgs/exec/up1x-package.yaml"] = file{content: packageFile + "---\n" + tt.short}
			short := tree(t, files)
			files["pkgs/exec/up1x-package.yaml"] = file{content: packageFile}
			files["pkgs/exec/defs/full.yaml"] = file{content: tt.full}
			full := tree(t, files)
			a := mustLoad(t, filepath.Join(short, "ws"), short)[0].Definitions
			b := mustLoad(t, filepath.Join(full, "ws"), full)[0].Definitions
			if len(a) != 2 || len(b) != 2 {
				t.Fatalf("%d and %d Definitions, want 2 of each", len(a), len(b))
			}
			if diff := cmp.Diff(b[0].Object, a[0].Object); diff != "" {
				t.Errorf("Definition (-long +short):\n%s", diff)
			}
		})
	}
}

func TestAMistakeInTheShortFormOfADefinitionIsAtItsLine(t *testing.T) {
	t.Parallel()
	const start = "kind: Definition\nmetadata: { name: lamps.example.dev }\nspec:\n  names: { kind: Lamp, plural: lamps }\n"
	for name, tt := range map[string]struct {
		content, msg string
		line, column int
	}{
		"schema with versions": {
			start + "  versions: [{ name: v1 }]\n  schema: {}\n",
			"has schema or versions, not both", 6, 3,
		},
		"a name without a dot": {
			strings.Replace(start, "lamps.example.dev", "lamps", 1) + "  schema: {}\n",
			`the name of a Definition is <plural>.<group>, such as lamps.lamp.example.com, not "lamps"`, 2, 13,
		},
		"a schema that is no mapping": {start + "  shorthand: lamps\n  schema: string\n", "want object", 6, 3},
		"an empty schema":             {start + "  shorthand: lamps\n  schema:\n", "want object", 6, 3},
		"an unknown field":            {start + "  schema: {}\n  colour: red\n", `unknown field "colour"`, 6, 3},
		"no spec":                     {"kind: Definition\nmetadata: { name: lamps.example.dev }\n", "missing required field", 1, 1},
		"an empty apiVersion":         {"apiVersion:\n" + start, "the apiVersion of the kernel kinds", 1, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			files := repo()
			files["pkgs/exec/defs/lamp.yaml"] = file{content: tt.content}
			top := tree(t, files)
			_, err := load(t, filepath.Join(top, "ws"), top)
			list, _ := errors.AsType[yamlval.Errors](err)
			for _, e := range list {
				if e.Pos == (yamlval.Position{File: "../pkgs/exec/defs/lamp.yaml", Line: tt.line, Column: tt.column}) && strings.Contains(e.Msg, tt.msg) {
					return
				}
			}
			t.Errorf("Load = %v, want %q at %d:%d", err, tt.msg, tt.line, tt.column)
		})
	}
}

func TestAnObjectOfAPluginKindNamedDefinitionStaysAsItIs(t *testing.T) {
	t.Parallel()
	files := repo()
	files["pkgs/exec/objects/all.yaml"] = file{content: "apiVersion: example.dev/v1\nkind: Definition\nmetadata: { name: word }\nspec: { schema: a plan }\n"}
	top := tree(t, files)
	for _, b := range mustLoad(t, filepath.Join(top, "ws"), top)[0].BuiltIns {
		if o := b.Manifest.Object; o.Kind == "Definition" {
			if diff := cmp.Diff(map[string]any{"schema": "a plan"}, o.Spec); diff != "" {
				t.Errorf("spec (-want +got):\n%s", diff)
			}
			return
		}
	}
	t.Error("the object word is not there")
}
