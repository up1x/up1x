package main

import (
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
)

// serverDefinition is a Composition of a Command that prints the numbers and the switch of the
// spec, and what its action show gives as an input that takes only text.
const serverDefinition = `apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: servers.net.example.com }
spec:
  group: net.example.com
  names: { kind: Server, plural: servers, singular: server }
  shorthand: servers
  owner: { compose: true }
  versions:
    - name: v1
      schema: { spec: { type: object, properties: { port: { type: integer }, tls: { type: boolean }, image: { type: string } } } }
  actions:
    - name: show
      inputs: { type: object, properties: { count: { type: integer } } }
      steps: [{ name: it, target: compose/cmd, action: run, with: { count: "${inputs.count}", ports: ["${inputs.count}"] } }]
  compose:
    - id: cmd
      template:
        apiVersion: exec.up1x.dev/v1alpha1
        kind: Command
        spec:
          argv: [sh, -c, 'echo "$@" "$TAG" "$UP1X_INPUT_COUNT"', sh, "${self.spec.port}", "${self.spec.tls}", "${self.spec.port}:80"]
          env: { TAG: "${self.spec.image.split(':')[1].upperAscii()}" }
          inputs: { type: object, properties: { count: { type: string }, ports: { type: array, items: { type: string } } } }
`

func TestANumberAndABoolOfASpecAreArgumentsOfAProgram(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/net]\n"+
		"policies: [{ name: free, kind: [Command, Server], action: [run, show], allow: true }]\n"+
		"servers:\n  web: { port: 8080, tls: true, image: \"web:v2\" }\n")
	w.write("pkgs/net/up1x-package.yaml", "package: { name: net, version: 1.0.0 }\ndefinitions: [\"defs/*.yaml\"]\n")
	w.write("pkgs/net/defs/server.yaml", serverDefinition)
	w.must("apply")
	w.must("run", "server/web", "show", "--with", "count=3")
	if r := w.must("logs", runNameOf(w.lastRunOf("web-cmd"))); r.stdout != "8080 true 8080:80 V2 3\n" {
		t.Errorf("the program printed %q", r.stdout)
	}

	// A kernel that starts anew gives the same object, so nothing changes.
	before := w.must("get", "command/web-cmd", "-o", "json").stdout
	w.stopKernel()
	if diff := cmp.Diff(before, w.must("get", "command/web-cmd", "-o", "json").stdout); diff != "" {
		t.Errorf("the object after the kernel started again (-before +after):\n%s", diff)
	}
	if r := w.must("apply"); strings.Contains(r.stdout, "web") {
		t.Errorf("apply = %q, want no change", r.stdout)
	}
	if diff := cmp.Diff(before, w.must("get", "command/web-cmd", "-o", "json").stdout); diff != "" {
		t.Errorf("the object after another apply (-before +after):\n%s", diff)
	}
}
