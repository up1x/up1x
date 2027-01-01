package apply_test

import (
	"cmp"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/run"
)

// probedFiles are convergeFiles of a Job with the action make and those of actions, whose Node
// converges by up, which does what its spec says, as a Host does by its probe. There are
// also the kinds Team, whose action tell runs a step on the Node box, and Crew, which has a
// Job as its child and converges as that does.
func probedFiles(props, compose, actions string) map[string]string {
	files := convergeFiles(props, compose, "{ converge: make }", actions)
	files["pkgs/svc/defs/node.yaml"] = strings.NewReplacer("  owner: { plugin: svc }\n", "  owner: { plugin: svc }\n  lifecycle: { converge: up }\n",
		"size: { type: integer }", "size: { type: integer }, job: { type: string, x-up1x-ref: { kind: svc.example.com/Job } }, test: { type: object, additionalProperties: true }").Replace(files["pkgs/svc/defs/node.yaml"]) +
		"    - { name: up, traits: { effect: write, reversibility: reversible, idempotent: true, privilege: user, runsPrograms: false } }\n"
	files["pkgs/svc/defs/team.yaml"] = strings.TrimSuffix(composedKind("Team", "teams", "note: { type: string }", ""), "  compose:\n") +
		"  actions:\n    - { name: tell, steps: [{ target: node/box, action: notify }] }\n"
	files["pkgs/svc/defs/plan.yaml"] = planKind
	files["pkgs/svc/defs/crew.yaml"] = composedKind("Crew", "crews", "note: { type: string }",
		"    - { id: job, template: { apiVersion: svc.example.com/v1, kind: Job, spec: {} } }\n")
	return files
}

const teamInside = "    - { id: in, template: { apiVersion: svc.example.com/v1, kind: Team, spec: {} } }\n"

func TestAConvergeByStepsWaitsForThatOfWhatItRunsStepsOn(t *testing.T) {
	t.Parallel()
	const steps = "    - name: make\n      steps: "
	for name, tt := range map[string]struct{ props, compose, actions, spec, kind string }{
		"a step":                                {actions: steps + "[{ target: node/box, action: notify }]\n"},
		"a step of finally":                     {actions: steps + "[{ target: node/free, action: notify }]\n      finally: [{ target: node/box, action: notify }]\n"},
		"a step of another kind":                {actions: steps + "[{ target: team/blue, action: tell }]\n"},
		"a step of a child":                     {compose: teamInside, actions: steps + "[{ target: compose/in, action: tell }]\n"},
		"a step of a kind that a field chooses": {props: "team: { type: string, x-up1x-ref: { kind: svc.example.com/Team } }", actions: steps + "[{ target: \"${self.spec.team}\", action: tell }]\n", spec: `{"team": "team/blue"}`},
		"a step that reads self.dir":            {actions: steps + "[{ target: node/box, action: notify, with: { args: [\"${self.dir}/a.tar\"] } }]\n"},
		"a step that reads a folder": {
			props: "folder: { type: string, format: up1x-dir }", spec: `{"folder": "pages"}`,
			actions: steps + "[{ target: node/box, action: notify, with: { args: [\"${self.dir}/${self.spec.folder.digest}.tar\", \"${self.spec.folder.path}\"] } }]\n",
		},
		"a step that the spec of an object holds": {actions: steps + "[{ target: plan/blue, action: run }]\n"},
		"a step of a child that converges":        {actions: steps + "[{ target: node/box, action: notify }]\n", kind: "Crew"},
	} {
		for ends, phase := range map[string]kinds.Phase{"succeeds": kinds.PhaseSucceeded, "fails": kinds.PhaseFailed} {
			t.Run(name+" that "+ends, func(t *testing.T) {
				t.Parallel()
				e := newLifecycleEnvWith(t, probedFiles(tt.props, tt.compose, tt.actions))
				if err := os.Mkdir(filepath.Join(e.store.Workspace(), "pages"), 0o755); err != nil {
					t.Fatal(err)
				}
				e.converge(e.object("Node", "free", `{}`), e.object("Team", "blue", `{}`))
				if name == "a step that the spec of an object holds" {
					e.apply(e.object("Plan", "blue", `{"steps": [{"target": "node/box", "action": "notify"}]}`))
				}
				file := filepath.Join(t.TempDir(), "go")
				test := `{"do": "wait", "file": "` + file + `"}`
				if phase == kinds.PhaseFailed {
					test = `{"do": "fail"}`
				}
				kind, spec := "Job", "{}"
				if tt.kind != "" {
					kind = tt.kind
				}
				if tt.spec != "" {
					spec = tt.spec
				}
				box, shop := e.object("Node", "box", `{"test": `+test+`}`), e.object(kind, "shop", spec)
				res := e.apply(box, shop)
				up, made := res.Changes[0].Converge, res.Changes[1].Converge
				if !made.WaitingForRefs {
					t.Error("make does not wait while box converges")
				}
				touch(t, file)
				was, c := e.settled(up.Name), e.settled(made.Name)
				if was.Status.Phase != phase || c.Status.Phase != phase {
					t.Fatalf("up = %s %+v, make = %s %+v; want both %s", was.Status.Phase, was.Status.Error, c.Status.Phase, c.Status.Error, phase)
				}
				if phase == kinds.PhaseSucceeded {
					if at(t, c.Status.StartedAt).Before(at(t, was.Status.FinishedAt)) {
						t.Errorf("make started at %v, before box converged at %v", c.Status.StartedAt, was.Status.FinishedAt)
					}
				} else if want := "the converge of Node box, which it refers to, ended Failed (Run " + up.Name + ")"; c.Status.Error.Reason != run.ReasonRefsFailed || c.Status.Error.Message != want || c.Status.StartedAt != "" {
					t.Errorf("make = %+v, started %q; want %s: %s", c.Status.Error, c.Status.StartedAt, run.ReasonRefsFailed, want)
				}
			})
		}
	}
}

func TestAConvergeWhoseStepsCannotBeToldWaitsForWhatTheyRunOn(t *testing.T) {
	t.Parallel()
	const broken, ofTeam = "{ name: a, target: node/free, action: notify, with: { args: [\"${self.spec.note}\"] } }", "{ name: a, target: team/blue, action: tell, when: self.spec.note == 'a' }"
	for name, tt := range map[string]struct{ steps, want string }{
		"its with":                      {strings.Replace(broken, "free", "box", 1), "step a: with: "},
		"its when":                      {"{ name: a, target: node/box, action: notify, when: self.spec.note == 'a' }", "step a: when: "},
		"that of a step before":         {broken + ", { target: node/box, action: notify }", "step a: with: "},
		"what one reads of such a step": {broken + ", { target: node/box, action: notify, when: steps.a.outputs.ok }", "step a: with: "},
		"one of another kind":           {ofTeam, "step a: when: "},
	} {
		for ends, reason := range map[string]string{"wait": run.ReasonCallFailed, "fail": run.ReasonRefsFailed} {
			t.Run(name+" and "+ends, func(t *testing.T) {
				t.Parallel()
				e := newLifecycleEnvWith(t, probedFiles("note: { type: string }", "", "    - { name: make, steps: ["+tt.steps+"] }\n"))
				e.converge(e.object("Node", "free", `{}`), e.object("Team", "blue", `{}`))
				file := filepath.Join(t.TempDir(), "go")
				box, shop := e.object("Node", "box", `{"test": {"do": "`+ends+`", "file": "`+file+`"}}`), e.object("Job", "shop", `{}`)
				if res := e.apply(shop, box); !res.Changes[0].Converge.WaitingForRefs {
					t.Error("make does not wait while box converges")
				}
				touch(t, file)
				up, c := e.onlyRun(box), e.onlyRun(shop)
				if c.Status.Phase != kinds.PhaseFailed || c.Status.Error.Reason != reason || reason == run.ReasonCallFailed && !strings.HasPrefix(c.Status.Error.Message, tt.want) {
					t.Fatalf("make = %s %+v, want %s %s", c.Status.Phase, c.Status.Error, reason, tt.want)
				}
				if s := c.Status.StartedAt; s != "" && at(t, s).Before(at(t, up.Status.FinishedAt)) {
					t.Errorf("make started at %s, before box converged at %s", s, up.Status.FinishedAt)
				}
			})
		}
	}
}

func TestAConvergeByStepsWaitsForNothingThatItsStepsDoNotNeed(t *testing.T) {
	t.Parallel()
	const free = "    - { name: make, steps: [{ target: node/free, action: notify }] }\n"
	for name, tt := range map[string]struct{ props, spec, compose, actions string }{
		"what another action runs on":         {actions: free + "    - { name: publish, steps: [{ target: node/box, action: notify }] }\n"},
		"what a step that is skipped runs on": {actions: strings.Replace(free, "}] }", "}, { target: node/box, action: notify, when: false }] }", 1)},
		"what a child runs on in no step":     {compose: teamInside, actions: free},
		"what a step that a folder skips runs on": {
			props: "folder: { type: string, format: up1x-dir }", spec: `{"folder": "pages"}`,
			actions: strings.Replace(free, "}] }", "}, { target: node/box, action: notify, when: self.spec.folder.files > 0 }] }", 1),
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newLifecycleEnvWith(t, probedFiles(tt.props, tt.compose, tt.actions))
			if err := os.Mkdir(filepath.Join(e.store.Workspace(), "pages"), 0o755); err != nil {
				t.Fatal(err)
			}
			e.converge(e.object("Node", "free", `{}`))
			file := filepath.Join(t.TempDir(), "go")
			box, shop := e.object("Node", "box", `{"test": {"do": "wait", "file": "`+file+`"}}`), e.object("Job", "shop", cmp.Or(tt.spec, "{}"))
			if res := e.apply(box, shop); res.Changes[1].Converge.WaitingForRefs {
				t.Error("make waits for box as it is applied")
			}
			if c := e.settled(e.runs(shop, run.LifecycleConverge)[0].Record.Object.Metadata.Name); c.Status.Phase != kinds.PhaseSucceeded {
				t.Errorf("make = %s %+v, want it not to wait for box", c.Status.Phase, c.Status.Error)
			}
			touch(t, file)
			if c := e.settled(e.runs(box, run.LifecycleConverge)[0].Record.Object.Metadata.Name); c.Status.Phase != kinds.PhaseSucceeded {
				t.Errorf("up of box = %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
			}
		})
	}
}

func TestAConvergeByStepsRunsOnWhatNeverHasOutputs(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, convergeFiles("", "", "{ converge: make }", "    - { name: make, steps: [{ target: node/box, action: notify }] }\n"))
	res := e.apply(e.object("Node", "box", `{}`), e.object("Job", "shop", `{}`))
	if len(res.Runs) != 1 || res.Changes[1].Converge.WaitingForRefs {
		t.Fatalf("apply = %+v, want the converge of the Job, which waits for nothing", res.Changes)
	}
	if c := e.settled(res.Runs[0]); c.Status.Phase != kinds.PhaseSucceeded {
		t.Errorf("make = %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
	}
}

func TestTwoConvergesThatWaitForEachOtherBothRun(t *testing.T) {
	t.Parallel()
	files := probedFiles("note: { type: string }", "", "    - { name: make, steps: [{ target: node/box, action: up }] }\n")
	e := newLifecycleEnvWith(t, files)
	e.converge(e.object("Node", "box", `{}`), e.object("Job", "shop", `{}`))
	file := filepath.Join(t.TempDir(), "go")
	box := func(size string) object.Object {
		return e.object("Node", "box", `{"job": "job/shop", "size": `+size+`, "test": {"do": "wait", "file": "`+file+`"}}`)
	}
	job := e.object("Job", "shop", `{"note": "b"}`)
	e.apply(box("1"))
	e.eventually("box to converge", func() bool { return exists(file + ".started") })
	e.apply(job)
	e.apply(box("2"))
	touch(t, file)
	for _, obj := range []object.Object{job, box("2")} {
		runs := e.runs(obj, run.LifecycleConverge)
		if c := e.settled(runs[len(runs)-1].Record.Object.Metadata.Name); c.Status.Phase != kinds.PhaseSucceeded {
			t.Errorf("the converge of %s = %s %+v, want Succeeded", obj.Metadata.Name, c.Status.Phase, c.Status.Error)
		}
	}
}

func TestAConvergeWaitsForNothingThatWaitsForItsChild(t *testing.T) {
	t.Parallel()
	tries := filepath.Join(t.TempDir(), "tries")
	files := probedFiles("", "", "    - { name: make, steps: [{ name: one, target: node/box, action: notify, with: { do: flaky, file: \""+tries+"\", succeedAt: 2 } }], outputs: { phase: \"${steps.one.phase}\" } }\n")
	e := newLifecycleEnvWith(t, files)
	box, crew := e.object("Node", "box", `{"job": "job/shop-job"}`), e.object("Crew", "shop", `{}`)
	// The first converge fails, and leaves the child without outputs.
	for _, name := range e.apply(e.object("Node", "box", `{}`), crew).Runs {
		e.settled(name)
	}
	e.apply(box, crew)
	for _, obj := range []object.Object{crew, box} {
		runs := e.runs(obj, run.LifecycleConverge)
		if c := e.settled(runs[len(runs)-1].Record.Object.Metadata.Name); len(runs) != 2 || c.Status.Phase != kinds.PhaseSucceeded {
			t.Errorf("the last of %d converges of %s = %s %+v, want the second to succeed", len(runs), obj.Metadata.Name, c.Status.Phase, c.Status.Error)
		}
	}
}
