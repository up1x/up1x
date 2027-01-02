package catalog_test

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/schema"
)

const backupFile = "pkgs/kit/defs/backup.yaml"

// hostActions are the actions of a Host: exec runs a program and gives what it writes
// once output says of which type that is, and look takes nothing.
const hostActions = `  actions:
    - name: exec
      inputs:
        type: object
        required: [args]
        properties:
          args: { type: array, items: { type: string }, x-up1x-args: true }
          output: { anyOf: [{ enum: [string, integer, number, boolean, object, array] }, { type: object }] }
      outputs:
        type: object
        properties:
          exitCode: { type: integer }
          value: { x-up1x-type-from: output }
      traits: { effect: write, reversibility: reversible, idempotent: true, privilege: user, runsPrograms: true }
      maxTimeout: 24h
    - { name: look, traits: { effect: read, reversibility: reversible, idempotent: true, dryRun: true, privilege: user, runsPrograms: false } }
    - { name: wipe, traits: { effect: write, reversibility: irreversible, privilege: root, runsPrograms: false } }
`

// stepFiles are a workspace with the Package tool, whose plugin owns Host, the Package
// notify with the Interface Notifier, and the Package kit with the kind Backup, whose
// Definition ends with body.
func stepFiles(body string) map[string]string {
	return map[string]string{
		"up1x.yaml":                   workspaceFile("", "tool", "notify", "kit"),
		"pkgs/tool/up1x-package.yaml": strings.Replace(pluginPackage("tool", "1.0.0", "{ kinds: [Host], actions: true }", ""), "[exec]", "[exec, privileged]", 1),
		"pkgs/tool/bin/plugin":        "#!/bin/sh\n",
		"pkgs/tool/defs/host.yaml": definition("tool.example.com", "Host", "hosts", "  names: { kind: Host, plural: hosts, singular: host }\n  owner: { plugin: tool }\n"+
			"  versions: [{ name: v1, schema: { spec: { type: object, properties: { os: { type: string } } }, status: { type: object, properties: { arch: { type: string } } } } }]\n"+hostActions),
		"pkgs/notify/up1x-package.yaml": "package: { name: notify, version: 1.0.0 }\ndefinitions: [\"defs/*.yaml\"]\n",
		"pkgs/notify/defs/notifier.yaml": definition("notify.example.com", "Notifier", "notifiers",
			"  abstract: true\n  versions: [{ name: v1 }]\n  actions: [{ name: send, inputs: { properties: { text: { type: string } } }, outputs: { type: object, properties: { id: { type: string } } }, traits: "+userTraits+" }]\n"),
		"pkgs/kit/up1x-package.yaml": "package: { name: kit, version: 1.0.0 }\ndefinitions: [\"defs/*.yaml\"]\n",
		backupFile:                   stepKind("Backup", "backups", body),
	}
}

// stepKind returns the Definition of a kind of the Package kit whose spec has the fields
// that the steps of the tests read, and that ends with body.
func stepKind(kind, plural, body string) string {
	return definition("kit.example.com", kind, plural, "  names: { kind: "+kind+", plural: "+plural+", singular: "+strings.ToLower(kind)+" }\n  owner: { compose: true }\n"+
		"  versions:\n    - name: v1\n      schema:\n        spec:\n          type: object\n          properties:\n"+
		"            folder: { type: string }\n            keep: { type: integer }\n            compress: { type: boolean }\n"+
		"            site: { type: string, format: up1x-dir }\n            page: { type: string, format: up1x-file }\n"+
		"            host: { type: string, x-up1x-ref: { kind: tool.example.com/Host } }\n"+
		"            notifier: { type: string, x-up1x-ref: { interface: notify.example.com/v1 } }\n"+
		"            notifiers: { type: array, x-up1x-ref: { interface: notify.example.com/v1, many: true } }\n"+body)
}

// backup is the body of a Backup whose action make has every form of a step.
const backup = `  compose:
    - { id: box, template: { apiVersion: tool.example.com/v1, kind: Host } }
  lifecycle: { converge: make }
  actions:
    - name: make
      inputs: { type: object, properties: { note: { type: string } } }
      steps:
        - name: cek-ukuran
          target: host/local
          action: exec
          with: { args: [sh, -c, "wc -c < ${self.spec.folder}"], output: integer }
        - when: self.spec.compress && steps.cek-ukuran.outputs.value > 10
          target: "${self.spec.host}"
          action: exec
          with: { args: [gzip, "${self.dir}/x", "${steps['cek-ukuran'].outputs.value}"] }
          timeout: 10h
        - { name: list, target: compose/box, action: exec, with: { args: [ls], output: { type: object, properties: { files: { type: array, items: { $ref: "#/$defs/file" } } }, $defs: { file: { type: object, properties: { path: { type: string } } } } } } }
        - { target: "${self.spec.notifier}", action: send, with: { text: "${inputs.note} of ${project.name}: ${steps.list.outputs.value.files[0].path}" }, when: true }
      finally:
        - { name: clean, target: host/local, action: exec, with: { args: [rm, "${steps.list.phase}"] }, when: steps.cek-ukuran.phase == 'Failed' }
      outputs: { size: "${steps.cek-ukuran.outputs.value}", files: "${steps.list.outputs.value.files}", label: "${self.metadata.name}-1", any: "${dyn(1)}" }
`

// compiled returns the Kind named name that r installed.
func compiled(t *testing.T, r result, name string) *catalog.Kind {
	t.Helper()
	k, err := r.cat.Kind(name)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestStepsAreCompiledIntoCalls(t *testing.T) {
	t.Parallel()
	k := compiled(t, mustInstall(t, stepFiles(backup)), "Backup")
	ca := k.Composition().Actions["make"]
	if ca == nil || len(ca.Calls) != 5 {
		t.Fatalf("make = %+v, want five steps", ca)
	}
	type step struct {
		ID, Callee, Child, Slot, Target string
		When, Finally                   bool
	}
	var got []step
	for _, c := range ca.Calls {
		s := step{ID: c.ID, Callee: c.Callee().Name(), Slot: c.Slot, Target: c.TargetName, When: c.When != nil, Finally: c.Finally}
		if c.Child != nil {
			s.Child = c.Child.ID
		}
		got = append(got, s)
	}
	host := "tool.example.com/Host"
	want := []step{
		{ID: "cek-ukuran", Callee: host, Target: "local"},
		{ID: "step-2", Callee: host, Slot: "host", When: true},
		{ID: "list", Callee: host, Child: "box"},
		{ID: "step-4", Callee: "notify.example.com/Notifier", Slot: "notifier"},
		{ID: "clean", Callee: host, Target: "local", When: true, Finally: true},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("steps (-want +got):\n%s", diff)
	}
	if c := ca.Calls[1]; c.Step.Timeout != "10h" || c.Step.When != "self.spec.compress && steps.cek-ukuran.outputs.value > 10" {
		t.Errorf("the second step is %+v, want it as it is written", c.Step)
	}
}

func TestTheOutputsOfStepsHaveTheTypesOfTheirExpressions(t *testing.T) {
	t.Parallel()
	k := compiled(t, mustInstall(t, stepFiles(backup)), "Backup")
	s := k.Outputs("make")
	if s == nil || k.StatusOutputs != s {
		t.Fatalf("outputs of make = %v, status.outputs = %v; want the same schema", s, k.StatusOutputs)
	}
	types := map[string]string{}
	for _, name := range s.Root().Properties() {
		ts, _ := s.Root().Property(name).Types()
		types[name] = strings.Join(ts, " ")
	}
	want := map[string]string{"size": "integer", "files": "array", "label": "string", "any": ""}
	if diff := cmp.Diff(want, types); diff != "" {
		t.Errorf("types (-want +got):\n%s", diff)
	}
	files, _ := s.Root().Property("files").Items()
	if ts, _ := files.Property("path").Types(); !slices.Equal(ts, []string{"string"}) {
		t.Errorf("the path of a file is %v, want a string", ts)
	}
}

// wantAt fails unless err has a problem that contains msg where text, which the file of
// files holds once, starts.
func wantAt(t *testing.T, err error, files map[string]string, file, text, msg string) {
	t.Helper()
	before, _, ok := strings.Cut(files[file], text)
	if !ok || strings.Count(files[file], text) != 1 {
		t.Fatalf("%q is not in %s once", text, file)
	}
	line := strings.Count(before, "\n") + 1
	column := len(before) - strings.LastIndex(before, "\n")
	if err == nil {
		t.Fatalf("no problem; want %q at %d:%d", msg, line, column)
	}
	for _, e := range asErrors(t, err) {
		if e.Pos.File == file && e.Pos.Line == line && e.Pos.Column == column && strings.Contains(e.Msg, msg) {
			return
		}
	}
	t.Errorf("problems:\n%v\nwant one at %s:%d:%d containing %q", err, file, line, column, msg)
}

func TestAMistakeInAStepIsRefusedWhereItIsWritten(t *testing.T) {
	t.Parallel()
	run := `{ name: size, target: host/local, action: exec, with: { args: [ls], output: integer } }`
	for name, tt := range map[string]struct {
		// steps are the items of steps, and rest what follows them in the action.
		steps, rest string
		at, msg     string
	}{
		"name of an output": {
			run + `, { target: host/local, action: exec, with: { args: ["${steps.size.outputs.exitCod}"] } }`, "",
			`"${steps.size.outputs.exitCod}"`, `undefined field 'exitCod'; did you mean "exitCode"?`,
		},
		"name of an output in outputs": {
			run, `, outputs: { sum: "${steps.size.outputs.total}" }`,
			`sum: "${steps.size.outputs.total}"`, `undefined field 'total'; there is exitCode, value`,
		},
		"name of a step": {
			run + `, { target: host/local, action: exec, with: { args: ["${steps.sise.outputs.exitCode}"] } }`, "",
			`"${steps.sise.outputs.exitCode}"`, `undefined field 'sise'; did you mean "size"?`,
		},
		"name of a step with a dash": {
			`{ name: cek-sehat, target: host/local, action: look }, { target: host/local, action: look, when: "steps.cek-sehta.phase == 'Failed'" }`, "",
			`when: "steps.cek-sehta.phase == 'Failed'"`, `undefined field 'cek-sehta'; did you mean "cek-sehat"?`,
		},
		"name of an input": {
			`{ target: host/local, action: exec, with: { args: [ls], outptu: integer } }`, "",
			`outptu: integer`, `outptu`,
		},
		"name of an input of the action": {
			`{ target: host/local, action: exec, with: { args: ["${inputs.nte}"] } }`, `, inputs: { type: object, properties: { note: { type: string } } }`,
			`"${inputs.nte}"`, `undefined field 'nte'; did you mean "note"?`,
		},
		"input of an action that takes none": {
			`{ target: host/local, action: exec, with: { args: ["${inputs.any}"] } }`, "",
			`"${inputs.any}"`, `undefined field 'any'`,
		},
		"input of an action that takes none, in outputs": {
			`{ target: host/local, action: look }`, `, outputs: { any: "${inputs.any}" }`,
			`any: "${inputs.any}"`, `undefined field 'any'`,
		},
		"name of an action": {
			`{ target: host/local, action: exce }`, "",
			`action: exce`, `tool.example.com/Host has no action "exce"; did you mean "exec"?`,
		},
		"kind of a target": {
			`{ target: hots/local, action: exec, with: { args: [ls] } }`, "",
			`target: hots/local`, `no kind from a Package is named "hots"; did you mean "host"?`,
		},
		"field of the spec": {
			`{ target: host/local, action: exec, with: { args: ["${self.spec.foldr}"] } }`, "",
			`"${self.spec.foldr}"`, `undefined field 'foldr'; did you mean "folder"?`,
		},
		"status of the object": {
			`{ target: host/local, action: look }`, `, outputs: { ready: "${self.status.ready}" }`,
			`ready: "${self.status.ready}"`, `undefined field 'status'`,
		},
		"folder in place of its path": {
			`{ target: host/local, action: exec, with: { args: [tar, "${self.spec.site}"] } }`, "",
			`"${self.spec.site}"`, `the expression gives object, want string`,
		},
		"file in place of its path": {
			`{ target: host/local, action: exec, with: { args: ["--page=${self.spec.page}"] } }`, "",
			`"--page=${self.spec.page}"`, `${self.spec.page} gives up1x.File, but inside other text`,
		},
		"field of a folder": {
			`{ target: host/local, action: look, when: self.spec.site.digets != '' }`, "",
			`when: self.spec.site.digets != ''`, `undefined field 'digets'; did you mean "digest"?`,
		},
		"field that only a folder has": {
			`{ target: host/local, action: look }`, `, finally: [{ target: host/local, action: exec, with: { args: ["${self.spec.page.files}"] } }]`,
			`"${self.spec.page.files}"`, `undefined field 'files'; there is digest, path, size`,
		},
		"when that is no bool": {
			`{ target: host/local, action: look, when: self.spec.folder }`, "",
			`when: self.spec.folder`, `when gives string, not a bool`,
		},
		"when with a template": {
			`{ target: host/local, action: look, when: "${self.spec.compress}" }`, "",
			`when: "${self.spec.compress}"`, "without ${...}",
		},
		"type of an input": {
			`{ target: host/local, action: exec, with: { args: "${self.spec.keep}" } }`, "",
			`args: "${self.spec.keep}"`, `the expression gives integer, want array`,
		},
		"use of a value of another type": {
			run + `, { target: host/local, action: exec, with: { args: ["${steps.size.outputs.value + 'x'}"] } }`, "",
			`"${steps.size.outputs.value + 'x'}"`, "no matching overload",
		},
		"value without output": {
			`{ name: size, target: host/local, action: exec, with: { args: [ls] } }, { target: host/local, action: exec, with: { args: ["${steps.size.outputs.value}"] } }`, "",
			`"${steps.size.outputs.value}"`, "the step gives value once its with says of which type it is, such as output: string",
		},
		"type of the value": {
			`{ target: host/local, action: exec, with: { args: [ls], output: { type: strng } } }`, "",
			`output: { type: strng }`, "is not the type of output value",
		},
		"input for an action that takes none": {
			`{ target: host/local, action: look, with: { deep: true } }`, "",
			`with: { deep: true }`, "takes no inputs",
		},
		"input that is required": {
			`{ target: host/local, action: exec, with: { output: string } }`, "",
			`with: { output: string }`, `missing required field "args"`,
		},
		"input that is required, without with": {
			`{ target: host/local, action: exec }`, "",
			`{ target: host/local, action: exec }`, `missing required field "args"`,
		},
		"two steps of one name": {
			run + `, { name: "size", target: host/local, action: look }`, "",
			`name: "size"`, "two steps of action make are named size",
		},
		"a name that a step without one has": {
			`{ name: step-2, target: host/local, action: look }, { target: host/local, action: look }`, "",
			`{ target: host/local, action: look }`, "two steps of action make are named step-2",
		},
		"a name that is none": {
			`{ name: Size, target: host/local, action: look }`, "",
			`name: Size`, "name of a step",
		},
		"a step that reads a later one": {
			`{ target: host/local, action: exec, with: { args: ["${steps.size.phase}"] } }, ` + run, "",
			`"${steps.size.phase}"`, "the step size runs later, and a step reads only those before it",
		},
		"a step that reads itself": {
			`{ name: size, target: host/local, action: exec, with: { args: ["${steps.size.phase}"] } }`, "",
			`"${steps.size.phase}"`, "the step size runs later",
		},
		"a step that reads one of finally": {
			`{ target: host/local, action: exec, with: { args: ["${steps.clean.phase}"] } }`, `, finally: [{ name: clean, target: host/local, action: look }]`,
			`"${steps.clean.phase}"`, "the step clean runs later",
		},
		"needs of no step": {
			run + `, { needs: [sise], target: host/local, action: look }`, "",
			`sise`, `no step is named "sise"; did you mean "size"?`,
		},
		"needs of a later step": {
			`{ needs: [size], target: host/local, action: look }, ` + run, "",
			`size], target`, "the step size is not written before this one",
		},
		"needs of itself": {
			`{ name: a, needs: [a], target: host/local, action: look }`, "",
			`a], target`, "the step a is not written before this one",
		},
		"needs of a later step beside it": {
			`{ parallel: [{ name: a, needs: [b], target: host/local, action: look }, { name: b, target: host/local, action: look }] }`, "",
			`b], target`, "the step b is not written before this one",
		},
		"mistake in a step of parallel": {
			`{ parallel: [{ target: host/local, action: look }, { target: host/local, action: exce }] }`, "",
			`action: exce`, `did you mean "exec"?`,
		},
		"a step without a name after parallel": {
			`{ parallel: [{ target: host/local, action: look }, { name: b, target: host/local, action: look }] }, { name: step-4, target: host/local, action: look }, { target: host/local, action: look, when: true }`, "",
			`{ target: host/local, action: look, when: true }`, "two steps of action make are named step-4",
		},
		"retry of what nobody says is idempotent": {
			`{ target: host/local, action: wipe, retry: { max: 1 } }`, "",
			`retry: { max: 1 }`, "nobody says that wipe of tool.example.com/Host is idempotent",
		},
		"retry of what is not idempotent, though it may fail": {
			`{ target: host/local, action: wipe, continueOnError: true, retry: { max: 1 } }`, `, traits: { idempotent: false }`,
			`retry: { max: 1 }`, "wipe of tool.example.com/Host is not idempotent",
		},
		"steps as a whole": {
			run + `, { target: host/local, action: exec, with: { args: ["${size(steps)}"] } }`, "",
			`"${size(steps)}"`, "steps is used only with a key",
		},
		"a key of steps that is not literal": {
			run + `, { target: host/local, action: exec, with: { args: ["${steps[self.spec.folder].phase}"] } }`, "",
			`"${steps[self.spec.folder].phase}"`, "the key of steps is a string literal",
		},
		"target without a name": {
			`{ target: host, action: look }`, "",
			`target: host, action`, "a target is <kind>/<name>",
		},
		"target whose name is a template": {
			`{ target: "host/${self.spec.folder}", action: look }`, "",
			`target: "host/${self.spec.folder}"`, "a target is <kind>/<name>",
		},
		"target of a field inside another": {
			`{ target: "${self.spec.host.name}", action: look }`, "",
			`target: "${self.spec.host.name}"`, "a target is <kind>/<name>",
		},
		"field that is no reference": {
			`{ target: "${self.spec.folder}", action: look }`, "",
			`target: "${self.spec.folder}"`, "field folder refers to no object; a target has x-up1x-ref",
		},
		"field that is not there": {
			`{ target: "${self.spec.hst}", action: look }`, "",
			`target: "${self.spec.hst}"`, `the spec has no field "hst"; did you mean "host"?`,
		},
		"slot with many objects": {
			`{ target: "${self.spec.notifiers}", action: send }`, "",
			`target: "${self.spec.notifiers}"`, "slot notifiers holds many objects",
		},
		"child that is not there": {
			`{ target: compose/web, action: look }`, "",
			`target: compose/web`, `compose has no child "web"; there is box`,
		},
		"timeout past the longest": {
			`{ target: host/local, action: exec, with: { args: [ls] }, timeout: 25h }`, "",
			`timeout: 25h`, "timeout 25h is longer than 24h",
		},
		"timeout past that of the action": {
			`{ target: compose/box, action: look, timeout: 6m }`, "",
			`timeout: 6m`, "timeout 6m is longer than 5m",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			files := stepFiles("  compose: [{ id: box, template: { apiVersion: tool.example.com/v1, kind: Host } }]\n  actions: [{ name: make, steps: [" + tt.steps + "]" + tt.rest + " }]\n")
			wantAt(t, install(t, files, nil).err, files, backupFile, tt.at, tt.msg)
		})
	}
}

func TestStepsReadTheFilesAndFoldersOfTheEffectiveSpec(t *testing.T) {
	t.Parallel()
	k := compiled(t, mustInstall(t, stepFiles("  actions:\n    - name: make\n      steps:\n"+
		"        - { target: host/local, action: exec, when: self.spec.site.files > 0, with: { args: [tar, \"${self.spec.site.path}\", \"${self.spec.page.path}\", \"${self.spec.page.size}\"] } }\n"+
		"      finally: [{ target: host/local, action: exec, with: { args: [rm, \"${self.dir}/${self.spec.site.digest}\"] } }]\n"+
		"      outputs: { path: \"${self.spec.site.path}\", bytes: \"${self.spec.site.size}\", page: \"${self.spec.page}\" }\n")), "Backup")
	got := map[string]string{}
	outputs := k.Outputs("make").Root()
	for _, n := range []string{"path", "bytes", "page"} {
		ts, _ := outputs.Property(n).Types()
		got[n] = strings.Join(ts, " ")
	}
	if diff := cmp.Diff(map[string]string{"path": "string", "bytes": "integer", "page": "object"}, got); diff != "" {
		t.Errorf("types (-want +got):\n%s", diff)
	}
}

func TestAStepWaitsForTheItemBeforeUnlessItSaysOtherwise(t *testing.T) {
	t.Parallel()
	look := func(name, more string) string {
		return "{ name: " + name + ", target: host/local, action: look" + more + " }"
	}
	k := compiled(t, mustInstall(t, stepFiles("  actions:\n    - name: make\n      steps:\n        - "+look("a", "")+
		"\n        - parallel: ["+look("b", "")+", { target: host/local, action: wipe, retry: { max: 2, backoff: 1m } }, "+look("c", ", when: steps.b.phase == 'Failed'")+"]"+
		"\n        - "+look("d", "")+"\n        - "+look("e", ", needs: []")+"\n        - "+look("f", ", needs: [a, c]")+
		"\n      finally:\n        - "+look("g", "")+"\n        - "+look("h", ", needs: []")+"\n      traits: { idempotent: true }\n")), "Backup")
	type waits struct{ After, Alongside string }
	got := map[string]waits{}
	for _, cc := range k.Composition().Actions["make"].Calls {
		got[cc.ID] = waits{strings.Join(cc.After, " "), strings.Join(cc.Alongside, " ")}
	}
	want := map[string]waits{
		"a": {"", "e"}, "b": {"a", "step-3 e"}, "step-3": {"a", "b c e f"}, "c": {"a b", "step-3 e"}, "d": {"b step-3 c", "e f"},
		"e": {"", "a b step-3 c d f"}, "f": {"a c", "step-3 d e"}, "g": {"", "h"}, "h": {"", "g"},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("what each step waits for (-want +got):\n%s", diff)
	}
}

// statusFiles are stepFiles whose Backup says that the outputs of its objects are status, and
// converges by an action that gives outputs.
func statusFiles(status, outputs string) map[string]string {
	files := stepFiles("  lifecycle: { converge: make }\n  actions:\n    - name: make\n      steps: [{ name: size, target: host/local, action: exec, with: { args: [ls], output: integer } }]\n      outputs: " + outputs + "\n")
	files[backupFile] = strings.Replace(files[backupFile], "      schema:\n", "      schema:\n        status: "+status+"\n", 1)
	return files
}

func TestOutputsThatTheStatusNeverTakesAreRefusedWhereTheyAreWritten(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct{ status, outputs, at, msg string }{
		"another type":           {`{ properties: { size: { type: boolean } } }`, `{ size: "${steps.size.outputs.value}" }`, `size: "${steps`, "the expression gives integer, want boolean"},
		"a number with a point":  {`{ properties: { size: { type: string } } }`, `{ size: "${1.5}" }`, `size: "${1.5}"`, "only a whole number becomes text by itself"},
		"a double":               {`{ properties: { size: { type: string } } }`, `{ size: "${double(self.spec.keep)}" }`, `size: "${double`, "write string(...) around it"},
		"a value as it is":       {`{ properties: { size: { type: string } } }`, `{ size: 5 }`, `size: 5`, "got number, want string"},
		"deeper":                 {`{ properties: { of: { type: object, properties: { size: { type: boolean } } } } }`, `{ of: { size: "${steps.size.outputs.value}" } }`, `size: "${steps`, "the expression gives integer, want boolean"},
		"a list of another type": {`{ properties: { sizes: { type: array, items: { type: string } } } }`, `{ sizes: "${[steps.size.outputs.value]}" }`, `sizes: "${[steps`, "each element of status.outputs: the expression gives integer, want string"},
		"a map of another type":  {`{ properties: { env: { type: object, additionalProperties: { type: string } } } }`, `{ env: "${{'a': steps.size.outputs.value}}" }`, `env: "${{`, "each element of status.outputs: the expression gives integer, want string"},
		"a field too many":       {`{ properties: { site: { type: object, properties: { path: { type: string }, digest: { type: string }, size: { type: integer } } } } }`, `{ site: "${self.spec.site}" }`, `site: "${self`, "an object with a field files, which the schema does not allow"},
		"no such output":         {`{ properties: { size: { type: string } } }`, `{ sise: "${steps.size.outputs.value}" }`, `sise: "${steps`, "sise"},
		"one that is not given":  {`{ required: [size, name], properties: { size: { type: string }, name: { type: string } } }`, `{ size: "${steps.size.outputs.value}" }`, `outputs: { size`, `missing required field "name"`},
		"an object for a secret": {`{ properties: { size: { type: string, x-up1x-sensitive: true } } }`, `{ size: "${self.spec.site}" }`, `size: "${self`, "the expression gives object, want string"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			files := statusFiles(tt.status, tt.outputs)
			wantAt(t, install(t, files, nil).err, files, backupFile, tt.at, tt.msg)
		})
	}
}

func TestOutputsThatTheStatusMayTakeAreInstalled(t *testing.T) {
	t.Parallel()
	mustInstall(t, statusFiles(`{ required: [size], properties: { size: { type: [string, "null"] }, any: {}, number: { type: number }, site: { type: object, properties: { path: { type: string }, digest: { type: string }, files: { type: integer }, size: { type: integer } } }, some: { type: string }, list: { type: array, items: { type: string } }, mark: { enum: [a, b] } } }`,
		`{ size: "${steps.size.outputs.value}", any: "${self.spec.site}", number: "${self.spec.keep}", site: "${self.spec.site}", some: "${dyn(1)}", list: ["${1}", "${self.spec.site.path}"], mark: "${self.spec.folder}" }`))
}

func TestAnOutputHasTheTypeThatTheStatusGivesIt(t *testing.T) {
	t.Parallel()
	k := compiled(t, mustInstall(t, statusFiles(`{ required: [size], properties: { size: { type: string }, big: { type: string }, of: { type: object, properties: { size: { type: string } } }, count: { type: integer } } }`,
		`{ size: "${steps.size.outputs.value}", big: "${steps.size.outputs.value > 3}", of: { size: "${1}" }, count: "${steps.size.outputs.value}" }`)), "Backup")
	got := map[string]string{}
	outputs := k.Outputs("make").Root()
	for name, n := range map[string]schema.Node{"size": outputs.Property("size"), "big": outputs.Property("big"), "of.size": outputs.Property("of").Property("size"), "count": outputs.Property("count")} {
		ts, _ := n.Types()
		got[name] = strings.Join(ts, " ")
	}
	if diff := cmp.Diff(map[string]string{"size": "string", "big": "string", "of.size": "string", "count": "integer"}, got); diff != "" {
		t.Errorf("types (-want +got):\n%s", diff)
	}
}

func TestAStepNamesAKindThatSeveralHaveWithItsGroup(t *testing.T) {
	t.Parallel()
	files := func(target string) map[string]string {
		fs := stepFiles("  actions: [{ name: make, steps: [{ target: " + target + ", action: look }] }]\n")
		fs["pkgs/kit/defs/host.yaml"] = definition("net.example.com", "Host", "hosts", "  names: { kind: Host, plural: hosts, singular: host }\n  owner: { compose: true }\n")
		// One whose name is that of the children in a target is written with its group too.
		fs["pkgs/kit/defs/compose.yaml"] = stepKind("Compose", "composes", "  actions: [{ name: look, steps: [{ target: host.tool.example.com/local, action: look }] }]\n")
		return fs
	}
	ambiguous := files("host/local")
	wantAt(t, install(t, ambiguous, nil).err, ambiguous, backupFile, "target: host/local", `"host" may be any of host.net.example.com, host.tool.example.com; write the kind with its group`)
	mustInstall(t, files("host.tool.example.com/local"))
	mustInstall(t, files("compose.kit.example.com/it"))
}

func TestAStepOfFinallyReadsEveryStep(t *testing.T) {
	t.Parallel()
	mustInstall(t, stepFiles("  actions:\n    - name: make\n      steps:\n"+
		"        - { name: a, target: host/local, action: look }\n        - { name: b, target: host/local, action: look }\n"+
		"      finally:\n        - { name: c, target: host/local, action: exec, with: { args: [\"${steps.a.phase}\", \"${steps.b.phase}\"] } }\n"+
		"        - { target: host/local, action: look, when: \"steps.c.phase == 'Failed' && steps.b.phase == 'Skipped'\" }\n"))
}

func TestWhatGoesWithSteps(t *testing.T) {
	t.Parallel()
	const step = "steps: [{ target: host/local, action: look }]"
	const plain = "  versions: [{ name: v1, schema: { spec: { type: object, properties: { list: { type: array, x-up1x-template: false } } } } }]\n"
	for name, tt := range map[string]struct{ body, msg string }{
		"finally alone":                         {"  actions: [{ name: make, finally: [{ target: host/local, action: look }] }]\n", "has finally without steps"},
		"timeout":                               {"  actions: [{ name: make, " + step + ", timeout: 1h }]\n", "so it has no timeout"},
		"output of status":                      {"  versions: [{ name: v1, schema: { status: { type: object, properties: { size: { type: integer } } } } }]\n  lifecycle: { converge: make }\n  actions: [{ name: make, " + step + ", outputs: { size: \"${self.metadata.name}\" } }]\n", "status.outputs: the expression gives string, want integer"},
		"composeStatus":                         {"  lifecycle: { converge: make }\n  composeStatus: { ready: \"true\" }\n  actions: [{ name: make, " + step + " }]\n", "so there is no composeStatus"},
		"steps from a field that is not there":  {"  actions: [{ name: make, stepsFrom: { path: spec.list } }]\n", "names no field of the spec schema"},
		"steps from a field that is rendered":   {"  versions: [{ name: v1, schema: { spec: { type: object, properties: { list: { type: array } } } } }]\n  actions: [{ name: make, stepsFrom: { path: spec.list } }]\n", "x-up1x-template: false"},
		"steps from the spec and written":       {plain + "  actions: [{ name: make, stepsFrom: { path: spec.list }, " + step + " }]\n", "takes its steps from the spec, so it has no steps"},
		"steps from the spec, and outputs":      {plain + "  actions: [{ name: make, stepsFrom: { path: spec.list }, outputs: { a: b } }]\n", "through outputsFrom, so it has no outputs"},
		"steps from the spec, and a timeout":    {plain + "  actions: [{ name: make, stepsFrom: { path: spec.list }, timeout: 1h }]\n", "so it has no timeout"},
		"finally from the spec alone":           {plain + "  actions: [{ name: make, finallyFrom: { path: spec.list } }]\n", "without stepsFrom"},
		"a converge with steps from the spec":   {plain + "  lifecycle: { converge: make }\n  actions: [{ name: make, stepsFrom: { path: spec.list } }]\n", "not supported yet"},
		"steps from the spec that orchestrates": {plain + "  actions: [{ name: make, orchestrates: true, stepsFrom: { path: spec.list } }]\n", "orchestrates"},
		"steps under a name that up1x gives":    {"  versions: [{ name: v1, schema: { spec: { type: object, $defs: { up1x.step: { type: object } }, properties: { list: { type: array, x-up1x-template: false, items: { $ref: \"#/$defs/up1x.step\" } } } } } }]\n  actions: [{ name: make, stepsFrom: { path: spec.list } }]\n", "names that begin with up1x. are those of up1x"},
		"adopt":                                 {"  lifecycle: { adopt: make }\n  actions: [{ name: make, " + step + " }]\n", "an adopt by steps is not supported yet"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			files := stepFiles("")
			files[backupFile] = definition("kit.example.com", "Backup", "backups", "  owner: { compose: true }\n"+tt.body)
			wantProblem(t, install(t, files, nil).err, backupFile, tt.msg)
		})
	}
	files := stepFiles(backup)
	files["pkgs/tool/defs/host.yaml"] += "    - { name: all, " + step + ", traits: " + userTraits + " }\n"
	wantProblem(t, install(t, files, nil).err, "pkgs/tool/defs/host.yaml", "has steps, which only a kind with owner: { compose: true } has")
	files = stepFiles(backup)
	files["pkgs/tool/defs/host.yaml"] += "    - { name: all, stepsFrom: { path: spec.os }, traits: " + userTraits + " }\n"
	wantProblem(t, install(t, files, nil).err, "pkgs/tool/defs/host.yaml", "has stepsFrom, which only a kind with owner: { compose: true } has")
}

func TestALifecycleByStepsHasNoChildWithOneOfItsOwn(t *testing.T) {
	t.Parallel()
	const site = "  owner: { compose: true }\n  compose: [{ id: db, template: { apiVersion: kit.example.com/v1, kind: Db } }]\n  actions: [{ name: make, steps: [{ target: compose/db, action: up }] }]\n"
	files := func(site, db string) map[string]string {
		fs := stepFiles(site)
		fs[backupFile] = definition("kit.example.com", "Backup", "backups", site)
		fs["pkgs/kit/defs/db.yaml"] = definition("kit.example.com", "Db", "dbs", "  owner: { compose: true }\n"+db+"  actions: [{ name: up, steps: [{ target: host/local, action: look }] }]\n")
		return fs
	}
	for _, child := range []string{"converge", "delete"} {
		for _, own := range []string{"converge", "delete"} {
			fs := files("  lifecycle: { "+own+": make }\n"+site, "  lifecycle: { "+child+": up }\n")
			wantProblem(t, install(t, fs, nil).err, backupFile, "a lifecycle by steps is not supported yet together with a child that has one of its own, such as db, a Db")
		}
	}
	// One without is fine, and one that writes no lifecycle derives it.
	k := compiled(t, mustInstall(t, files("  lifecycle: { converge: make }\n"+site, "")), "Backup")
	if lc := k.Lifecycle(); lc != (kinds.Lifecycle{Converge: "make"}) || !k.ConvergesBySteps() || k.ConvergesChildren() {
		t.Errorf("lifecycle = %+v, by steps %t, of its children %t; want its own", lc, k.ConvergesBySteps(), k.ConvergesChildren())
	}
	k = compiled(t, mustInstall(t, files(site, "  lifecycle: { converge: up }\n")), "Backup")
	if lc := k.Lifecycle(); lc != (kinds.Lifecycle{Converge: catalog.LifecycleConverge}) || k.ConvergesBySteps() || !k.ConvergesChildren() {
		t.Errorf("lifecycle = %+v, by steps %t, of its children %t; want that of the child", lc, k.ConvergesBySteps(), k.ConvergesChildren())
	}
}

func TestAStepOfAKindThatAnotherPackageBringsIsNotCheckedForAPackageAlone(t *testing.T) {
	body := "  actions:\n    - name: make\n      steps:\n        - { name: a, target: %, action: exec, with: { args: [ls], output: integer } }\n" +
		"        - { target: \"${self.spec.host}\", action: look, when: steps.a.outputs.value > 1 }\n      outputs: { count: \"${steps.a.outputs.value}\" }\n"
	for _, target := range []string{"host/local", "host.tool.example.com/local"} {
		t.Run(target, func(t *testing.T) {
			name, _, _ := strings.Cut(target, "/")
			warns, err := check(t, stepFiles(strings.Replace(body, "%", target, 1)), "kit")
			if err != nil || len(warns) != 1 || !has(warns, "up1x-package.yaml", name) || !has(warns, "up1x-package.yaml", "is checked only when a workspace installs them all") {
				t.Errorf("Check = %v, %v; want one warning that names %s", warns, err, name)
			}
		})
	}
	// What the Package itself holds is checked all the same.
	files := stepFiles(strings.Replace(strings.Replace(body, "%", "host/local", 1), "steps.a.outputs", "steps.b.outputs", 1))
	_, err := check(t, files, "kit")
	wantProblem(t, err, "defs/backup.yaml", "undefined field 'b'")
}

func TestAKindIsCheckedAfterThoseThatItsStepsRun(t *testing.T) {
	t.Parallel()
	// The Definitions are read in the order of their files, so archive comes first.
	reads := func(output string) map[string]string {
		fs := stepFiles(backup)
		fs["pkgs/kit/defs/archive.yaml"] = stepKind("Archive", "archives", "  actions:\n    - name: all\n      steps:\n        - { name: one, target: backup/shop, action: make }\n      outputs: { count: \"${steps.one.outputs."+output+"}\" }\n")
		return fs
	}
	k := compiled(t, mustInstall(t, reads("size")), "Archive")
	if ts, _ := k.Outputs("all").Root().Property("count").Types(); !slices.Equal(ts, []string{"integer"}) {
		t.Errorf("count is %v, want the integer that Backup gives", ts)
	}
	files := reads("sise")
	wantAt(t, install(t, files, nil).err, files, "pkgs/kit/defs/archive.yaml", `count: "${steps.one.outputs.sise}"`, `did you mean "size"?`)
}

func TestKindsWhoseStepsRunEachOtherTakeAnyOutput(t *testing.T) {
	t.Parallel()
	files := stepFiles("  actions:\n    - name: make\n      steps: [{ name: a, target: archive/x, action: make }]\n      outputs: { count: \"${steps.a.outputs.count}\" }\n")
	files["pkgs/kit/defs/archive.yaml"] = stepKind("Archive", "archives", "  actions:\n    - name: make\n      steps: [{ name: b, target: backup/x, action: make }]\n      outputs: { count: \"${steps.b.outputs.count}\" }\n")
	r := mustInstall(t, files)
	for _, name := range []string{"Archive", "Backup"} {
		k := compiled(t, r, name)
		if ts, typed := k.Outputs("make").Root().Property("count").Types(); typed {
			t.Errorf("count of %s is %v, want anything", name, ts)
		}
		if got := k.HeaviestTraits("make"); !cmp.Equal(got, kinds.Worst()) {
			t.Errorf("the traits of %s are %+v, want the heaviest of all", name, got)
		}
	}
}

func TestTheTraitsOfAnActionAreTheHeaviestOfItsSteps(t *testing.T) {
	t.Parallel()
	steps := map[string]string{
		"reads":   "steps: [{ target: host/local, action: look }]",
		"writes":  "steps: [{ target: host/local, action: look }, { target: \"${self.spec.host}\", action: exec, with: { args: [ls] } }]",
		"finally": "steps: [{ target: host/local, action: look }], finally: [{ target: host/local, action: wipe }]",
		"kind":    "steps: [{ target: backup/other, action: finally }]",
	}
	body := "  actions:\n"
	for _, name := range slices.Sorted(maps.Keys(steps)) {
		body += "    - { name: " + name + ", " + steps[name] + " }\n"
	}
	k := compiled(t, mustInstall(t, stepFiles(body)), "Backup")
	type traits struct {
		Effect        kinds.Effect
		Reversibility kinds.Reversibility
		Privilege     kinds.Privilege
	}
	for name, want := range map[string]traits{
		"reads":   {kinds.EffectRead, kinds.Reversible, kinds.PrivilegeUser},
		"writes":  {kinds.EffectWrite, kinds.Reversible, kinds.PrivilegeUser},
		"finally": {kinds.EffectWrite, kinds.Irreversible, kinds.PrivilegeRoot},
		"kind":    {kinds.EffectWrite, kinds.Irreversible, kinds.PrivilegeRoot},
	} {
		if h := k.HeaviestTraits(name); (traits{h.Effect, h.Reversibility, h.Privilege}) != want {
			t.Errorf("the traits of %s are %+v, want %+v", name, h, want)
		}
	}
}

func TestAnActionWithStepsImplementsAnInterfaceWithTheirTraits(t *testing.T) {
	t.Parallel()
	files := func(action string) map[string]string {
		return stepFiles("  implements: [{ interface: notify.example.com/v1 }]\n  actions: [{ name: send, inputs: { properties: { text: { type: string } } }, steps: [{ target: host/local, action: " + action + " }] }]\n")
	}
	wantProblem(t, install(t, files("look"), nil).err, backupFile, "has a lighter effect than the Interface")
	mustInstall(t, files("wipe"))
}

func TestAnActionSaysWhatItsStepsLeaveOpen(t *testing.T) {
	t.Parallel()
	const run = "steps: [{ name: run, target: host/local, action: exec, with: { args: [ls] } }]"
	files := stepFiles("  actions:\n" +
		"    - { name: open, " + run + " }\n" +
		"    - { name: said, traits: { reversibility: reversible, idempotent: true, privilege: user, runsPrograms: false }, " + run + " }\n" +
		"    - { name: wipes, traits: { reversibility: reversible }, steps: [{ target: host/local, action: wipe }] }\n" +
		"    - { name: sometimes, traits: { reversibility: reversible, idempotent: true }, traitsWhen: [{ when: has(self.spec.host), set: { reversibility: irreversible, idempotent: false } }], " + run + " }\n" +
		"    - { name: above, traits: { reversibility: reversible }, steps: [{ name: in, target: backup/other, action: open }] }\n" +
		"    - { name: both, traits: { reversibility: reversible }, steps: [{ name: in, target: backup/other, action: said }] }\n" +
		"    - { name: slot, traits: { reversibility: reversible }, steps: [{ target: \"${self.spec.notifier}\", action: send }] }\n")
	files["pkgs/tool/defs/host.yaml"] = strings.Replace(files["pkgs/tool/defs/host.yaml"], "effect: write, reversibility: reversible, idempotent: true, privilege: user, runsPrograms: true", "effect: write, privilege: user, runsPrograms: true", 1)
	k := compiled(t, mustInstall(t, files), "Backup")
	for name, want := range map[string]struct{ traits, open string }{
		"open":      {"irreversible false user true", "run"},
		"said":      {"reversible true user true", ""},
		"wipes":     {"irreversible false root false", ""},
		"sometimes": {"irreversible false user true", ""},
		"above":     {"reversible false user true", "in/run"},
		"both":      {"reversible true user true", ""},
		"slot":      {"irreversible false root true", ""},
	} {
		h := k.HeaviestTraits(name)
		if got := fmt.Sprint(h.Reversibility, " ", *h.Idempotent, " ", h.Privilege, " ", *h.RunsPrograms); got != want.traits {
			t.Errorf("the traits of %s are %s, want %s", name, got, want.traits)
		}
		if got := k.OpenStep(name); got != want.open {
			t.Errorf("the open step of %s is %q, want %q", name, got, want.open)
		}
	}
}

func TestAnActionSaysOfItsStepsNoLessThanTheInterfaceThatItImplements(t *testing.T) {
	t.Parallel()
	files := func(traits string) map[string]string {
		files := stepFiles("  implements: [{ interface: notify.example.com/v1 }]\n" +
			"  actions: [{ name: send, " + traits + "inputs: { properties: { text: { type: string } } }, steps: [{ target: host/local, action: exec, with: { args: [ls] } }] }]\n")
		files["pkgs/tool/defs/host.yaml"] = strings.Replace(files["pkgs/tool/defs/host.yaml"], "effect: write, reversibility: reversible,", "effect: write,", 1)
		files["pkgs/notify/defs/notifier.yaml"] = strings.Replace(files["pkgs/notify/defs/notifier.yaml"], "reversibility: reversible", "reversibility: irreversible", 1)
		return files
	}
	mustInstall(t, files(""))
	wantProblem(t, install(t, files("traits: { reversibility: reversible }, "), nil).err, backupFile, "has a lighter reversibility than the Interface")
}
