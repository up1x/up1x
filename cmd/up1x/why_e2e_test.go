package main

import (
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/object"
)

func TestAnApprovalSaysWhyItIsAskedFor(t *testing.T) {
	const freed = "policies:\n  - { name: free, kind: Command, action: run, allow: true }\n"
	w := newWorld(t)
	w.write("up1x.yaml", strings.Replace(byHandRoot, "project: { name: shop }\n", "project: { name: shop }\npackages: [./pkgs/app]\n", 1)+freed+"apps:\n  shop: {}\n")
	w.write("pkgs/app/up1x-package.yaml", "package: { name: app, version: 1.0.0 }\ndefinitions: [\"defs/*.yaml\"]\n")
	w.write("pkgs/app/defs/app.yaml", `apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: apps.app.example.com }
spec:
  group: app.example.com
  names: { kind: App, plural: apps, singular: app }
  shorthand: apps
  owner: { compose: true }
  versions: [{ name: v1, served: true, storage: true, schema: { spec: { type: object, properties: { word: { type: string, default: a } } } } }]
  actions: [{ name: go, calls: [{ id: it, child: cmd, action: run }] }]
  compose:
    - id: cmd
      template: { apiVersion: exec.up1x.dev/v1alpha1, kind: Command, spec: { argv: [echo, "${self.spec.word}"] } }
`)
	w.must("trust")
	w.must("apply")
	me := strings.TrimPrefix(w.envValue("USER"), "user:")
	theirs := func(kind, apiVersion, name string, spec map[string]any) {
		t.Helper()
		o := object.Object{APIVersion: apiVersion, Kind: kind, Metadata: object.Meta{Name: name}, Spec: spec}
		// A command at the terminal of the test is of another version, and replaces the kernel.
		w.must("status")
		if err := w.caller("mcp").Call(t.Context(), api.MethodApply, api.ApplyParams{Objects: []object.Object{o}}, nil); err != nil {
			t.Fatal(err)
		}
	}
	// asks runs up1x with args as a person at a terminal, who says no, and checks the lines
	// that say why they are asked.
	asks := func(args []string, want ...string) {
		t.Helper()
		r := w.atTerminal("n\n", args...)
		var got []string
		for line := range strings.Lines(r.stdout + r.stderr) {
			if l, ok := strings.CutPrefix(line, "  why: "); ok {
				got = append(got, strings.TrimSpace(l))
			}
		}
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Errorf("up1x %v says why:\n%s\nwant\n%s\nin %s%s", args, strings.Join(got, "\n"), strings.Join(want, "\n"), r.stdout, r.stderr)
		}
		if strings.Contains(r.stdout+r.stderr, "approval.") {
			t.Errorf("up1x %v prints a message id: %s%s", args, r.stdout, r.stderr)
		}
	}
	const command = "exec.up1x.dev/v1alpha1"
	who := "agent:" + me
	asks([]string{"run", "host/local", "--", "uname"}, "it cannot be undone")

	theirs("Command", command, "hello", map[string]any{"env": map[string]any{"A": "1"}})
	asks([]string{"run", "command/hello"},
		"it cannot be undone", "it runs a program that comes from "+who, who+" wrote its spec last",
		"the Policy free, which would allow it, does not count: its field env was written through mcp")

	theirs("Overlay", "up1x.dev/v1alpha1", "patch", map[string]any{
		"target": map[string]any{"kind": "exec.up1x.dev/Command", "name": "broken"}, "patch": map[string]any{"spec": map[string]any{"env": map[string]any{"B": "1"}}},
	})
	asks([]string{"run", "command/broken"},
		"it cannot be undone", "it runs a program that comes from "+who, who+" wrote its spec last",
		"the Policy free, which would allow it, does not count: the Overlay patch, written through the API, patches it")

	// The Command itself is as the files have it, but the Host it runs on is not.
	theirs("Host", command, "far", map[string]any{"ssh": map[string]any{"address": "far.example"}})
	w.write("up1x.yaml", w.entry()+"---\napiVersion: exec.up1x.dev/v1alpha1\nkind: Command\nmetadata: { name: away }\nspec: { argv: [id], host: host/far }\n")
	w.must("apply")
	asks([]string{"run", "command/away"},
		"it cannot be undone", "the Policy free, which would allow it, does not count: it refers to Host/far, and there the object was written through mcp")

	// The child of a Composition is named.
	theirs("App", "app.example.com/v1", "shop", map[string]any{"word": "theirs"})
	asks([]string{"run", "app/shop", "go"},
		"Command/shop-cmd: it cannot be undone", "Command/shop-cmd: it runs a program that comes from "+who, "Command/shop-cmd: "+who+" wrote its spec last",
		"Command/shop-cmd: the Policy free, which would allow it, does not count: it refers to App/shop, and there its field word was written through mcp")
}
