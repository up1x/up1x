package apply_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/check"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/render"
)

// stepsFiles are svcFiles with the Composition Crew of a Db, whose action go has steps on
// that Db and on the App desk, and the Composition Team of a Crew, whose action all calls go.
func stepsFiles() map[string]string {
	files := svcFiles()
	files["pkgs/svc/defs/crew.yaml"] = composedKind("Crew", "crews", "size: { type: integer }",
		"    - { id: db, template: { apiVersion: svc.example.com/v1, kind: Db, spec: {} } }\n") +
		"  actions:\n    - { name: go, steps: [{ target: compose/db, action: up }, { target: app/desk, action: up }] }\n"
	files["pkgs/svc/defs/team.yaml"] = composedKind("Team", "teams", "size: { type: integer }",
		"    - { id: db, template: { apiVersion: svc.example.com/v1, kind: Db, spec: {} } }\n    - { id: crew, template: { apiVersion: svc.example.com/v1, kind: Crew, spec: {} } }\n") +
		"  actions:\n    - { name: all, steps: [{ name: db, target: compose/db, action: up }, { name: crew, target: compose/crew, action: go }] }\n"
	return files
}

func TestAConvergeDoesNotWaitForWhatAStepRunsOn(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, stepsFiles())
	crew, desk := e.object("Crew", "shop", `{}`), e.object("App", "desk", `{}`)
	// The App desk is not there yet.
	e.converge(crew)
	reversibility := func() kinds.Reversibility {
		rec, _ := e.lookup(crew)
		r, _, err := render.ReadRendered(rec)
		if err != nil {
			t.Fatal(err)
		}
		return r.Actions["go"].Traits.Reversibility
	}
	e.converge(desk)
	if got := reversibility(); got != kinds.Reversible {
		t.Errorf("go is %s, want reversible as the action up of desk", got)
	}
	_, err := e.delete(desk)
	refused(t, err, apply.ReasonObjectInUse)
	if _, err := e.delete(crew, desk); err != nil {
		t.Errorf("delete both: %v", err)
	}
}

func TestAStepOnWhatReadsItsObjectIsACycle(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, stepsFiles())
	_, err := e.try(apply.Request{Objects: []object.Object{e.object("Crew", "shop", `{}`), e.object("App", "desk", `{"host": "${refs[\"crew/shop\"].status.outputs.host}"}`)}})
	if err == nil || !strings.Contains(err.Error(), "depend on each other in a cycle") {
		t.Errorf("apply = %v, want a cycle", err)
	}
}

func TestACheckFindsMistakesInStepsAndInWhatReadsTheirOutputs(t *testing.T) {
	definition := func(step string) string {
		return `apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: playbooks.site.example.com }
spec:
  group: site.example.com
  names: { kind: Playbook, plural: playbooks, singular: playbook }
  shorthand: playbooks
  owner: { compose: true }
  lifecycle: { converge: play }
  versions: [{ name: v1, schema: { spec: { type: object, properties: { file: { type: string } } } } }]
  actions:
    - name: play
      steps:
        - name: facts
          target: host/local
          action: exec
          with: { argv: [cat, "${self.spec.file}"], output: { type: object, properties: { servers: { type: array, items: { type: string } } } } }
        - target: host/local
          action: exec
          with: { argv: [echo, "${` + step + `}"] }
      outputs: { servers: "${steps.facts.outputs.value.servers}" }
`
	}
	for name, tt := range map[string]struct {
		step, reads, at, msg string
	}{
		"in a step": {
			step: "steps.facts.outputs.value.servrs[0]", reads: "servers",
			at: "pkgs/site/defs/playbook.yaml:20:32", msg: `undefined field 'servrs'; did you mean "servers"?`,
		},
		"in what reads the outputs": {
			step: "steps.facts.outputs.value.servers[0]", reads: "servrs",
			at: "up1x.yaml:9:12", msg: `undefined field 'servrs'; did you mean "servers"?`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newOfficial(t, "")
			e.write("pkgs/site/defs/playbook.yaml", definition(tt.step))
			e.write("up1x.yaml", officialEntry+"playbooks: { hosts: { file: x } }\nnotes:\n  first: { text: \"${refs['playbook/hosts'].status.outputs."+tt.reads+"[0]}\" }\n")
			var errs []string
			for _, f := range e.check(nil) {
				if f.Level == check.LevelError {
					errs = append(errs, fmt.Sprintf("%s:%d:%d: %s", f.File, f.Line, f.Column, f.Message))
				}
			}
			if len(errs) != 1 || !strings.HasPrefix(errs[0], tt.at) || !strings.HasSuffix(errs[0], tt.msg) {
				t.Errorf("Check found %q, want %s: %s", errs, tt.at, tt.msg)
			}
			if _, err := e.try(apply.WorkspaceRequest{}); err == nil || !strings.Contains(err.Error(), tt.at) || !strings.Contains(err.Error(), tt.msg) {
				t.Errorf("apply = %v, want %s: %s", err, tt.at, tt.msg)
			}
		})
	}
}

func TestACheckFindsAMistakeInTheShortFormOfADefinition(t *testing.T) {
	const lamp = `package: { name: site, version: 1.0.0 }
---
kind: Definition
metadata: { name: pages.site.example.com }
spec:
  names: { kind: Page, plural: pages }
  schema: { properties: { file: { type: string } } }
  actions:
    - name: read
      steps: [{ target: host/local, action: exec, with: { argv: [cat, "${self.spec.fil}"] } }]
`
	e := newOfficial(t, "")
	e.write("pkgs/site/up1x-package.yaml", lamp)
	const at, msg = "pkgs/site/up1x-package.yaml:10:71", `undefined field 'fil'; did you mean "file"?`
	var errs []string
	for _, f := range e.check(nil) {
		if f.Level == check.LevelError {
			errs = append(errs, fmt.Sprintf("%s:%d:%d: %s", f.File, f.Line, f.Column, f.Message))
		}
	}
	if len(errs) != 1 || !strings.HasPrefix(errs[0], at) || !strings.HasSuffix(errs[0], msg) {
		t.Errorf("Check found %q, want %s: %s", errs, at, msg)
	}
	if _, err := e.try(apply.WorkspaceRequest{}); err == nil || !strings.Contains(err.Error(), at) || !strings.Contains(err.Error(), msg) {
		t.Errorf("apply = %v, want %s: %s", err, at, msg)
	}
}

func TestWhatAPackageWasHasTheTraitsOfItsSteps(t *testing.T) {
	fs := wsFiles(localDev("traits: [{ kind: Kit, action: worse, set: { idempotent: false } }]\n"))
	fs["pkgs/dev/defs/host.yaml"] += "    - { name: open, traits: { effect: write, privilege: user } }\n"
	fs["pkgs/dev/defs/kit.yaml"] = `apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: kits.dev.example.com }
spec:
  group: dev.example.com
  names: { kind: Kit, plural: kits, singular: kit }
  owner: { compose: true }
  versions: [{ name: v1, schema: { spec: { type: object, properties: { host: { type: string, x-up1x-ref: { kind: dev.example.com/Host } } } } } }]
  compose: [{ id: box, template: { apiVersion: dev.example.com/v1, kind: Host } }]
  actions:
    - { name: named, steps: [{ target: host/web, action: deploy }] }
    - { name: field, steps: [{ target: "${self.spec.host}", action: deploy }] }
    - { name: child, steps: [{ target: compose/box, action: deploy }], finally: [{ target: host/web, action: remove }] }
    - { name: kind, steps: [{ target: kit.dev.example.com/other, action: named }] }
    - { name: itself, steps: [{ target: kit/other, action: itself }] }
    - { name: said, traits: { reversibility: reversible, idempotent: true }, steps: [{ target: host/web, action: open }] }
    - { name: worse, traits: { reversibility: reversible, idempotent: true }, steps: [{ target: host/web, action: open }] }
`
	e := newFromGit(t, fs)
	e.trust()
	e.apply(apply.WorkspaceRequest{})
	e.tag("dev", "1.1.0", map[string]string{"defs/kit.yaml": strings.Replace(fs["pkgs/dev/defs/kit.yaml"], "name: v1,", "name: v1, deprecated: true,", 1)})
	res, err := e.try(apply.WorkspaceRequest{DryRun: true, Update: &apply.Update{}})
	if err != nil || res.NeedsConfirmation == nil || res.NeedsConfirmation.Packages[0].Was == nil {
		t.Fatalf("apply = %+v, %v; want a confirmation of a change", res, err)
	}
	kit := func(ks []apply.InstallKind) []apply.InstallAction {
		i := slices.IndexFunc(ks, func(k apply.InstallKind) bool { return k.Kind == "dev.example.com/Kit" })
		if i < 0 {
			t.Fatalf("kinds = %+v, want Kit", ks)
		}
		return ks[i].Actions
	}
	p := res.NeedsConfirmation.Packages[0]
	now, was := kit(p.Kinds), kit(p.Was.Kinds)
	if diff := cmp.Diff(now, was); diff != "" {
		t.Errorf("only the version changed, and the actions as well (-now +was):\n%s", diff)
	}
	if was[0].Traits.Reversibility != kinds.Reversible || was[4].Traits.Reversibility != kinds.Irreversible {
		t.Errorf("actions were %+v, want named reversible and itself the heaviest", was)
	}
	if said, worse := was[5].Traits, was[6].Traits; said.Reversibility != kinds.Reversible || !*said.Idempotent || *worse.Idempotent {
		t.Errorf("actions were %+v and %+v, want what the kind says of its steps, but for what the root files do", said, worse)
	}
}

func TestCheckFindsAConvergeOfWhichNobodySaysThatItCanBeUndone(t *testing.T) {
	t.Parallel()
	e := newOfficial(t, "")
	const play = "steps: [{ name: run, target: host/local, action: exec, with: { argv: [ls] } }] }\n"
	for name, tt := range map[string]struct {
		play, more, step string
	}{
		"nobody says it":            {play: "{ name: play, " + play, step: "run"},
		"the kind does":             {play: "{ name: play, traits: { reversibility: reversible }, " + play},
		"it only reads":             {play: "{ name: play, steps: [{ target: host/local, action: probe }] }\n"},
		"it cannot, as is written":  {play: "{ name: play, steps: [{ target: host/local, action: exec-root, with: { argv: [ls] } }] }\n"},
		"nobody says it of another": {play: "{ name: play, traits: { reversibility: reversible }, steps: [{ name: in, target: playbook/other, action: other }] }\n", more: "    - { name: other, " + play, step: "in/run"},
		"nor of what it is not":     {play: "{ name: play, traits: { reversibility: reversible }, " + play, more: "    - { name: other, " + play},
	} {
		e.write("pkgs/site/defs/playbook.yaml", `apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: playbooks.site.example.com }
spec:
  group: site.example.com
  names: { kind: Playbook, plural: playbooks, singular: playbook }
  owner: { compose: true }
  lifecycle: { converge: play }
  versions: [{ name: v1, schema: { spec: { type: object } } }]
  actions:
    - `+tt.play+tt.more)
		found := slices.DeleteFunc(e.check(nil), func(f check.Finding) bool { return f.Code != check.ConvergeAsks })
		switch {
		case tt.step == "" && len(found) > 0:
			t.Errorf("%s: check finds %+v, want nothing", name, found)
		case tt.step != "" && (len(found) != 1 || found[0].File != "pkgs/site/defs/playbook.yaml" || found[0].Line != 11 || found[0].Object != "Definition/playbooks.site.example.com" ||
			!strings.Contains(found[0].Message, "the step "+tt.step+" of play")):
			t.Errorf("%s: check finds %+v, want the step %s of the converge", name, found, tt.step)
		}
	}
}

func TestAStepToAHostTakesTheNamesOfACommandOnly(t *testing.T) {
	t.Parallel()
	e := newOfficial(t, "")
	for name, tt := range map[string]struct {
		with, want string
	}{
		"argv and workdir": {"argv: [ls]\n            workdir: sub", ""},
		"args":             {"argv: [ls]\n            args: [ls]", `unknown field "args"`},
		"dir":              {"argv: [ls]\n            dir: sub", `unknown field "dir"`},
	} {
		for _, action := range []string{"exec", "exec-root"} {
			e.write("pkgs/site/defs/playbook.yaml", `apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: playbooks.site.example.com }
spec:
  group: site.example.com
  names: { kind: Playbook, plural: playbooks, singular: playbook }
  owner: { compose: true }
  versions: [{ name: v1, schema: { spec: { type: object } } }]
  actions:
    - name: play
      steps:
        - target: host/local
          action: `+action+`
          with:
            `+tt.with+"\n")
			found := slices.DeleteFunc(e.check(nil), func(f check.Finding) bool { return f.Level != check.LevelError })
			switch {
			case tt.want == "" && len(found) > 0:
				t.Errorf("%s of %s: check finds %+v, want nothing", name, action, found)
			case tt.want != "" && (len(found) != 1 || found[0].File != "pkgs/site/defs/playbook.yaml" || found[0].Line != 16 || !strings.Contains(found[0].Message, tt.want)):
				t.Errorf("%s of %s: check finds %+v, want %s at the field", name, action, found, tt.want)
			}
		}
	}
}

func TestCheckFindsTraitsThatAreLighterThanTheSteps(t *testing.T) {
	t.Parallel()
	e := newOfficial(t, "")
	e.write("pkgs/site/defs/reader.yaml", `apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: readers.site.example.com }
spec:
  group: site.example.com
  names: { kind: Reader, plural: readers }
  abstract: true
  versions: [{ name: v1 }]
  actions: [{ name: read, traits: { effect: read, privilege: user, runsPrograms: false } }]
`)
	const run = "steps: [{ name: run, target: host/local, action: exec, with: { argv: [ls] } }] }\n"
	for name, tt := range map[string]struct {
		play string
		want []string
	}{
		"only reads, it says": {"{ name: play, traits: { effect: read }, " + run, []string{"effect read of play", "its step run has write"}},
		"each of the three": {
			"{ name: play, traits: { effect: none, privilege: user, runsPrograms: false }, steps: [{ target: host/local, action: exec-root, with: { argv: [ls] } }] }\n",
			[]string{"effect none of play", "privilege user of play", "runsPrograms false of play"},
		},
		"in what a step runs": {"{ name: play, traits: { effect: read }, steps: [{ name: in, target: playbook/other, action: other }] }\n    - { name: other, " + run, []string{"its step in/run has write"}},
		"what a step says": {"{ name: play, traits: { effect: read, privilege: user }, steps: [{ name: in, target: playbook/other, action: other }] }\n" +
			"    - { name: other, traits: { effect: write }, steps: [{ target: host/local, action: probe }] }\n", []string{"effect read of play changes nothing: its step in has write"}},
		"in finally":        {"{ name: play, traits: { effect: read }, steps: [{ target: host/local, action: probe }], finally: [{ name: end, target: host/local, action: exec, with: { argv: [ls] } }] }\n", []string{"its step end has write"}},
		"as heavy":          {"{ name: play, traits: { effect: write, privilege: user, runsPrograms: true }, " + run, nil},
		"heavier":           {"{ name: play, traits: { effect: write, privilege: root, runsPrograms: true }, steps: [{ target: host/local, action: probe }] }\n", nil},
		"what it may say":   {"{ name: play, traits: { reversibility: reversible, idempotent: true }, " + run, nil},
		"nothing":           {"{ name: play, " + run, nil},
		"what fills a slot": {"{ name: play, traits: { effect: read, privilege: user, runsPrograms: false }, steps: [{ target: \"${self.spec.reader}\", action: read }] }\n", nil},
		"what a Workflow runs": {"{ name: play, traits: { effect: read }, steps: [{ name: in, target: playbook/other, action: other }] }\n" +
			"    - { name: other, steps: [{ target: workflow/any, action: run }] }\n", nil},
	} {
		e.write("pkgs/site/defs/playbook.yaml", `apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: playbooks.site.example.com }
spec:
  group: site.example.com
  names: { kind: Playbook, plural: playbooks, singular: playbook }
  owner: { compose: true }
  versions: [{ name: v1, schema: { spec: { type: object, properties: { reader: { type: string, x-up1x-ref: { interface: site.example.com/v1 } } } } } }]
  actions:
    - `+tt.play)
		var got []string
		for _, f := range e.check(nil) {
			switch {
			case f.Code == check.TraitsTooLight && (f.File != "pkgs/site/defs/playbook.yaml" || f.Line != 10 || f.Column < 20 || f.Object != "Definition/playbooks.site.example.com"):
				t.Errorf("%s: check finds %+v, want it at the trait", name, f)
			case f.Code == check.TraitsTooLight:
				got = append(got, f.Message)
			case f.Level == check.LevelError:
				t.Errorf("%s: check finds %+v", name, f)
			}
		}
		all := strings.Join(got, "\n")
		if tt.want == nil && got != nil || slices.ContainsFunc(tt.want, func(w string) bool { return !strings.Contains(all, w) }) {
			t.Errorf("%s: check finds %q, want %q", name, got, tt.want)
		}
	}
}
