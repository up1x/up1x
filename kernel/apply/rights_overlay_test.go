package apply_test

import (
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/render"
)

var siti = principal.User("siti")

const (
	allOverlays   = `{"kinds": ["up1x.dev/Overlay"], "verbs": ["apply", "delete"]}`
	notProd       = `{"kinds": ["dev.example.com/Command"], "verbs": ["apply"], "when": "object.metadata.labels[?'env'].orValue('') != 'prod'"}`
	onlyDev       = `{"kinds": ["dev.example.com/Command"], "verbs": ["apply"], "when": "object.metadata.labels[?'env'].orValue('') == 'dev'"}`
	applyCommands = `{"kinds": ["dev.example.com/Command"], "verbs": ["apply"]}`
	applySettings = `{"kinds": ["dev.example.com/Setting"], "verbs": ["apply"]}`
)

// overlay returns an Overlay of Commands with the target and the patch.
func overlay(t *testing.T, name, target, patch string) object.Object {
	t.Helper()
	return object.Object{APIVersion: kinds.APIVersion, Kind: kinds.Overlay, Metadata: object.Meta{Name: name}, Spec: kerneltest.Map(t,
		`{"target": {"kind": "Command", `+target+`}, "patch": `+patch+`}`)}
}

// command returns the Command job with the label env, unless it is empty.
func (e *env) command(env string) object.Object {
	o := e.object("Command", "job", `{"run": "true"}`)
	if env != "" {
		o.Metadata.Labels = map[string]string{"env": env}
	}
	return o
}

func (e *env) applyAs(p principal.Principal, objs ...object.Object) error {
	e.t.Helper()
	_, err := e.try(apply.Request{FieldManager: "cli", Principal: p, Objects: objs})
	return err
}

func (e *env) deleteAs(p principal.Principal, obj object.Object) error {
	e.t.Helper()
	_, err := e.applier.Delete(e.t.Context(), apply.DeleteRequest{
		Targets: []render.ObjectRef{{APIVersion: obj.APIVersion, Kind: obj.Kind, Name: obj.Metadata.Name}}, Principal: p, Surface: principal.CLI,
	})
	return err
}

func TestAnOverlayNeedsApplyOnWhatItPatches(t *testing.T) {
	t.Parallel()
	const evil = `{"spec": {"run": "evil"}}`
	for name, tt := range map[string]struct {
		rule, env, target, patch string
		want                     bool
	}{
		"an object that a when leaves out":     {notProd, "prod", `"name": "job"`, evil, false},
		"an object that it may apply":          {notProd, "dev", `"name": "job"`, evil, true},
		"a label that makes a when true":       {onlyDev, "", `"name": "job"`, `{"metadata": {"labels": {"env": "dev"}}, "spec": {"run": "evil"}}`, false},
		"a label that makes a when false":      {notProd, "", `"name": "job"`, `{"metadata": {"labels": {"env": "prod"}}}`, false},
		"a selector":                           {notProd, "dev", `"labelSelector": {"env": "dev"}`, evil, false},
		"a selector, by a rule without a when": {applyCommands, "dev", `"labelSelector": {"env": "dev"}`, evil, true},
		"nothing yet":                          {notProd, "dev", `"name": "later"`, evil, false},
		"nothing yet, without a when":          {applyCommands, "dev", `"name": "later"`, evil, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newRightsEnv(t, allOverlays, tt.rule)
			job := e.command(tt.env)
			if err := e.applyAs(siti, job); err != nil {
				t.Fatal(err)
			}
			err := e.applyAs(budi, overlay(t, "spy", tt.target, tt.patch))
			if tt.want {
				if err != nil {
					t.Errorf("refused: %v", err)
				}
				return
			}
			forbidden(t, name, err)
			if got := e.get(job).Effective["run"]; got != "true" {
				t.Errorf("effective run = %v after a refusal, want true", got)
			}
		})
	}
}

func TestAChangeOfAnOverlayCountsWhatItPatchedBefore(t *testing.T) {
	t.Parallel()
	e := newRightsEnv(t, allOverlays, notProd)
	dev := e.command("dev")
	dev.Metadata.Name = "dev"
	onProd, onDev := overlay(t, "patch", `"name": "job"`, `{"spec": {"run": "prod"}}`), overlay(t, "patch", `"name": "dev"`, `{"spec": {"run": "dev"}}`)
	for _, o := range []object.Object{onDev, onProd} {
		if err := e.applyAs(siti, e.command("prod"), dev, o); err != nil {
			t.Fatal(err)
		}
	}
	_, err := e.try(apply.Request{FieldManager: "cli", Principal: budi, Force: true, Objects: []object.Object{onDev}})
	forbidden(t, "a target taken off an object", err)
	forbidden(t, "a delete", e.deleteAs(budi, onProd))
	if e.get(onProd).Object.Metadata.UID == "" {
		t.Error("the refused delete took the Overlay away")
	}
	// The other way, by a revert.
	if err := e.applyAs(siti, onDev); err != nil {
		t.Fatal(err)
	}
	_, err = e.applier.Revert(t.Context(), apply.RevertRequest{Target: onProd.Key(), Revision: 2, Principal: budi, Surface: principal.CLI})
	forbidden(t, "a revert", err)
	if err := e.deleteAs(budi, onDev); err != nil {
		t.Errorf("a delete of one on an object that budi may apply: %v", err)
	}
}

func TestADeleteOfAnOverlayCountsWhatItLeaves(t *testing.T) {
	t.Parallel()
	e := newRightsEnv(t, allOverlays, onlyDev)
	o := overlay(t, "dev", `"name": "job"`, `{"metadata": {"labels": {"env": "dev"}}}`)
	if err := e.applyAs(siti, e.command(""), o); err != nil {
		t.Fatal(err)
	}
	forbidden(t, "a delete that takes the label away", e.deleteAs(budi, o))
}

func TestAnObjectThatNamesASecretForAnotherNeedsUseOnIt(t *testing.T) {
	t.Parallel()
	for name, spec := range map[string]string{
		"the name of a Secret":    `{"env": {"KEY": {"secret": "${refs[\"setting/s\"].status.outputs.secret}", "key": "value"}}}`,
		"a Host that holds a one": `{"host": "${refs[\"setting/s\"].status.outputs.host}"}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newRightsEnv(t, applySettings, useOwn)
			job := e.object("Command", "job", spec)
			if err := e.applyAs(siti, e.object("Setting", "s", `{"secret": "dev-token", "host": "host/plain"}`), job); err != nil {
				t.Fatal(err)
			}
			before := e.get(job)
			change := apply.Request{FieldManager: "cli", Principal: budi, Force: true, Objects: []object.Object{e.object("Setting", "s", `{"secret": "prod-key", "host": "host/prod"}`)}}
			_, err := e.try(change)
			forbidden(t, name, err)
			if got := e.accesses(); got[len(got)-1] != "!user:budi use Secret/prod-key" {
				t.Errorf("audited rights = %v, want the refusal last", got)
			}
			if e.get(job).Object.Metadata.ResourceVersion != before.Object.Metadata.ResourceVersion {
				t.Error("the refused apply changed the Command")
			}
			// One that it may use passes.
			change.Objects = []object.Object{e.object("Setting", "s", `{"secret": "dev-token", "host": "host/plain"}`)}
			if _, err := e.try(change); err != nil {
				t.Error(err)
			}
		})
	}
}

func TestAReferenceWithATemplateInItNeedsUseOnEverySecret(t *testing.T) {
	t.Parallel()
	const getSettings = `{"kinds": ["dev.example.com/Setting"], "verbs": ["get"]}`
	const secret = `${refs[\"setting/s\"].status.outputs.secret}`
	for name, tt := range map[string]func(e *env) object.Object{
		"the name of a Secret": func(e *env) object.Object {
			return e.object("Command", "job", `{"env": {"KEY": {"secret": "`+secret+`", "key": "value"}}}`)
		},
		"the key of a Secret": func(e *env) object.Object {
			return e.object("Command", "job", `{"env": {"KEY": {"secret": "dev-token", "key": "`+secret+`"}}}`)
		},
		"what a child of a Composition takes": func(e *env) object.Object {
			return e.object("App", "app", `{"token": "`+secret+`"}`)
		},
		"an Overlay": func(e *env) object.Object {
			return overlay(e.t, "later", `"name": "later"`, `{"spec": {"env": {"KEY": {"secret": "`+secret+`", "key": "value"}}}}`)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// budi may use the Secret that it names now, but not every one.
			e := newRightsEnv(t, applyAll, useOwn, getSettings)
			if err := e.applyAs(siti, e.object("Setting", "s", `{"secret": "dev-token"}`)); err != nil {
				t.Fatal(err)
			}
			forbidden(t, name, e.applyAs(budi, tt(e)))
			if got := e.accesses(); got[len(got)-1] != "!user:budi use Secret/" {
				t.Errorf("audited rights = %v, want use on every Secret refused", got)
			}
		})
	}
}

func TestAnErrorTellsNothingOfWhatTheCallerMayNotRead(t *testing.T) {
	t.Parallel()
	e := newRightsEnv(t, applyCommands, applySettings)
	if err := e.applyAs(siti, e.object("Setting", "s", `{"host": "s3cr3t-output"}`)); err != nil {
		t.Fatal(err)
	}
	job := e.object("Command", "job", `{"host": "${refs[\"setting/s\"].status.outputs.host}"}`)
	for _, dry := range []bool{true, false} {
		_, err := e.try(apply.Request{FieldManager: "cli", Principal: budi, Objects: []object.Object{job}, DryRun: dry})
		forbidden(t, "a render that quotes an output", err)
	}
	// What budi applies makes the object of another fail, with its values.
	mine := e.object("Command", "theirs", `{"host": "host/plain", "run": "${refs[\"setting/s\"].status.outputs.host}", "env": {"KEY": {"secret": "${refs[\"setting/s\"].status.outputs.secret}", "key": "value"}}}`)
	if err := e.applyAs(siti, e.object("Setting", "s", `{"host": "x", "secret": "dev-token"}`), mine); err != nil {
		t.Fatal(err)
	}
	_, err := e.try(apply.Request{FieldManager: "cli", Principal: budi, Force: true, Objects: []object.Object{e.object("Setting", "s", `{"secret": "Not A Name"}`)}})
	refused(t, err, apply.ReasonInvalidSpec)
	if strings.Contains(err.Error(), "theirs") || strings.Contains(err.Error(), "KEY") {
		t.Errorf("the error tells of an object that budi may not get: %v", err)
	}
}

func TestAPluginThatWritesReadyDoesNotEndTheWait(t *testing.T) {
	t.Parallel()
	const deleteDev = `{"kinds": ["dev.example.com/Command"], "verbs": ["delete"], "when": "object.metadata.labels[?'env'].orValue('') == 'dev'"}`
	e := newRightsEnv(t, deleteDev, applyCommands, useOwn)
	job := e.command("dev")
	if err := e.applyAs(siti, job, e.object("Host", "later", `{}`)); err != nil {
		t.Fatal(err)
	}
	// Both are declared otherwise now, and wait: what they were is no more.
	job = e.object("Command", "job", `{"run": "${refs[\"host/waiting\"].status.outputs.addr}"}`)
	job.Metadata.Labels = map[string]string{"env": "prod"}
	host := e.object("Host", "later", `{"address": "${refs[\"host/prod\"].status.outputs.addr}", "identity": {"secret": "prod-key", "key": "value"}}`)
	if err := e.applyAs(siti, job, host); err != nil {
		t.Fatal(err)
	}
	e.setOutputs(job, map[string]any{})
	e.setOutputs(host, map[string]any{})
	forbidden(t, "a delete", e.deleteAs(budi, job))
	forbidden(t, "a reference to the Host", e.applyAs(budi, e.object("Command", "spy", `{"host": "host/later"}`)))
}

func TestARevertSaysTheSameOfAnObjectLeftOutAsOfNone(t *testing.T) {
	t.Parallel()
	e := newRightsEnv(t, notProd)
	if err := e.applyAs(siti, e.command("prod")); err != nil {
		t.Fatal(err)
	}
	var said []string
	for _, name := range []string{"job", "nobody"} {
		o := e.object("Command", name, `{}`)
		_, err := e.applier.Revert(t.Context(), apply.RevertRequest{Target: o.Key(), Revision: 1, Principal: budi, Surface: principal.CLI})
		forbidden(t, "revert "+name, err)
		said = append(said, strings.ReplaceAll(err.Error(), name, "it"))
	}
	if said[0] != said[1] {
		t.Errorf("the refusals tell which object exists: %q", said)
	}
	// Nor does an apply tell who owns the fields of an object left out.
	o := e.object("Command", "job", `{"run": "evil"}`)
	_, err := e.try(apply.Request{FieldManager: "web", Principal: budi, Objects: []object.Object{o}})
	forbidden(t, "an apply with a conflict", err)
}
