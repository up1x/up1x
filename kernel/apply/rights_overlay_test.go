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
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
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

func TestADeletedOverlayTellsOfWhatItPatchedOnlyToWhoMayGetIt(t *testing.T) {
	t.Parallel()
	const getCommands = `{"kinds": ["dev.example.com/Command"], "verbs": ["get"]}`
	for name, rules := range map[string][]string{"with get": {allOverlays, applyCommands, getCommands}, "without": {allOverlays, applyCommands}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newRightsEnv(t, rules...)
			job, o := e.command(""), overlay(t, "dev", `"name": "job"`, `{"spec": {"run": "patched"}}`)
			if err := e.applyAs(siti, job, o); err != nil {
				t.Fatal(err)
			}
			res, err := e.applier.Delete(t.Context(), apply.DeleteRequest{
				Targets: []render.ObjectRef{{APIVersion: o.APIVersion, Kind: o.Kind, Name: "dev"}}, Principal: budi, Surface: principal.CLI,
			})
			if err != nil {
				t.Fatal(err)
			}
			if want := len(rules) - 1; len(res.Changes) != want || res.Changes[0].Target.Kind != kinds.Overlay {
				t.Errorf("changes = %+v, want %d, the Overlay first", res.Changes, want)
			}
			if got := e.get(job).Effective["run"]; got != "true" {
				t.Errorf("effective run = %v, want true, as it is declared", got)
			}
		})
	}
}

func TestAnOverlayThatADeleteGoesByNamesThatOnlyToWhoMayGetIt(t *testing.T) {
	t.Parallel()
	const getCommands = `{"kinds": ["dev.example.com/Command"], "verbs": ["get"]}`
	for name, rules := range map[string][]string{"with get": {allOverlays, applyCommands, getCommands}, "without": {allOverlays, applyCommands}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newRightsEnv(t, rules...)
			job, o := e.command(""), overlay(t, "dev", `"name": "job"`, `{"spec": {"run": "patched"}}`)
			if err := e.applyAs(siti, job, o); err != nil {
				t.Fatal(err)
			}
			err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
				rec, err := tx.Get(t.Context(), job.Key())
				if err != nil {
					return err
				}
				rec.Object.Status = map[string]any{run.StatusDeletionRequested: "a-run"}
				_, err = tx.Update(t.Context(), rec, nil)
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			ae := refused(t, e.deleteAs(budi, o), apply.ReasonObjectInUse)
			d, _ := ae.Details.(apply.InUseByDetails)
			if len(d.Objects) != 1 {
				t.Fatalf("details = %+v, want one Overlay", ae.Details)
			}
			if told, want := strings.Contains(ae.Message, "job"), name == "with get"; told != want || len(d.Objects[0].Referrers) != len(rules)-2 {
				t.Errorf("refused with %q for %+v, want the Command named: %t", ae.Message, d.Objects, want)
			}
		})
	}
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

const (
	readCommands = `{"kinds": ["dev.example.com/Command"], "verbs": ["get"]}`
	readSettings = `{"kinds": ["dev.example.com/Setting"], "verbs": ["get"]}`
	useAny       = `{"kinds": ["up1x.dev/Secret"], "verbs": ["use"]}`
)

func TestAnOverlayThatReadsAnObjectNeedsGetBeforeItRenders(t *testing.T) {
	t.Parallel()
	const host = `{"spec": {"host": "${refs[\"setting/s\"].status.outputs.host}"}}`
	e := newRightsEnv(t, allOverlays, applyCommands, readCommands)
	if err := e.applyAs(siti, e.object("Setting", "s", `{"host": "s3cr3t-output"}`), e.command("")); err != nil {
		t.Fatal(err)
	}
	err := e.applyAs(budi, overlay(t, "spy", `"name": "job"`, host))
	forbidden(t, "a render that quotes an output", err)
	if err != nil && strings.Contains(err.Error(), "s3cr3t") {
		t.Errorf("the refusal quotes the output: %v", err)
	}

	// What the object read before needs no right.
	reads := e.object("Command", "job", `{"run": "${refs[\"setting/s\"].status.outputs.host}"}`)
	if _, err := e.try(apply.Request{FieldManager: "cli", Principal: siti, Force: true, Objects: []object.Object{reads}}); err != nil {
		t.Fatal(err)
	}
	if err := e.applyAs(budi, overlay(t, "plain", `"name": "job"`, `{"spec": {"host": "host/plain"}}`)); err != nil {
		t.Errorf("an Overlay beside what the object read before: %v", err)
	}
}

func TestAnOverlayTakenOffNeedsTheRightsOnWhatComesBack(t *testing.T) {
	t.Parallel()
	const (
		prod  = `{"env": {"KEY": {"secret": "prod-key", "key": "value"}}}`
		dev   = `{"spec": {"env": {"KEY": {"secret": "dev-token", "key": "value"}}}}`
		waits = `"run": "${refs[\"host/waiting\"].status.outputs.addr}"`
	)
	for name, tt := range map[string]struct {
		job, patch string
		// more is what budi needs besides, and refused what the audit log
		// holds without it.
		more, refused string
	}{
		"a Secret": {prod, dev, useAny, "!user:budi use Secret/prod-key"},
		"another key while the object waits": {
			`{"env": {"KEY": {"secret": "prod-key", "key": "value"}}, ` + waits + `}`,
			`{"spec": {"env": {"KEY": {"key": "other"}}}}`, useAny, "!user:budi use Secret/prod-key",
		},
		"an object that it reads": {`{"run": "${refs[\"setting/s\"].status.outputs.host}"}`, `{"spec": {"run": "true"}}`, readSettings, "!user:budi get Setting/s"},
	} {
		for way, take := range map[string]func(e *env, o object.Object) error{
			"delete": func(e *env, o object.Object) error { return e.deleteAs(budi, o) },
			"another target": func(e *env, o object.Object) error {
				o.Spec = kerneltest.Map(e.t, `{"target": {"kind": "Command", "name": "other"}, "patch": {"spec": {"run": "true"}}}`)
				_, err := e.try(apply.Request{FieldManager: "cli", Principal: budi, Force: true, Objects: []object.Object{o}})
				return err
			},
			"revert": func(e *env, o object.Object) error {
				_, err := e.applier.Revert(e.t.Context(), apply.RevertRequest{Target: o.Key(), Revision: 1, Principal: budi, Surface: principal.CLI})
				return err
			},
		} {
			t.Run(name+", "+way, func(t *testing.T) {
				t.Parallel()
				for _, allowed := range []bool{false, true} {
					rules := []string{allOverlays, applyCommands, readCommands}
					if allowed {
						rules = append(rules, tt.more)
					}
					e := newRightsEnv(t, rules...)
					o := overlay(t, "patch", `"name": "other"`, `{"spec": {"run": "true"}}`)
					if err := e.applyAs(siti, e.object("Setting", "s", `{"host": "x"}`), e.object("Command", "job", tt.job), o); err != nil {
						t.Fatal(err)
					}
					o = overlay(t, "patch", `"name": "job"`, tt.patch)
					if err := e.applyAs(siti, o); err != nil {
						t.Fatal(err)
					}
					err := take(e, o)
					if allowed {
						if err != nil {
							t.Errorf("with the right: %v", err)
						}
						continue
					}
					forbidden(t, name, err)
					if got := e.accesses(); len(got) == 0 || got[len(got)-1] != tt.refused {
						t.Errorf("audited rights = %v, want %s last", got, tt.refused)
					}
					if target, _ := e.get(o).Object.Spec["target"].(map[string]any); target["name"] != "job" {
						t.Errorf("the Overlay targets %v after a refusal", target)
					}
				}
			})
		}
	}
}

func TestAnOverlayTakenOffAnObjectThatNoLongerRendersNeedsAnOwner(t *testing.T) {
	t.Parallel()
	e := newRightsEnv(t, allOverlays, applyCommands, readCommands, useAny)
	o := overlay(t, "fix", `"name": "job"`, `{"spec": {"host": "host/plain"}}`)
	if err := e.applyAs(siti, o); err != nil {
		t.Fatal(err)
	}
	if err := e.applyAs(siti, e.object("Command", "job", `{"host": "not a host"}`)); err != nil {
		t.Fatal(err)
	}
	forbidden(t, "a delete", e.deleteAs(budi, o))
	if err := e.deleteAs(siti, o); err != nil {
		t.Errorf("a delete by an owner: %v", err)
	}
}

func TestAnOverlayOfNothingYetNeedsTheRightsOnWhatItWrites(t *testing.T) {
	t.Parallel()
	const key = `{"spec": {"env": {"KEY": `
	for name, tt := range map[string]struct{ patch, more string }{
		"the name of a Secret alone":      {key + `{"secret": "prod-key"}}}}`, useAny},
		"the key of a Secret alone":       {key + `{"key": "value"}}}}`, useAny},
		"an object that it reads":         {`{"spec": {"run": "${refs[\"setting/s\"].status.outputs.host}"}}`, readSettings},
		"an object to read, not there":    {`{"spec": {"run": "a ${refs[\"setting/later\"].status.outputs.host}"}}`, readSettings},
		"an object named without a kind":  {`{"spec": {"run": "${refs.s.status.outputs.host}"}}`, readSettings},
		"an object of nobody knows which": {`{"spec": {"run": "${refs.later.status.outputs.host}"}}`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			spy := overlay(t, "spy", `"name": "later"`, tt.patch)
			for _, more := range []string{"", tt.more} {
				rules := []string{allOverlays, applyCommands, useOwn}
				if more != "" {
					rules = append(rules, more)
				}
				e := newRightsEnv(t, rules...)
				if err := e.applyAs(siti, e.object("Setting", "s", `{"host": "x"}`)); err != nil {
					t.Fatal(err)
				}
				err := e.applyAs(budi, spy)
				if more == "" {
					forbidden(t, name, err)
				} else if err != nil {
					t.Errorf("with the right: %v", err)
				}
			}
		})
	}
	e := newRightsEnv(t, allOverlays, applyCommands, useOwn)
	if err := e.applyAs(budi, overlay(t, "mine", `"name": "later"`, key+`{"secret": "dev-token"}}}}`)); err != nil {
		t.Errorf("the name of a Secret that budi may use: %v", err)
	}
}

func TestARefusalNamesNoObjectThatTheCallerMayNotRead(t *testing.T) {
	t.Parallel()
	const job = `{"env": {"KEY": {"secret": "${refs[\"setting/s\"].status.outputs.secret}", "key": "value"}}}`
	for name, tt := range map[string]struct {
		read string
		try  func(e *env) error
		// hidden is what only a caller with read is told.
		hidden []string
		access string
	}{
		"an object that reads the one sent": {readCommands, func(e *env) error {
			_, err := e.try(apply.Request{FieldManager: "cli", Principal: budi, Force: true, Objects: []object.Object{e.object("Setting", "s", `{"secret": "prod-key"}`)}})
			return err
		}, []string{"job", "prod-key"}, "!user:budi use Secret/prod-key"},
		"the Secret of an object that the one sent refers to": {readHosts, func(e *env) error {
			return e.applyAs(budi, e.object("Command", "mine", `{"host": "host/prod"}`))
		}, []string{"prod-key"}, "!user:budi use Secret/prod-key"},
		"an object that an Overlay patched": {readCommands, func(e *env) error {
			return e.deleteAs(budi, overlay(e.t, "patch", `"name": "job"`, `{}`))
		}, []string{"job"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, reads := range []bool{false, true} {
				rules := []string{
					applySettings, useOwn, `{"kinds": ["up1x.dev/Overlay"], "verbs": ["delete", "apply"]}`,
					`{"kinds": ["dev.example.com/Command"], "verbs": ["apply"], "when": "object.metadata.name == 'mine'"}`,
				}
				if reads {
					rules = append(rules, tt.read)
				}
				e := newRightsEnv(t, rules...)
				if err := e.applyAs(siti, e.object("Setting", "s", `{"secret": "dev-token"}`), e.object("Command", "job", job), overlay(t, "patch", `"name": "job"`, `{"spec": {"run": "true"}}`)); err != nil {
					t.Fatal(err)
				}
				err := tt.try(e)
				forbidden(t, name, err)
				if err == nil {
					continue
				}
				for _, s := range tt.hidden {
					if strings.Contains(err.Error(), s) != reads {
						t.Errorf("with get %t: the refusal %q names %s: %t", reads, err, s, !reads)
					}
				}
				if got := e.accesses(); tt.access != "" && got[len(got)-1] != tt.access {
					t.Errorf("audited rights = %v, want %s last", got, tt.access)
				}
			}
		})
	}
}
