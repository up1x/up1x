package apply_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/run"
)

const (
	holdProps = "file: { type: string }, text: { type: string }, host: { type: string }"
	holdSteps = "steps: [{ name: first, target: node/box, action: notify }, { name: hold, target: node/box, action: notify, with: { do: wait, file: \"${self.spec.file}\" } }]\n"
	undoStep  = "      finally: [{ name: undo, target: node/box, action: notify }]\n"
)

// holdFiles are the files of a Job whose action go, and make, by which it converges, wait in
// their last step, and give what its spec says. finally is that of both, if any.
func holdFiles(finally string) map[string]string {
	action := func(name string) string {
		return "    - name: " + name + "\n      concurrency: none\n      " + holdSteps + finally + "      outputs: { text: \"${self.spec.text}\" }\n"
	}
	return convergeFiles(holdProps, "", "{ converge: make }", action("go")+action("make"))
}

// held waits until the step that waits for file runs, and returns the Run named name.
func (e *lcEnv) held(name, file string) run.Created {
	e.t.Helper()
	e.eventually("the last step to run", func() bool { return exists(file + ".started") })
	return e.run(name)
}

func TestTheOutputsOfARunAreOfTheSpecThatWasJudged(t *testing.T) {
	t.Parallel()
	changes := map[string]func(e *lcEnv, file string){
		"another spec": func(e *lcEnv, file string) { e.saves(`{"file": "` + file + `", "text": "new"}`) },
		"a spec that does not render": func(e *lcEnv, file string) {
			e.saves(`{"file": "` + file + `", "text": "new", "host": "${refs['app/none'].status.outputs.host}"}`)
		},
		"no object": func(e *lcEnv, _ string) {
			job := e.object("Job", "shop", `{}`)
			e.forget(job.Key())
		},
	}
	for what, change := range changes {
		for with, finally := range map[string]string{"without finally": "", "with finally": undoStep} {
			for _, action := range []string{"go", "make"} {
				t.Run(action+", "+what+" "+with, func(t *testing.T) {
					t.Parallel()
					file := filepath.Join(t.TempDir(), "go")
					e := newLifecycleEnvWith(t, holdFiles(finally))
					e.converge(e.object("Node", "box", `{}`))
					job := e.object("Job", "shop", `{"file": "`+file+`", "text": "old"}`)
					var name string
					if action == "go" {
						e.saves(`{"file": "` + file + `", "text": "old"}`)
						name = e.request(job, "go")
					} else {
						name = e.apply(job).Runs[0]
					}
					e.held(name, file)
					change(e, file)
					touch(t, file)
					c := e.settled(name)
					if c.Status.Phase != kinds.PhaseSucceeded || c.Status.Outputs["text"] != "old" || c.Status.Judged != nil {
						t.Fatalf("%s = %s %+v with %v, want Succeeded with the text old", action, c.Status.Phase, c.Status.Error, c.Status.Outputs)
					}
					if action == "go" || what != "another spec" {
						return
					}
					status := func(want string) {
						t.Helper()
						rec, _ := e.lookup(job)
						if diff := cmp.Diff(map[string]any{"text": want}, rec.Object.Status["outputs"]); diff != "" {
							t.Errorf("status.outputs (-want +got):\n%s", diff)
						}
					}
					status("old")
					// The converge of the new spec brings its own.
					if c := e.oneRun(e.object("Job", "shop", `{"file": "`+file+`", "text": "new"}`)); c.Status.Phase != kinds.PhaseSucceeded {
						t.Fatalf("the next converge = %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
					}
					status("new")
				})
			}
		}
	}
}

func TestTheOutputsOfAChildAreOfTheSpecThatWasJudged(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"go", "the converge"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			file := filepath.Join(t.TempDir(), "go")
			files := holdFiles("")
			files["pkgs/svc/defs/crew.yaml"] = composedKind("Crew", "crews", holdProps,
				"    - { id: job, template: { apiVersion: svc.example.com/v1, kind: Job, spec: { file: \"${self.spec.file}\", text: \"${self.spec.text}\" } } }\n") +
				"  actions: [{ name: go, concurrency: none, steps: [{ name: child, target: compose/job, action: go }], outputs: { text: \"${steps.child.outputs.text}\" } }]\n"
			e := newLifecycleEnvWith(t, files)
			crew := func(text string) object.Object {
				return e.object("Crew", "all", `{"file": "`+file+`", "text": "`+text+`"}`)
			}
			save := func(obj object.Object) {
				t.Helper()
				if _, err := e.try(apply.Request{Objects: []object.Object{obj}, SaveOnly: true}); err != nil {
					t.Fatal(err)
				}
			}
			e.converge(e.object("Node", "box", `{}`))
			var name string
			if action == "go" {
				save(crew("old"))
				name = e.request(crew("old"), "go")
			} else {
				name = e.apply(crew("old")).Runs[0]
			}
			if j := e.held(name, file).Status.Judged; j != nil {
				t.Errorf("the Run above keeps %+v, which none of its own outputs reads", j)
			}
			save(crew("new"))
			touch(t, file)
			c := e.settled(name)
			if c.Status.Phase != kinds.PhaseSucceeded {
				t.Fatalf("%s = %s %+v, want Succeeded", action, c.Status.Phase, c.Status.Error)
			}
			if in := e.run(c.Status.Calls[0].Run); in.Status.Outputs["text"] != "old" {
				t.Errorf("the child gave %v, want the text old", in.Status.Outputs)
			}
			if got := c.Status.Outputs["text"]; action == "go" && got != "old" {
				t.Errorf("the Run above gave %v, want the text old", got)
			}
		})
	}
}

func TestOnlyARunWhoseOutputsReadTheObjectKeepsItsSpec(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		outputs string
		keeps   bool
	}{
		"no outputs":       {"", false},
		"those of a step":  {"      outputs: { text: \"${steps.hold.phase}\" }\n", false},
		"the spec":         {"      outputs: { text: \"${steps.hold.phase + self.spec.text}\" }\n", true},
		"the whole object": {"      outputs: { text: \"${[self].map(s, s.spec.text)[0]}\" }\n", true},
		"the folder":       {"      outputs: { text: \"${self.dir}\" }\n", true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			file := filepath.Join(t.TempDir(), "go")
			e, job := newJobEnv(t, holdProps, `{"file": "`+file+`", "text": "old"}`, "    - name: go\n      concurrency: none\n      "+holdSteps+tt.outputs)
			name := e.begin(job, nil, file)
			if got := e.held(name, file).Status.Judged != nil; got != tt.keeps {
				t.Errorf("the Run keeps the spec: %v, want %v", got, tt.keeps)
			}
			e.saves(`{"file": "` + file + `", "text": "new"}`)
			touch(t, file)
			c := e.settled(name)
			if c.Status.Phase != kinds.PhaseSucceeded {
				t.Fatalf("go = %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
			}
			if dir, _ := c.Status.Outputs["text"].(string); strings.Contains(tt.outputs, "self.dir") && !strings.HasSuffix(dir, "/objects/jobs.svc.example.com/shop") {
				t.Errorf("self.dir = %q, want the folder of the Job", dir)
			}
		})
	}
}
