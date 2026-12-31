package apply_test

import (
	"maps"
	"path/filepath"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
)

func TestNoStepRunsAgainInAWorkspaceOpenedLongAfterTheKernelStopped(t *testing.T) {
	t.Parallel()
	const steps = "    - name: make\n      steps:\n        - { name: one, target: node/free, action: notify }\n" +
		"        - { name: two, target: node/box, action: notify, with: { do: \"${self.spec.do}\", file: \"${self.spec.file}\" } }\n"
	const props = "do: { type: string, default: wait }, file: { type: string }"
	files := convergeFiles(props, "", "{ converge: make }", steps)
	files["pkgs/svc/defs/crew.yaml"] = composedKind("Crew", "crews", props,
		"    - { id: one, template: { apiVersion: svc.example.com/v1, kind: Db, spec: { test: { do: status, status: { outputs: { host: a } } } } } }\n"+
			"    - { id: two, template: { apiVersion: svc.example.com/v1, kind: Db, spec: { test: { do: \"${self.spec.do}\", file: \"${self.spec.file}\", note: \"${one.status.outputs.host}\" } } } }\n")
	for name, kind := range map[string]string{"an action with steps": "Job", "the converge of the children": "Crew"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newLifecycleEnvWith(t, files)
			e.converge(e.object("Node", "box", `{}`), e.object("Node", "free", `{}`))
			file := filepath.Join(t.TempDir(), "go")
			name := e.apply(e.object(kind, "shop", `{"file": "`+file+`"}`)).Runs[0]
			e.eventually("the second one to run", func() bool { return exists(file + ".started") })
			e.dies()
			first := e.childRuns(name)[0]
			if err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
				rec := first.Record
				rec.Object.Status = maps.Clone(rec.Object.Status)
				rec.Object.Status["finishedAt"] = time.Now().Add(-2 * run.LongRetention).UTC().Format(time.RFC3339Nano)
				_, err := tx.Update(t.Context(), rec, nil)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			touch(t, file)
			e.restart()
			// Once this one converged, the Executor pruned and looked at the Run.
			e.converge(e.object("Db", "other", `{}`))
			if kind == "Crew" {
				if c := e.settled(name); c.Status.Phase != kinds.PhaseSucceeded {
					t.Errorf("the converge = %s %+v, want it to go on and succeed", c.Status.Phase, c.Status.Error)
				}
			}
			var ones []string
			for _, c := range e.childRuns(name) {
				if c.Spec.Target.UID == first.Spec.Target.UID {
					ones = append(ones, c.Record.Object.Metadata.Name)
				}
			}
			if len(ones) != 1 || ones[0] != first.Record.Object.Metadata.Name {
				t.Errorf("the first one ran as %v, want only %s", ones, first.Record.Object.Metadata.Name)
			}
		})
	}
}
