package main

import (
	"strings"
	"testing"
)

func TestAScriptBelongsToTheShell(t *testing.T) {
	t.Parallel()
	const (
		head   = "up1x: 1\nproject: { name: shop }\npackages: [../../plugins/exec, ./pkgs/app]\n"
		script = `NAME=me
for f in a.yaml b.yaml; do echo "${f%.yaml} of ${NAME} and ${WHO}"; done
echo '$${X} ${refs["command/x"]}'
`
	)
	// indented returns the script as a block of YAML.
	indented := func(by string) string {
		return by + strings.ReplaceAll(strings.TrimSuffix(script, "\n"), "\n", "\n"+by) + "\n"
	}
	w := newWorld(t)
	w.write("up1x.yaml", head+"commands:\n  own:\n    env: { WHO: \"${project.name}\" }\n    script: |\n"+indented("      ")+"apps:\n  a: {}\n")
	w.write("pkgs/app/up1x-package.yaml", "package: { name: app, version: 1.0.0 }\ndefinitions: [\"defs/*.yaml\"]\n")
	w.write("pkgs/app/defs/app.yaml", `apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: apps.app.example.com }
spec:
  group: app.example.com
  names: { kind: App, plural: apps, singular: app }
  shorthand: apps
  owner: { compose: true }
  versions: [{ name: v1, served: true, storage: true, schema: { spec: { type: object, properties: {} } } }]
  actions: [{ name: go, calls: [{ id: it, child: cmd, action: run }] }]
  compose:
    - id: cmd
      template:
        apiVersion: exec.up1x.dev/v1alpha1
        kind: Command
        spec:
          env: { WHO: "${self.metadata.name}" }
          script: |
`+indented("            "))
	w.must("trust")
	w.must("apply")
	want := func(who string) string {
		return "a of me and " + who + "\nb of me and " + who + "\n$${X} ${refs[\"command/x\"]}\n"
	}
	if r := w.must("run", "command/own"); r.stdout != want("shop") {
		t.Errorf("run = %q, want %q", r.stdout, want("shop"))
	}
	w.must("run", "app/a", "go")
	child := w.lastRunOf("a-cmd")
	if r := w.must("logs", runNameOf(child)); r.stdout != want("a") {
		t.Errorf("the child of a Composition printed %q, want %q", r.stdout, want("a"))
	}

	for spec, says := range map[string]string{
		`argv: [sh, -c, "echo ${HOME}"]`:    "write $${HOME}",
		"interpreter: [bash]":               `missing required field "script"`,
		"description: nothing to run":       `missing required field "argv"`,
		"argv: [sh], script: echo":          "/spec/argv: no value is allowed here",
		"argv: [sh], interpreter: [python]": `missing required field "script"`,
		// It would set the variable A in place of the secret of that name.
		`argv: [sh], env: { "A=b": x }`: "A=b",
	} {
		w.write("up1x.yaml", head+"commands:\n  own: { "+spec+" }\n")
		if r := w.up1x(nil, "apply", "--dry-run"); r.code != 2 || !strings.Contains(r.stderr, says) || strings.Contains(r.stderr, "failed") {
			t.Errorf("a Command with %s = %d %q, want %q", spec, r.code, r.stderr, says)
		}
	}
}
