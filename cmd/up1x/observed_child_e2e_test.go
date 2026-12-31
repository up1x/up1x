package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// pairPackage has the kind Pair, which is made of the Links first and second.
var pairPackage = linksPackage + `---
apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: pairs.links.example.com }
spec:
  group: links.example.com
  names: { kind: Pair, plural: pairs, singular: pair }
  shorthand: pairs
  owner: { compose: true }
  versions: [{ name: v1, schema: { spec: { type: object } } }]
  compose:
    - { id: first, template: { apiVersion: links.example.com/v1, kind: Link, spec: { run: echo first >> ran } } }
    - { id: second, template: { apiVersion: links.example.com/v1, kind: Link, spec: { run: echo second >> ran } } }
`

func TestAChildThatIsObservedIsAppliedByHandToBeManagedAgain(t *testing.T) {
	t.Parallel()
	w := newChain(t, "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/links]\npairs: { shop: {} }\n")
	without, _, _ := strings.CutLast(pairPackage, "    - { id: second")
	const child = "apiVersion: links.example.com/v1\nkind: Link\nmetadata: { name: shop-second"
	ran := func(want int) {
		t.Helper()
		if data, _ := os.ReadFile(filepath.Join(w.ws, "ran")); strings.Count(string(data), "second") != want {
			t.Errorf("the Links ran %q, want second %d times", data, want)
		}
	}
	w.write("pkgs/links/up1x-package.yaml", pairPackage)
	w.must("apply")
	ran(1)
	w.write("pkgs/links/up1x-package.yaml", without)
	w.must("apply")
	w.write("observed.yaml", child+", annotations: { up1x.dev/ownership: observed } }\n")
	w.must("apply", "-f", "observed.yaml")

	w.write("pkgs/links/up1x-package.yaml", pairPackage)
	r := w.up1x(nil, "apply")
	if r.code != 2 || !strings.Contains(r.stderr, "Link/shop-second, which is observed") || !strings.Contains(r.stderr, "up1x.dev/ownership") {
		t.Errorf("apply = %d %q, want it refused with the child and its annotation", r.code, r.stderr)
	}
	w.write("managed.yaml", child+" }\n")
	w.must("apply", "-f", "managed.yaml")
	ran(1)
	w.must("apply")
	ran(2)
}
