package main

import (
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/cmd/up1x/internal/why"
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
  actions: [{ name: go, steps: [{ name: it, target: compose/cmd, action: run }] }]
  compose:
    - id: cmd
      template: { apiVersion: exec.up1x.dev/v1alpha1, kind: Command, spec: { argv: [echo, "${self.spec.word}"] } }
`)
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
			if l, ok := strings.CutPrefix(line, "  because    "); ok {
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
	asks([]string{"run", "httpapi/till", "post"}, "it cannot be undone")

	theirs("Command", command, "hello", map[string]any{"env": map[string]any{"A": "1"}})
	asks([]string{"run", "command/hello"},
		"nothing says that it can be undone", "it runs a program that comes from "+who, who+" wrote its spec last",
		"the Policy free, which would allow it, does not count: its field env was written through mcp")

	theirs("Overlay", "up1x.dev/v1alpha1", "patch", map[string]any{
		"target": map[string]any{"kind": "exec.up1x.dev/Command", "name": "broken"}, "patch": map[string]any{"spec": map[string]any{"env": map[string]any{"B": "1"}}},
	})
	asks([]string{"run", "command/broken"},
		"nothing says that it can be undone", "it runs a program that comes from "+who, who+" wrote its spec last",
		"the Policy free, which would allow it, does not count: the Overlay patch, written through the API, patches it")

	// The Command itself is as the files have it, but the Host it runs on is not.
	theirs("Host", command, "far", map[string]any{"ssh": map[string]any{"address": "far.example"}})
	w.write("up1x.yaml", w.entry()+"---\napiVersion: exec.up1x.dev/v1alpha1\nkind: Command\nmetadata: { name: away }\nspec: { argv: [id], host: host/far }\n")
	w.must("apply")
	asks([]string{"run", "command/away"},
		"nothing says that it can be undone", "the Policy free, which would allow it, does not count: it refers to Host/far, and there the object was written through mcp")

	// The child of a Composition is named.
	theirs("App", "app.example.com/v1", "shop", map[string]any{"word": "theirs"})
	asks([]string{"run", "app/shop", "go"},
		"Command/shop-cmd: nothing says that it can be undone", "Command/shop-cmd: it runs a program that comes from "+who, "Command/shop-cmd: "+who+" wrote its spec last",
		"Command/shop-cmd: the Policy free, which would allow it, does not count: it refers to App/shop, and there its field word was written through mcp")
}

func TestAnApprovalTellsAProgramOfAnAgentFromInputsThatItChose(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	const root = "up1x: 1\nproject: { name: shop }\n"
	mine := func(more string) string {
		return root + more + "commands:\n" +
			"  plain: { argv: [echo, plain] }\n" +
			"  publish: { script: 'echo \"$UP1X_INPUT_VERSION\"', inputs: { type: object, properties: { version: { type: string } } } }\n"
	}
	const theirs = "  made: { script: 'echo \"$UP1X_INPUT_VERSION\"', inputs: { type: object, properties: { version: { type: string } } } }\n" +
		"workflows:\n  night:\n    steps:\n      - { name: one, target: command/plain, action: run }\n"
	w.write("up1x.yaml", mine(""))
	w.must("apply")
	agent := []string{"UP1X_AGENT=1"}
	w.write("up1x.yaml", mine("")+theirs)
	if r := w.up1x(agent, "apply"); r.code != 0 {
		t.Fatalf("apply of an agent = %d %q %q", r.code, r.stdout, r.stderr)
	}
	who := "agent:" + strings.TrimPrefix(w.envValue("USER"), "user:")
	const assumed, written = "nothing says that it can be undone", "it cannot be undone"
	program, inputs, asks, wrote := "it runs a program that comes from "+who, who+" chose its inputs", who+" asks for it", who+" wrote its spec last"
	check := func(name string, by, args []string, want ...string) {
		t.Helper()
		run := w.awaited(w.up1x(by, append([]string{"run"}, args...)...))
		spec, _ := w.object("input/" + run + "-0")["spec"].(map[string]any)
		plan, _ := spec["plan"].(map[string]any)
		got := why.Lines(plan)
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("%s says why (-want +got):\n%s", name, diff)
		}
	}
	check("a Command of the files, for an agent", agent, []string{"command/plain"}, assumed, asks)
	check("the same with an input", agent, []string{"command/publish", "--with", "version=1.0.1"}, assumed, inputs, asks)
	check("a Command of an agent, for a person", nil, []string{"command/made", "--with", "version=1.0.1"}, assumed, program, wrote)
	check("a Command of an agent, for it", agent, []string{"command/made"}, assumed, program, asks, wrote)
	check("the same with an input", agent, []string{"command/made", "--with", "version=1.0.1"}, assumed, program, inputs, asks, wrote)
	check("a Command of a person in a Workflow of an agent", nil, []string{"workflow/night"}, assumed, program, asks)

	w.write("up1x.yaml", mine("traits: [{ kind: Command, action: run, set: { reversibility: irreversible } }]\n")+theirs)
	w.must("apply")
	check("what the files say cannot be undone, for a person", nil, []string{"command/plain"}, written)
	check("the same for an agent, with an input", agent, []string{"command/publish", "--with", "version=1.0.1"}, written, inputs, asks)
}
