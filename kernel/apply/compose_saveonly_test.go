package apply_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/run"
)

// trioFiles are pairFiles with a Composition Trio of the Dbs first, wait, which
// waits for a file, and last, one after the other, each with a size of its own.
// first gives an output that wait reads, and wait one that last reads. A
// Composition Outer holds a Trio.
func trioFiles() map[string]string {
	files := pairFiles(byName)
	files["pkgs/svc/defs/db.yaml"] = strings.Replace(files["pkgs/svc/defs/db.yaml"], "            size: { type: integer }\n",
		"            size: { type: integer }\n            after: { type: string }\n", 1)
	const props = "firstSize: { type: integer }, lastSize: { type: integer }, host: { type: string }, file: { type: string }"
	give := func(v string) string { return "do: status, status: { outputs: { host: \"" + v + "\" } }" }
	files["pkgs/svc/defs/trio.yaml"] = composedKind("Trio", "trios", props,
		"    - { id: first, template: { apiVersion: svc.example.com/v1, kind: Db, spec: { size: \"${self.spec.firstSize}\", test: { "+give("${self.spec.host}")+" } } } }\n"+
			"    - { id: wait, template: { apiVersion: svc.example.com/v1, kind: Db, spec: { after: \"${first.status.outputs.host}\", test: { do: wait, file: \"${self.spec.file}\" } } } }\n"+
			"    - { id: last, template: { apiVersion: svc.example.com/v1, kind: Node, spec: { net: \"db/${wait.metadata.name}\", names: { size: \"${string(self.spec.lastSize)}\" } } } }\n")
	files["pkgs/svc/defs/outer.yaml"] = composedKind("Outer", "outers", props,
		"    - { id: trio, template: { apiVersion: svc.example.com/v1, kind: Trio, spec: { firstSize: \"${self.spec.firstSize}\", lastSize: \"${self.spec.lastSize}\", host: \"${self.spec.host}\", file: \"${self.spec.file}\" } } }\n")
	return files
}

func TestASpecSavedWhileACompositionConvergesIsConvergedByTheNextApply(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"Trio", "Outer"} {
		for name, tc := range map[string]struct {
			first, last int
			// phase is how the converge under way ends.
			phase kinds.Phase
		}{
			"of a child that ended":         {first: 2, last: 1, phase: kinds.PhaseSucceeded},
			"of a child that has not begun": {first: 1, last: 2, phase: kinds.PhaseFailed},
			"of nothing":                    {first: 1, last: 1, phase: kinds.PhaseSucceeded},
		} {
			t.Run(kind+", "+name, func(t *testing.T) {
				t.Parallel()
				e := newLifecycleEnvWith(t, trioFiles())
				file := filepath.Join(t.TempDir(), "go")
				trio := func(first, last int) object.Object {
					return e.object(kind, "shop", fmt.Sprintf(`{"firstSize": %d, "lastSize": %d, "host": "db.local", "file": %q}`, first, last, file))
				}
				parent := e.apply(trio(1, 1)).Runs[0]
				e.eventually("wait to begin", func() bool {
					_, err := os.Stat(file + ".started")
					return err == nil
				})
				if tc.first != 1 || tc.last != 1 {
					if _, err := e.try(apply.Request{Objects: []object.Object{trio(tc.first, tc.last)}, SaveOnly: true}); err != nil {
						t.Fatal(err)
					}
				}
				touch(t, file)
				if c := e.settled(parent); c.Status.Phase != tc.phase {
					t.Fatalf("converge = %s %+v, want %s", c.Status.Phase, c.Status.Error, tc.phase)
				}
				e.awaitIdle()
				again := e.apply(trio(tc.first, tc.last))
				if tc.first == 1 && tc.last == 1 {
					if len(again.Runs) != 0 {
						t.Errorf("apply again without a change made Runs %v, want none", again.Runs)
					}
					return
				}
				if len(again.Runs) != 1 {
					t.Fatalf("the next apply made Runs %v, want one converge", again.Runs)
				}
				if c := e.settled(again.Runs[0]); c.Status.Phase != kinds.PhaseSucceeded {
					t.Fatalf("the next converge = %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
				}
				e.awaitIdle()
				prefix := "shop"
				if kind == "Outer" {
					prefix = "shop-trio"
				}
				first, _ := e.lookup(e.object("Db", prefix+"-first", "{}"))
				last, _ := e.lookup(e.object("Node", prefix+"-last", "{}"))
				if got := fmt.Sprint(first.Effective["size"]); got != fmt.Sprint(tc.first) {
					t.Errorf("size of first = %s, want %d", got, tc.first)
				}
				if got := last.Effective["names"].(map[string]any)["size"]; got != fmt.Sprint(tc.last) {
					t.Errorf("size of last = %v, want %d", got, tc.last)
				}
				if n := len(e.runs(trio(tc.first, tc.last), run.LifecycleConverge)); n != 2 {
					t.Errorf("%d converges, want 2", n)
				}
				if more := e.apply(trio(tc.first, tc.last)); len(more.Runs) != 0 {
					t.Errorf("a third apply made Runs %v, want none", more.Runs)
				}
			})
		}
	}
}
