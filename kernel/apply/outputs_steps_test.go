package apply_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/run"
)

// newRotatingEnv is newFlowEnv with the Jobs reads, which reads the output of the Db as the
// App solo does, and plain, whose steps change that output and then need what reads it: run
// ends as the inputs say, and outer runs it from a Job above.
func newRotatingEnv(t *testing.T) (e *flowEnv, reads, plain object.Object) {
	t.Helper()
	const rotate = "{ name: rotate, target: db/main, action: notify, with: { do: secret, status: { outputs: { host: db.second } } } }"
	files := jobFiles("host: { type: string }", "",
		"    - { name: say, steps: [{ name: it, target: node/box, action: notify, with: { args: [\"${self.spec.host}\"] } }] }\n"+
			"    - { name: own, steps: ["+rotate+", { name: last, target: node/box, action: notify, with: { args: [\"${self.spec.host}\"] } }] }\n"+
			"    - name: go\n      inputs: { type: object, properties: { do: { type: string, default: succeed }, file: { type: string, default: none } } }\n"+
			"      steps: ["+rotate+", { name: tell, target: app/solo, action: notify, with: { do: \"${inputs.do}\", file: \"${inputs.file}\" } }]\n"+
			"      finally: [{ name: end, target: app/solo, action: notify, with: { do: succeed } }]\n"+
			"    - { name: outer, steps: [{ name: in, target: team/all, action: go }, { name: after, target: app/solo, action: notify, with: { do: succeed } }] }\n")
	files["pkgs/svc/defs/team.yaml"] = strings.Replace(strings.TrimSuffix(composedKind("Team", "teams", "", ""), "  compose:\n"), "plural: teams", "plural: teams, singular: team", 1) +
		"  actions: [{ name: go, steps: [" + rotate + ", { name: tell, target: app/solo, action: notify, with: { do: succeed } }] }]\n"
	r := flowFiles()
	files["pkgs/svc/defs/db.yaml"], files["pkgs/svc/defs/app.yaml"] = r["pkgs/svc/defs/db.yaml"], r["pkgs/svc/defs/app.yaml"]
	e = &flowEnv{lcEnv: newLifecycleEnvWith(t, files)}
	e.db = e.object("Db", "main", `{"test": {"do": "status", "status": {"outputs": {"host": "db.local"}}}}`)
	e.app = e.object("App", "solo", `{"host": "${refs['db/main'].status.outputs.host}"}`)
	reads, plain = e.object("Job", "reads", `{"host": "${refs['db/main'].status.outputs.host}"}`), e.object("Job", "plain", `{}`)
	e.converge(e.db, e.object("Node", "box", `{}`))
	e.converge(e.app, reads, plain, e.object("Team", "all", `{}`))
	return e, reads, plain
}

func TestOutputsThatStepsChangeReachTheirReadersOnceTheRunAtTheTopHasEnded(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		onReads        bool
		action, inputs string
		cancel         bool
		phase          kinds.Phase
		steps          string
	}{
		"what the target of the Run reads":  {onReads: true, action: "own", inputs: `{}`, phase: kinds.PhaseSucceeded, steps: "rotate Succeeded, last Succeeded"},
		"what the target of a step reads":   {action: "go", inputs: `{}`, phase: kinds.PhaseSucceeded, steps: "rotate Succeeded, tell Succeeded, end Succeeded"},
		"a Run that fails":                  {action: "go", inputs: `{"do": "fail"}`, phase: kinds.PhaseFailed, steps: "rotate Succeeded, tell Failed, end Succeeded"},
		"a Run that is cancelled":           {action: "go", cancel: true, phase: kinds.PhaseCancelled, steps: "rotate Succeeded, tell Cancelled, end Succeeded"},
		"a step whose action has steps too": {action: "outer", inputs: `{}`, phase: kinds.PhaseSucceeded, steps: "in Succeeded, after Succeeded"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, reads, plain := newRotatingEnv(t)
			before := e.generation(reads)
			job := plain
			if tt.onReads {
				job = reads
			}
			var c run.Created
			if tt.cancel {
				file := filepath.Join(t.TempDir(), "go")
				name := e.begin(job, map[string]any{"do": "wait", "file": file}, file)
				if n := len(e.runs(e.app, run.LifecycleConverge)); n != 1 {
					t.Errorf("%d converges of the App while the Run goes on, want none more", n)
				}
				e.cancel(name)
				c = e.settled(name)
			} else {
				c = e.runWith(job, tt.action, tt.inputs)
			}
			if c.Status.Phase != tt.phase || stepsRun(c) != tt.steps {
				t.Fatalf("%s = %s %+v after %s, want %s after %s", tt.action, c.Status.Phase, c.Status.Error, stepsRun(c), tt.phase, tt.steps)
			}
			e.wantConvergedAfter(c, "db.second")
			if rec, _ := e.lookup(reads); rec.Effective["host"] != "db.second" || rec.Object.Metadata.Generation != before+1 {
				t.Errorf("the Job that reads the output has %v at generation %d, want db.second, rendered again once from %d", rec.Effective["host"], rec.Object.Metadata.Generation, before)
			}
		})
	}
}

func TestARunOnWhatReadsAnOutputGoesByTheOldOneUntilTheRunThatChangedItHasEnded(t *testing.T) {
	t.Parallel()
	t.Run("the Run itself, of an orchestrator", func(t *testing.T) {
		t.Parallel()
		e := newFlowEnv(t)
		f := e.object("Flow", "f", `{"test": {"do": "orchestrate", "host": "${refs['db/main'].status.outputs.host}", "steps": [`+gives("one", "db.second")+", "+step("two", "App", "solo", "notify", `{"do": "succeed"}`)+`]}}`)
		e.apply(f)
		e.wantConvergedAfter(e.ended(e.request(f, "notify"), kinds.PhaseSucceeded), "db.second")
	})
	t.Run("another Run", func(t *testing.T) {
		t.Parallel()
		e, reads, plain := newRotatingEnv(t)
		file := filepath.Join(t.TempDir(), "go")
		name := e.begin(plain, map[string]any{"do": "wait", "file": file}, file)
		if c := e.runWith(reads, "say", `{}`); c.Status.Phase != kinds.PhaseSucceeded {
			t.Errorf("say = %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
		} else if args := e.toldBy(c.Record.Object.Metadata.Name, "it"); len(args) != 1 || args[0] != "db.local" {
			t.Errorf("say ran with %v, want the output of before", args)
		}
		touch(t, file)
		e.wantConvergedAfter(e.settled(name), "db.second")
		if c := e.runWith(reads, "say", `{}`); len(e.toldBy(c.Record.Object.Metadata.Name, "it")) != 1 || e.toldBy(c.Record.Object.Metadata.Name, "it")[0] != "db.second" {
			t.Errorf("say ran with %v once the Run ended, want the output of now", e.toldBy(c.Record.Object.Metadata.Name, "it"))
		}
	})
}
